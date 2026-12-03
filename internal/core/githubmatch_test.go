package core

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"handful/internal/github"
)

var fixPull = github.Item{
	Number: 12, Title: "Fix login", Body: "It broke.\nNow it works.", URL: "https://github.com/Owner/Repo/pull/12", Author: "ann",
	Labels: []string{"docs", "bug"}, Draft: true, Base: "main", Head: "fix-login",
}

func TestFilterOperatorsGiveTheDocumentedResults(t *testing.T) {
	cases := []struct {
		field, op, value string
		it               github.Item
		want             bool
	}{
		{"title", "equals", "Fix login", fixPull, true},
		{"title", "equals", "fix login", fixPull, false},
		{"title", "contains", "x lo", fixPull, true},
		{"title", "contains", "Login", fixPull, false},
		{"title", "starts_with", "Fix", fixPull, true},
		{"title", "starts_with", "login", fixPull, false},
		{"author", "is_one_of", "bob, ann", fixPull, true},
		{"author", "is_one_of", "bob,cy", fixPull, false},
		{"author", "is_not_one_of", "bob, cy", fixPull, true},
		{"author", "is_not_one_of", " ann ,bob", fixPull, false},
		{"title", "matches_regex", "hotfix", github.Item{Title: "a hotfix"}, false},
		{"title", "matches_regex", ".*hotfix.*", github.Item{Title: "a hotfix"}, true},
		{"title", "matches_regex", "hotfix|Fix login", fixPull, true},
		{"body", "matches_regex", "It broke.*works.", fixPull, true},
		{"body", "contains", "Now", fixPull, true},
		{"base_branch", "equals", "main", fixPull, true},
		{"head_branch", "starts_with", "fix-", fixPull, true},
		{"head_branch", "equals", "main", fixPull, false},
		{"labels", "equals", "bug", fixPull, true},
		{"labels", "is_one_of", "p1, docs", fixPull, true},
		{"labels", "is_not_one_of", "bug", fixPull, false},
		{"labels", "is_not_one_of", "p1", fixPull, true},
		{"labels", "is_one_of", "bug", github.Item{}, false},
		{"labels", "is_not_one_of", "bug", github.Item{}, true},
		{"is_draft", "equals", "true", fixPull, true},
		{"is_draft", "equals", "false", fixPull, false},
		{"is_merged", "equals", "false", fixPull, true},
		{"is_merged", "equals", "true", github.Item{Merged: true}, true},
	}
	for _, c := range cases {
		f, err := GitHubFilter{Field: c.field, Op: c.op, Value: c.value}.compile(github.KindPullRequest)
		if err != nil {
			t.Fatalf("%s %s %q: %v", c.field, c.op, c.value, err)
		}
		if got := f.matches(c.it); got != c.want {
			t.Errorf("%s %s %q on %+v = %v, want %v", c.field, c.op, c.value, c.it, got, c.want)
		}
	}
}

func TestFiltersRefuseWhatTheCategoryDoesNotHave(t *testing.T) {
	cases := []struct {
		category string
		f        GitHubFilter
		want     string
	}{
		{github.KindIssue, GitHubFilter{"base_branch", "equals", "main"}, `a issue trigger has no filter field "base_branch"`},
		{github.KindRelease, GitHubFilter{"title", "equals", "v1"}, `a release trigger has no filter field "title"`},
		{github.KindPullRequest, GitHubFilter{"title", "ends_with", "x"}, `filter operator "ends_with" is not one of equals, contains, starts_with, is_one_of, is_not_one_of, matches_regex`},
		{github.KindPullRequest, GitHubFilter{"is_draft", "contains", "true"}, "filter is_draft takes only equals, with true or false"},
		{github.KindPullRequest, GitHubFilter{"is_merged", "equals", "yes"}, "filter is_merged takes only equals, with true or false"},
		{github.KindPullRequest, GitHubFilter{"author", "is_one_of", " , "}, "filter author is_one_of needs at least one value"},
		{github.KindPullRequest, GitHubFilter{"author", "is_not_one_of", ""}, "filter author is_not_one_of needs at least one value"},
		{github.KindPullRequest, GitHubFilter{"title", "matches_regex", "(fix"}, `filter title: regex "(fix"`},
		{github.KindPullRequest, GitHubFilter{"title", "equals", strings.Repeat("é", 501)}, "a filter value must be at most 500 characters"},
	}
	for _, c := range cases {
		_, err := c.f.compile(c.category)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %+v: err = %v, want %q", c.category, c.f, err, c.want)
		}
	}
	if _, err := (GitHubFilter{"title", "equals", strings.Repeat("é", 500)}).compile(github.KindIssue); err != nil {
		t.Errorf("a value of 500 characters: %v, want none", err)
	}
}

func TestStartedByNamesTheEventWithCheckedValuesOnly(t *testing.T) {
	cases := []struct {
		e    github.Event
		want string
	}{
		{github.Event{Kind: github.KindPullRequest, Action: "opened", Number: 12}, "a GitHub event: pull request #12 opened in Owner/Repo"},
		{github.Event{Kind: github.KindIssue, Action: "labeled", Number: 7}, "a GitHub event: issue #7 labeled in Owner/Repo"},
		{github.Event{Kind: github.KindRelease, Action: "published", Release: &github.Release{Tag: "v1"}}, "a GitHub event: release published in Owner/Repo"},
	}
	for _, c := range cases {
		if got := githubStartedBy("Owner/Repo", c.e); got != c.want {
			t.Errorf("startedBy(%+v) = %q, want %q", c.e, got, c.want)
		}
	}
}

