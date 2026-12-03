package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"handful/internal/db"
	"handful/internal/github"
)

// A GitHub trigger runs its routine on each event of a repository that matches it. Handful
// polls each watched repository's events, once for every trigger on it, with the token of the
// GitHub CLI login.
const (
	maxGitHubTriggers = 10
	maxGitHubFilters  = 10
	// githubFeedDays is how many days old the oldest event in a repository's events can be.
	githubFeedDays = 30
	// githubRetry is the wait after a poll that failed for a reason other than a rate limit.
	githubRetry = time.Minute
)

// githubMissed is the note of a trigger that found some events gone from GitHub.
const githubMissed = "Some events may be missed: more than GitHub keeps came while Handful was off."

// githubRepoName is owner/name as GitHub allows them.
var githubRepoName = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`)

// WithGitHub sets the client that reads GitHub for the GitHub triggers.
func WithGitHub(c *github.Client) Option {
	return func(s *Service) { s.github = c }
}

// GitHubTrigger is a GitHub trigger of a routine.
type GitHubTrigger struct {
	ID        string `json:"id"`
	RoutineID string `json:"routineId"`
	Repo      string `json:"repo"`
	Category  string `json:"category"`
	// Action is "" for any action of the category.
	Action    string         `json:"action"`
	Filters   []GitHubFilter `json:"filters"`
	SkipMine  bool           `json:"skipMine"`
	SkipBots  bool           `json:"skipBots"`
	CreatedAt int64          `json:"createdAt"`
	// State is the state of the repository's polls: "Checked 08:41", "Waiting for GitHub:
	// rate limit until 09:00", "Not checked yet", or why the last poll failed.
	State string `json:"state"`
	// FilteredToday counts the events that the skips and filters dropped today.
	FilteredToday int64 `json:"filteredToday"`
	// Note warns that some events may be missed; "" when none were.
	Note string `json:"note"`
}

// GitHubTriggerSpec is a new GitHub trigger. A nil skip is on.
type GitHubTriggerSpec struct {
	Repo     string         `json:"repo"`
	Category string         `json:"category"`
	Action   string         `json:"action"`
	Filters  []GitHubFilter `json:"filters"`
	SkipMine *bool          `json:"skipMine"`
	SkipBots *bool          `json:"skipBots"`
}

// check returns spec's filters as stored, or why spec is not a valid trigger.
func (spec GitHubTriggerSpec) check() (string, error) {
	repo := spec.Repo
	if name := repo[strings.IndexByte(repo, '/')+1:]; !githubRepoName.MatchString(repo) || name == "." || name == ".." {
		return "", invalid("repository %q must be owner/name", repo)
	}
	actions, ok := githubActions[spec.Category]
	if !ok {
		return "", invalid("event category %q must be pull_request, issue or release", spec.Category)
	}
	if spec.Action != "" && !slices.Contains(actions, spec.Action) {
		return "", invalid("a %s trigger takes one of the actions %s, or any", categoryWords(spec.Category), strings.Join(actions, ", "))
	}
	if len(spec.Filters) > maxGitHubFilters {
		return "", invalid("a trigger can have at most %d filters", maxGitHubFilters)
	}
	for _, f := range spec.Filters {
		if _, err := f.compile(spec.Category); err != nil {
			return "", err
		}
	}
	filters, err := json.Marshal(append([]GitHubFilter{}, spec.Filters...))
	if err != nil {
		return "", fmt.Errorf("encode the filters: %w", err)
	}
	return string(filters), nil
}

// Summary words trigger t: "owner/name, pull request opened", or "owner/name, any issue
// event".
func (t GitHubTrigger) Summary() string {
	if t.Action == "" {
		return fmt.Sprintf("%s, any %s event", t.Repo, categoryWords(t.Category))
	}
	return fmt.Sprintf("%s, %s %s", t.Repo, categoryWords(t.Category), t.Action)
}

// Details words the filters of trigger t and the skips that it has off, each part after "; ",
// or "" when it has no filter and both skips on.
func (t GitHubTrigger) Details() string {
	var b strings.Builder
	for i, f := range t.Filters {
		sep := ", "
		if i == 0 {
			sep = "; filters: "
		}
		fmt.Fprintf(&b, "%s%s %s %q", sep, strings.ReplaceAll(f.Field, "_", " "), strings.ReplaceAll(f.Op, "_", " "), f.Value)
	}
	if !t.SkipMine {
		b.WriteString(`; "Skip events by my GitHub account" off`)
	}
	if !t.SkipBots {
		b.WriteString(`; "Skip events by bot accounts" off`)
	}
	return b.String()
}

// AddGitHubTrigger adds a GitHub trigger to routine routineID. It checks first that the GitHub
// CLI login can read the repository, and refuses the trigger with the reason when it cannot.
// The trigger runs on the events that GitHub lists after it is saved. byBot names the bot that
// added it; empty means the user. A bot's change gets a line in its chat, since the trigger
// runs the bot without the user.
func (s *Service) AddGitHubTrigger(ctx context.Context, routineID string, spec GitHubTriggerSpec, byBot string) (GitHubTrigger, error) {
	r, err := s.GetRoutine(ctx, routineID)
	if err != nil {
		return GitHubTrigger{}, err
	}
	if err := needsClaudeCode(ctx, s.q, r, "can't get a GitHub trigger", "GitHub triggers"); err != nil {
		return GitHubTrigger{}, err
	}
	spec.Repo = strings.TrimSpace(spec.Repo)
	filters, err := spec.check()
	if err != nil {
		return GitHubTrigger{}, err
	}
	start, err := s.githubStart(ctx, spec.Repo)
	if err != nil {
		return GitHubTrigger{}, s.githubSaveError(err, spec.Repo)
	}
	var row db.GithubTrigger
	err = s.inTx(ctx, func(q *db.Queries) (err error) {
		if err := q.WatchGitHubRepo(ctx, start.repo); err != nil {
			return fmt.Errorf("watch repository %s: %w", start.repo, err)
		}
		row, err = q.CreateGitHubTrigger(ctx, db.CreateGitHubTriggerParams{
			ID: uuid.NewString(), RoutineID: routineID, Repo: start.repo, Category: spec.Category, Action: spec.Action, Filters: filters,
			SkipMine: boolInt(spec.SkipMine == nil || *spec.SkipMine), SkipBots: boolInt(spec.SkipBots == nil || *spec.SkipBots),
			Mark: start.mark, Since: start.since, CreatedAt: s.nowMs(), MaxTriggers: maxGitHubTriggers,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return invalid("a routine can have at most %d GitHub triggers", maxGitHubTriggers)
		}
		if err != nil {
			return fmt.Errorf("add a GitHub trigger to routine %s: %w", routineID, err)
		}
		return nil
	})
	if err != nil {
		return GitHubTrigger{}, err
	}
	triggers, err := s.ListGitHubTriggers(ctx, routineID)
	if err != nil {
		return GitHubTrigger{}, err
	}
	i := slices.IndexFunc(triggers, func(t GitHubTrigger) bool { return t.ID == row.ID })
	if i < 0 {
		return GitHubTrigger{}, notFound("GitHub trigger", row.ID)
	}
	return triggers[i], s.noteTriggerChange(ctx, r, byBot, fmt.Sprintf("Added a GitHub trigger to %q: %s%s", r.Name, triggers[i].Summary(), triggers[i].Details()))
}

// noteTriggerChange puts text in the chat of routine r's bot when bot byBot changed a trigger
// of r. An empty text puts no line.
func (s *Service) noteTriggerChange(ctx context.Context, r Routine, byBot, text string) error {
	if byBot == "" || text == "" {
		return nil
	}
	_, err := s.AppendEntry(ctx, r.BotID, KindEvent, "", map[string]string{"type": "routine-trigger", "text": text})
	return err
}

// githubStart is where a new trigger starts on a repository's events.
type githubStart struct {
	// repo is the repository as GitHub spells it.
	repo string
	// mark is the trigger's first mark: a JSON array of the ids of the first page of events.
	mark string
	// since is the newest creation time on that page, or GitHub's time for an empty page, in
	// Unix ms. It is GitHub's time, so a local clock that is wrong does not move it.
	since int64
}

// errNoGitHub means that the server has no client that reads GitHub.
var errNoGitHub = errors.New("this Handful server has no GitHub client")

// githubStart reads where a new trigger on repo starts. Its errors are GitHub's, as the
// client returns them, or errNoGitHub.
func (s *Service) githubStart(ctx context.Context, repo string) (githubStart, error) {
	if s.github == nil {
		return githubStart{}, errNoGitHub
	}
	var spelled string
	var page github.Events
	session, err := s.github.Open(ctx)
	if err == nil {
		spelled, err = session.Repo(ctx, repo)
	}
	if err == nil && githubRepoName.MatchString(spelled) {
		page, err = session.Events(ctx, spelled, "", 1)
	}
	if err != nil {
		return githubStart{}, fmt.Errorf("check repository %s on GitHub: %w", repo, err)
	}
	if !githubRepoName.MatchString(spelled) {
		return githubStart{}, fmt.Errorf("check repository %s on GitHub: GitHub named it %q", repo, spelled)
	}
	mark, err := json.Marshal(githubMark(page.List))
	if err != nil {
		return githubStart{}, fmt.Errorf("encode the events of repository %s: %w", repo, err)
	}
	since := page.Date
	if len(page.List) > 0 {
		since = slices.MaxFunc(page.List, func(a, b github.Event) int { return a.CreatedAt.Compare(b.CreatedAt) }).CreatedAt
	}
	if since.IsZero() {
		return githubStart{}, fmt.Errorf("check repository %s on GitHub: GitHub sent no events and no Date header", repo)
	}
	return githubStart{repo: spelled, mark: string(mark), since: since.UnixMilli()}, nil
}

// githubRestarts returns where the GitHub triggers of routine r start again when it resumes:
// at GitHub's newest event of each repository, as a new trigger starts. When GitHub cannot be
// read, the triggers on that repository start at the local time, and the repository's state
// shows why, as after a failed poll.
func (s *Service) githubRestarts(ctx context.Context, r Routine) ([]db.RestartPausedGitHubTriggersParams, error) {
	var out []db.RestartPausedGitHubTriggersParams
	for _, t := range r.GitHubTriggers {
		if slices.ContainsFunc(out, func(p db.RestartPausedGitHubTriggersParams) bool { return p.Repo == t.Repo }) {
			continue
		}
		restart := db.RestartPausedGitHubTriggersParams{Since: s.nowMs(), RoutineID: r.ID, Repo: t.Repo}
		start, err := s.githubStart(ctx, t.Repo)
		if err == nil {
			restart.Since, restart.Mark = start.since, sql.NullString{String: start.mark, Valid: true}
		} else if err := s.saveGitHubFailure(ctx, t.Repo, err); err != nil {
			return nil, err
		}
		out = append(out, restart)
	}
	return out, nil
}

// githubSaveError is the error of a save of a trigger on repo whose start githubStart could
// not read, with err: the reason for the user when the login, the CLI or the rate limit is the
// cause.
func (s *Service) githubSaveError(err error, repo string) error {
	if errors.Is(err, errNoGitHub) {
		return conflict("%v", err)
	}
	if errors.Is(err, github.ErrNoCLI) || errors.Is(err, github.ErrSignedOut) || errors.Is(err, github.ErrNoAccess) {
		return invalid("%s", s.githubReason(err, repo))
	}
	if limit, ok := errors.AsType[*github.RateLimitError](err); ok {
		return tooMany(fmt.Sprintf("GitHub's rate limit is reached until %s. Save the trigger after that.", limit.Until.In(s.Location()).Format("15:04")))
	}
	return err
}

// githubReason words why reading repo from GitHub failed with err, for the user.
func (s *Service) githubReason(err error, repo string) string {
	switch {
	case errors.Is(err, github.ErrNoCLI):
		return "GitHub CLI not found"
	case errors.Is(err, github.ErrSignedOut):
		return "Not signed in to the GitHub CLI"
	case errors.Is(err, github.ErrNoAccess):
		return fmt.Sprintf("Your GitHub login can't read %s", repo)
	}
	return fmt.Sprintf("Could not read %s from GitHub: %v. Handful tries again in a minute.", repo, err)
}

// ListGitHubTriggers returns the GitHub triggers of routine routineID, oldest first.
func (s *Service) ListGitHubTriggers(ctx context.Context, routineID string) ([]GitHubTrigger, error) {
	r, err := s.GetRoutine(ctx, routineID)
	return r.GitHubTriggers, err
}

// githubTriggers returns the GitHub triggers of routine routineID, oldest first, read with q.
func (s *Service) githubTriggers(ctx context.Context, q *db.Queries, routineID string) ([]GitHubTrigger, error) {
	rows, err := q.ListGitHubTriggers(ctx, db.ListGitHubTriggersParams{DayStart: s.dayStart(s.now()).UnixMilli(), RoutineID: routineID})
	if err != nil {
		return nil, fmt.Errorf("list the GitHub triggers of routine %s: %w", routineID, err)
	}
	out := []GitHubTrigger{}
	for _, row := range rows {
		t, err := s.toGitHubTrigger(row)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// githubTriggersOfBot returns the GitHub triggers of the routines of bot botID, oldest first,
// by routine id.
func (s *Service) githubTriggersOfBot(ctx context.Context, botID string) (map[string][]GitHubTrigger, error) {
	rows, err := s.q.ListGitHubTriggersOfBot(ctx, db.ListGitHubTriggersOfBotParams{DayStart: s.dayStart(s.now()).UnixMilli(), BotID: botID})
	if err != nil {
		return nil, fmt.Errorf("list the GitHub triggers of bot %s: %w", botID, err)
	}
	out := map[string][]GitHubTrigger{}
	for _, row := range rows {
		t, err := s.toGitHubTrigger(db.ListGitHubTriggersRow(row))
		if err != nil {
			return nil, err
		}
		out[t.RoutineID] = append(out[t.RoutineID], t)
	}
	return out, nil
}

func (s *Service) toGitHubTrigger(r db.ListGitHubTriggersRow) (GitHubTrigger, error) {
	t := GitHubTrigger{
		ID: r.ID, RoutineID: r.RoutineID, Repo: r.Repo, Category: r.Category, Action: r.Action,
		SkipMine: r.SkipMine == 1, SkipBots: r.SkipBots == 1, CreatedAt: r.CreatedAt, FilteredToday: r.Filtered,
		State: s.githubState(r.Error, r.LimitedUntil, r.CheckedAt),
	}
	if err := json.Unmarshal([]byte(r.Filters), &t.Filters); err != nil {
		return GitHubTrigger{}, fmt.Errorf("read the filters of GitHub trigger %s: %w", r.ID, err)
	}
	if r.MissedAt.Valid {
		t.Note = githubMissed
	}
	return t, nil
}

// githubState words the state of a repository's polls.
func (s *Service) githubState(failure string, limitedUntil int64, checkedAt sql.NullInt64) string {
	if failure != "" {
		return failure
	}
	if limitedUntil > s.nowMs() {
		return "Waiting for GitHub: rate limit until " + time.UnixMilli(limitedUntil).In(s.Location()).Format("15:04")
	}
	if checkedAt.Valid {
		return "Checked " + time.UnixMilli(checkedAt.Int64).In(s.Location()).Format("15:04")
	}
	return "Not checked yet"
}

// DeleteGitHubTrigger deletes GitHub trigger id of routine routineID. Handful stops polling its
// repository when no other trigger watches it. byBot names the bot that deleted it; empty means
// the user. A bot's change gets a line in its chat.
func (s *Service) DeleteGitHubTrigger(ctx context.Context, routineID, id, byBot string) error {
	r, err := s.GetRoutine(ctx, routineID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(r.GitHubTriggers, func(t GitHubTrigger) bool { return t.ID == id })
	if i < 0 {
		return notFound("GitHub trigger", id)
	}
	n, err := s.q.DeleteGitHubTrigger(ctx, db.DeleteGitHubTriggerParams{ID: id, RoutineID: routineID})
	if err != nil {
		return fmt.Errorf("delete GitHub trigger %s: %w", id, err)
	}
	if n == 0 {
		return notFound("GitHub trigger", id)
	}
	if err := s.q.ForgetUnwatchedGitHubRepos(ctx); err != nil {
		return fmt.Errorf("forget the repositories that no trigger watches: %w", err)
	}
	t := r.GitHubTriggers[i]
	return s.noteTriggerChange(ctx, r, byBot, fmt.Sprintf("Removed a GitHub trigger from %q: %s%s", r.Name, t.Summary(), t.Details()))
}
