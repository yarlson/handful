package core

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"handful/internal/db"
)

// switchEngine moves the fixture's bot to engine, as the bot's Settings do.
func (f *eventFixture) switchEngine(t *testing.T, engine string) {
	t.Helper()
	if _, err := f.svc.UpdateBotSettings(context.Background(), f.bot.ID, BotPatch{Engine: &engine}); err != nil {
		t.Fatalf("switch Scout to %s: %v", engine, err)
	}
}

// eventLines counts the event entries in the fixture bot's chat.
func (f *eventFixture) eventLines(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.svc.sqlDB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM entries WHERE bot_id = ? AND kind = 'event'`, f.bot.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *eventFixture) lastRunAt(t *testing.T) *int64 {
	t.Helper()
	r, err := f.svc.GetRoutine(context.Background(), f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	return r.LastRunAt
}

// AC31 (e): every way into startEventRun is refused for a bot on Codex or Antigravity.
func TestEventRunsOfABotOnCodexOrAntigravityAreRefusedAndLeaveNoTrace(t *testing.T) {
	ctx := context.Background()
	for engine, want := range map[string]string{
		EngineCodex:       `Routine "Digest" did not run: its bot "Scout" runs on Codex. Runs with text and trigger URLs need a bot on Claude Code.`,
		EngineAntigravity: `Routine "Digest" did not run: its bot "Scout" runs on Antigravity. Runs with text and trigger URLs need a bot on Claude Code.`,
	} {
		f := newEventFixture(t)
		f.switchEngine(t, engine)
		lines := f.eventLines(t)
		recorded := false
		starts := map[string]func() error{
			"Run now with text": func() error { _, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "Issue #12"); return err },
			"StartEventRun":     func() error { _, err := f.svc.StartEventRun(ctx, f.routine.ID, triggerURL, ""); return err },
			"startEventRun": func() error {
				_, err := f.svc.startEventRun(ctx, f.routine.ID, EventTrigger{StartedBy: "a later trigger", LastRunBy: "a later trigger"}, "event", func(*db.Queries) error {
					recorded = true
					return nil
				})
				return err
			},
		}
		for how, start := range starts {
			if err := start(); !errors.Is(err, ErrConflict) || err.Error() != want {
				t.Errorf("%s, %s: %v; want the conflict %q", engine, how, err, want)
			}
		}
		if recorded {
			t.Errorf("%s: the refused run wrote its record", engine)
		}
		if got := routineRuns(t, f.svc, f.routine.ID); len(got) != 0 {
			t.Errorf("%s: runs = %v; want none", engine, got)
		}
		if got := f.lastRunAt(t); got != nil {
			t.Errorf("%s: last run at %d; want none", engine, *got)
		}
		if got := f.eventLines(t); got != lines {
			t.Errorf("%s: chat event lines = %d; want %d", engine, got, lines)
		}
	}
}

// AC31 (a): Run now without text runs the routine as on its schedule on every engine.
func TestRunNowWithoutTextRunsTheRoutineOfACodexBot(t *testing.T) {
	f := newEventFixture(t)
	f.switchEngine(t, EngineCodex)
	id, err := f.svc.RunRoutineForUser(context.Background(), f.routine.ID, "  ")
	if err != nil {
		t.Fatalf("Run now without text: %v", err)
	}
	if turn := f.queued(t, id); turn.Event || turn.Source != SourceRoutine {
		t.Fatalf("run = event %v, source %q; want a scheduled-style routine run", turn.Event, turn.Source)
	}
}

func TestASwitchBackToClaudeCodeTakesEventRunsAgain(t *testing.T) {
	f := newEventFixture(t)
	f.switchEngine(t, EngineAntigravity)
	f.switchEngine(t, EngineClaude)
	id, err := f.svc.RunRoutineForUser(context.Background(), f.routine.ID, "Issue #12")
	if err != nil {
		t.Fatalf("Run now with text after the switch back: %v", err)
	}
	if turn := f.queued(t, id); !turn.Event {
		t.Fatalf("run %s is not an event run", id)
	}
}

// AC31 (b) and (f): the bot's routine gets no new trigger URL or GitHub trigger.
func TestARoutineOfACodexBotGetsNoNewTriggerURLOrGitHubTrigger(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	f.switchEngine(t, EngineCodex)
	_, err := f.svc.NewRoutineToken(ctx, f.routine.ID)
	if want := `Routine "Digest" can't get a trigger URL: its bot "Scout" runs on Codex. Trigger URLs need a bot on Claude Code.`; !errors.Is(err, ErrConflict) || err.Error() != want {
		t.Errorf("new token: %v; want the conflict %q", err, want)
	}
	_, err = f.svc.AddGitHubTrigger(ctx, f.routine.ID, prOpened, "")
	if want := `Routine "Digest" can't get a GitHub trigger: its bot "Scout" runs on Codex. GitHub triggers need a bot on Claude Code.`; !errors.Is(err, ErrConflict) || err.Error() != want {
		t.Errorf("new GitHub trigger: %v; want the conflict %q", err, want)
	}
	r, err := f.svc.GetRoutine(ctx, f.routine.ID)
	if err != nil || r.TriggerURL || len(r.GitHubTriggers) != 0 {
		t.Fatalf("routine = trigger URL %v, GitHub triggers %v, %v; want neither", r.TriggerURL, r.GitHubTriggers, err)
	}
}

