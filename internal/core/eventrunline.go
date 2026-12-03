package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"handful/internal/db"
)

// The error texts of a turn that ended because the server stopped: the runner's, when it stops
// the turn, and AbandonRunningTurns's, when the server starts after a stop it missed.
const (
	ServerStopped   = "server stopped"
	serverRestarted = "server restarted"
)

// routineChanged is the error text of a run that an edit or a pause of its routine cancelled.
const routineChanged = "the routine changed"

// runState is what an event run's status is made of: its turn's status and error text, the limit
// that stopped it, its turn limit, and how many of its approval cards wait or refused a call.
type runState struct {
	status, errText, stop      string
	maxTurns, pending, refused int64
}

// words returns the run's status as its chat line, its history and the bot's main session say it.
func (r runState) words() string {
	switch r.stop {
	case StopTurns:
		return fmt.Sprintf("stopped at the limit (%d agent turns)", r.maxTurns)
	case StopBudget:
		return "stopped at the spending limit"
	}
	if r.status == "interrupted" && (r.errText == ServerStopped || r.errText == serverRestarted) {
		return "failed"
	}
	if r.status == "interrupted" {
		return "cancelled"
	}
	if r.status == "running" && r.pending > 0 {
		return "waiting for your approval"
	}
	if r.status == "done" && r.refused > 0 {
		if r.refused == 1 {
			return "done with 1 action not approved"
		}
		return fmt.Sprintf("done with %d actions not approved", r.refused)
	}
	return r.status
}

// cancelWords are the run history's words for a run that a change cancelled, by its error text.
var cancelWords = map[string]string{routineChanged: "cancelled: routine changed", engineChanged: "cancelled: engine changed"}

// historyWords returns the run's status as the routine's run history says it: a run that a
// change of the routine or of its bot's engine cancelled says so.
func (r runState) historyWords() string {
	if words, ok := cancelWords[r.errText]; ok && r.status == "interrupted" {
		return words
	}
	return r.words()
}

func (r runState) ended() bool {
	return r.status == "done" || r.status == "failed" || r.status == "interrupted"
}

// triggerSummary is how a run's line and history name what started it.
func triggerSummary(startedBy string) string { return "started by " + startedBy }

// runLine is the body of an event run's line in the bot's chat. The line is an event entry
// whose id is the run's id. Text is the whole line, for a client that shows only an event's text.
type runLine struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	Run       string `json:"run"`
	RoutineID string `json:"routineId"`
	Routine   string `json:"routine"`
	Trigger   string `json:"trigger"`
	Status    string `json:"status"`
	Ended     bool   `json:"ended"`
}

// noteEventRun puts event run id's line in its bot's chat, or brings the line's status up to
// date. It does nothing for a turn that is not an event run.
func (s *Service) noteEventRun(ctx context.Context, id string) error {
	row, err := s.q.GetEventRunState(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get the state of event run %s: %w", id, err)
	}
	state := runState{status: row.Status, errText: row.Error, stop: row.Stop, maxTurns: row.MaxTurns, pending: row.Pending, refused: row.Refused}
	trigger := triggerSummary(row.StartedBy)
	line := runLine{
		Type: "event-run", Text: fmt.Sprintf("Routine %q · %s · %s", row.RoutineName, trigger, state.words()),
		Run: id, RoutineID: row.RoutineID, Routine: row.RoutineName, Trigger: trigger, Status: state.words(), Ended: state.ended(),
	}
	raw, err := json.Marshal(line)
	if err != nil {
		return fmt.Errorf("encode the line of event run %s: %w", id, err)
	}
	// Two changes of one run's state must not both add its line.
	s.runLines.Lock()
	defer s.runLines.Unlock()
	cur, err := s.q.GetEntry(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = s.appendEntryWithID(ctx, id, row.BotID, KindEvent, "", line)
		return err
	}
	if err != nil {
		return fmt.Errorf("get the line of event run %s: %w", id, err)
	}
	if cur.Body == string(raw) {
		return nil
	}
	_, err = s.UpdateEntry(ctx, id, line)
	return err
}

