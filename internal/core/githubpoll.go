package core

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"handful/internal/db"
	"handful/internal/github"
)

// The outcomes of an event that a trigger handled (github_events.outcome).
const (
	githubRan      = "run"
	githubLimited  = "limit"
	githubFiltered = "filtered"
)

// githubWatch is a trigger of a routine that is not paused, ready to match events.
type githubWatch struct {
	db.ListPolledGitHubTriggersRow
	filters []githubFilter
	// mark holds the ids of the newest events that the trigger read.
	mark []int64
}

func toGitHubWatch(row db.ListPolledGitHubTriggersRow) (githubWatch, error) {
	var specs []GitHubFilter
	if err := json.Unmarshal([]byte(row.Filters), &specs); err != nil {
		return githubWatch{}, fmt.Errorf("read the filters of GitHub trigger %s: %w", row.ID, err)
	}
	w := githubWatch{ListPolledGitHubTriggersRow: row}
	if err := json.Unmarshal([]byte(row.Mark), &w.mark); err != nil {
		return githubWatch{}, fmt.Errorf("read the last read events of GitHub trigger %s: %w", row.ID, err)
	}
	for _, f := range specs {
		c, err := f.compile(row.Category)
		if err != nil {
			return githubWatch{}, fmt.Errorf("GitHub trigger %s: %w", row.ID, err)
		}
		w.filters = append(w.filters, c)
	}
	return w, nil
}

// wants reports whether the trigger handles event e: e came at or after the trigger's start,
// and its category and action match the trigger's.
func (w githubWatch) wants(e github.Event) bool {
	return e.CreatedAt.UnixMilli() >= w.Since && e.Kind == w.Category &&
		slices.Contains(githubActions[e.Kind], e.Action) && (w.Action == "" || w.Action == e.Action)
}

// unread returns how many of events, newest first, GitHub listed above the trigger's mark:
// all of them when the read did not reach the mark.
func (w githubWatch) unread(events []github.Event) int {
	i := slices.IndexFunc(events, func(e github.Event) bool { return slices.Contains(w.mark, e.ID) })
	if i < 0 {
		return len(events)
	}
	return i
}

// PollGitHub reads the events of each watched repository whose poll is due, and starts an
// event run for each new event that a trigger of a routine that is not paused matches.
// It records a failure to read GitHub in the repository's state; it returns database errors.
func (s *Service) PollGitHub(ctx context.Context) error {
	if s.github == nil {
		return nil
	}
	now := s.now()
	// A handled event is kept one day longer than GitHub lists it.
	if err := s.q.PruneGitHubEvents(ctx, now.AddDate(0, 0, -githubFeedDays-1).UnixMilli()); err != nil {
		return fmt.Errorf("forget the old GitHub events: %w", err)
	}
	if err := s.q.ForgetUnwatchedGitHubRepos(ctx); err != nil {
		return fmt.Errorf("forget the repositories that no trigger watches: %w", err)
	}
	rows, err := s.q.ListPolledGitHubTriggers(ctx)
	if err != nil {
		return fmt.Errorf("list the GitHub triggers: %w", err)
	}
	repos, err := dueGitHubRepos(rows, now.UnixMilli())
	if err != nil || len(repos) == 0 {
		return err
	}
	session, err := s.github.Open(ctx)
	if err != nil {
		for _, watches := range repos {
			if err := s.saveGitHubFailure(ctx, watches[0].Repo, err); err != nil {
				return err
			}
		}
		return nil
	}
	p := &githubPoll{s: s, session: session, now: now, items: map[int64]github.Item{}}
	for _, watches := range repos {
		if err := p.poll(ctx, watches); err != nil {
			return err
		}
	}
	return nil
}

// dueGitHubRepos groups rows, which are sorted by repository, into one list per repository,
// and keeps the repositories whose next poll is due at now.
func dueGitHubRepos(rows []db.ListPolledGitHubTriggersRow, now int64) ([][]githubWatch, error) {
	var repos [][]githubWatch
	for _, row := range rows {
		if row.NextPollAt > now {
			continue
		}
		w, err := toGitHubWatch(row)
		if err != nil {
			return nil, err
		}
		if n := len(repos); n > 0 && repos[n-1][0].Repo == row.Repo {
			repos[n-1] = append(repos[n-1], w)
			continue
		}
		repos = append(repos, []githubWatch{w})
	}
	return repos, nil
}

