package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"handful/internal/github"
)

// fakeGitHub serves the parts of GitHub's REST API that the poller reads, for repository
// Owner/Repo and the token "tok". Repository Owner/Twin has the same events.
type fakeGitHub struct {
	mu sync.Mutex
	// events are the repository's events, newest first, as GitHub sends them.
	events  []map[string]any
	nextID  int64
	version int
	// interval is the X-Poll-Interval header.
	interval string
	login    string
	// pulls are the pull requests that differ from defaultPull; pullStatus answers a pull
	// request read with a status.
	pulls      map[int64]map[string]any
	pullStatus map[int64]int
	// date is GitHub's clock, sent in the Date header.
	date func() time.Time
	// limitUntil, when set, answers every request with a rate limit that ends then.
	limitUntil   time.Time
	eventsStatus int
	eventReads   []string
	pullReads    []int64
	userReads    int
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{nextID: 1000, interval: "60", login: "me", pulls: map[int64]map[string]any{}, pullStatus: map[int64]int{}}
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w.Header().Set("Date", g.date().UTC().Format(http.TimeFormat))
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !g.limitUntil.IsZero() {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(g.limitUntil.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		return
	}
	const pulls = "/repos/Owner/Repo/pulls/"
	switch path := r.URL.Path; {
	case path == "/user":
		g.userReads++
		writeJSON(w, map[string]any{"login": g.login})
	case strings.EqualFold(path, "/repos/owner/repo"):
		writeJSON(w, map[string]any{"full_name": "Owner/Repo"})
	case strings.EqualFold(path, "/repos/owner/twin"):
		writeJSON(w, map[string]any{"full_name": "Owner/Twin"})
	case path == "/repos/owner/nameless":
		writeJSON(w, map[string]any{})
	case path == "/repos/Owner/Repo/events" || path == "/repos/Owner/Twin/events":
		g.serveEvents(w, r)
	case strings.HasPrefix(path, pulls):
		n, err := strconv.ParseInt(strings.TrimPrefix(path, pulls), 10, 64)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		g.pullReads = append(g.pullReads, n)
		if code := g.pullStatus[n]; code != 0 {
			w.WriteHeader(code)
			return
		}
		pull, ok := g.pulls[n]
		if !ok {
			pull = defaultPull(n)
		}
		writeJSON(w, pull)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (g *fakeGitHub) serveEvents(w http.ResponseWriter, r *http.Request) {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 || r.URL.Query().Get("per_page") != "100" {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	etag := r.Header.Get("If-None-Match")
	g.eventReads = append(g.eventReads, fmt.Sprintf("page=%d etag=%s", page, etag))
	if g.eventsStatus != 0 {
		w.WriteHeader(g.eventsStatus)
		return
	}
	current := fmt.Sprintf(`W/"v%d"`, g.version)
	w.Header().Set("ETag", current)
	w.Header().Set("X-Poll-Interval", g.interval)
	if etag == current {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	from := min((page-1)*github.PageSize, len(g.events))
	writeJSON(w, g.events[from:min(from+github.PageSize, len(g.events))])
}

func writeJSON(w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func defaultPull(n int64) map[string]any {
	return map[string]any{
		"number": n, "title": fmt.Sprintf("Change %d", n), "body": "", "html_url": fmt.Sprintf("https://github.com/Owner/Repo/pull/%d", n),
		"user": map[string]any{"login": "ann"}, "labels": []any{}, "draft": false, "merged": false,
		"base": map[string]any{"ref": "main"}, "head": map[string]any{"ref": "feature"},
	}
}

// with changes g while no request reads it.
func (g *fakeGitHub) with(change func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change()
}

// add adds an event of type typ to the repository's events, and returns its id.
func (g *fakeGitHub) add(typ, action, actor string, number int64, at time.Time) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextID++
	payload := map[string]any{"action": action, "number": number}
	switch typ {
	case "IssuesEvent":
		payload["issue"] = map[string]any{
			"number": number, "title": fmt.Sprintf("Issue %d", number), "body": "", "html_url": fmt.Sprintf("https://github.com/Owner/Repo/issues/%d", number),
			"user": map[string]any{"login": actor}, "labels": []any{},
		}
	case "ReleaseEvent":
		payload["release"] = map[string]any{"tag_name": fmt.Sprintf("v%d", number), "name": "", "body": "", "html_url": "https://github.com/Owner/Repo/releases", "author": map[string]any{"login": actor}}
	}
	e := map[string]any{"id": strconv.FormatInt(g.nextID, 10), "type": typ, "actor": map[string]any{"login": actor}, "created_at": at.UTC().Format(time.RFC3339), "payload": payload}
	g.events = append([]map[string]any{e}, g.events...)
	g.version++
	return g.nextID
}

// reads returns the requests for events since the last save of a trigger through the fixture.
func (g *fakeGitHub) reads() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.eventReads)
}

// githubFixture is an event fixture whose service reads a fake GitHub on the fixture's clock.
type githubFixture struct {
	*eventFixture
	gh     *fakeGitHub
	client *github.Client
	// tokenErr is what reading the GitHub CLI's token fails with; nil gives the token "tok".
	tokenErr error
}

func newGitHubFixture(t *testing.T) *githubFixture {
	t.Helper()
	f := &githubFixture{eventFixture: newEventFixture(t), gh: newFakeGitHub()}
	f.gh.date = func() time.Time { return f.at }
	srv := httptest.NewServer(f.gh)
	t.Cleanup(srv.Close)
	token := func(context.Context) (string, error) {
		if f.tokenErr != nil {
			return "", f.tokenErr
		}
		return "tok", nil
	}
	f.client = github.New(srv.URL, token, func() time.Time { return f.at })
	f.svc.github = f.client
	return f
}

func (f *githubFixture) trigger(t *testing.T, routineID string, spec GitHubTriggerSpec) GitHubTrigger {
	t.Helper()
	tr, err := f.svc.AddGitHubTrigger(context.Background(), routineID, spec, "")
	if err != nil {
		t.Fatalf("add trigger %+v: %v", spec, err)
	}
	f.gh.with(func() { f.gh.eventReads = nil })
	return tr
}

func (f *githubFixture) poll(t *testing.T) {
	t.Helper()
	if err := f.svc.PollGitHub(context.Background()); err != nil {
		t.Fatalf("poll: %v", err)
	}
}

func (f *githubFixture) wait(d time.Duration) { f.at = f.at.Add(d) }

// restart replaces the service with a new one on the same database, as a restart of Handful.
func (f *githubFixture) restart(t *testing.T) {
	t.Helper()
	svc, err := New(f.svc.sqlDB, f.svc.dataDir, time.UTC, WithClock(func() time.Time { return f.at }), WithGitHub(f.client))
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
}

func (f *githubFixture) routineNamed(t *testing.T, name string) Routine {
	t.Helper()
	r, err := f.svc.CreateRoutine(context.Background(), f.bot.ID, name, "Look at the new changes.", "0 9 * * *")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// runs returns the queued event runs, oldest first, as "routine: started by".
func (f *githubFixture) runs(t *testing.T) []string {
	t.Helper()
	turns, err := f.svc.QueuedTurnsPage(context.Background(), false, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, tr := range turns {
		if !tr.Event {
			continue
		}
		run, err := f.svc.EventRunOf(context.Background(), tr.ID)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, run.RoutineName+": "+run.StartedBy)
	}
	return out
}

// prompts returns the prompts of the queued event runs, oldest first.
func (f *githubFixture) prompts(t *testing.T) []string {
	t.Helper()
	turns, err := f.svc.QueuedTurnsPage(context.Background(), false, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, tr := range turns {
		if tr.Event {
			out = append(out, tr.Prompt)
		}
	}
	return out
}

// outcomes returns what the triggers recorded for each event they handled, in order.
func (f *githubFixture) outcomes(t *testing.T) []string {
	t.Helper()
	rows, err := f.svc.sqlDB.QueryContext(context.Background(), `SELECT event_id, outcome FROM github_events ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		var outcome string
		if err := rows.Scan(&id, &outcome); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d %s", id, outcome))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *githubFixture) only(t *testing.T, routineID string) GitHubTrigger {
	t.Helper()
	triggers, err := f.svc.ListGitHubTriggers(context.Background(), routineID)
	if err != nil || len(triggers) != 1 {
		t.Fatalf("triggers of %s = %+v, %v; want one", routineID, triggers, err)
	}
	return triggers[0]
}

var prOpened = GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindPullRequest, Action: "opened"}

func TestAnOpenedPullRequestStartsOneRunWithItsSummary(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, prOpened)
	f.gh.with(func() {
		f.gh.pulls[12] = map[string]any{
			"number": 12, "title": "Fix login", "body": "It broke.", "html_url": "https://github.com/Owner/Repo/pull/12", "user": map[string]any{"login": "ann"},
			"labels": []any{map[string]any{"name": "docs"}, map[string]any{"name": "bug"}}, "draft": false, "merged": false,
			"base": map[string]any{"ref": "main"}, "head": map[string]any{"ref": "fix-login"},
		}
	})
	f.wait(time.Minute)
	f.gh.add("PullRequestEvent", "opened", "bob", 12, f.at)
	f.poll(t)

	prompts := f.prompts(t)
	if len(prompts) != 1 {
		t.Fatalf("runs = %d, want 1", len(prompts))
	}
	for _, want := range []string{
		`[routine] "Digest" (id ` + f.routine.ID + `) was started by a GitHub event: pull request #12 opened in Owner/Repo, at Thu Nov 19 2026 10:16 UTC.`,
		"<routine-fire-payload>\nRepository: Owner/Repo\nEvent: pull request\nAction: opened\nNumber: 12\nURL: https://github.com/Owner/Repo/pull/12\nActor: bob\nTitle: Fix login\nLabels: docs, bug\nBase branch: main\nHead branch: fix-login\nBody:\nIt broke.\n</routine-fire-payload>",
	} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("run prompt does not hold\n%s\nprompt:\n%s", want, prompts[0])
		}
	}
	r, err := f.svc.GetRoutine(context.Background(), f.routine.ID)
	if err != nil || r.LastRunBy != "a GitHub event" {
		t.Errorf("routine last run by %q, %v; want %q", r.LastRunBy, err, "a GitHub event")
	}

	f.wait(time.Minute)
	f.poll(t)
	if got := len(f.runs(t)); got != 1 {
		t.Errorf("runs after a poll with no new event = %d, want 1", got)
	}
	if got, want := f.gh.reads(), []string{"page=1 etag=", `page=1 etag=W/"v1"`}; !slices.Equal(got, want) {
		t.Errorf("event reads = %q, want %q", got, want)
	}
	if got := f.only(t, f.routine.ID).State; got != "Checked 10:17" {
		t.Errorf("state = %q, want %q", got, "Checked 10:17")
	}
}

func TestOneRepositoryIsPolledOnceForAllItsRoutinesAtGitHubsInterval(t *testing.T) {
	f := newGitHubFixture(t)
	f.gh.with(func() { f.gh.interval = "90" })
	triage := f.routineNamed(t, "Triage")
	f.trigger(t, f.routine.ID, prOpened)
	f.trigger(t, triage.ID, GitHubTriggerSpec{Repo: "Owner/Repo", Category: github.KindPullRequest})
	f.gh.add("PullRequestEvent", "opened", "bob", 12, f.at)
	f.poll(t)

	started := "a GitHub event: pull request #12 opened in Owner/Repo"
	if got, want := slices.Sorted(slices.Values(f.runs(t))), []string{"Digest: " + started, "Triage: " + started}; !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
	f.gh.with(func() {
		if !slices.Equal(f.gh.pullReads, []int64{12}) {
			t.Errorf("pull request reads = %v, want one of #12", f.gh.pullReads)
		}
	})
	f.wait(89 * time.Second)
	f.poll(t)
	if got := len(f.gh.reads()); got != 1 {
		t.Errorf("event reads 89 s after the first = %d, want 1", got)
	}
	f.wait(time.Second)
	f.poll(t)
	if got, want := f.gh.reads(), []string{"page=1 etag=", `page=1 etag=W/"v1"`}; !slices.Equal(got, want) {
		t.Errorf("event reads 90 s after the first = %q, want %q", got, want)
	}
	if got := len(f.runs(t)); got != 2 {
		t.Errorf("runs = %d, want 2", got)
	}
}

func TestATriggerRunsOnlyOnEventsListedAfterItsSave(t *testing.T) {
	f := newGitHubFixture(t)
	start := f.at.Add(-time.Hour)
	f.gh.add("PullRequestEvent", "opened", "bob", 1, start)
	f.trigger(t, f.routine.ID, prOpened)
	f.poll(t)
	f.wait(time.Minute)
	// GitHub can list an event minutes after it happened.
	f.gh.add("PullRequestEvent", "opened", "bob", 2, f.at.Add(-2*time.Minute))
	f.gh.add("PullRequestEvent", "opened", "bob", 3, start.Add(-time.Second))
	f.gh.add("PullRequestEvent", "opened", "bob", 4, start)
	f.gh.add("PullRequestEvent", "opened", "bob", 5, f.at)
	f.poll(t)

	want := []string{
		"Digest: a GitHub event: pull request #2 opened in Owner/Repo",
		"Digest: a GitHub event: pull request #4 opened in Owner/Repo",
		"Digest: a GitHub event: pull request #5 opened in Owner/Repo",
	}
	if got := f.runs(t); !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q: the events listed after the save, created at or after the newest event before it", got, want)
	}
}

func TestEventsThatCameWhileHandfulWasOffRunOldestFirstAndOnceEach(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindIssue, Action: "opened"})
	f.poll(t)
	for n := range int64(3) {
		f.gh.add("IssuesEvent", "opened", "bob", n+1, f.at.Add(time.Duration(n+1)*time.Minute))
	}
	f.gh.add("IssuesEvent", "closed", "bob", 1, f.at.Add(4*time.Minute))
	f.wait(2 * time.Hour)
	f.restart(t)
	f.poll(t)

	want := []string{
		"Digest: a GitHub event: issue #1 opened in Owner/Repo",
		"Digest: a GitHub event: issue #2 opened in Owner/Repo",
		"Digest: a GitHub event: issue #3 opened in Owner/Repo",
	}
	if got := f.runs(t); !slices.Equal(got, want) {
		t.Errorf("runs after the restart = %q, want %q", got, want)
	}
	f.gh.with(func() {
		if len(f.gh.pullReads) != 0 {
			t.Errorf("pull request reads = %v, want none for issue events", f.gh.pullReads)
		}
		f.gh.version++
	})
	f.wait(2 * time.Minute)
	f.restart(t)
	f.poll(t)
	if got := f.runs(t); !slices.Equal(got, want) {
		t.Errorf("runs after a second restart and new ETag = %q, want %q", got, want)
	}
	if got := f.only(t, f.routine.ID).Note; got != "" {
		t.Errorf("note = %q, want none", got)
	}
}