// noteEventRuns brings the lines of the turns ids up to date; turns that are not event runs
// have none.
func (s *Service) noteEventRuns(ctx context.Context, ids []string) error {
	for _, id := range ids {
		if err := s.noteEventRun(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// publishEntry sends entry e, just written, to the chat that shows it. An event run's tool
// calls and events show only in the run's transcript, so they go out as "run-entry"; its
// approval cards show in the bot's chat and also set the run's line.
func (s *Service) publishEntry(ctx context.Context, e Entry) error {
	run := false
	if e.TurnID != "" {
		var err error
		if run, err = s.q.IsEventRun(ctx, e.TurnID); err != nil {
			return fmt.Errorf("look up the event run of entry %s: %w", e.ID, err)
		}
	}
	kind := "entry"
	if run && (e.Kind == KindActivity || e.Kind == KindEvent) {
		kind = "run-entry"
	}
	s.hub.Publish(Event{Type: kind, BotID: e.BotID, Entry: &e})
	if run && e.Kind == KindApproval {
		return s.noteEventRun(ctx, e.TurnID)
	}
	return nil
}

// RoutineRun is one row of a routine's run history: an event run, or an event that the hourly
// limit skipped. Times are Unix milliseconds; a run that has not started or ended has none.
type RoutineRun struct {
	ID         string `json:"id"`
	BotID      string `json:"botId"`
	RoutineID  string `json:"routineId"`
	Routine    string `json:"routine"`
	Trigger    string `json:"trigger"`
	Status     string `json:"status"`
	Ended      bool   `json:"ended"`
	Skipped    bool   `json:"skipped"`
	CreatedAt  int64  `json:"createdAt"`
	StartedAt  *int64 `json:"startedAt"`
	FinishedAt *int64 `json:"finishedAt"`
}

// maxRunHistory is how many rows a routine's run history shows; maxRoutineSkips is how many
// skipped events a routine keeps.
const (
	maxRunHistory   = 50
	maxRoutineSkips = 100
)

// RoutineRunHistory returns routine id's newest event runs and skipped events, newest first.
func (s *Service) RoutineRunHistory(ctx context.Context, id string) ([]RoutineRun, error) {
	r, err := s.GetRoutine(ctx, id)
	if err != nil {
		return nil, err
	}
	runs, err := s.q.ListRoutineRunHistory(ctx, db.ListRoutineRunHistoryParams{RoutineID: id, Page: maxRunHistory})
	if err != nil {
		return nil, fmt.Errorf("list the runs of routine %s: %w", id, err)
	}
	skips, err := s.q.ListRoutineSkips(ctx, db.ListRoutineSkipsParams{RoutineID: id, Page: maxRunHistory})
	if err != nil {
		return nil, fmt.Errorf("list the skipped events of routine %s: %w", id, err)
	}
	history := make([]RoutineRun, 0, len(runs)+len(skips))
	for _, row := range runs {
		state := runState{status: row.Status, errText: row.Error, stop: row.Stop, maxTurns: row.MaxTurns, pending: row.Pending, refused: row.Refused}
		history = append(history, RoutineRun{
			ID: row.TurnID, BotID: r.BotID, RoutineID: id, Routine: r.Name, Trigger: triggerSummary(row.StartedBy),
			Status: state.historyWords(), Ended: state.ended(), CreatedAt: row.CreatedAt,
			StartedAt: nullableMs(row.StartedAt), FinishedAt: nullableMs(row.FinishedAt),
		})
	}
	for _, row := range skips {
		history = append(history, RoutineRun{
			ID: row.ID, BotID: r.BotID, RoutineID: id, Routine: r.Name, Trigger: triggerSummary(row.StartedBy),
			Status: "skipped: hourly limit", Ended: true, Skipped: true, CreatedAt: row.CreatedAt,
		})
	}
	slices.SortStableFunc(history, func(a, b RoutineRun) int { return int(b.CreatedAt - a.CreatedAt) })
	return history[:min(len(history), maxRunHistory)], nil
}

// SkipEventRun records that routine id's hourly limit dropped an event that trigger brought, so
// that the routine's run history lists it. The routine keeps its newest maxRoutineSkips skips.
func (s *Service) SkipEventRun(ctx context.Context, id string, trigger EventTrigger) error {
	return s.skipEventRun(ctx, id, trigger, nil)
}

// skipEventRun is SkipEventRun; record, when not nil, writes more state in the skip's
// transaction.
func (s *Service) skipEventRun(ctx context.Context, id string, trigger EventTrigger, record func(q *db.Queries) error) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		if err := q.InsertRoutineSkip(ctx, db.InsertRoutineSkipParams{ID: uuid.NewString(), RoutineID: id, StartedBy: trigger.StartedBy, CreatedAt: s.nowMs()}); err != nil {
			return fmt.Errorf("record a skipped event of routine %s: %w", id, err)
		}
		if err := q.TrimRoutineSkips(ctx, db.TrimRoutineSkipsParams{RoutineID: id, Keep: maxRoutineSkips}); err != nil {
			return fmt.Errorf("drop the old skipped events of routine %s: %w", id, err)
		}
		if record == nil {
			return nil
		}
		return record(q)
	})
}

