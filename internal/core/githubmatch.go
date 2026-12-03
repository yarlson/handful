package core

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"handful/internal/github"
)

// githubActions are the actions that GitHub's events report, per category. A trigger offers
// only these, and matches an event only when its action is one of them.
var githubActions = map[string][]string{
	github.KindPullRequest: {"opened", "closed", "merged", "reopened", "assigned", "unassigned", "labeled", "unlabeled"},
	github.KindIssue:       {"opened", "closed", "reopened", "assigned", "unassigned", "labeled", "unlabeled"},
	github.KindRelease:     {"published"},
}

// githubFilterFields are the fields that a trigger's filters can test, per category. A
// release has none.
var githubFilterFields = map[string][]string{
	github.KindPullRequest: {"author", "title", "body", "base_branch", "head_branch", "labels", "is_draft", "is_merged"},
	github.KindIssue:       {"author", "title", "body", "labels"},
}

// The filter operators.
const (
	opEquals       = "equals"
	opContains     = "contains"
	opStartsWith   = "starts_with"
	opIsOneOf      = "is_one_of"
	opIsNotOneOf   = "is_not_one_of"
	opMatchesRegex = "matches_regex"
)

var githubFilterOps = []string{opEquals, opContains, opStartsWith, opIsOneOf, opIsNotOneOf, opMatchesRegex}

const maxGitHubFilterValue = 500

// GitHubFilter is one filter row of a GitHub trigger: the field of the pull request or issue,
// the operator and the value. Values compare case-sensitively. "is one of" and "is not one of"
// take a comma-separated list. "matches regex" tests the whole value, and "." also matches a
// line break. The labels field matches when any label matches, and "is not one of" when no
// label is in the list. is_draft and is_merged take only "equals", with "true" or "false".
type GitHubFilter struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

// githubFilter is a GitHubFilter ready to test.
type githubFilter struct {
	GitHubFilter
	list []string
	re   *regexp.Regexp
}

// compile checks filter f of a trigger on category and returns it ready to test.
func (f GitHubFilter) compile(category string) (githubFilter, error) {
	if !slices.Contains(githubFilterFields[category], f.Field) {
		return githubFilter{}, invalid("a %s trigger has no filter field %q", categoryWords(category), f.Field)
	}
	if !slices.Contains(githubFilterOps, f.Op) {
		return githubFilter{}, invalid("filter operator %q is not one of %s", f.Op, strings.Join(githubFilterOps, ", "))
	}
	if utf8.RuneCountInString(f.Value) > maxGitHubFilterValue {
		return githubFilter{}, invalid("a filter value must be at most %d characters", maxGitHubFilterValue)
	}
	out := githubFilter{GitHubFilter: f}
	if f.Field == "is_draft" || f.Field == "is_merged" {
		if f.Op != opEquals || (f.Value != "true" && f.Value != "false") {
			return githubFilter{}, invalid("filter %s takes only equals, with true or false", f.Field)
		}
		return out, nil
	}
	if f.Op == opIsOneOf || f.Op == opIsNotOneOf {
		if out.list = filterList(f.Value); len(out.list) == 0 {
			return githubFilter{}, invalid("filter %s %s needs at least one value", f.Field, f.Op)
		}
		return out, nil
	}
	if f.Op != opMatchesRegex {
		return out, nil
	}
	re, err := regexp.Compile(`(?s)\A(?:` + f.Value + `)\z`)
	if err != nil {
		return githubFilter{}, invalid("filter %s: regex %q: %v", f.Field, f.Value, err)
	}
	out.re = re
	return out, nil
}

// filterList returns the values of comma-separated list, without blanks.
func filterList(list string) []string {
	var out []string
	for v := range strings.SplitSeq(list, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// matches reports whether item it passes the filter.
func (f githubFilter) matches(it github.Item) bool {
	values := filterValues(f.Field, it)
	if f.Op == opIsNotOneOf {
		return !slices.ContainsFunc(values, func(v string) bool { return slices.Contains(f.list, v) })
	}
	return slices.ContainsFunc(values, f.test)
}

// test reports whether value v passes the filter's operator.
func (f githubFilter) test(v string) bool {
	switch f.Op {
	case opContains:
		return strings.Contains(v, f.Value)
	case opStartsWith:
		return strings.HasPrefix(v, f.Value)
	case opIsOneOf:
		return slices.Contains(f.list, v)
	case opMatchesRegex:
		return f.re.MatchString(v)
	}
	return v == f.Value
}

// filterValues returns the values of field of item it; labels has one per label.
func filterValues(field string, it github.Item) []string {
	switch field {
	case "author":
		return []string{it.Author}
	case "title":
		return []string{it.Title}
	case "body":
		return []string{it.Body}
	case "base_branch":
		return []string{it.Base}
	case "head_branch":
		return []string{it.Head}
	case "labels":
		return it.Labels
	case "is_draft":
		return []string{strconv.FormatBool(it.Draft)}
	}
	return []string{strconv.FormatBool(it.Merged)}
}

// categoryWords names a trigger category in the words of the run's header and chat lines.
func categoryWords(category string) string {
	return strings.ReplaceAll(category, "_", " ")
}

// githubStartedBy is what an event run that event e of repo started says after "started by".
// It holds only checked values: the repository was checked at save, the category and action
// are in githubActions, and the number is a number.
func githubStartedBy(repo string, e github.Event) string {
	if e.Kind == github.KindRelease {
		return fmt.Sprintf("a GitHub event: release %s in %s", e.Action, repo)
	}
	return fmt.Sprintf("a GitHub event: %s #%d %s in %s", categoryWords(e.Kind), e.Number, e.Action, repo)
}

// bodyCut ends a body that the payload had to cut; %d is the number of characters left out.
const bodyCut = "\n[Handful cut the body here: %d more characters are not shown.]"

// githubPayload is the text of an event run that event e of repo started: a fixed-shape
// summary of the event, with the pull request or issue it, nil for a release. The body is
// cut so that the text, with closing tags of the payload block neutralised, stays within
// MaxEventText characters.
func githubPayload(repo string, e github.Event, it *github.Item) string {
	var b strings.Builder
	line := func(name, value string) {
		fmt.Fprintf(&b, "%s: %s\n", name, payloadEnd.ReplaceAllString(value, "&lt;/routine-fire-payload"))
	}
	line("Repository", repo)
	line("Event", categoryWords(e.Kind))
	line("Action", e.Action)
	var body string
	if r := e.Release; r != nil {
		line("Tag", r.Tag)
		line("URL", r.URL)
		line("Actor", e.Actor)
		line("Title", r.Name)
		body = r.Body
	} else {
		line("Number", strconv.FormatInt(e.Number, 10))
		line("URL", it.URL)
		line("Actor", e.Actor)
		line("Title", it.Title)
		line("Labels", strings.Join(it.Labels, ", "))
		if e.Kind == github.KindPullRequest {
			line("Base branch", it.Base)
			line("Head branch", it.Head)
		}
		body = it.Body
	}
	b.WriteString("Body:\n")
	head := b.String()
	body = payloadEnd.ReplaceAllString(body, "&lt;/routine-fire-payload")
	room := MaxEventText - utf8.RuneCountInString(head)
	if n := utf8.RuneCountInString(body); n > room {
		mark := fmt.Sprintf(bodyCut, n)
		keep := max(room-utf8.RuneCountInString(mark), 0)
		body = firstRunes(body, keep) + fmt.Sprintf(bodyCut, n-keep)
	}
	return firstRunes(head+body, MaxEventText)
}

// firstRunes returns the first n characters of s.
func firstRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}