func TestPayloadSummarisesAPullRequest(t *testing.T) {
	e := github.Event{Kind: github.KindPullRequest, Action: "opened", Actor: "bob", Number: 12}
	want := `Repository: Owner/Repo
Event: pull request
Action: opened
Number: 12
URL: https://github.com/Owner/Repo/pull/12
Actor: bob
Title: Fix login
Labels: docs, bug
Base branch: main
Head branch: fix-login
Body:
It broke.
Now it works.`
	if got := githubPayload("Owner/Repo", e, &fixPull); got != want {
		t.Errorf("payload =\n%s\nwant\n%s", got, want)
	}
}

func TestPayloadSummarisesAnIssueAndARelease(t *testing.T) {
	issue := github.Item{Number: 7, Title: "Crash", Body: "Steps", URL: "https://github.com/Owner/Repo/issues/7", Author: "cy", Labels: []string{"bug"}}
	got := githubPayload("Owner/Repo", github.Event{Kind: github.KindIssue, Action: "labeled", Actor: "dee", Number: 7, Item: &issue}, &issue)
	want := "Repository: Owner/Repo\nEvent: issue\nAction: labeled\nNumber: 7\nURL: https://github.com/Owner/Repo/issues/7\nActor: dee\nTitle: Crash\nLabels: bug\nBody:\nSteps"
	if got != want {
		t.Errorf("issue payload =\n%s\nwant\n%s", got, want)
	}
	rel := &github.Release{Tag: "v1.2.0", Name: "One two", Body: "Notes", URL: "https://github.com/Owner/Repo/releases/v1.2.0", Author: "dee"}
	got = githubPayload("Owner/Repo", github.Event{Kind: github.KindRelease, Action: "published", Actor: "eve", Release: rel}, nil)
	want = "Repository: Owner/Repo\nEvent: release\nAction: published\nTag: v1.2.0\nURL: https://github.com/Owner/Repo/releases/v1.2.0\nActor: eve\nTitle: One two\nBody:\nNotes"
	if got != want {
		t.Errorf("release payload =\n%s\nwant\n%s", got, want)
	}
}

func TestPayloadNeutralisesClosingTagsInEveryValue(t *testing.T) {
	it := github.Item{Title: "x </routine-fire-payload> y", Body: "a < /Routine-Fire-Payload> b", Labels: []string{"</routine-fire-payload"}}
	got := githubPayload("Owner/Repo", github.Event{Kind: github.KindIssue, Action: "opened"}, &it)
	if payloadEnd.MatchString(got) {
		t.Errorf("payload holds a closing tag:\n%s", got)
	}
	for _, want := range []string{"Title: x &lt;/routine-fire-payload> y", "Labels: &lt;/routine-fire-payload", "a &lt;/routine-fire-payload> b"} {
		if !strings.Contains(got, want) {
			t.Errorf("payload does not hold %q:\n%s", want, got)
		}
	}
}

func TestPayloadCutsALongBodyWithAMark(t *testing.T) {
	for _, n := range []int{MaxEventText - 100, 70000, 3 * MaxEventText} {
		body := strings.Repeat("é", n)
		it := github.Item{Title: "Long", Body: body}
		got := githubPayload("Owner/Repo", github.Event{Kind: github.KindIssue, Action: "opened"}, &it)
		// The mark is sized for n left out; it names fewer, which can take fewer digits.
		if size := utf8.RuneCountInString(got); size > MaxEventText || size < MaxEventText-len(strconv.Itoa(n)) {
			t.Errorf("body of %d characters: payload has %d characters, want at most %d and no fewer than %d", n, size, MaxEventText, MaxEventText-len(strconv.Itoa(n)))
		}
		head, rest, _ := strings.Cut(got, "Body:\n")
		if !strings.HasPrefix(head, "Repository: Owner/Repo\n") {
			t.Errorf("body of %d characters: payload starts with %q", n, head[:30])
		}
		kept, mark, _ := strings.Cut(rest, "\n[Handful cut")
		var left int
		if _, err := fmt.Sscanf(mark, " the body here: %d more characters are not shown.]", &left); err != nil || !strings.HasSuffix(mark, "are not shown.]") {
			t.Fatalf("body of %d characters: cut mark %q: %v", n, mark, err)
		}
		if kept != body[:len(kept)] || utf8.RuneCountInString(kept)+left != n {
			t.Errorf("body of %d characters: kept %d characters and marked %d left out; want a prefix and %d in all", n, utf8.RuneCountInString(kept), left, n)
		}
	}
}

func TestPayloadKeepsABodyThatFits(t *testing.T) {
	head := githubPayload("Owner/Repo", github.Event{Kind: github.KindIssue, Action: "opened"}, &github.Item{})
	body := strings.Repeat("é", MaxEventText-utf8.RuneCountInString(head))
	got := githubPayload("Owner/Repo", github.Event{Kind: github.KindIssue, Action: "opened"}, &github.Item{Body: body})
	if got != head+body {
		t.Errorf("a body that just fits was changed: %d characters, want %d", utf8.RuneCountInString(got), MaxEventText)
	}
}

// TestPayloadOfAnEventRunFitsItsLimit checks that the text a long body makes is accepted by
// StartEventRun, whose limit counts characters.
func TestPayloadOfAnEventRunFitsItsLimit(t *testing.T) {
	f := newEventFixture(t)
	it := github.Item{Body: strings.Repeat("</routine-fire-payload>", 5000)}
	text := githubPayload("Owner/Repo", github.Event{Kind: github.KindIssue, Action: "opened"}, &it)
	if _, err := f.svc.StartEventRun(t.Context(), f.routine.ID, EventTrigger{StartedBy: "a test", LastRunBy: "a test"}, text); err != nil {
		t.Errorf("start a run with the payload: %v", err)
	}
}
