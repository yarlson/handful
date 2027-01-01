package agent

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"handful/internal/core"
)

// shownState is what the chat of a bot or a room shows its stop buttons by.
type shownState struct{ running, chatTurn bool }

// states returns the states published for the chat id since the last call.
func states(events <-chan core.Event, id string) []shownState {
	var out []shownState
	for {
		select {
		case e := <-events:
			if e.Type == "state" && e.BotID == id {
				out = append(out, shownState{*e.Running, *e.ChatTurn})
			}
		default:
			return out
		}
	}
}

// wantState fails unless the chat id shows want, in the bot list and in the last state event.
func (h *harness) wantState(t *testing.T, events <-chan core.Event, id, when string, want shownState) {
	t.Helper()
	if got := (shownState{h.runner.Running(id), h.runner.ChatTurn(id)}); got != want {
		t.Fatalf("%s: state %+v; want %+v", when, got, want)
	}
	if got := states(events, id); len(got) == 0 || got[len(got)-1] != want {
		t.Fatalf("%s: published %+v; want the last one %+v", when, got, want)
	}
}

func (h *harness) goalState(t *testing.T, teamID string) string {
	t.Helper()
	board, err := h.svc.Board(context.Background(), teamID)
	if err != nil || board.Goal == nil {
		t.Fatalf("board = %+v, %v; want a Now task", board, err)
	}
	return board.Goal.State
}

// A team's chat has a turn for Stop turn only while the conversation runs, not while only the
// board's work runs beside it. The page learns of each change, though the team works all the time.
func TestAChatTurnBesideBoardWorkStartsAndEndsTheTeamsChatTurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "sleep")
	h.runner.stopWait = 100 * time.Millisecond
	ctx := context.Background()
	team, _, bo, _ := h.newTeam(t)
	h.newGoal(t, team, boardItem("Parse", "Parse it.", bo.ID, ""))
	teamEvents, unsubscribeTeam := h.svc.Hub().Subscribe()
	defer unsubscribeTeam()
	boEvents, unsubscribeBo := h.svc.Hub().Subscribe()
	defer unsubscribeBo()
	h.start(t)
	waitFor(t, "Bo's work to run", func() bool { return h.runner.Running(bo.ID) })
	h.wantState(t, teamEvents, team.ID, "only Bo's work runs", shownState{running: true})
	h.wantState(t, boEvents, bo.ID, "Bo's own chat, while Bo works on the board", shownState{running: true})

	if _, _, err := h.svc.SubmitUserMessage(ctx, team.ID, "How is it going?", "n1"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the lead's answer to run", func() bool { return h.runner.ChatTurn(team.ID) })
	h.wantState(t, teamEvents, team.ID, "the lead answers beside Bo's work", shownState{running: true, chatTurn: true})

	if !h.runner.StopTurn(team.ID) {
		t.Fatal("StopTurn returned false for the lead's answer")
	}
	waitFor(t, "the lead's answer to end", func() bool { return !h.runner.ChatTurn(team.ID) })
	waitFor(t, "the end to be published", func() bool {
		got := states(teamEvents, team.ID)
		return len(got) > 0 && got[len(got)-1] == shownState{running: true}
	})
	if got := h.goalState(t, team.ID); !h.runner.Running(bo.ID) || got != core.GoalActive {
		t.Fatalf("after Stop turn: Bo works %v, task %s; want Bo's work and the task to go on", h.runner.Running(bo.ID), got)
	}
}

// Stop in a team's chat stops the lead's answer and the board's work, and pauses the task.
func TestStopInATeamStopsTheChatTurnAndTheBoardWork(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "sleep")
	ctx := context.Background()
	team, _, bo, _ := h.newTeam(t)
	h.newGoal(t, team, boardItem("Parse", "Parse it.", bo.ID, ""))
	h.start(t)
	waitFor(t, "Bo's work to run", func() bool { return h.runner.Running(bo.ID) })
	if _, _, err := h.svc.SubmitUserMessage(ctx, team.ID, "How is it going?", "n1"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the lead's answer to run", func() bool { return h.runner.ChatTurn(team.ID) })
	if stopped, err := h.runner.Interrupt(ctx, team.ID); !stopped || err != nil {
		t.Fatalf("Interrupt = %v, %v; want true", stopped, err)
	}
	waitFor(t, "the team's turns to end", func() bool { return !h.runner.Running(team.ID) })
	if got := h.goalState(t, team.ID); got != core.GoalPaused {
		t.Fatalf("task after Stop = %s; want it paused", got)
	}
}

