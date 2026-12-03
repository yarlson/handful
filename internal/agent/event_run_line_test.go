package agent

import (
	"context"
	"testing"
	"time"

	"handful/internal/core"
)

// runStatus returns the status that event run id's chat line shows.
func (h *harness) runStatus(t *testing.T, id string) any {
	t.Helper()
	line, err := h.svc.GetEntry(context.Background(), id)
	if err != nil {
		t.Fatalf("line of run %s: %v", id, err)
	}
	return bodyField(line, "status")
}

// A bot's event run waits behind the bot's earlier queued turn while that turn may not start:
// here Bo's turn in the team's room, which waits for Ana's conversation turn there.
func TestAnEventRunWaitsWhileItsBotsEarlierTurnMayNotStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "reply")
	ctx := context.Background()
	team, ana, bo, _ := h.newTeam(t)
	r, err := h.svc.CreateRoutine(ctx, bo.ID, "Digest", "Sum up the new issues.", "0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	id, err := h.svc.RunRoutineForUser(ctx, r.ID, "Issue #12")
	if err != nil {
		t.Fatal(err)
	}
	queued, err := h.svc.QueuedTurnsPage(ctx, false, 0, dispatchPage)
	if err != nil || len(queued) != 1 || queued[0].ID != id {
		t.Fatalf("queue = %+v, %v; want the event run", queued, err)
	}
	room := core.Turn{ID: "room-turn", BotID: bo.ID, RoomID: team.ID, Source: core.SourceRoom}
	h.runner.mu.Lock()
	h.runner.running[ana.ID] = runningTurn{id: "ana-turn", roomID: team.ID, cancel: func(error) {}}
	if !h.runner.mayStartLocked(ctx, queued[0]) || h.runner.mayStartLocked(ctx, room) {
		h.runner.mu.Unlock()
		t.Fatal("want the event run free to start and Bo's room turn held by Ana's turn")
	}
	h.runner.mu.Unlock()

	started, full := h.runner.startTurns(ctx, []core.Turn{room, queued[0]}, map[string]bool{})
	if started != 0 || full {
		t.Fatalf("startTurns = %d started, full %v; want nothing started", started, full)
	}
	if status := h.turnStatus(t, id); status != "queued" {
		t.Fatalf("event run is %s; want queued behind Bo's room turn", status)
	}
}

// Event runs do not count in a team's daily budget, so a bot's event run does not wait behind
// the bot's earlier team turn that waits only for that budget.
func TestAnEventRunStartsWhileItsBotsEarlierTurnWaitsForTheTeamsBudget(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "reply")
	ctx := context.Background()
	team, _, bo, _ := h.newTeam(t)
	h.newGoal(t, team, boardItem("Parse", "Parse it.", bo.ID, ""))
	one := int64(1)
	if _, err := h.svc.UpdateTeam(ctx, team.ID, core.TeamPatch{DailyBudget: &one}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := h.conn.ExecContext(ctx, `INSERT INTO turns (id, bot_id, source, prompt, status, room_id, created_at, started_at) VALUES ('chat', ?, 'room', '', 'done', ?, ?, ?)`, bo.ID, team.ID, now, now); err != nil {
		t.Fatal(err)
	}
	r, err := h.svc.CreateRoutine(ctx, bo.ID, "Digest", "Sum up the new issues.", "0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	id, err := h.svc.RunRoutineForUser(ctx, r.ID, "Issue #12")
	if err != nil {
		t.Fatal(err)
	}
	queued, err := h.svc.QueuedTurnsPage(ctx, false, 0, dispatchPage)
	if err != nil || len(queued) != 2 || queued[1].ID != id {
		t.Fatalf("queue = %+v, %v; want Bo's work, then the event run", queued, err)
	}
	work := queued[0]

	started, full := h.runner.startTurns(ctx, queued, map[string]bool{})
	if started != 1 || full {
		t.Fatalf("startTurns = %d started, full %v; want the event run started", started, full)
	}
	if status := h.turnStatus(t, work.ID); status != "queued" {
		t.Fatalf("Bo's work is %s; want it queued for the team's budget", status)
	}
	if status := h.turnStatus(t, id); status == "queued" {
		t.Fatal("event run is queued; want it started past Bo's work held by the budget")
	}
}

func TestStopCancelsAQueuedEventRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "reply")
	ctx := context.Background()
	bot := h.newBot(t)
	r, err := h.svc.CreateRoutine(ctx, bot.ID, "Digest", "Sum up the new issues.", "0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	id, err := h.svc.RunRoutineForUser(ctx, r.ID, "Issue #12")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := h.runner.StopRun(ctx, id); !ok || err != nil {
		t.Fatalf("stop a queued run = %v, %v; want true", ok, err)
	}
	if status, line := h.turnStatus(t, id), h.runStatus(t, id); status != "interrupted" || line != "cancelled" {
		t.Fatalf("run after Stop = %s, line %v; want interrupted, cancelled", status, line)
	}
	if ok, err := h.runner.StopRun(ctx, id); ok || err != nil {
		t.Fatalf("stop a cancelled run = %v, %v; want false", ok, err)
	}
}

