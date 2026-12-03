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
}

func toGitHubWatch(row db.ListPolledGitHubTriggersRow) (githubWatch, error) {
	var specs []GitHubFilter
	if err := json.Unmarshal([]byte(row.Filters), &specs); err != nil {
		return githubWatch{}, fmt.Errorf("read the filters of GitHub trigger %s: %w", row.ID, err)
	}
	w := githubWatch{ListPolledGitHubTriggersRow: row}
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

// reached reports whether events go back to the trigger's last read or its start.
func (w githubWatch) reached(events []github.Event) bool {
	return slices.ContainsFunc(events, func(e github.Event) bool {
		return e.ID <= w.AfterID || e.CreatedAt.UnixMilli() < w.Since
	})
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
			if err := s.saveGitHubFailure(ctx, watches[0], err); err != nil {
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

// saveGitHubFailure records that reading the repository of w failed with err: a rate limit
// holds the polls until it ends; any other failure is the repository's state until a poll a
// minute later succeeds.
func (s *Service) saveGitHubFailure(ctx context.Context, w githubWatch, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	params := db.SetGitHubRepoParams{Etag: w.Etag, NextPollAt: s.now().Add(githubRetry).UnixMilli(), CheckedAt: w.CheckedAt, Error: s.githubReason(err, w.Repo), Repo: w.Repo}
	if limit, ok := errors.AsType[*github.RateLimitError](err); ok {
		params.NextPollAt, params.LimitedUntil, params.Error = limit.Until.UnixMilli(), limit.Until.UnixMilli(), ""
	}
	if err := s.q.SetGitHubRepo(ctx, params); err != nil {
		return fmt.Errorf("save the state of repository %s: %w", w.Repo, err)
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
		return p.s.saveGitHubFailure(ctx, repo, failure.error)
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

// read returns the repository's events, newest first, back to where every trigger of
// watches last read or started, and whether GitHub returns no more of them.
func (p *githubPoll) read(ctx context.Context, watches []githubWatch) (github.Events, bool, error) {
	repo := watches[0]
	page, err := p.session.Events(ctx, repo.Repo, repo.Etag, 1)
	if err != nil {
		return github.Events{}, false, githubFailure{err}
	}
	all := page
	allReached := func() bool {
		return !slices.ContainsFunc(watches, func(w githubWatch) bool { return !w.reached(all.List) })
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

// handleAll handles events, newest first, oldest event first, for each trigger of watches,
// then records how far each trigger read. full is true when GitHub returns no more events.
func (p *githubPoll) handleAll(ctx context.Context, watches []githubWatch, events []github.Event, full bool) error {
	for _, e := range slices.Backward(events) {
		for _, w := range watches {
			if err := p.handle(ctx, w, e); err != nil {
				return err
			}
		}
	}
	for _, w := range watches {
		if err := p.finish(ctx, w, events, full); err != nil {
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
		return p.record(ctx, p.s.q, w, e, githubFiltered, startedBy)
	}
	record := func(q *db.Queries) error { return p.record(ctx, q, w, e, githubRan, startedBy) }
	_, err = p.s.startEventRun(ctx, w.RoutineID, EventTrigger{StartedBy: startedBy, LastRunBy: "a GitHub event"}, githubPayload(w.Repo, e, it), record)
	switch {
	case errors.Is(err, ErrTooMany):
		return p.record(ctx, p.s.q, w, e, githubLimited, startedBy)
	case errors.Is(err, ErrConflict), errors.Is(err, ErrNotFound):
		// The routine was paused or deleted during the poll.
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
func (p *githubPoll) record(ctx context.Context, q *db.Queries, w githubWatch, e github.Event, outcome, startedBy string) error {
	err := q.InsertGitHubEvent(ctx, db.InsertGitHubEventParams{TriggerID: w.ID, EventID: e.ID, RoutineID: w.RoutineID, Outcome: outcome, StartedBy: startedBy, CreatedAt: p.now.UnixMilli()})
	if err != nil {
		return fmt.Errorf("record GitHub event %d of trigger %s: %w", e.ID, w.ID, err)
	}
	return nil
}

// finish records that trigger w read events, newest first. When they do not go back to its
// last read and GitHub may no longer have the events between, the trigger gets a note and the
// bot's chat a line.
func (p *githubPoll) finish(ctx context.Context, w githubWatch, events []github.Event, full bool) error {
	params := db.SetGitHubTriggerReadParams{AfterID: w.AfterID, ID: w.ID}
	if len(events) > 0 {
		params.AfterID = max(w.AfterID, events[0].ID)
	}
	lastRead := time.UnixMilli(max(w.CheckedAt.Int64, w.Since))
	missed := !w.reached(events) && (full || lastRead.Before(p.now.AddDate(0, 0, -githubFeedDays)))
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
	_, err := p.s.AppendEntry(ctx, w.BotID, KindEvent, "", map[string]string{"type": "routine-missed", "text": text})
	return err
}