// RunTranscript is one page of an event run's transcript: the run, the message it started with
// (on the first page only) and its entries.
type RunTranscript struct {
	Run     RoutineRun `json:"run"`
	Prompt  string     `json:"prompt,omitempty"`
	Entries []Entry    `json:"entries"`
}

// MaxRunPage is the most entries one page of a run's transcript holds.
const MaxRunPage = 500

// EventRunTranscript returns event run id with its entries after seq after, in chat order, at
// most MaxRunPage of them. A shorter page reaches the run's newest entry.
func (s *Service) EventRunTranscript(ctx context.Context, id string, after int64) (RunTranscript, error) {
	row, err := s.q.GetEventRunState(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return RunTranscript{}, notFound("event run", id)
	}
	if err != nil {
		return RunTranscript{}, fmt.Errorf("get event run %s: %w", id, err)
	}
	state := runState{status: row.Status, errText: row.Error, stop: row.Stop, maxTurns: row.MaxTurns, pending: row.Pending, refused: row.Refused}
	out := RunTranscript{Run: RoutineRun{
		ID: id, BotID: row.BotID, RoutineID: row.RoutineID, Routine: row.RoutineName, Trigger: triggerSummary(row.StartedBy),
		Status: state.words(), Ended: state.ended(), CreatedAt: row.CreatedAt,
		StartedAt: nullableMs(row.StartedAt), FinishedAt: nullableMs(row.FinishedAt),
	}}
	if after == 0 {
		if out.Prompt, err = s.q.GetTurnPrompt(ctx, id); err != nil {
			return RunTranscript{}, fmt.Errorf("get the message of event run %s: %w", id, err)
		}
	}
	rows, err := s.q.ListTurnEntries(ctx, db.ListTurnEntriesParams{BotID: row.BotID, TurnID: id, After: after, Page: MaxRunPage})
	if err != nil {
		return RunTranscript{}, fmt.Errorf("list the entries of event run %s: %w", id, err)
	}
	out.Entries = make([]Entry, 0, len(rows))
	for _, e := range rows {
		out.Entries = append(out.Entries, toEntry(e))
	}
	return out, nil
}

// CancelEventRun cancels event run id while it waits in the queue, as the user's Stop does. It
// returns false, and changes nothing, when the run is not queued.
func (s *Service) CancelEventRun(ctx context.Context, id string) (bool, error) {
	run, err := s.q.IsEventRun(ctx, id)
	if err != nil {
		return false, fmt.Errorf("look up event run %s: %w", id, err)
	}
	if !run {
		return false, notFound("event run", id)
	}
	n, err := s.q.CancelTurn(ctx, db.CancelTurnParams{Error: errStoppedByUser, FinishedAt: sql.NullInt64{Int64: s.nowMs(), Valid: true}, ID: id})
	if err != nil {
		return false, fmt.Errorf("cancel event run %s: %w", id, err)
	}
	if n == 0 {
		return false, nil
	}
	return true, s.noteEventRun(ctx, id)
}

// errStoppedByUser is the error text of a turn that the user stopped.
const errStoppedByUser = "stopped by the user"