func TestTheSkipsDropTheUsersAndBotsEvents(t *testing.T) {
	f := newGitHubFixture(t)
	f.gh.with(func() { f.gh.login = "Me" })
	all := f.routineNamed(t, "All")
	off := false
	f.trigger(t, f.routine.ID, prOpened)
	f.trigger(t, all.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindPullRequest, Action: "opened", SkipMine: &off, SkipBots: &off})
	f.gh.add("PullRequestEvent", "opened", "me", 1, f.at)
	f.gh.add("PullRequestEvent", "opened", "Renovate[Bot]", 2, f.at)
	f.gh.add("PullRequestEvent", "opened", "botanist", 3, f.at)
	f.poll(t)

	got := f.runs(t)
	want := []string{
		"All: a GitHub event: pull request #1 opened in Owner/Repo",
		"All: a GitHub event: pull request #2 opened in Owner/Repo",
		"Digest: a GitHub event: pull request #3 opened in Owner/Repo",
		"All: a GitHub event: pull request #3 opened in Owner/Repo",
	}
	if !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
	if got := f.only(t, f.routine.ID).FilteredToday; got != 2 {
		t.Errorf("filtered today = %d, want 2", got)
	}
	f.gh.with(func() {
		if f.gh.userReads != 1 {
			t.Errorf("login reads = %d, want 1 per poll", f.gh.userReads)
		}
	})
}

