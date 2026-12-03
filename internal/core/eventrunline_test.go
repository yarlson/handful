package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// lineOf returns the chat line of event run id.
func lineOf(t *testing.T, svc *Service, id string) runLine {
	t.Helper()
	e, err := svc.GetEntry(context.Background(), id)
	if err != nil {
		t.Fatalf("line of run %s: %v", id, err)
	}
	if e.Kind != KindEvent || e.TurnID != "" {
		t.Fatalf("line of run %s is a %s entry of turn %q; want an event entry of no turn", id, e.Kind, e.TurnID)
	}
	var line runLine
	if err := json.Unmarshal(e.Body, &line); err != nil {
		t.Fatal(err)
	}
	return line
}

// card adds an approval card of turn id with status, and returns its id.
func card(t *testing.T, svc *Service, botID, id, status string) string {
	t.Helper()
	e, err := svc.AppendEntry(context.Background(), botID, KindApproval, id, map[string]string{"tool": "Bash", "status": status})
	if err != nil {
		t.Fatal(err)
	}
	return e.ID
}

func TestAnEventRunHasOneChatLineWhoseStatusChangesInPlace(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	id, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "Issue #12")
	if err != nil {
		t.Fatal(err)
	}
	want := runLine{
		Type: "event-run", Text: `Routine "Digest" · started by the user, with Run now · queued`, Run: id,
		RoutineID: f.routine.ID, Routine: "Digest", Trigger: "started by the user, with Run now", Status: "queued",
	}
	if got := lineOf(t, f.svc, id); got != want {
		t.Fatalf("line of a queued run = %+v; want %+v", got, want)
	}
	var cardID string
	steps := []struct {
		change func() error
		status string
	}{
		{func() error { _, err := f.svc.StartTurn(ctx, id); return err }, "running"},
		{func() error { cardID = card(t, f.svc, f.bot.ID, id, "pending"); return nil }, "waiting for your approval"},
		{func() error {
			_, err := f.svc.UpdateEntry(ctx, cardID, map[string]string{"tool": "Bash", "status": "denied"})
			return err
		}, "running"},
		{func() error { return f.svc.FinishTurn(ctx, id, "done", "") }, "done with 1 action not approved"},
	}
	for _, s := range steps {
		if err := s.change(); err != nil {
			t.Fatal(err)
		}
		if got := lineOf(t, f.svc, id); got.Status != s.status || got.Text != `Routine "Digest" · started by the user, with Run now · `+s.status {
			t.Fatalf("line = %+v; want status %q", got, s.status)
		}
		bots, err := f.svc.ListBots(ctx)
		if err != nil {
			t.Fatal(err)
		}
		waiting := s.status == "waiting for your approval"
		for _, b := range bots {
			if b.ID == f.bot.ID && (b.Attention == AttentionApproval) != waiting {
				t.Fatalf("bot attention while the line says %q = %q; want approval only while a card waits", s.status, b.Attention)
			}
		}
	}
	if !lineOf(t, f.svc, id).Ended {
		t.Fatal("line of a done run is not ended")
	}
	var lines int
	if err := f.svc.sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM entries WHERE body LIKE '%"type":"event-run"%'`).Scan(&lines); err != nil || lines != 1 {
		t.Fatalf("run lines in the chat = %d, %v; want 1", lines, err)
	}
}

func TestAnEventRunsLineSaysHowItEnded(t *testing.T) {
	cases := []struct {
		name            string
		stop            string
		status, errText string
		refused         []string
		want            string
	}{
		{"done", "", "done", "", nil, "done"},
		{"one refused", "", "done", "", []string{"denied"}, "done with 1 action not approved"},
		{"refused and expired", "", "done", "", []string{"denied", "expired", "allowed"}, "done with 2 actions not approved"},
		{"turn limit", StopTurns, "done", "", nil, "stopped at the limit (12 agent turns)"},
		{"spending limit", StopBudget, "done", "", nil, "stopped at the spending limit"},
		{"failed", "", "failed", "exit status 1", nil, "failed"},
		{"stopped by the user", "", "interrupted", "stopped by the user", nil, "cancelled"},
		{"routine changed", "", "interrupted", "the routine changed", nil, "cancelled"},
		{"server stopped", "", "interrupted", ServerStopped, nil, "failed"},
		{"server restarted", "", "interrupted", "server restarted", nil, "failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newEventFixture(t)
			ctx := context.Background()
			limits := RoutineLimits{MaxTurns: 12}
			if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Limits: &limits}, ""); err != nil {
				t.Fatal(err)
			}
			id, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "event")
			if err != nil {
				t.Fatal(err)
			}
			for _, status := range c.refused {
				card(t, f.svc, f.bot.ID, id, status)
			}
			if c.stop != "" {
				if err := f.svc.StopEventRun(ctx, id, c.stop); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.svc.FinishTurn(ctx, id, c.status, c.errText); err != nil {
				t.Fatal(err)
			}
			if got := lineOf(t, f.svc, id); got.Status != c.want || !got.Ended {
				t.Fatalf("line after %s %q, stop %q, cards %v = %+v; want status %q, ended", c.status, c.errText, c.stop, c.refused, got, c.want)
			}
		})
	}
}

func TestARunThatTheServerStopFoundRunningFailsAfterTheRestart(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	id, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "event")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.StartTurn(ctx, id); err != nil {
		t.Fatal(err)
	}
	card(t, f.svc, f.bot.ID, id, "pending")
	if err := f.svc.RecoverAfterRestart(ctx); err != nil {
		t.Fatal(err)
	}
	if got := lineOf(t, f.svc, id); got.Status != "failed" || !got.Ended {
		t.Fatalf("line after the restart = %+v; want failed, ended", got)
	}
}

func TestStopCancelsAQueuedEventRunOnce(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	id, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "event")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := f.svc.CancelEventRun(ctx, id); !ok || err != nil {
		t.Fatalf("cancel a queued run = %v, %v; want true", ok, err)
	}
	if got := lineOf(t, f.svc, id); got.Status != "cancelled" || !got.Ended {
		t.Fatalf("line after Stop = %+v; want cancelled", got)
	}
	if ok, err := f.svc.CancelEventRun(ctx, id); ok || err != nil {
		t.Fatalf("cancel a cancelled run = %v, %v; want false", ok, err)
	}
	plain, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CancelEventRun(ctx, plain); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel a run without text: %v; want not found", err)
	}
	if got := routineRuns(t, f.svc, f.routine.ID); got[1] != "queued" {
		t.Fatalf("runs = %v; want the run without text still queued", got)
	}
}

func TestPausingOrDeletingARoutineMarksTheLinesOfAllItsQueuedRunsCancelled(t *testing.T) {
	ctx := context.Background()
	paused := false
	for what, change := range map[string]func(f *eventFixture) error{
		"pause": func(f *eventFixture) error {
			_, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &paused}, "")
			return err
		},
		"delete": func(f *eventFixture) error { return f.svc.DeleteRoutine(ctx, f.routine.ID, "") },
	} {
		f := newEventFixture(t)
		var ids []string
		for _, text := range []string{"first event", "second event"} {
			id, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, text)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := change(f); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		for _, id := range ids {
			if got := lineOf(t, f.svc, id); got.Status != "cancelled" || !got.Ended {
				t.Fatalf("%s: line of run %s = %+v; want cancelled", what, id, got)
			}
		}
	}
}

// A pause that commits after Run now read the clock, and before its transaction, is seen: the
// run is refused, not queued behind the pause.
func TestRunNowWithTextReadsThePausedStateInItsTransaction(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	paused := false
	f.svc.now = func() time.Time {
		if !paused {
			paused = true
			if _, err := f.svc.sqlDB.ExecContext(ctx, `UPDATE routines SET enabled = 0 WHERE id = ?`, f.routine.ID); err != nil {
				t.Error(err)
			}
		}
		return f.at
	}
	if _, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "event"); !errors.Is(err, ErrConflict) {
		t.Fatalf("run while a pause commits: %v; want a conflict", err)
	}
	if got := routineRuns(t, f.svc, f.routine.ID); len(got) != 0 {
		t.Fatalf("runs = %v; want none", got)
	}
}

func TestARoutinesRunHistoryListsRunsAndSkippedEventsNewestFirst(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	start := f.at
	done, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.StartTurn(ctx, done); err != nil {
		t.Fatal(err)
	}
	f.at = start.Add(90 * time.Second)
	if err := f.svc.FinishTurn(ctx, done, "done", ""); err != nil {
		t.Fatal(err)
	}
	f.at = start.Add(2 * time.Minute)
	if err := f.svc.SkipEventRun(ctx, f.routine.ID, EventTrigger{StartedBy: "a GitHub event"}); err != nil {
		t.Fatal(err)
	}
	f.at = start.Add(3 * time.Minute)
	changed, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "second")
	if err != nil {
		t.Fatal(err)
	}
	paused := false
	if _, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Enabled: &paused}, ""); err != nil {
		t.Fatal(err)
	}
	// An event that comes while the routine is paused is refused and not recorded.
	if _, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "third"); !errors.Is(err, ErrConflict) {
		t.Fatalf("run of a paused routine: %v; want a conflict", err)
	}
	got, err := f.svc.RoutineRunHistory(ctx, f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	ms := func(d time.Duration) *int64 { v := start.Add(d).UnixMilli(); return &v }
	base := RoutineRun{BotID: f.bot.ID, RoutineID: f.routine.ID, Routine: "Digest", Trigger: "started by the user, with Run now", Ended: true}
	cancelled, skipped, finished := base, base, base
	cancelled.ID, cancelled.Status, cancelled.CreatedAt, cancelled.FinishedAt = changed, "cancelled: routine changed", start.Add(3*time.Minute).UnixMilli(), ms(3*time.Minute)
	skipped.ID, skipped.Trigger, skipped.Status, skipped.Skipped, skipped.CreatedAt = got[1].ID, "started by a GitHub event", "skipped: hourly limit", true, start.Add(2*time.Minute).UnixMilli()
	finished.ID, finished.Status, finished.CreatedAt, finished.StartedAt, finished.FinishedAt = done, "done", start.UnixMilli(), ms(0), ms(90*time.Second)
	want := []RoutineRun{cancelled, skipped, finished}
	if len(got) != len(want) {
		t.Fatalf("history = %+v; want %+v", got, want)
	}
	for i := range want {
		if !sameRun(got[i], want[i]) {
			t.Errorf("history[%d] = %+v; want %+v", i, got[i], want[i])
		}
	}
}

func sameRun(a, b RoutineRun) bool {
	same := func(x, y *int64) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	sa, sb := a, b
	sa.StartedAt, sa.FinishedAt, sb.StartedAt, sb.FinishedAt = nil, nil, nil, nil
	return sa == sb && same(a.StartedAt, b.StartedAt) && same(a.FinishedAt, b.FinishedAt)
}

func TestARoutineKeepsItsNewestHundredSkippedEventsAndShowsFifty(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	start := f.at
	for i := range 101 {
		f.at = start.Add(time.Duration(i) * time.Second)
		if err := f.svc.SkipEventRun(ctx, f.routine.ID, EventTrigger{StartedBy: fmt.Sprint("event ", i)}); err != nil {
			t.Fatal(err)
		}
	}
	var kept int
	if err := f.svc.sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM routine_skips WHERE routine_id = ? AND started_by = 'event 0'`, f.routine.ID).Scan(&kept); err != nil || kept != 0 {
		t.Fatalf("skips of the oldest event = %d, %v; want it dropped", kept, err)
	}
	if err := f.svc.sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM routine_skips WHERE routine_id = ?`, f.routine.ID).Scan(&kept); err != nil || kept != 100 {
		t.Fatalf("skips kept = %d, %v; want 100", kept, err)
	}
	got, err := f.svc.RoutineRunHistory(ctx, f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 50 || got[0].Trigger != "started by event 100" || got[49].Trigger != "started by event 51" {
		t.Fatalf("history = %d rows from %q to %q; want 50, from event 100 to event 51", len(got), got[0].Trigger, got[len(got)-1].Trigger)
	}
}

func TestAnEventRunsToolCallsShowOnlyInItsTranscript(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	events, stop := f.svc.Hub().Subscribe()
	defer stop()
	id, err := f.svc.RunRoutineForUser(ctx, f.routine.ID, "Issue #12")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.StartTurn(ctx, id); err != nil {
		t.Fatal(err)
	}
	call, err := f.svc.AppendEntry(ctx, f.bot.ID, KindActivity, id, map[string]string{"tool": "Bash", "status": "done"})
	if err != nil {
		t.Fatal(err)
	}
	approval := card(t, f.svc, f.bot.ID, id, "allowed")
	result, err := f.svc.AppendEntry(ctx, f.bot.ID, KindEvent, id, map[string]string{"type": "run-result", "text": "Labelled #12."})
	if err != nil {
		t.Fatal(err)
	}
	published := map[string]string{}
	for len(published) < 3 {
		e := <-events
		if e.Entry != nil && (e.Entry.ID == call.ID || e.Entry.ID == approval || e.Entry.ID == result.ID) {
			published[e.Entry.ID] = e.Type
		}
	}
	if want := map[string]string{call.ID: "run-entry", approval: "entry", result.ID: "run-entry"}; !maps.Equal(published, want) {
		t.Fatalf("published = %v; want %v", published, want)
	}
	chat, err := f.svc.Entries(ctx, f.bot.ID, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	window, err := f.svc.EntryWindow(ctx, f.bot.ID, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	for name, list := range map[string][]Entry{"entries": chat, "window": window} {
		ids := entryIDs(list)
		if slices.Contains(ids, call.ID) || slices.Contains(ids, result.ID) || !slices.Contains(ids, approval) || !slices.Contains(ids, id) {
			t.Fatalf("%s = %v; want the run's line and card, not its call or result", name, ids)
		}
	}
	page, err := f.svc.EventRunTranscript(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ids := entryIDs(page.Entries); !slices.Equal(ids, []string{call.ID, approval, result.ID}) || page.Run.Status != "running" || page.Run.ID != id {
		t.Fatalf("transcript = run %+v, entries %v; want running, entries %v", page.Run, ids, []string{call.ID, approval, result.ID})
	}
	if !strings.Contains(page.Prompt, "Issue #12") {
		t.Fatalf("first page's prompt = %q; want the run's message", page.Prompt)
	}
	next, err := f.svc.EventRunTranscript(ctx, id, page.Entries[0].Seq)
	if err != nil {
		t.Fatal(err)
	}
	if ids := entryIDs(next.Entries); next.Prompt != "" || !slices.Equal(ids, []string{approval, result.ID}) {
		t.Fatalf("page after the first entry = prompt %q, entries %v; want no prompt and the last two", next.Prompt, ids)
	}
	if _, err := f.svc.EventRunTranscript(ctx, "missing", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("transcript of a missing run: %v; want not found", err)
	}
}

func entryIDs(list []Entry) []string {
	ids := make([]string, 0, len(list))
	for _, e := range list {
		ids = append(ids, e.ID)
	}
	return ids
}

func TestARoutineWithNoScheduleRunsOnlyOnRunNow(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	r, err := f.svc.CreateRoutine(ctx, f.bot.ID, "Triage", "Label new issues.", " ")
	if err != nil {
		t.Fatal(err)
	}
	if r.Schedule != "" || !r.Enabled || r.NextRunAt != nil {
		t.Fatalf("routine with no schedule = %+v; want enabled, no next run", r)
	}
	chat, err := f.svc.Entries(ctx, f.bot.ID, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	var body struct{ Text string }
	if err := json.Unmarshal(chat[len(chat)-1].Body, &body); err != nil || body.Text != `Created routine "Triage" (runs only on Run now)` {
		t.Fatalf("created entry = %q, %v", body.Text, err)
	}
	none := ""
	updated, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Schedule: &none}, "")
	if err != nil || updated.NextRunAt != nil || updated.Schedule != "" {
		t.Fatalf("routine after its schedule was cleared = %+v, %v; want no next run", updated, err)
	}
	paused, resumed := false, true
	for _, enabled := range []*bool{&paused, &resumed} {
		if r, err = f.svc.UpdateRoutine(ctx, r.ID, RoutinePatch{Enabled: enabled}, ""); err != nil || r.NextRunAt != nil {
			t.Fatalf("routine with no schedule, enabled %v = %+v, %v; want no next run", *enabled, r, err)
		}
	}
	f.at = f.at.Add(48 * time.Hour)
	if n, err := f.svc.FireDueRoutines(ctx); err != nil || n != 0 {
		t.Fatalf("fire two days later = %d, %v; want none", n, err)
	}
	if _, err := f.svc.RunRoutineForUser(ctx, r.ID, "event"); err != nil {
		t.Fatalf("Run now of a routine with no schedule: %v", err)
	}
}
