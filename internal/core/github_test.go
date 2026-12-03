package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"handful/internal/github"
)

// chatTexts returns the texts of the chat events of type typ of bot botID, oldest first.
func chatTexts(t *testing.T, svc *Service, botID, typ string) []string {
	t.Helper()
	entries, err := svc.Entries(context.Background(), botID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		var body struct{ Type, Text string }
		if json.Unmarshal(e.Body, &body) == nil && body.Type == typ {
			out = append(out, body.Text)
		}
	}
	return out
}

func TestABotsTriggerChangesPutALineInItsChat(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	off := false
	specs := []GitHubTriggerSpec{
		prOpened,
		{Repo: "owner/repo", Category: github.KindIssue, Filters: []GitHubFilter{{Field: "labels", Op: "is_one_of", Value: "bug,crash"}}, SkipMine: &off},
		{Repo: "owner/repo", Category: github.KindRelease, Action: "published", SkipBots: &off},
	}
	var added []GitHubTrigger
	for _, spec := range specs {
		tr, err := f.svc.AddGitHubTrigger(ctx, f.routine.ID, spec, "Scout")
		if err != nil {
			t.Fatalf("add %+v: %v", spec, err)
		}
		added = append(added, tr)
	}
	if err := f.svc.DeleteGitHubTrigger(ctx, f.routine.ID, added[1].ID, "Scout"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`Added a GitHub trigger to "Digest": Owner/Repo, pull request opened`,
		`Added a GitHub trigger to "Digest": Owner/Repo, any issue event; filters: labels is one of "bug,crash"; "Skip events by my GitHub account" off`,
		`Added a GitHub trigger to "Digest": Owner/Repo, release published; "Skip events by bot accounts" off`,
		`Removed a GitHub trigger from "Digest": Owner/Repo, any issue event; filters: labels is one of "bug,crash"; "Skip events by my GitHub account" off`,
	}
	if got := chatTexts(t, f.svc, f.bot.ID, "routine-trigger"); !slices.Equal(got, want) {
		t.Errorf("chat lines =\n%q\nwant\n%q", got, want)
	}
}

func TestABotsScheduleChangesAndDeletePutALineInItsChat(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	r, err := svc.CreateRoutine(ctx, bot.ID, "Joke", "Tell a joke.", "")
	if err != nil {
		t.Fatal(err)
	}
	prompt := "Tell a short joke."
	for _, p := range []RoutinePatch{
		{Schedule: new("0 8 * * *")},
		{Schedule: new("0 8 * * *"), Prompt: &prompt},
		{Schedule: new("0 9 * * *")},
		{Schedule: new("")},
	} {
		if _, err := svc.UpdateRoutine(ctx, r.ID, p, bot.Name); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.DeleteRoutine(ctx, r.ID, bot.Name); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`Added a schedule to "Joke": 0 8 * * *`,
		`Changed the schedule of "Joke" to 0 9 * * * (was 0 8 * * *)`,
		`Removed the schedule from "Joke": 0 9 * * *`,
		`Deleted routine "Joke"`,
	}
	if got := chatTexts(t, svc, bot.ID, "routine-trigger"); !slices.Equal(got, want) {
		t.Errorf("chat lines =\n%q\nwant\n%q", got, want)
	}
}

func TestTwoFiltersAreListedInTheirOrder(t *testing.T) {
	tr := GitHubTrigger{Repo: "Owner/Repo", Category: github.KindPullRequest, SkipMine: true, SkipBots: true, Filters: []GitHubFilter{
		{Field: "base_branch", Op: "equals", Value: "main"}, {Field: "is_draft", Op: "equals", Value: "false"},
	}}
	if got, want := tr.Summary()+tr.Details(), `Owner/Repo, any pull request event; filters: base branch equals "main", is draft equals "false"`; got != want {
		t.Errorf("words = %q, want %q", got, want)
	}
}