// saveGitHubFailure records that reading repository repo failed with err: a rate limit holds
// the polls until it ends; any other failure is the repository's state until a poll a minute
// later succeeds.
func (s *Service) saveGitHubFailure(ctx context.Context, repo string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	params := db.FailGitHubRepoParams{NextPollAt: s.now().Add(githubRetry).UnixMilli(), Error: s.githubReason(err, repo), Repo: repo}
	if limit, ok := errors.AsType[*github.RateLimitError](err); ok {
		params.NextPollAt, params.LimitedUntil, params.Error = limit.Until.UnixMilli(), limit.Until.UnixMilli(), ""
	}
	if err := s.q.FailGitHubRepo(ctx, params); err != nil {
		return fmt.Errorf("save the state of repository %s: %w", repo, err)
	}
	return nil
}

// githubFailure is an error from GitHub, as opposed to one from the database.
type githubFailure struct{ error }

func (f githubFailure) Unwrap() error { return f.error }

// githubPoll is one poll of the due repositories, with one token.
type githubPoll struct {
	s       *Service
	session *github.Session
	now     time.Time
	// login is the token's user; "" until a trigger that skips the user's own events needs it.
	login string
	// items are the pull requests read in this poll, by event id.
	items map[int64]github.Item
}

// poll reads the new events of the repository of watches, which are its triggers, and
// handles them. It saves the repository's state, and returns only database errors.
func (p *githubPoll) poll(ctx context.Context, watches []githubWatch) error {
	repo := watches[0]
	events, full, err := p.read(ctx, watches)
	if err == nil && !events.NotModified {
		err = p.handleAll(ctx, watches, events.List, full)
	}
	if failure := (githubFailure{}); errors.As(err, &failure) {
		return p.s.saveGitHubFailure(ctx, repo.Repo, failure.error)
	}
	if err != nil {
		return err
	}
	err = p.s.q.SetGitHubRepo(ctx, db.SetGitHubRepoParams{
		Etag: cmp.Or(events.ETag, repo.Etag), NextPollAt: p.now.Add(events.PollInterval).UnixMilli(),
		CheckedAt: sql.NullInt64{Int64: p.now.UnixMilli(), Valid: true}, Repo: repo.Repo,
	})
	if err != nil {
		return fmt.Errorf("save the state of repository %s: %w", repo.Repo, err)
	}
	return nil
}

// read returns the repository's events, newest first, down to the mark of every trigger of
// watches, and whether it stopped at the last page that GitHub returns before it got there.
func (p *githubPoll) read(ctx context.Context, watches []githubWatch) (github.Events, bool, error) {
	repo := watches[0]
	page, err := p.session.Events(ctx, repo.Repo, repo.Etag, 1)
	if err != nil {
		return github.Events{}, false, githubFailure{err}
	}
	all := page
	allReached := func() bool {
		return !slices.ContainsFunc(watches, func(w githubWatch) bool { return w.unread(all.List) == len(all.List) })
	}
	for n := 2; len(page.List) == github.PageSize && !allReached(); n++ {
		if n > github.MaxPages {
			return all, true, nil
		}
		if page, err = p.session.Events(ctx, repo.Repo, "", n); err != nil {
			return github.Events{}, false, githubFailure{err}
		}
		all.List = append(all.List, page.List...)
	}
	return all, false, nil
}

// handleAll handles events, newest first, oldest event first, for each trigger of watches
// that has not read them, then records how far each trigger read. full is true when the read
// stopped at the last page that GitHub returns.
func (p *githubPoll) handleAll(ctx context.Context, watches []githubWatch, events []github.Event, full bool) error {
	unread := make([]int, len(watches))
	for j, w := range watches {
		unread[j] = w.unread(events)
	}
	for i, e := range slices.Backward(events) {
		for j, w := range watches {
			if i >= unread[j] {
				continue
			}
			if err := p.handle(ctx, w, e); err != nil {
				return err
			}
		}
	}
	for j, w := range watches {
		if err := p.finish(ctx, w, events, unread[j] < len(events), full); err != nil {
			return err
		}
	}
	return nil
}

// handle starts a run of the routine of trigger w for event e when w matches e. The routine
// runs each event at most once, whichever of its triggers matches it.
func (p *githubPoll) handle(ctx context.Context, w githubWatch, e github.Event) error {
	if !w.wants(e) {
		return nil
	}
	handled, err := p.s.q.GitHubEventHandled(ctx, db.GitHubEventHandledParams{RoutineID: w.RoutineID, EventID: e.ID, TriggerID: w.ID})
	if err != nil {
		return fmt.Errorf("check whether routine %s handled GitHub event %d: %w", w.RoutineID, e.ID, err)
	}
	if handled {
		return nil
	}
	it, ok, err := p.admit(ctx, w, e)
	if err != nil {
		return err
	}
	startedBy := githubStartedBy(w.Repo, e)
	if !ok {
		return p.record(ctx, p.s.q, w, e, githubFiltered)
	}
	record := func(q *db.Queries) error { return p.record(ctx, q, w, e, githubRan) }
	_, err = p.s.startEventRun(ctx, w.RoutineID, EventTrigger{StartedBy: startedBy, LastRunBy: "a GitHub event"}, githubPayload(w.Repo, e, it), record)
	switch {
	case errors.Is(err, ErrTooMany):
		limited := func(q *db.Queries) error { return p.record(ctx, q, w, e, githubLimited) }
		return p.s.skipEventRun(ctx, w.RoutineID, EventTrigger{StartedBy: startedBy}, limited)
	case errors.Is(err, ErrConflict), errors.Is(err, ErrNotFound):
		// The routine was paused or deleted during the poll, or its bot runs on an engine
		// without event runs.
		return nil
	}
	return err
}

