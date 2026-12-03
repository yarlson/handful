package agent

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"handful/internal/core"
)

// AC1: a bot with no stored engine, as every bot made before engines
// existed, runs its turn on claude with the flags it had before.
func TestABotWithNoStoredEngineRunsClaudeWithTheSameFlags(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "reply")
	bot := h.newBot(t)
	var stored int
	if err := h.conn.QueryRowContext(t.Context(), `SELECT count(*) FROM bot_engines WHERE bot_id = ?`, bot.ID).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("stored engines of the bot = %d, %v; want none", stored, err)
	}
	h.start(t)
	if _, _, err := h.svc.SubmitUserMessage(context.Background(), bot.ID, "hi", "n1"); err != nil {
		t.Fatal(err)
	}
	h.waitEntry(t, bot.ID, func(e core.Entry) bool { return e.Kind == core.KindBot })
	call, _, _ := strings.Cut(h.argsLog(t)[0], "\n<<SYSTEM>>")
	flags := regexp.MustCompile(`(?:^| )(-p|--[a-z][a-zA-Z-]+)\b`).FindAllStringSubmatch(call, -1)
	var got []string
	for _, f := range flags {
		got = append(got, f[1])
	}
	want := []string{
		"-p", "--input-format", "--output-format", "--verbose", "--setting-sources", "--strict-mcp-config",
		"--mcp-config", "--settings", "--system-prompt-snapshot", "--autocompact", "--append-system-prompt-file",
		"--agents", "--tools", "--allowedTools", "--permission-prompt-tool", "--session-id",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("flags = %q; want %q", got, want)
	}
}

// Until Handful runs Codex and Antigravity, a turn of a bot on either fails at
// once with a line that names the engine, and starts no process.
func TestATurnOfABotOnAnEngineNotBuiltYetFailsAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "reply")
	ctx := context.Background()
	h.start(t)
	for _, c := range []struct{ engine, want string }{
		{core.EngineCodex, "Coder runs on Codex, which Handful can't run yet. Switch its engine to Claude Code in its Settings tab."},
		{core.EngineAntigravity, "Glider runs on Antigravity, which Handful can't run yet. Switch its engine to Claude Code in its Settings tab."},
	} {
		name := map[string]string{core.EngineCodex: "Coder", core.EngineAntigravity: "Glider"}[c.engine]
		bot, err := h.svc.CreateBotWithSettings(ctx, name, "", "", "", c.engine)
		if err != nil {
			t.Fatal(err)
		}
		failed := h.waitEntry(t, bot.ID, func(e core.Entry) bool { return e.Kind == core.KindEvent && bodyField(e, "type") == "turn-failed" })
		if got := bodyField(failed, "text"); got != c.want {
			t.Errorf("%s: failure = %q; want %q", c.engine, got, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(h.dir, "args.log")); !os.IsNotExist(err) {
		t.Fatalf("claude ran for a bot on another engine: %v", err)
	}
}

// HoldIdle refuses a bot with a running turn, holds an idle bot's turns until
// every hold on it ends, and leaves other bots' turns free.
func TestHoldIdleRefusesABusyBotAndHoldsAnIdleBotsTurns(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "reply")
	busy, idle, other := h.newNamedBot(t, "Busy"), h.newNamedBot(t, "Idle"), h.newNamedBot(t, "Other")
	r := h.runner
	r.mu.Lock()
	r.running[busy.ID] = runningTurn{}
	r.mu.Unlock()
	if release, ok := r.HoldIdle(busy.ID); ok || release != nil {
		t.Fatal("HoldIdle held a bot with a running turn")
	}
	mayStart := func(bot core.Bot) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.mayStartLocked(context.Background(), core.Turn{BotID: bot.ID})
	}
	release, ok := r.HoldIdle(idle.ID)
	if !ok {
		t.Fatal("HoldIdle refused an idle bot")
	}
	deleted, err := r.BeginDelete(context.Background(), idle.ID)
	if err != nil {
		t.Fatal(err)
	}
	if mayStart(idle) || !mayStart(other) {
		t.Fatalf("while held: Idle may start %v, Other %v; want false, true", mayStart(idle), mayStart(other))
	}
	release()
	if mayStart(idle) {
		t.Fatal("Idle may start while a deletion still holds it")
	}
	deleted()
	if !mayStart(idle) {
		t.Fatal("Idle may not start after every hold ended")
	}
}