func TestStopEndsARunningEventRunAndItsSessionAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "turn-stop")
	ctx := context.Background()
	bot := h.newBot(t)
	r, err := h.svc.CreateRoutine(ctx, bot.ID, "Digest", "Sum up the new issues.", "0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	h.start(t)
	id, err := h.svc.RunRoutineForUser(ctx, r.ID, "HANG on the build")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run's tool call", func() bool {
		var n int
		_ = h.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM entries WHERE turn_id = ? AND kind = 'activity'`, id).Scan(&n)
		return n > 0
	})
	if status := h.runStatus(t, id); status != "running" {
		t.Fatalf("line of the running run = %v; want running", status)
	}
	if ok, err := h.runner.StopRun(ctx, id); !ok || err != nil {
		t.Fatalf("stop a running run = %v, %v; want true", ok, err)
	}
	h.waitTurnStatus(t, id, bot.ID, "interrupted")
	h.waitEventSessionGone(t, id)
	if line := h.runStatus(t, id); line != "cancelled" {
		t.Fatalf("line after Stop = %v; want cancelled", line)
	}
	if ok, err := h.runner.StopRun(ctx, id); ok || err != nil {
		t.Fatalf("stop an ended run = %v, %v; want false", ok, err)
	}
	if _, err := h.runner.StopRun(ctx, "missing"); err == nil {
		t.Fatal("stop a missing run: no error; want not found")
	}
}

func TestAnEventRunsFinalTextIsInItsTranscript(t *testing.T) {
	t.Parallel()
	h, bot, r := eventRunHarness(t)
	ctx := context.Background()
	id, err := h.svc.RunRoutineForUser(ctx, r.ID, "Issue #12 was opened.")
	if err != nil {
		t.Fatal(err)
	}
	h.waitTurnStatus(t, id, bot.ID, "done")
	page, err := h.svc.EventRunTranscript(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	last := page.Entries[len(page.Entries)-1]
	if last.Kind != core.KindEvent || bodyField(last, "type") != "run-result" || bodyField(last, "text") != "checked" || page.Run.Status != "done" {
		t.Fatalf("transcript = run %+v, last entry %s %s; want done, the final text \"checked\"", page.Run, last.Kind, last.Body)
	}
}

func TestAPostOfAnEventRunNamesItsRoutine(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "reply")
	bot := h.newBot(t)
	if m := h.runner.postMeta(runContext{BotID: bot.ID, Event: &core.EventRun{RoutineName: "Digest"}}); m.Routine != "Digest" {
		t.Fatalf("post meta of an event run = %+v; want routine Digest", m)
	}
	if m := h.runner.postMeta(runContext{BotID: bot.ID}); m.Routine != "" {
		t.Fatalf("post meta of a chat turn = %+v; want no routine", m)
	}
}