// A team whose task is started but has no turn now has nothing for Stop or Stop turn.
func TestATeamWithATaskButNoTurnShowsNoStop(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "sleep")
	team, _, bo, _ := h.newTeam(t)
	h.newGoal(t, team, boardItem("Parse", "Parse it.", bo.ID, ""))
	if h.runner.Running(team.ID) || h.runner.ChatTurn(team.ID) || len(h.runner.Tasks(team.ID)) != 0 {
		t.Fatalf("running %v, chat turn %v, tasks %+v; want none", h.runner.Running(team.ID), h.runner.ChatTurn(team.ID), h.runner.Tasks(team.ID))
	}
}

// Stop in a bot's own chat ends its work on the board: the step becomes blocked, so the lead can
// decide on it, and the team's task goes on.
func TestStopInABotsOwnChatBlocksItsStep(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "sleep")
	ctx := context.Background()
	team, ana, bo, _ := h.newTeam(t)
	items := h.newGoal(t, team, boardItem("Parse", "Parse it.", bo.ID, ""))
	h.start(t)
	waitFor(t, "Bo's work to run", func() bool { return h.runner.Running(bo.ID) })
	if stopped, err := h.runner.Interrupt(ctx, bo.ID); !stopped || err != nil {
		t.Fatalf("Interrupt = %v, %v; want true for Bo's work in the team", stopped, err)
	}
	var step core.Item
	waitFor(t, "Bo's step to be blocked", func() bool {
		board, err := h.svc.Board(ctx, team.ID)
		if err != nil {
			t.Fatal(err)
		}
		step = board.Items[0]
		return step.State == core.ItemBlocked
	})
	if step.Note != "Bo stopped before handing it on; see the channel for why." || h.runner.Running(bo.ID) {
		t.Fatalf("step note %q, Bo works %v; want the note that Bo stopped", step.Note, h.runner.Running(bo.ID))
	}
	if got := h.goalState(t, team.ID); got != core.GoalActive {
		t.Fatalf("task after Stop in Bo's chat = %s; want it active", got)
	}
	waitFor(t, "the lead to wake for the blocked step", func() bool { return h.runner.Running(ana.ID) })
	lead := core.Actor{BotID: ana.ID, TeamID: team.ID, Role: core.RoleLead}
	again, err := h.svc.UnblockItem(ctx, lead, items[0].ID, "Go on.")
	if err != nil || again.State == core.ItemBlocked {
		t.Fatalf("unblock the step = %+v, %v; want Bo to work on it again", again, err)
	}
}

// A bot's background tasks in a room are the room's: Stop shows and ends them there, and the
// bot's own chat shows none.
func TestABotsBackgroundTasksInARoomStopFromTheRoom(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "background")
	ctx := context.Background()
	ana := h.newNamedBot(t, "Ana")
	room, err := h.svc.CreateRoom(ctx, "Plan", "", []string{ana.ID})
	if err != nil {
		t.Fatal(err)
	}
	h.start(t)
	if _, _, err := h.svc.SubmitUserMessage(ctx, room.ID, "build the site", "n1"); err != nil {
		t.Fatal(err)
	}
	h.waitRoomTurnsDone(t, ana.ID, room.ID, 1)
	waitFor(t, "Ana's turn is over", func() bool { return !h.runner.Running(ana.ID) })
	want := []core.BackgroundTask{{ID: "t1", Description: "Build the site", Bot: "Ana"}}
	if own, inRoom := h.runner.Tasks(ana.ID), h.runner.Tasks(room.ID); len(own) != 0 || h.runner.Running(ana.ID) || !reflect.DeepEqual(inRoom, want) {
		t.Fatalf("tasks in Ana's chat %+v, in the room %+v; want none and %+v", own, inRoom, want)
	}
	if stopped, err := h.runner.Interrupt(ctx, room.ID); !stopped || err != nil {
		t.Fatalf("Interrupt = %v, %v; want true for a room with background tasks", stopped, err)
	}
	waitFor(t, "the process exits", func() bool { return !h.runner.HasSession(room.ID) })
	if got := h.runner.Tasks(room.ID); len(got) != 0 {
		t.Fatalf("tasks after Stop = %+v; want none", got)
	}
}

