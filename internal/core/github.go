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
	// githubFeedAge is how old the oldest event in a repository's events can be.
	githubFeedAge = 30 * 24 * time.Hour
	// githubEventsKept is how long a handled event is remembered: past githubFeedAge, GitHub
	// no longer returns it.
	githubEventsKept = githubFeedAge + 24*time.Hour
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

// AddGitHubTrigger adds a GitHub trigger to routine routineID. It checks first that the GitHub
// CLI login can read the repository, and refuses the trigger with the reason when it cannot.
// The trigger runs on the events that come after it is saved.
func (s *Service) AddGitHubTrigger(ctx context.Context, routineID string, spec GitHubTriggerSpec) (GitHubTrigger, error) {
	if _, err := s.GetRoutine(ctx, routineID); err != nil {
		return GitHubTrigger{}, err
	}
	spec.Repo = strings.TrimSpace(spec.Repo)
	filters, err := spec.check()
	if err != nil {
		return GitHubTrigger{}, err
	}
	repo, err := s.githubRepo(ctx, spec.Repo)
	if err != nil {
		return GitHubTrigger{}, err
	}
	now := s.nowMs()
	var row db.GithubTrigger
	err = s.inTx(ctx, func(q *db.Queries) (err error) {
		if err := q.WatchGitHubRepo(ctx, repo); err != nil {
			return fmt.Errorf("watch repository %s: %w", repo, err)
		}
		row, err = q.CreateGitHubTrigger(ctx, db.CreateGitHubTriggerParams{
			ID: uuid.NewString(), RoutineID: routineID, Repo: repo, Category: spec.Category, Action: spec.Action, Filters: filters,
			SkipMine: boolInt(spec.SkipMine == nil || *spec.SkipMine), SkipBots: boolInt(spec.SkipBots == nil || *spec.SkipBots),
			Since: now, CreatedAt: now, MaxTriggers: maxGitHubTriggers,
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
	return triggers[i], nil
}

// githubRepo returns repo as GitHub spells it, or the reason why the GitHub CLI login cannot
// read it.
func (s *Service) githubRepo(ctx context.Context, repo string) (string, error) {
	if s.github == nil {
		return "", conflict("this Handful server has no GitHub client")
	}
	var spelled string
	session, err := s.github.Open(ctx)
	if err == nil {
		spelled, err = session.Repo(ctx, repo)
	}
	var limit *github.RateLimitError
	switch {
	case errors.Is(err, github.ErrNoCLI), errors.Is(err, github.ErrSignedOut), errors.Is(err, github.ErrNoAccess):
		return "", invalid("%s", s.githubReason(err, repo))
	case errors.As(err, &limit):
		return "", tooMany(fmt.Sprintf("GitHub's rate limit is reached until %s. Save the trigger after that.", limit.Until.In(s.Location()).Format("15:04")))
	case err != nil:
		return "", fmt.Errorf("check repository %s on GitHub: %w", repo, err)
	case !githubRepoName.MatchString(spelled):
		return "", fmt.Errorf("check repository %s on GitHub: GitHub named it %q", repo, spelled)
	}
	return spelled, nil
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
	if _, err := s.GetRoutine(ctx, routineID); err != nil {
		return nil, err
	}
	now := s.now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	rows, err := s.q.ListGitHubTriggers(ctx, db.ListGitHubTriggersParams{DayStart: today.UnixMilli(), RoutineID: routineID})
	if err != nil {
		return nil, fmt.Errorf("list the GitHub triggers of routine %s: %w", routineID, err)
	}
	out := make([]GitHubTrigger, 0, len(rows))
	for _, r := range rows {
		t := GitHubTrigger{
			ID: r.ID, RoutineID: r.RoutineID, Repo: r.Repo, Category: r.Category, Action: r.Action,
			SkipMine: r.SkipMine == 1, SkipBots: r.SkipBots == 1, CreatedAt: r.CreatedAt, FilteredToday: r.Filtered,
			State: s.githubState(r.Error, r.LimitedUntil, r.CheckedAt),
		}
		if err := json.Unmarshal([]byte(r.Filters), &t.Filters); err != nil {
			return nil, fmt.Errorf("read the filters of GitHub trigger %s: %w", r.ID, err)
		}
		if r.MissedAt.Valid {
			t.Note = githubMissed
		}
		out = append(out, t)
	}
	return out, nil
}

// githubState words the state of a repository's polls.
func (s *Service) githubState(failure string, limitedUntil int64, checkedAt sql.NullInt64) string {
	switch {
	case failure != "":
		return failure
	case limitedUntil > s.nowMs():
		return "Waiting for GitHub: rate limit until " + time.UnixMilli(limitedUntil).In(s.Location()).Format("15:04")
	case checkedAt.Valid:
		return "Checked " + time.UnixMilli(checkedAt.Int64).In(s.Location()).Format("15:04")
	}
	return "Not checked yet"
}

// DeleteGitHubTrigger deletes GitHub trigger id. Handful stops polling its repository when no
// other trigger watches it.
func (s *Service) DeleteGitHubTrigger(ctx context.Context, id string) error {
	n, err := s.q.DeleteGitHubTrigger(ctx, id)
	if err != nil {
		return fmt.Errorf("delete GitHub trigger %s: %w", id, err)
	}
	if n == 0 {
		return notFound("GitHub trigger", id)
	}
	if err := s.q.ForgetUnwatchedGitHubRepos(ctx); err != nil {
		return fmt.Errorf("forget the repositories that no trigger watches: %w", err)
	}
	return nil
}
