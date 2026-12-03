package agent

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"handful/internal/core"
)

// eventRunHarness is a started harness in event-run mode with bot Tester and its routine Digest,
// whose event runs stop after 7 agent turns or $2.25.
func eventRunHarness(t *testing.T) (*harness, core.Bot, core.Routine) {
	t.Helper()
	h := newHarness(t, "event-run")
	bot := h.newBot(t)
	ctx := context.Background()
	r, err := h.svc.CreateRoutine(ctx, bot.ID, "Digest", "Sum up the new issues.", "0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	limits := core.RoutineLimits{MaxTurns: 7, MaxBudgetUSD: 2.25}
	if r, err = h.svc.UpdateRoutine(ctx, r.ID, core.RoutinePatch{Limits: &limits}, ""); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	return h, bot, r
}

// chat sends the user's message to bot and waits until its turn is done.
func (h *harness) chat(t *testing.T, bot core.Bot, text, nonce string) {
	t.Helper()
	id, _, err := h.svc.SubmitUserMessage(context.Background(), bot.ID, text, nonce)
	if err != nil {
		t.Fatal(err)
	}
	h.waitTurnStatus(t, id, bot.ID, "done")
}

// eventSessionGone waits until the runner holds no session of event run id.
func (h *harness) waitEventSessionGone(t *testing.T, id string) {
	t.Helper()
	waitFor(t, "the event run's session ends", func() bool {
		h.runner.mu.Lock()
		defer h.runner.mu.Unlock()
		for key := range h.runner.sessions {
			if key.run == id {
				return false
			}
		}
		return true
	})
}

func TestAnEventRunRunsInANewSessionWithItsLimitsAndToolsAndEndsIt(t *testing.T) {
	t.Parallel()
	h, bot, r := eventRunHarness(t)
	ctx := context.Background()
	h.chat(t, bot, "hello", "n1")
	main, err := h.svc.GetBot(ctx, bot.ID)
	if err != nil || main.ClaudeSessionID == "" {
		t.Fatalf("bot = %+v, %v; want its main session", main, err)
	}

	id, err := h.svc.RunRoutineForUser(ctx, r.ID, "Issue #12 was opened.")
	if err != nil {
		t.Fatal(err)
	}
	h.waitTurnStatus(t, id, bot.ID, "done")
	h.waitEventSessionGone(t, id)

	calls := h.argsLog(t)
	if len(calls) != 2 {
		t.Fatalf("claude calls = %d; want the main chat's and the event run's", len(calls))
	}
	var session string
	if err := h.conn.QueryRowContext(ctx, `SELECT session_id FROM routine_runs WHERE turn_id = ?`, id).Scan(&session); err != nil {
		t.Fatal(err)
	}
	call := calls[1]
	if session == "" || session == main.ClaudeSessionID || !strings.Contains(call, "--session-id "+session) || strings.Contains(call, "--resume") {
		t.Fatalf("event run call = %q; want a new session %q, not the main one %q", call, session, main.ClaudeSessionID)
	}
	for _, want := range []string{"--max-turns 7", "--max-budget-usd 2.25", "<routine-fire-payload>\nIssue #12 was opened.\n</routine-fire-payload>"} {
		if !strings.Contains(call, want) {
			t.Errorf("event run call lacks %q:\n%s", want, call)
		}
	}
	if strings.Contains(calls[0], "--max-turns") || strings.Contains(calls[0], "--max-budget-usd") || strings.Contains(calls[0], `"ask"`) {
		t.Errorf("main chat call has an event run's limits:\n%s", calls[0])
	}
	if !strings.Contains(calls[0], githubTriggerLine) || strings.Contains(call, githubTriggerLine) {
		t.Errorf("the GitHub trigger line is in the main chat's prompt %v and in the event run's %v; want only the main chat's, since an event run has no update_routine",
			strings.Contains(calls[0], githubTriggerLine), strings.Contains(call, githubTriggerLine))
	}
	allowed := regexp.MustCompile(`--allowedTools (\S+)`).FindStringSubmatch(call)
	wantAllowed := "Task,TaskStop,Read,Glob,Grep,Skill,mcp__handful__send_to_user,mcp__handful__recall_memory,mcp__handful__find_artifacts,mcp__handful__read_artifact,mcp__handful__update_artifact"
	if allowed == nil || allowed[1] != wantAllowed {
		t.Errorf("event run's allowed tools = %v; want %s", allowed, wantAllowed)
	}
	if !strings.Contains(call, `"ask":["Bash","Monitor","Write","Edit","WebSearch"]`) {
		t.Errorf("event run's settings do not ask for Bash, Monitor, Write, Edit and WebSearch every time:\n%s", call)
	}
	end := `{"type":"control_request","request_id":"end-` + id + `","request":{"subtype":"end_session"}}`
	if log := h.stdinLog(t); !strings.Contains(log, end) {
		t.Fatalf("stdin = %q; want the end_session request %s while its background task runs", log, end)
	}

	if _, err := h.svc.UpdateRoutine(ctx, r.ID, core.RoutinePatch{Limits: &core.RoutineLimits{}}, ""); err != nil {
		t.Fatal(err)
	}
	off, err := h.svc.RunRoutineForUser(ctx, r.ID, "Issue #13 was opened.")
	if err != nil {
		t.Fatal(err)
	}
	h.waitTurnStatus(t, off, bot.ID, "done")
	h.waitEventSessionGone(t, off)
	if calls := h.argsLog(t); len(calls) != 3 || strings.Contains(calls[2], "--max-turns") || strings.Contains(calls[2], "--max-budget-usd") {
		t.Fatalf("claude calls = %q; want a third, for the event run with both limits off, without --max-turns or --max-budget-usd", calls)
	}
}

func TestAnEventRunStoppedAtItsTurnLimitIsDoneAndTheMainSessionHearsOnce(t *testing.T) {
	t.Parallel()
	h, bot, r := eventRunHarness(t)
	ctx := context.Background()
	h.chat(t, bot, "hello", "n1")
	for _, text := range []string{"LIMIT-TURNS issue #12", "LIMIT-BUDGET issue #13"} {
		id, err := h.svc.RunRoutineForUser(ctx, r.ID, text)
		if err != nil {
			t.Fatal(err)
		}
		h.waitTurnStatus(t, id, bot.ID, "done")
	}
	h.chat(t, bot, "what happened?", "n2")
	h.chat(t, bot, "and now?", "n3")

	// The main session's process got both messages on stdin.
	var notes []string
	for line := range strings.SplitSeq(strings.TrimSpace(h.stdinLog(t)), "\n") {
		var msg struct {
			Type    string `json:"type"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &msg) != nil || msg.Type != "user" {
			continue
		}
		if before, _, ok := strings.Cut(msg.Message.Content, "</event_runs>"); ok {
			_, block, _ := strings.Cut(before, "<event_runs>\n")
			notes = append(notes, block)
		}
		if strings.Contains(msg.Message.Content, "issue #1") {
			t.Errorf("main session message has the event text: %q", msg.Message.Content)
		}
	}
	want := `Event runs of your routines that ended since your last turn here. Each ran in a session of its own, so this session did not see its work.
- Routine "Digest" (id ` + r.ID + `), started by the user, with Run now: stopped at the limit (7 agent turns)
- Routine "Digest" (id ` + r.ID + `), started by the user, with Run now: stopped at the spending limit
`
	if !slices.Equal(notes, []string{want}) {
		t.Fatalf("event run notes in the main session = %q; want once:\n%s", notes, want)
	}
}

func TestAnEventRunsToolsAreOnlyTheReadingAndReportingOnes(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "reply")
	ctx := context.Background()
	team, ana, _, _ := h.newTeam(t)
	srv := httptest.NewServer(h.runner.MCPHandler())
	t.Cleanup(srv.Close)
	event := &core.EventRun{RoutineID: "r1", RoutineName: "Digest", StartedBy: "the user, with Run now", Limits: core.RoutineLimits{MaxTurns: 100}}
	token, err := h.runner.tokens.issue(runContext{BotID: ana.ID, BotName: "Ana", TurnID: "t1", Event: event})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcpSession(t, srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	listed, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if want := []string{"approve", "find_artifacts", "read_artifact", "recall_memory", "send_to_user", "update_artifact"}; !slices.Equal(names, want) {
		t.Fatalf("tools of a member of team %s in an event run = %v; want %v", team.ID, names, want)
	}

	// The approval card names the routine and what started the run.
	events, stop := h.svc.Hub().Subscribe()
	defer stop()
	answered := make(chan string, 1)
	go func() {
		text, _ := callText(t, cs, "approve", map[string]any{"tool_name": "Bash", "input": map[string]any{"command": "ls"}})
		answered <- text
	}()
	for {
		e := <-events
		if e.Type != "entry" || e.Entry.Kind != core.KindApproval {
			continue
		}
		if run := bodyField(*e.Entry, "run"); run != `Routine "Digest", started by the user, with Run now` {
			t.Fatalf("card's run line = %v; want the routine and the trigger", run)
		}
		if err := h.svc.ResolveApproval(ctx, e.Entry.ID, core.DecisionDeny); err != nil {
			t.Fatal(err)
		}
		break
	}
	if text := <-answered; !strings.Contains(text, `"behavior":"deny"`) {
		t.Fatalf("approve = %q; want deny", text)
	}
}

// stdinRecorder is a session's stdin that keeps what was written and whether it was closed.
type stdinRecorder struct {
	strings.Builder
	closed bool
}

func (w *stdinRecorder) Close() error {
	w.closed = true
	return nil
}

func TestASessionClosesOnlyWhenNoCommandIsPendingAndAnEventRunsAlsoEnds(t *testing.T) {
	t.Parallel()
	for _, run := range []string{"", "turn-1"} {
		in := &stdinRecorder{}
		s := &session{key: sessionKey{botID: "bot", run: run}, stdin: in, open: true, pending: map[string]*command{"turn-1": {}}}
		r := &Runner{}
		r.closeIfIdle(s)
		if !s.open || in.closed {
			t.Fatalf("run %q: with a command pending, open=%v closed=%v; want the session open", run, s.open, in.closed)
		}
		delete(s.pending, "turn-1")
		r.closeIfIdle(s)
		if s.open || !in.closed {
			t.Fatalf("run %q: with no command pending, open=%v closed=%v; want stdin closed", run, s.open, in.closed)
		}
		if ended := strings.Contains(in.String(), `"subtype":"end_session"`); ended != (run != "") {
			t.Fatalf("run %q: stdin = %q; want end_session only for an event run", run, in.String())
		}
	}
}

func TestATurnThatALimitStoppedHasNotFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		out  outcome
		want bool
	}{
		{outcome{}, false},
		{outcome{resultError: true}, true},
		{outcome{resultError: true, stop: core.StopTurns}, false},
		{outcome{resultError: true, stop: core.StopBudget}, false},
	} {
		if got := tc.out.failed(); got != tc.want {
			t.Errorf("failed() of %+v = %v; want %v", tc.out, got, tc.want)
		}
	}
}