func TestFiltersDecideWhichEventsRun(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindPullRequest, Filters: []GitHubFilter{
		{Field: "title", Op: "matches_regex", Value: "hotfix"},
		{Field: "base_branch", Op: "equals", Value: "main"},
	}})
	f.gh.with(func() {
		for n, pr := range map[int64][2]string{1: {"a hotfix", "main"}, 2: {"hotfix", "main"}, 3: {"hotfix", "dev"}} {
			pull := defaultPull(n)
			pull["title"], pull["base"] = pr[0], map[string]any{"ref": pr[1]}
			f.gh.pulls[n] = pull
		}
	})
	for n := range int64(3) {
		f.gh.add("PullRequestEvent", "opened", "bob", n+1, f.at)
	}
	f.poll(t)

	if got, want := f.runs(t), []string{"Digest: a GitHub event: pull request #2 opened in Owner/Repo"}; !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
	if got := f.only(t, f.routine.ID).FilteredToday; got != 2 {
		t.Errorf("filtered today = %d, want 2", got)
	}
}

func TestEventsOutsideTheTriggersCategoryOrActionAreNotHandled(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, prOpened)
	f.gh.add("PullRequestEvent", "closed", "bob", 1, f.at)
	f.gh.add("PullRequestEvent", "assigned", "bob", 2, f.at)
	f.gh.add("IssuesEvent", "opened", "bob", 3, f.at)
	f.gh.add("PushEvent", "", "bob", 0, f.at)
	f.poll(t)

	if got := f.outcomes(t); len(got) != 0 {
		t.Errorf("handled events = %q, want none", got)
	}
	if got := f.only(t, f.routine.ID).FilteredToday; got != 0 {
		t.Errorf("filtered today = %d, want 0", got)
	}
}