// A turn that a finished background task started in a bot's own chat is for Stop turn until it
// is stopped or ends, also while the bot's turn in a room goes on and keeps the bot working.
func TestATaskTurnBesideARoomTurnStartsAndEndsTheChatTurn(t *testing.T) {
	t.Parallel()
	for _, stop := range []bool{false, true} {
		name := "ends by itself"
		if stop {
			name = "stopped"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, "reply")
			ana := h.newNamedBot(t, "Ana")
			room, err := h.svc.CreateRoom(context.Background(), "Plan", "", []string{ana.ID})
			if err != nil {
				t.Fatal(err)
			}
			s := &session{key: sessionKey{botID: ana.ID}, bot: ana, stdin: &stdinBuffer{}, exited: make(chan struct{})}
			close(s.exited)
			h.runner.running[ana.ID] = runningTurn{roomID: room.ID, cancel: func(error) {}}
			h.runner.sessions[s.key] = s
			events, unsubscribe := h.svc.Hub().Subscribe()
			defer unsubscribe()

			task := h.runner.startTask(s)
			h.wantState(t, events, ana.ID, "the task turn runs", shownState{running: true, chatTurn: true})
			if stop {
				if !h.runner.StopTurn(ana.ID) {
					t.Fatal("StopTurn returned false for the task turn")
				}
				h.wantState(t, events, ana.ID, "the task turn is stopped", shownState{running: true})
			}
			h.runner.finishTask(s, task, "done", "")
			h.wantState(t, events, ana.ID, "the task turn ended", shownState{running: true})
			if !h.runner.ChatTurn(room.ID) {
				t.Fatal("the room lost its chat turn")
			}
		})
	}
}

// An idle compaction counts as working, and Stop ends it. Stop turn has nothing to stop: the
// compaction is no turn of the chat.
func TestStopEndsAnIdleCompactionAndStopTurnHasNone(t *testing.T) {
	t.Parallel()
	for _, inRoom := range []bool{false, true} {
		name := "own chat"
		if inRoom {
			name = "room"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, c := newIdleHarness(t, "idle", largeCall)
			h.env = append(h.env, "FAKE_HOLD=1")
			ctx := context.Background()
			ana := h.newNamedBot(t, "Ana")
			chat := ana
			if inRoom {
				room, err := h.svc.CreateRoom(ctx, "Plan", "", []string{ana.ID})
				if err != nil {
					t.Fatal(err)
				}
				chat = room
			}
			w := c.turn(t, h, chat.ID, "hello")
			if w == nil {
				t.Fatal("no idle compaction planned")
			}
			events, unsubscribe := h.svc.Hub().Subscribe()
			defer unsubscribe()
			// The fake holds the compaction until it is stopped; a failed check must not leave it running.
			t.Cleanup(func() { _, _ = h.runner.Interrupt(ctx, chat.ID) })
			c.fire(w, idleStart.Add(54*time.Minute))
			waitFor(t, "the compaction's process to run", func() bool { return h.runner.HasSession(chat.ID) })
			h.wantState(t, events, chat.ID, "the session compacts", shownState{running: true})
			if h.runner.StopTurn(chat.ID) {
				t.Fatal("StopTurn stopped the idle compaction")
			}
			if stopped, err := h.runner.Interrupt(ctx, chat.ID); !stopped || err != nil {
				t.Fatalf("Interrupt = %v, %v; want true for a compaction", stopped, err)
			}
			c.settle(t, h)
			h.wantState(t, events, chat.ID, "the compaction is stopped", shownState{})
			if turns := h.compactionTurns(t, ana.ID); !slices.Equal(turns, []string{"failed"}) {
				t.Fatalf("compact turns = %q; want one, failed", turns)
			}
		})
	}
}