// admit returns the item of event e and true when e passes the skips and the filters of
// trigger w; the item is nil for a release.
func (p *githubPoll) admit(ctx context.Context, w githubWatch, e github.Event) (*github.Item, bool, error) {
	if w.SkipBots == 1 && strings.HasSuffix(strings.ToLower(e.Actor), "[bot]") {
		return nil, false, nil
	}
	if w.SkipMine == 1 {
		login, err := p.userLogin(ctx)
		if err != nil || strings.EqualFold(e.Actor, login) {
			return nil, false, err
		}
	}
	if e.Kind == github.KindRelease {
		return nil, true, nil
	}
	it, err := p.item(ctx, w.Repo, e)
	if errors.Is(err, github.ErrNoAccess) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, githubFailure{err}
	}
	for _, f := range w.filters {
		if !f.matches(it) {
			return nil, false, nil
		}
	}
	return &it, true, nil
}

// userLogin returns the login of the token's user.
func (p *githubPoll) userLogin(ctx context.Context) (string, error) {
	if p.login != "" {
		return p.login, nil
	}
	login, err := p.session.Login(ctx)
	if err != nil {
		return "", githubFailure{err}
	}
	p.login = login
	return login, nil
}

// item returns the issue or the pull request of event e of repo. An issue event holds its
// issue; a pull request is read once per event.
func (p *githubPoll) item(ctx context.Context, repo string, e github.Event) (github.Item, error) {
	if e.Item != nil {
		return *e.Item, nil
	}
	if it, ok := p.items[e.ID]; ok {
		return it, nil
	}
	it, err := p.session.PullRequest(ctx, repo, e.Number)
	if err != nil {
		return github.Item{}, err
	}
	p.items[e.ID] = it
	return it, nil
}

// record records that trigger w handled event e with outcome.
func (p *githubPoll) record(ctx context.Context, q *db.Queries, w githubWatch, e github.Event, outcome string) error {
	err := q.InsertGitHubEvent(ctx, db.InsertGitHubEventParams{TriggerID: w.ID, EventID: e.ID, RoutineID: w.RoutineID, Outcome: outcome, CreatedAt: p.now.UnixMilli()})
	if err != nil {
		return fmt.Errorf("record GitHub event %d of trigger %s: %w", e.ID, w.ID, err)
	}
	return nil
}

// finish records that trigger w read events, newest first, and whether they reached its
// mark. When they did not, and GitHub may no longer have the events between, the trigger gets a
// note and the bot's chat a line. full is true when the read stopped at the last page that
// GitHub returns.
func (p *githubPoll) finish(ctx context.Context, w githubWatch, events []github.Event, reached, full bool) error {
	mark, err := json.Marshal(githubMark(events))
	if err != nil {
		return fmt.Errorf("encode the last read events of GitHub trigger %s: %w", w.ID, err)
	}
	params := db.SetGitHubTriggerReadParams{Mark: string(mark), ID: w.ID}
	// An event created before the trigger's start shows that the read went back past it.
	pastStart := slices.ContainsFunc(events, func(e github.Event) bool { return e.CreatedAt.UnixMilli() < w.Since })
	lastRead := time.UnixMilli(max(w.CheckedAt.Int64, w.Since))
	missed := !reached && !pastStart && (full || lastRead.Before(p.now.AddDate(0, 0, -githubFeedDays)))
	if missed {
		params.MissedAt = sql.NullInt64{Int64: p.now.UnixMilli(), Valid: true}
	}
	if err := p.s.q.SetGitHubTriggerRead(ctx, params); err != nil {
		return fmt.Errorf("save how far GitHub trigger %s read: %w", w.ID, err)
	}
	if !missed {
		return nil
	}
	text := fmt.Sprintf("Routine %q · GitHub: some events may be missed while Handful was off", w.RoutineName)
	_, err = p.s.AppendEntry(ctx, w.BotID, KindEvent, "", map[string]string{"type": "routine-missed", "text": text})
	return err
}

// githubMark returns the ids of the first page of events, newest first.
func githubMark(events []github.Event) []int64 {
	mark := []int64{}
	for _, e := range events[:min(len(events), github.PageSize)] {
		mark = append(mark, e.ID)
	}
	return mark
}