func TestAReleaseRunsWithoutAPullRequestRead(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindRelease, Action: "published"})
	f.gh.add("ReleaseEvent", "published", "bob", 2, f.at)
	f.poll(t)

	if got, want := f.runs(t), []string{"Digest: a GitHub event: release published in Owner/Repo"}; !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
	if prompts := f.prompts(t); len(prompts) != 1 || !strings.Contains(prompts[0], "\nTag: v2\n") {
		t.Errorf("prompts = %q, want one with the tag v2", prompts)
	}
}

func TestARateLimitHoldsThePollsUntilItEnds(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, prOpened)
	until := f.at.Add(15 * time.Minute)
	f.gh.with(func() { f.gh.limitUntil = until })
	f.poll(t)
	if got, want := f.only(t, f.routine.ID).State, "Waiting for GitHub: rate limit until 10:30"; got != want {
		t.Errorf("state = %q, want %q", got, want)
	}
	f.wait(14*time.Minute + 59*time.Second)
	f.poll(t)
	if got := len(f.gh.reads()); got != 0 {
		t.Errorf("event reads during the limit = %d, want 0", got)
	}
	f.wait(time.Second)
	if got, want := f.only(t, f.routine.ID).State, "Not checked yet"; got != want {
		t.Errorf("state when the limit ends = %q, want %q", got, want)
	}
	f.gh.with(func() { f.gh.limitUntil = time.Time{} })
	f.poll(t)
	if got := len(f.gh.reads()); got != 1 {
		t.Errorf("event reads after the limit = %d, want 1", got)
	}
	if got, want := f.only(t, f.routine.ID).State, "Checked 10:30"; got != want {
		t.Errorf("state = %q, want %q", got, want)
	}
}

func TestASavedTriggerShowsWhyGitHubCannotBeReadAndRecovers(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, prOpened)
	if got := f.only(t, f.routine.ID).State; got != "Not checked yet" {
		t.Errorf("state before a poll = %q, want %q", got, "Not checked yet")
	}
	cases := []struct {
		name   string
		break_ func()
		want   string
	}{
		{"no CLI", func() { f.tokenErr = github.ErrNoCLI }, "GitHub CLI not found"},
		{"signed out", func() { f.tokenErr = github.ErrSignedOut }, "Not signed in to the GitHub CLI"},
		{"no access", func() { f.gh.with(func() { f.gh.eventsStatus = http.StatusNotFound }) }, "Your GitHub login can't read Owner/Repo"},
		{
			"server error", func() { f.gh.with(func() { f.gh.eventsStatus = http.StatusBadGateway }) },
			"Could not read Owner/Repo from GitHub: GET /repos/Owner/Repo/events?per_page=100&page=1 from GitHub: status 502. Handful tries again in a minute.",
		},
	}
	for _, c := range cases {
		c.break_()
		f.poll(t)
		if got := f.only(t, f.routine.ID).State; got != c.want {
			t.Errorf("%s: state = %q, want %q", c.name, got, c.want)
		}
		f.tokenErr = nil
		f.gh.with(func() { f.gh.eventsStatus = 0 })
		f.wait(59 * time.Second)
		reads := len(f.gh.reads())
		f.poll(t)
		if got := len(f.gh.reads()); got != reads {
			t.Errorf("%s: event reads 59 s after the failure = %d, want %d", c.name, got, reads)
		}
		f.wait(time.Second)
		f.poll(t)
		if got, want := f.only(t, f.routine.ID).State, "Checked "+f.at.Format("15:04"); got != want {
			t.Errorf("%s: state a minute after the failure = %q, want %q", c.name, got, want)
		}
		f.wait(time.Minute)
	}
}