// AC31 (b): a trigger URL made on Claude Code stays after the switch, is refused, and deletes.
func TestATriggerURLMadeBeforeTheSwitchStaysAndDeletes(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	token, err := f.svc.NewRoutineToken(ctx, f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.switchEngine(t, EngineCodex)
	if _, _, err := f.svc.FireRoutine(ctx, f.routine.ID, token, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("fire after the switch: %v; want a conflict", err)
	}
	if r, err := f.svc.GetRoutine(ctx, f.routine.ID); err != nil || !r.TriggerURL {
		t.Fatalf("trigger URL after the switch = %v, %v; want kept", r.TriggerURL, err)
	}
	if err := f.svc.DeleteRoutineToken(ctx, f.routine.ID); err != nil {
		t.Fatalf("delete the token: %v", err)
	}
	if r, err := f.svc.GetRoutine(ctx, f.routine.ID); err != nil || r.TriggerURL {
		t.Fatalf("trigger URL after delete = %v, %v; want gone", r.TriggerURL, err)
	}
}

// AC31 (d): the switch cancels the bot's queued event runs; scheduled runs and history stay.
func TestASwitchToCodexCancelsTheBotsQueuedEventRunsOnly(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	done, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "first event")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.sqlDB.ExecContext(ctx, `UPDATE turns SET status = 'done', started_at = ?, finished_at = ? WHERE id = ?`, f.at.UnixMilli(), f.at.UnixMilli(), done); err != nil {
		t.Fatal(err)
	}
	f.at = f.at.Add(time.Minute)
	queued, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "second event")
	if err != nil {
		t.Fatal(err)
	}
	scheduled, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	f.at = f.at.Add(time.Minute)
	f.switchEngine(t, EngineCodex)

	if line := lineOf(t, f.svc, queued); line.Status != "cancelled" || !line.Ended {
		t.Errorf("line of the queued run = %+v; want cancelled", line)
	}
	history, err := f.svc.RoutineRunHistory(ctx, f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, run := range history {
		got = append(got, run.Status)
	}
	if want := []string{"cancelled: engine changed", "done"}; !slices.Equal(got, want) {
		t.Errorf("run history = %q; want %q", got, want)
	}
	if turn := f.queued(t, scheduled); turn.Event {
		t.Errorf("the queued run without text is an event run")
	}
	if _, err := f.svc.EventRunTranscript(ctx, done, 0); err != nil {
		t.Errorf("open the run from before the switch: %v", err)
	}
}

// AC31 (f): a GitHub event for a Codex bot starts nothing and is not replayed after a switch back.
func TestAGitHubEventForACodexBotStartsNoRunAndIsNotReplayed(t *testing.T) {
	f := newGitHubFixture(t)
	tr := f.trigger(t, f.routine.ID, prOpened)
	f.poll(t)
	f.switchEngine(t, EngineCodex)
	lines := f.eventLines(t)
	f.wait(time.Minute)
	f.gh.add("PullRequestEvent", "opened", "bob", 1, f.at)
	f.wait(time.Minute)
	f.poll(t)
	if got := f.runs(t); len(got) != 0 {
		t.Errorf("runs on Codex = %q; want none", got)
	}
	if got := f.outcomes(t); len(got) != 0 {
		t.Errorf("handled events on Codex = %q; want none", got)
	}
	if got := f.lastRunAt(t); got != nil {
		t.Errorf("last run at %d; want none", *got)
	}
	if got := f.eventLines(t); got != lines {
		t.Errorf("chat event lines = %d; want %d", got, lines)
	}
	if got := f.only(t, f.routine.ID); got.ID != tr.ID {
		t.Fatalf("trigger after the switch = %+v; want %s kept", got, tr.ID)
	}

	f.switchEngine(t, EngineClaude)
	f.wait(time.Minute)
	f.poll(t)
	if got := f.runs(t); len(got) != 0 {
		t.Errorf("runs after the switch back = %q; want none", got)
	}
	f.wait(time.Minute)
	f.gh.add("PullRequestEvent", "opened", "bob", 2, f.at)
	f.poll(t)
	if got, want := f.runs(t), []string{"Digest: a GitHub event: pull request #2 opened in Owner/Repo"}; !slices.Equal(got, want) {
		t.Errorf("runs = %q, want %q", got, want)
	}
}

// AC31 (f): a GitHub trigger made before the switch is listed and deletes.
func TestAGitHubTriggerMadeBeforeTheSwitchStaysAndDeletes(t *testing.T) {
	f := newGitHubFixture(t)
	ctx := context.Background()
	tr := f.trigger(t, f.routine.ID, prOpened)
	f.switchEngine(t, EngineAntigravity)
	if got := f.only(t, f.routine.ID); got.ID != tr.ID {
		t.Fatalf("trigger = %+v; want %s", got, tr.ID)
	}
	if err := f.svc.DeleteGitHubTrigger(ctx, f.routine.ID, tr.ID, ""); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got, err := f.svc.ListGitHubTriggers(ctx, f.routine.ID); err != nil || len(got) != 0 {
		t.Fatalf("triggers after delete = %+v, %v; want none", got, err)
	}
}
