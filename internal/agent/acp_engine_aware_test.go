package agent

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"handful/internal/core"
)

// compactAgy asks for a compaction of chatID and waits until its turn ends.
func (h *harness) compactAgy(t *testing.T, chatID string) (string, string) {
	t.Helper()
	if _, err := h.svc.QueueCompaction(context.Background(), chatID); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := h.conn.QueryRowContext(t.Context(), `SELECT id FROM turns WHERE source = 'compact' ORDER BY rowid DESC LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return h.turnEnd(t, id)
}

// AC22: /compact of a bot on Antigravity goes to its stored session as the whole message. The
// chat says that the context was compacted only when the engine lists the command.
func TestCompactRunsOnAnAntigravitySession(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ scenario, want string }{
		{"compact", "Context compacted. Earlier messages stay visible here."},
		{"commands", "Antigravity does not list /compact as a command, so it read it as a message and the context was not compacted. It answered: Hello, world."},
	} {
		t.Run(c.scenario, func(t *testing.T) {
			t.Parallel()
			h := newAgyHarness(t, c.scenario)
			bot := h.newAgyBot(t, "Glider", "gemini-4-carbon", "")
			h.start(t)
			if status, errText := h.agyTurn(t, bot.ID, "hi"); status != "done" {
				t.Fatalf("turn = %s %q; want done", status, errText)
			}
			if status, errText := h.compactAgy(t, bot.ID); status != "done" {
				t.Fatalf("compact turn = %s %q; want done", status, errText)
			}
			if got := h.events(t, bot.ID, "context-compacted"); !slices.Equal(got, []string{c.want}) {
				t.Errorf("notes = %q; want %q", got, c.want)
			}
			prompt := h.sent(t, "session/prompt")[1]
			if got := jsonOf(t, prompt); got != `{"prompt":[{"text":"/compact","type":"text"}],"sessionId":"s-new"}` {
				t.Errorf("compact prompt = %s; want /compact alone, on the stored session", got)
			}
			if got := len(h.sent(t, "session/new")); got != 1 {
				t.Errorf("new sessions = %d; want only the first turn's", got)
			}
			if got := h.sent(t, "session/set_config_option"); len(got) != 2 || got[1]["value"] != "gemini-4-carbon" {
				t.Errorf("config options set = %v; want the bot's model in both turns", got)
			}
		})
	}
}

// A room's /compact names the bot whose session it compacted.
func TestCompactInARoomNamesTheAntigravityBot(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "compact")
	ctx := context.Background()
	bot := h.newAgyBot(t, "Glider", "", "")
	room, err := h.svc.CreateRoom(ctx, "Plan", "", []string{bot.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.SetRoomSession(ctx, room.ID, bot.ID, "s-room"); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	if status, errText := h.compactAgy(t, room.ID); status != "done" {
		t.Fatalf("compact turn = %s %q; want done", status, errText)
	}
	if got, want := h.events(t, room.ID, "context-compacted"), []string{"Glider: context compacted. Earlier messages stay visible here."}; !slices.Equal(got, want) {
		t.Errorf("notes = %q; want %q", got, want)
	}
	if got := h.sent(t, "session/resume"); len(got) != 1 || got[0]["sessionId"] != "s-room" {
		t.Errorf("resumes = %v; want one of s-room", got)
	}
}

// A compaction that can't run fails with the engine's reason. It starts no new session, which
// would have nothing to compact, and keeps the stored one for the next turn.
func TestACompactionThatAntigravityCantRunSaysWhy(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, scenario, session, model, want string }{
		{"the session is gone", "compact", "s-gone", "", "Antigravity failed: Session s-gone not found"},
		{"the model is refused", "compact", "s-1", "gemini-refused", "Antigravity couldn't run model `gemini-refused` (set on this bot): gemini-refused is not available on your plan"},
		{"the quota is used up", "quota", "s-1", "", "Antigravity failed: You've hit your session limit: quota exceeded for gemini-4-neon"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newAgyHarness(t, c.scenario)
			bot := h.newAgyBot(t, "Glider", c.model, "")
			if err := h.svc.SetSession(context.Background(), bot.ID, c.session); err != nil {
				t.Fatal(err)
			}
			h.start(t)
			if status, errText := h.compactAgy(t, bot.ID); status != "failed" || errText != c.want {
				t.Fatalf("compact turn = %s %q; want failed %q", status, errText, c.want)
			}
			if got := h.sent(t, "session/new"); got != nil {
				t.Errorf("new sessions = %v; want none", got)
			}
			if got := h.events(t, bot.ID, "context-compacted"); got != nil {
				t.Errorf("compaction notes = %q; want none", got)
			}
			stored, err := h.svc.GetBot(context.Background(), bot.ID)
			if err != nil || stored.ClaudeSessionID != c.session {
				t.Errorf("stored session = %q, %v; want %q", stored.ClaudeSessionID, err, c.session)
			}
		})
	}
}

// AC22: the chat menu offers /compact for the bots on Antigravity once a session lists it, and
// the UI hears of the change.
func TestTheMenuOffersCompactOnceAntigravityListsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		scenario string
		want     bool
	}{{"compact", true}, {"commands", false}, {"reply", false}} {
		t.Run(c.scenario, func(t *testing.T) {
			t.Parallel()
			h := newAgyHarness(t, c.scenario)
			bot := h.newAgyBot(t, "Glider", "", "")
			if h.runner.OffersCompact(core.EngineAntigravity) {
				t.Error("the menu offers /compact before a session listed it")
			}
			h.start(t)
			if status, errText := h.agyTurn(t, bot.ID, "hi"); status != "done" {
				t.Fatalf("turn = %s %q; want done", status, errText)
			}
			if got := h.runner.OffersCompact(core.EngineAntigravity); got != c.want {
				t.Errorf("the menu offers /compact = %v; want %v", got, c.want)
			}
			for _, engine := range []string{"", core.EngineClaude, core.EngineCodex} {
				if !h.runner.OffersCompact(engine) {
					t.Errorf("the menu of a bot on %q offers no /compact", engine)
				}
			}
		})
	}
}

func TestAChangedCommandListRefreshesTheBots(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "compact")
	events, unsubscribe := h.svc.Hub().Subscribe()
	defer unsubscribe()
	refreshed := func() int {
		n := 0
		for {
			select {
			case e := <-events:
				if e.Type == "bots" {
					n++
				}
			default:
				return n
			}
		}
	}
	for i, c := range []struct {
		listed bool
		want   int
	}{{false, 0}, {true, 1}, {true, 0}, {false, 1}} {
		h.runner.noteCompacts(core.EngineAntigravity, c.listed)
		if got := refreshed(); got != c.want {
			t.Errorf("list %d (compact = %v): %d refreshes; want %d", i, c.listed, got, c.want)
		}
	}
}

// The user's "/deploy staging" reaches each engine in the engine's own form.
func TestASkillCommandTakesTheEnginesPrefix(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ prefix, want string }{
		{"/", "/deploy staging"},
		{"$", "$deploy staging"},
	} {
		if got := (acpEngine{skillPrefix: c.prefix}).skillCommand("/deploy staging"); got != c.want {
			t.Errorf("prefix %q: command = %q; want %q", c.prefix, got, c.want)
		}
	}
}

// AC26: a quota error of the engine fails its turn with the engine's text and pauses nothing, even
// when the text reads like that of a Claude usage limit.
func TestAnAntigravityQuotaErrorFailsOnlyItsTurn(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "quota")
	glider, ana := h.newAgyBot(t, "Glider", "", ""), h.newBot(t)
	h.start(t)
	const want = "Antigravity failed: You've hit your session limit: quota exceeded for gemini-4-neon"
	if status, errText := h.agyTurn(t, glider.ID, "hi"); status != "failed" || errText != want {
		t.Fatalf("turn = %s %q; want failed %q", status, errText, want)
	}
	if got := h.events(t, glider.ID, "turn-failed"); !slices.Equal(got, []string{want}) {
		t.Errorf("failure lines = %q; want %q", got, want)
	}
	if until := h.runner.PausedUntil(); !until.IsZero() {
		t.Errorf("PausedUntil = %v; want no pause", until)
	}
	if status, errText := h.agyTurn(t, ana.ID, "hi"); status != "done" {
		t.Errorf("turn of the bot on Claude Code = %s %q; want done", status, errText)
	}
}

// A model that the engine refuses is no usage limit, whatever the refusal says.
func TestARefusedModelIsNoUsageLimit(t *testing.T) {
	t.Parallel()
	limit := outcome{resultError: true, resultText: usageLimitPrefix + " · resets 3pm"}
	refused := limit
	refused.modelNotFound = true
	if !limit.hitUsageLimit() || refused.hitUsageLimit() {
		t.Errorf("hitUsageLimit = %v for a limit, %v for a refused model; want true, false", limit.hitUsageLimit(), refused.hitUsageLimit())
	}
}

// AC26: while a Claude usage limit holds the Claude Code bots, a bot on Antigravity runs.
func TestAClaudeUsageLimitHoldsNoAntigravityBot(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "reply")
	glider, ana := h.newAgyBot(t, "Glider", "", ""), h.newBot(t)
	h.runner.mu.Lock()
	h.runner.pausedUntil = time.Now().Add(time.Hour)
	h.runner.mu.Unlock()
	held, _, err := h.svc.SubmitUserMessage(context.Background(), ana.ID, "hi", "n1")
	if err != nil {
		t.Fatal(err)
	}
	h.start(t)
	if status, errText := h.agyTurn(t, glider.ID, "hi"); status != "done" {
		t.Fatalf("turn on Antigravity = %s %q; want done", status, errText)
	}
	h.waitTurnStatus(t, held, ana.ID, "queued")
}

// AC27: a turn's cost is what the session's reported cost grew by in it; an engine that reports
// none has only tokens.
func TestAnAntigravityTurnRecordsTheCostTheEngineReports(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "cost")
	bot := h.newAgyBot(t, "Glider", "", "")
	h.start(t)
	for i, text := range []string{"hi", "again"} {
		if status, errText := h.agyTurn(t, bot.ID, text); status != "done" {
			t.Fatalf("turn = %s %q; want done", status, errText)
		}
		bots, err := h.svc.SpendSince(context.Background(), time.Hour)
		if err != nil || len(bots) != 1 {
			t.Fatalf("spend = %+v, %v; want one bot", bots, err)
		}
		if want := 0.5 * float64(i+1); math.Abs(bots[0].CostUSD-want) > 1e-9 {
			t.Errorf("cost after turn %d = %v; want %v", i+1, bots[0].CostUSD, want)
		}
		if want := int64(1620 * (i + 1)); bots[0].Tokens != want {
			t.Errorf("tokens after turn %d = %d; want %d", i+1, bots[0].Tokens, want)
		}
	}
}

func TestSessionCostTakesOnlyDollars(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		known        bool
		updates      []string
		before, cost float64
	}{
		{"a new session", true, []string{`{"cost":{"amount":0.25,"currency":"USD"}}`}, 0, 0.25},
		{"a resumed session", false, []string{`{"cost":{"amount":2,"currency":"USD"}}`, `{"cost":{"amount":2.5,"currency":"USD"}}`}, 2, 2.5},
		{"another currency", true, []string{`{"cost":{"amount":3,"currency":"EUR"}}`}, 0, 0},
		{"no cost", true, []string{`{"used":10,"size":100}`, `{"cost":null}`, `{"cost":5}`}, 0, 0},
	} {
		a := &acpTurn{costKnown: c.known}
		for _, u := range c.updates {
			a.sessionCost([]byte(u))
		}
		if a.costBefore != c.before || a.cost != c.cost {
			t.Errorf("%s: before %v, now %v; want %v, %v", c.name, a.costBefore, a.cost, c.before, c.cost)
		}
	}
}

// AC25: a turn on Antigravity plans no idle compaction, whatever its size.
func TestAnAntigravityTurnPlansNoIdleCompaction(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "compact")
	h.runner.idleMinContext = 1
	bot := h.newAgyBot(t, "Glider", "", "")
	h.start(t)
	if status, errText := h.agyTurn(t, bot.ID, "hi"); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	if p := h.plan(sessionKey{botID: bot.ID}); p != nil {
		t.Errorf("idle compaction planned: %+v", p)
	}
}

// Handful ends an ACP engine's process with the turn, and each engine names MCP tools its own way,
// so the prompt promises no wake-up and names no Claude Code tool.
func TestThePromptOfAnACPBotNamesNoClaudeCodeTool(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	const (
		wait  = "- Run a long command (a build, a test suite) so that you wait for its result in the same turn. Everything you started ends with the turn: a command, a helper or a timer that still runs then is stopped, and nothing wakes you. For work that must run later, create a routine with update_routine.\n"
		tools = "\nTools named mcp__yargpt__… or mcp__handful__… in older notes and in skills are the tools of your MCP server \"handful\".\n"
	)
	for engine := range acpEngines {
		got := systemPrompt(promptContext{Bot: core.Bot{ID: "a", Name: "Ana", Engine: engine}, Now: now})
		for _, want := range []string{wait, tools} {
			if !strings.Contains(got, want) {
				t.Errorf("the prompt of a bot on %s lacks %q", engine, want)
			}
		}
		for _, claude := range []string{"run_in_background", "with Monitor", "you are woken", "are now mcp__handful__"} {
			if strings.Contains(got, claude) {
				t.Errorf("the prompt of a bot on %s holds %q", engine, claude)
			}
		}
	}
	access := "explain what you need.\n- A command has no network and can't write files until the user allows it. Ask with sandbox_permissions \"with_additional_permissions\", and name in additional_permissions all that the command needs: network.enabled, and in file_system.write each folder it writes to. To write to a Git repository, name its .git folder too. A command with \"require_escalated\" can write files but still has no network.\n" + wait
	for _, engine := range []string{core.EngineClaude, core.EngineAntigravity, core.EngineCodex} {
		got := systemPrompt(promptContext{Bot: core.Bot{ID: "a", Name: "Ana", Engine: engine}, Now: now})
		if holds, want := strings.Contains(got, access), engine == core.EngineCodex; holds != want || strings.Contains(got, "sandbox_permissions") != want {
			t.Errorf("the prompt of a bot on %s says how a Codex command asks for access: %v; want %v", engine, holds, want)
		}
	}
	got := systemPrompt(promptContext{Bot: core.Bot{ID: "a", Name: "Ana", Engine: core.EngineClaude}, Now: now})
	for _, want := range []string{"\nTools named mcp__yargpt__… in older notes are now mcp__handful__….\n", "\n- Run a long command (a build, a test suite, a dev server) with Bash run_in_background, and watch"} {
		if !strings.Contains(got, want) {
			t.Errorf("the prompt of a bot on Claude Code lacks %q", want)
		}
	}
}