func TestSavingATriggerFailsWithTheReasonGitHubCannotBeRead(t *testing.T) {
	f := newGitHubFixture(t)
	cases := []struct {
		name     string
		tokenErr error
		repo     string
		is       error
		want     string
	}{
		{"no CLI", github.ErrNoCLI, "owner/repo", ErrInvalid, "GitHub CLI not found"},
		{"signed out", github.ErrSignedOut, "owner/repo", ErrInvalid, "Not signed in to the GitHub CLI"},
		{"no access", nil, "owner/secret", ErrInvalid, "Your GitHub login can't read owner/secret"},
	}
	for _, c := range cases {
		f.tokenErr = c.tokenErr
		_, err := f.svc.AddGitHubTrigger(context.Background(), f.routine.ID, GitHubTriggerSpec{Repo: c.repo, Category: github.KindIssue}, "")
		if !errors.Is(err, c.is) || !strings.HasSuffix(err.Error(), ": "+c.want) {
			t.Errorf("%s: err = %v, want %v with %q", c.name, err, c.is, c.want)
		}
	}
	f.tokenErr = nil
	f.gh.with(func() { f.gh.limitUntil = f.at.Add(5 * time.Minute) })
	_, err := f.svc.AddGitHubTrigger(context.Background(), f.routine.ID, prOpened, "")
	if want := "GitHub's rate limit is reached until 10:20. Save the trigger after that."; !errors.Is(err, ErrTooMany) || err.Error() != want {
		t.Errorf("rate limit: err = %v, want %q", err, want)
	}
	f.gh.with(func() { f.gh.limitUntil, f.gh.eventsStatus = time.Time{}, http.StatusBadGateway })
	_, err = f.svc.AddGitHubTrigger(context.Background(), f.routine.ID, prOpened, "")
	if want := "check repository owner/repo on GitHub: GET /repos/Owner/Repo/events?per_page=100&page=1 from GitHub: status 502"; err == nil || err.Error() != want {
		t.Errorf("events not read: err = %v, want %q", err, want)
	}
	f.gh.with(func() { f.gh.eventsStatus, f.gh.date = 0, func() time.Time { return time.Time{} } })
	_, err = f.svc.AddGitHubTrigger(context.Background(), f.routine.ID, prOpened, "")
	if want := "check repository owner/repo on GitHub: GitHub sent no events and no Date header"; err == nil || err.Error() != want {
		t.Errorf("no events and no time: err = %v, want %q", err, want)
	}
	_, err = f.svc.AddGitHubTrigger(context.Background(), f.routine.ID, GitHubTriggerSpec{Repo: "owner/nameless", Category: github.KindIssue}, "")
	if want := `check repository owner/nameless on GitHub: GitHub named it ""`; err == nil || err.Error() != want {
		t.Errorf("a repository without a name: err = %v, want %q", err, want)
	}
	f.svc.github = nil
	if _, err := f.svc.AddGitHubTrigger(context.Background(), f.routine.ID, prOpened, ""); !errors.Is(err, ErrConflict) {
		t.Errorf("no client: err = %v, want %v", err, ErrConflict)
	}
	if triggers, err := f.svc.ListGitHubTriggers(context.Background(), f.routine.ID); err != nil || len(triggers) != 0 {
		t.Errorf("triggers = %+v, %v; want none saved", triggers, err)
	}
}

func TestAGapLongerThanGitHubKeepsGivesANoteAndAChatLine(t *testing.T) {
	// created is when the events were created, after the save.
	cases := []struct {
		name    string
		events  int
		gap     time.Duration
		created time.Duration
		reads   int
		missed  bool
	}{
		{"more events than three pages", 350, time.Hour, time.Hour, 1 + github.MaxPages, true},
		{"more events than three pages, created at the save", 350, time.Hour, 0, 1 + github.MaxPages, true},
		{"two pages", 150, time.Hour, time.Hour, 1 + 2, false},
		{"older than GitHub keeps", 1, 31 * 24 * time.Hour, 31 * 24 * time.Hour, 1 + 1, true},
		{"just within what GitHub keeps", 1, 30 * 24 * time.Hour, 30 * 24 * time.Hour, 1 + 1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newGitHubFixture(t)
			saved := f.at
			spec := GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindIssue, Action: "opened"}
			f.trigger(t, f.routine.ID, spec)
			other := f.routineNamed(t, "Other")
			f.trigger(t, other.ID, spec)
			f.poll(t)
			f.wait(c.gap)
			for range c.events {
				f.gh.add("PushEvent", "", "bob", 0, saved.Add(c.created))
			}
			f.restart(t)
			f.poll(t)

			if got := len(f.gh.reads()); got != c.reads {
				t.Errorf("event reads = %d, want %d", got, c.reads)
			}
			note := ""
			if c.missed {
				note = "Some events may be missed: more than GitHub keeps came while Handful was off."
			}
			for _, r := range []Routine{f.routine, other} {
				if got := f.only(t, r.ID).Note; got != note {
					t.Errorf("note of %s = %q, want %q", r.Name, got, note)
				}
			}
			line := `Routine "Digest" · GitHub: some events may be missed while Handful was off`
			if got := chatHolds(t, f.svc, f.bot.ID, line); got != c.missed {
				t.Errorf("chat holds %q = %v, want %v", line, got, c.missed)
			}
		})
	}
}

func TestReadingFollowsGitHubsListNotTheEventIDsOrTimes(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindIssue, Action: "opened"})
	// GitHub gives push events higher ids than issue events, and lists events in the order
	// it adds them, whatever their creation times.
	add := func(id int64, typ string, number int64, at time.Time) {
		f.gh.with(func() { f.gh.nextID = id - 1 })
		f.gh.add(typ, "opened", "bob", number, at)
	}
	add(28_980_000_000, "PushEvent", 0, f.at)
	f.poll(t)
	f.wait(time.Hour)
	pushes := func(from int64) {
		for i := range int64(60) {
			add(from+i, "PushEvent", 0, f.at.Add(-30*time.Minute))
		}
	}
	add(22_090_000_001, "IssuesEvent", 1, f.at.Add(-10*time.Minute))
	pushes(28_980_000_100)
	add(22_090_000_002, "IssuesEvent", 2, f.at.Add(-40*time.Minute))
	pushes(28_980_000_200)
	add(22_090_000_003, "IssuesEvent", 3, f.at.Add(-20*time.Minute))
	f.poll(t)

	want := []string{
		"Digest: a GitHub event: issue #1 opened in Owner/Repo",
		"Digest: a GitHub event: issue #2 opened in Owner/Repo",
		"Digest: a GitHub event: issue #3 opened in Owner/Repo",
	}
	if got := f.runs(t); !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
	if got, want := f.gh.reads(), []string{"page=1 etag=", `page=1 etag=W/"v1"`, "page=2 etag="}; !slices.Equal(got, want) {
		t.Errorf("event reads = %q, want %q: down to the push event that was first at the last read", got, want)
	}
	f.gh.with(func() { f.gh.version++ })
	f.wait(time.Minute)
	f.poll(t)
	if got := f.runs(t); !slices.Equal(got, want) {
		t.Errorf("runs after a read of the same events = %q, want %q", got, want)
	}
	if got := len(f.gh.reads()); got != 4 {
		t.Errorf("event reads = %d, want 4: one page down to the new mark", got)
	}
	if got := f.only(t, f.routine.ID).Note; got != "" {
		t.Errorf("note = %q, want none", got)
	}
}