func TestTheUsersTriggerChangesPutNoLineInTheChat(t *testing.T) {
	f := newGitHubFixture(t)
	tr := f.trigger(t, f.routine.ID, prOpened)
	if err := f.svc.DeleteGitHubTrigger(context.Background(), f.routine.ID, tr.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := chatTexts(t, f.svc, f.bot.ID, "routine-trigger"); len(got) != 0 {
		t.Errorf("chat lines = %q, want none", got)
	}
}

func TestATriggerIsDeletedOnlyThroughItsOwnRoutine(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	other := f.routineNamed(t, "Other")
	tr := f.trigger(t, f.routine.ID, prOpened)
	if err := f.svc.DeleteGitHubTrigger(ctx, other.ID, tr.ID, "Scout"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete through another routine: err = %v, want %v", err, ErrNotFound)
	}
	if err := f.svc.DeleteGitHubTrigger(ctx, "nope", tr.ID, "Scout"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete through a missing routine: err = %v, want %v", err, ErrNotFound)
	}
	if got := f.only(t, f.routine.ID).ID; got != tr.ID {
		t.Errorf("trigger left = %s, want %s", got, tr.ID)
	}
	if got := chatTexts(t, f.svc, f.bot.ID, "routine-trigger"); len(got) != 0 {
		t.Errorf("chat lines = %q, want none", got)
	}
}

func TestARoutineCarriesItsGitHubTriggers(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	other := f.routineNamed(t, "Other")
	stranger := newTestBot(t, f.svc)
	theirs, err := f.svc.CreateRoutine(ctx, stranger.ID, "Theirs", "Look.", "")
	if err != nil {
		t.Fatal(err)
	}
	first := f.trigger(t, f.routine.ID, prOpened)
	second := f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/twin", Category: github.KindIssue})
	f.trigger(t, theirs.ID, prOpened)

	routines, err := f.svc.ListRoutines(ctx, f.bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string][]string{}
	for _, r := range routines {
		ids[r.Name] = []string{}
		for _, tr := range r.GitHubTriggers {
			ids[r.Name] = append(ids[r.Name], tr.ID)
		}
	}
	if got, want := ids["Digest"], []string{first.ID, second.ID}; !slices.Equal(got, want) {
		t.Errorf("listed triggers of Digest = %q, want %q", got, want)
	}
	if got := ids["Other"]; got == nil || len(got) != 0 {
		t.Errorf("listed triggers of Other = %q, want an empty list", got)
	}
	if _, ok := ids["Theirs"]; ok {
		t.Errorf("another bot's routine is listed: %q", ids)
	}
	got, err := f.svc.GetRoutine(ctx, f.routine.ID)
	if err != nil || len(got.GitHubTriggers) != 2 || got.GitHubTriggers[1].Repo != "Owner/Twin" {
		t.Errorf("routine = %+v, %v; want its two triggers", got.GitHubTriggers, err)
	}
	body, err := json.Marshal(other)
	if err != nil || !strings.Contains(string(body), `"githubTriggers":[]`) {
		t.Errorf("routine without triggers = %s, %v; want an empty githubTriggers list", body, err)
	}
}

func TestAResumedRoutineStartsAtGitHubsTimeWhenTheLocalClockIsAhead(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	f.gh.with(func() { f.gh.date = func() time.Time { return f.at.Add(-time.Hour) } })
	f.trigger(t, f.routine.ID, prOpened)
	f.poll(t)
	off, on := false, true
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &off}, ""); err != nil {
		t.Fatal(err)
	}
	f.wait(time.Hour)
	f.gh.add("PullRequestEvent", "opened", "bob", 1, f.at.Add(-time.Hour))
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &on}, ""); err != nil {
		t.Fatal(err)
	}
	f.wait(time.Minute)
	f.gh.add("PullRequestEvent", "opened", "bob", 2, f.at.Add(-time.Hour))
	f.poll(t)
	if got, want := f.runs(t), []string{"Digest: a GitHub event: pull request #2 opened in Owner/Repo"}; !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
}

func TestAResumeThatCannotReadGitHubResumesAndShowsWhy(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	f.trigger(t, f.routine.ID, prOpened)
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindIssue})
	f.poll(t)
	off, on := false, true
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &off}, ""); err != nil {
		t.Fatal(err)
	}
	f.gh.add("PullRequestEvent", "opened", "bob", 9, f.at)
	f.wait(time.Minute)
	f.tokenErr = github.ErrSignedOut
	r, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &on}, "")
	if err != nil || !r.Enabled {
		t.Fatalf("resume = %+v, %v; want the routine on", r, err)
	}
	got, err := f.svc.ListGitHubTriggers(ctx, f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range got {
		if tr.State != "Not signed in to the GitHub CLI" {
			t.Errorf("state of %s = %q, want the reason", tr.ID, tr.State)
		}
	}
	f.tokenErr = nil
	f.wait(time.Minute)
	f.gh.add("PullRequestEvent", "opened", "bob", 1, f.at)
	f.poll(t)
	if got, want := f.runs(t), []string{"Digest: a GitHub event: pull request #1 opened in Owner/Repo"}; !slices.Equal(got, want) {
		t.Errorf("runs after the failed resume = %q, want %q", got, want)
	}
}

func TestAResumeReadsEachRepositoryOnce(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	f.trigger(t, f.routine.ID, prOpened)
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/twin", Category: github.KindIssue})
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/twin", Category: github.KindPullRequest})
	off, on := false, true
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &off}, ""); err != nil {
		t.Fatal(err)
	}
	f.gh.with(func() { f.gh.eventReads = nil })
	name := "Renamed"
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Name: &name}, ""); err != nil {
		t.Fatal(err)
	}
	if got := len(f.gh.reads()); got != 0 {
		t.Errorf("event reads for a change that keeps the pause = %d, want 0", got)
	}
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &on}, ""); err != nil {
		t.Fatal(err)
	}
	if got := len(f.gh.reads()); got != 2 {
		t.Errorf("event reads at resume = %d, want 2: one per repository", got)
	}
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &on}, ""); err != nil {
		t.Fatal(err)
	}
	if got := len(f.gh.reads()); got != 2 {
		t.Errorf("event reads after a resume of a routine that runs = %d, want 2", got)
	}
}

func TestARoutineRunsOnlyOnRunNowWhenItHasNoTrigger(t *testing.T) {
	cases := []struct {
		name string
		r    Routine
		want bool
	}{
		{"no trigger", Routine{}, true},
		{"a schedule", Routine{Schedule: "0 9 * * *"}, false},
		{"a trigger URL", Routine{TriggerURL: true}, false},
		{"a GitHub trigger", Routine{GitHubTriggers: []GitHubTrigger{{Repo: "Owner/Repo"}}}, false},
	}
	for _, c := range cases {
		if got := c.r.RunsOnlyOnRunNow(); got != c.want {
			t.Errorf("%s: RunsOnlyOnRunNow() = %v, want %v", c.name, got, c.want)
		}
	}
}