func TestATriggerStartsAtGitHubsTimeWhenTheLocalClockIsAhead(t *testing.T) {
	f := newGitHubFixture(t)
	f.gh.with(func() { f.gh.date = func() time.Time { return f.at.Add(-time.Hour) } })
	f.trigger(t, f.routine.ID, prOpened)
	f.wait(time.Minute)
	f.gh.add("PullRequestEvent", "opened", "bob", 1, f.at.Add(-time.Hour))
	f.poll(t)
	if got, want := f.runs(t), []string{"Digest: a GitHub event: pull request #1 opened in Owner/Repo"}; !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
}

func TestAResumedRoutineGetsNoNoteForTheEventsOfItsPause(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	f.trigger(t, f.routine.ID, prOpened)
	f.poll(t)
	off, on := false, true
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &off}, ""); err != nil {
		t.Fatal(err)
	}
	for range 350 {
		f.gh.add("PushEvent", "", "bob", 0, f.at)
	}
	f.wait(time.Hour)
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &on}, ""); err != nil {
		t.Fatal(err)
	}
	f.poll(t)
	if got := len(f.gh.reads()); got != 3 {
		t.Errorf("event reads = %d, want 3: one poll before the pause, the resume, and one page after it", got)
	}
	if got := f.only(t, f.routine.ID).Note; got != "" {
		t.Errorf("note = %q, want none: the events GitHub no longer lists came during the pause", got)
	}
}

func TestAQuietRepositoryGivesNoNoteWhenGitHubStopsListingItsLastEvents(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindIssue, Action: "opened"})
	f.gh.add("IssuesEvent", "opened", "bob", 1, f.at)
	f.poll(t)
	f.wait(30 * 24 * time.Hour)
	f.poll(t)
	f.gh.with(func() { f.gh.events = nil })
	f.wait(24 * time.Hour)
	f.gh.add("IssuesEvent", "opened", "bob", 2, f.at)
	f.poll(t)

	want := []string{"Digest: a GitHub event: issue #1 opened in Owner/Repo", "Digest: a GitHub event: issue #2 opened in Owner/Repo"}
	if got := f.runs(t); !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
	if got := f.only(t, f.routine.ID).Note; got != "" {
		t.Errorf("note = %q, want none: Handful read the repository every day", got)
	}
}

func chatHolds(t *testing.T, svc *Service, botID, text string) bool {
	t.Helper()
	entries, err := svc.Entries(context.Background(), botID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(entries, func(e Entry) bool {
		var body struct{ Type, Text string }
		return json.Unmarshal(e.Body, &body) == nil && body.Type == "routine-missed" && body.Text == text
	})
}

func TestAPausedRoutineIgnoresEventsAndResumesWithoutReplay(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	f.trigger(t, f.routine.ID, prOpened)
	f.poll(t)
	off, on := false, true
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &off}, ""); err != nil {
		t.Fatal(err)
	}
	f.wait(time.Minute)
	f.gh.add("PullRequestEvent", "opened", "bob", 1, f.at)
	f.wait(time.Minute)
	f.poll(t)
	if got := len(f.gh.reads()); got != 1 {
		t.Errorf("event reads while paused = %d, want 1 (before the pause)", got)
	}
	f.wait(time.Minute)
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &on}, ""); err != nil {
		t.Fatal(err)
	}
	f.poll(t)
	if got := f.outcomes(t); len(got) != 0 {
		t.Errorf("handled events after resume = %q, want none", got)
	}
	f.wait(time.Minute)
	f.gh.add("PullRequestEvent", "opened", "bob", 2, f.at)
	f.poll(t)
	if got, want := f.runs(t), []string{"Digest: a GitHub event: pull request #2 opened in Owner/Repo"}; !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
}

func TestAPausedRoutineSkipsEventsThatAnotherRoutineOnTheRepositoryReads(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	other := f.routineNamed(t, "Other")
	f.trigger(t, f.routine.ID, prOpened)
	f.trigger(t, other.ID, prOpened)
	off, on := false, true
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &off}, ""); err != nil {
		t.Fatal(err)
	}
	f.gh.add("PullRequestEvent", "opened", "bob", 1, f.at)
	f.poll(t)
	f.wait(time.Minute)
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &on}, ""); err != nil {
		t.Fatal(err)
	}
	f.gh.with(func() { f.gh.version++ })
	f.poll(t)
	if got, want := f.runs(t), []string{"Other: a GitHub event: pull request #1 opened in Owner/Repo"}; !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
}

func TestDeletingTheLastTriggerOfARepositoryStopsItsPolls(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	other := f.routineNamed(t, "Other")
	mine := f.trigger(t, f.routine.ID, prOpened)
	f.trigger(t, other.ID, prOpened)
	if err := f.svc.DeleteGitHubTrigger(ctx, f.routine.ID, mine.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.poll(t)
	if got := len(f.gh.reads()); got != 1 {
		t.Errorf("event reads with one trigger left = %d, want 1", got)
	}
	if err := f.svc.DeleteRoutine(ctx, other.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.wait(time.Hour)
	f.poll(t)
	if got := len(f.gh.reads()); got != 1 {
		t.Errorf("event reads with no trigger left = %d, want 1", got)
	}
	var repos int
	if err := f.svc.sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM github_repos`).Scan(&repos); err != nil || repos != 0 {
		t.Errorf("watched repositories = %d, %v; want 0", repos, err)
	}
	if err := f.svc.DeleteGitHubTrigger(ctx, f.routine.ID, mine.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete a deleted trigger: err = %v, want %v", err, ErrNotFound)
	}
}

func TestAnEventPastTheHourlyLimitIsRecordedAsSkipped(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	f.trigger(t, f.routine.ID, prOpened)
	for range eventRunsPerRoutine {
		if _, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "text"); err != nil {
			t.Fatal(err)
		}
	}
	id := f.gh.add("PullRequestEvent", "opened", "bob", 7, f.at)
	f.poll(t)
	if got := len(f.runs(t)); got != eventRunsPerRoutine {
		t.Errorf("runs = %d, want %d", got, eventRunsPerRoutine)
	}
	if got, want := f.outcomes(t), []string{fmt.Sprintf("%d limit", id)}; !slices.Equal(got, want) {
		t.Errorf("handled events = %q, want %q", got, want)
	}
	f.gh.with(func() { f.gh.version++ })
	f.wait(2 * time.Hour)
	f.poll(t)
	if got := len(f.runs(t)); got != eventRunsPerRoutine {
		t.Errorf("runs after the hour = %d, want %d: a skipped event does not run later", got, eventRunsPerRoutine)
	}
	history, err := f.svc.RoutineRunHistory(ctx, f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	skipped := slices.DeleteFunc(history, func(r RoutineRun) bool { return !r.Skipped })
	if want := "started by a GitHub event: pull request #7 opened in Owner/Repo"; len(skipped) != 1 || skipped[0].Trigger != want || skipped[0].Status != "skipped: hourly limit" {
		t.Errorf("skipped runs in the history = %+v, want one %q, skipped: hourly limit", skipped, want)
	}
}

func TestARoutineRunsAnEventOnceWhenTwoOfItsTriggersMatch(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, prOpened)
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindPullRequest})
	f.gh.add("PullRequestEvent", "opened", "bob", 1, f.at)
	f.poll(t)
	if got := len(f.runs(t)); got != 1 {
		t.Errorf("runs = %d, want 1", got)
	}
}

func TestAFailedPullRequestReadRetriesTheEventOnce(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, prOpened)
	f.gh.add("PullRequestEvent", "opened", "bob", 1, f.at)
	f.gh.add("PullRequestEvent", "opened", "bob", 2, f.at)
	f.gh.with(func() { f.gh.pullStatus[2] = http.StatusInternalServerError })
	f.poll(t)
	if got := len(f.runs(t)); got != 1 {
		t.Errorf("runs after the failed read = %d, want 1", got)
	}
	f.gh.with(func() { delete(f.gh.pullStatus, 2) })
	f.wait(time.Minute)
	f.poll(t)
	want := []string{"Digest: a GitHub event: pull request #1 opened in Owner/Repo", "Digest: a GitHub event: pull request #2 opened in Owner/Repo"}
	if got := f.runs(t); !slices.Equal(got, want) {
		t.Errorf("runs after the retry = %q, want %q", got, want)
	}
	if got := f.gh.reads(); len(got) != 2 || got[1] != "page=1 etag=" {
		t.Errorf("event reads = %q, want the retry without the ETag of the failed poll", got)
	}
}

func TestAPullRequestTheLoginCannotReadIsFilteredOut(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, prOpened)
	f.gh.add("PullRequestEvent", "opened", "bob", 1, f.at)
	f.gh.with(func() { f.gh.pullStatus[1] = http.StatusNotFound })
	f.poll(t)
	if got := len(f.runs(t)); got != 0 {
		t.Errorf("runs = %d, want 0", got)
	}
	if got := f.only(t, f.routine.ID); got.FilteredToday != 1 || got.State != "Checked 10:15" {
		t.Errorf("trigger = filtered %d, state %q; want 1 and %q", got.FilteredToday, got.State, "Checked 10:15")
	}
}

func TestTheFilteredCountStartsAgainEachDay(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindIssue, Filters: []GitHubFilter{{Field: "title", Op: "equals", Value: "none"}}})
	f.gh.add("IssuesEvent", "opened", "bob", 1, f.at)
	f.gh.add("IssuesEvent", "opened", "bob", 2, f.at)
	f.poll(t)
	if got := f.only(t, f.routine.ID).FilteredToday; got != 2 {
		t.Errorf("filtered today = %d, want 2", got)
	}
	f.at = time.Date(2026, 11, 19, 23, 59, 59, 0, time.UTC)
	if got := f.only(t, f.routine.ID).FilteredToday; got != 2 {
		t.Errorf("filtered at the end of the day = %d, want 2", got)
	}
	f.at = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	f.gh.add("IssuesEvent", "opened", "bob", 3, f.at)
	f.poll(t)
	if got := f.only(t, f.routine.ID).FilteredToday; got != 1 {
		t.Errorf("filtered the next day = %d, want 1", got)
	}
}

func TestATriggerSpecIsChecked(t *testing.T) {
	f := newGitHubFixture(t)
	many := make([]GitHubFilter, maxGitHubFilters+1)
	for i := range many {
		many[i] = GitHubFilter{Field: "title", Op: "contains", Value: "x"}
	}
	cases := []struct {
		spec GitHubTriggerSpec
		want string
	}{
		{GitHubTriggerSpec{Repo: "repo", Category: github.KindIssue}, `repository "repo" must be owner/name`},
		{GitHubTriggerSpec{Repo: "owner/repo/x", Category: github.KindIssue}, `repository "owner/repo/x" must be owner/name`},
		{GitHubTriggerSpec{Repo: "owner/..", Category: github.KindIssue}, `repository "owner/.." must be owner/name`},
		{GitHubTriggerSpec{Repo: "owner/.", Category: github.KindIssue}, `repository "owner/." must be owner/name`},
		{GitHubTriggerSpec{Repo: "own er/repo", Category: github.KindIssue}, `repository "own er/repo" must be owner/name`},
		{GitHubTriggerSpec{Repo: "owner/repo", Category: "push"}, `event category "push" must be pull_request, issue or release`},
		{GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindRelease, Action: "opened"}, "a release trigger takes one of the actions published, or any"},
		{GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindIssue, Filters: many}, "a trigger can have at most 10 filters"},
		{GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindIssue, Filters: []GitHubFilter{{Field: "is_draft", Op: "equals", Value: "true"}}}, `a issue trigger has no filter field "is_draft"`},
	}
	for _, c := range cases {
		_, err := f.svc.AddGitHubTrigger(context.Background(), f.routine.ID, c.spec, "")
		if !errors.Is(err, ErrInvalid) || !strings.HasSuffix(err.Error(), ": "+c.want) {
			t.Errorf("%+v: err = %v, want %q", c.spec, err, c.want)
		}
	}
	if _, err := f.svc.AddGitHubTrigger(context.Background(), f.routine.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindIssue, Filters: many[:maxGitHubFilters]}, ""); err != nil {
		t.Errorf("10 filters: err = %v, want the trigger saved", err)
	}
	if _, err := f.svc.AddGitHubTrigger(context.Background(), "nope", prOpened, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown routine: err = %v, want %v", err, ErrNotFound)
	}
	if _, err := f.svc.ListGitHubTriggers(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("list of unknown routine: err = %v, want %v", err, ErrNotFound)
	}
}

func TestATriggerIsSavedWithItsDefaultsAndRepositorySpelling(t *testing.T) {
	f := newGitHubFixture(t)
	got := f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: " owner/repo ", Category: github.KindIssue})
	want := GitHubTrigger{ID: got.ID, RoutineID: f.routine.ID, Repo: "Owner/Repo", Category: "issue", Filters: []GitHubFilter{}, SkipMine: true, SkipBots: true, CreatedAt: f.at.UnixMilli(), State: "Not checked yet"}
	if gotJSON, wantJSON := fmt.Sprintf("%+v", got), fmt.Sprintf("%+v", want); gotJSON != wantJSON {
		t.Errorf("trigger = %s, want %s", gotJSON, wantJSON)
	}
	for range maxGitHubTriggers - 1 {
		f.trigger(t, f.routine.ID, prOpened)
	}
	if _, err := f.svc.AddGitHubTrigger(context.Background(), f.routine.ID, prOpened, ""); !errors.Is(err, ErrInvalid) || !strings.HasSuffix(err.Error(), "a routine can have at most 10 GitHub triggers") {
		t.Errorf("trigger 11: err = %v, want the limit of 10", err)
	}
}

func TestPollingWithoutAClientOrTriggersReadsNothing(t *testing.T) {
	f := newGitHubFixture(t)
	f.poll(t)
	f.trigger(t, f.routine.ID, prOpened)
	f.svc.github = nil
	f.poll(t)
	if got := len(f.gh.reads()); got != 0 {
		t.Errorf("event reads = %d, want 0", got)
	}
}

func TestEveryWatchedRepositoryIsReadInOnePoll(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, prOpened)
	other := f.routineNamed(t, "Other")
	f.trigger(t, other.ID, GitHubTriggerSpec{Repo: "owner/twin", Category: github.KindPullRequest, Action: "opened"})
	f.tokenErr = github.ErrNoCLI
	f.poll(t)
	for _, r := range []Routine{f.routine, other} {
		if got := f.only(t, r.ID).State; got != "GitHub CLI not found" {
			t.Errorf("state of %s = %q, want %q", r.Name, got, "GitHub CLI not found")
		}
	}
	f.tokenErr = nil
	f.wait(time.Minute)
	f.poll(t)
	want := "Checked " + f.at.Format("15:04")
	for _, r := range []Routine{f.routine, other} {
		if got := f.only(t, r.ID).State; got != want {
			t.Errorf("state of %s = %q, want %q", r.Name, got, want)
		}
	}
	if got := len(f.gh.reads()); got != 2 {
		t.Errorf("event reads = %d, want one per repository, 2", got)
	}
}

func TestATriggerReadsTheEventsListedAboveItsMark(t *testing.T) {
	w := githubWatch{mark: []int64{28_980_000_001, 22_090_000_001}}
	events := func(ids ...int64) []github.Event {
		var out []github.Event
		for _, id := range ids {
			out = append(out, github.Event{ID: id})
		}
		return out
	}
	cases := []struct {
		name   string
		events []github.Event
		want   int
	}{
		{"a lower id above the mark", events(22_090_000_002, 22_090_000_001, 28_980_000_001), 1},
		{"the mark first", events(28_980_000_001, 28_980_000_002), 0},
		{"no mark", events(28_980_000_003, 22_090_000_000), 2},
		{"no events", nil, 0},
	}
	for _, c := range cases {
		if got := w.unread(c.events); got != c.want {
			t.Errorf("%s: unread = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestAHandledEventIsForgottenADayAfterGitHubStopsListingIt(t *testing.T) {
	f := newGitHubFixture(t)
	f.trigger(t, f.routine.ID, GitHubTriggerSpec{Repo: "owner/repo", Category: github.KindIssue})
	f.poll(t)
	f.wait(time.Minute)
	f.gh.add("IssuesEvent", "opened", "ann", 7, f.at)
	f.poll(t)
	if got := len(f.outcomes(t)); got != 1 {
		t.Fatalf("handled events = %d, want 1", got)
	}
	f.gh.with(func() { f.gh.events = nil })
	f.wait(31*24*time.Hour - time.Minute)
	f.poll(t)
	if got := len(f.outcomes(t)); got != 1 {
		t.Errorf("handled events 31 days later = %d, want 1", got)
	}
	f.wait(time.Minute + time.Millisecond)
	f.poll(t)
	if got := len(f.outcomes(t)); got != 0 {
		t.Errorf("handled events past 31 days = %d, want 0", got)
	}
}
