package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"handful/internal/core"
)

// newAgyHarness makes a harness whose Antigravity program is the fake ACP engine (acp_fake_test.go)
// in scenario.
func newAgyHarness(t *testing.T, scenario string) *harness {
	t.Helper()
	h := newHarnessWith(t, "reply", "opus", "max")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.runner.cfg.AgyPath, h.runner.cfg.Version = exe, "9.9.9"
	h.env = append(h.env, "FAKE_ACP="+scenario, "FAKE_ACP_LOG="+filepath.Join(h.dir, "acp.log"))
	h.runner.log = slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	// No scenario makes these steps fail: one that logs without an error shows here.
	t.Cleanup(func() {
		for _, msg := range []string{"send session/cancel", "answer the engine", "decide on a tool call", "remove the engine folder"} {
			if logs := h.logs.String(); strings.Contains(logs, `msg="`+msg+`"`) {
				t.Errorf("the runner logged %q:\n%s", msg, logs)
			}
		}
	})
	return h
}

// newAgyBot creates a bot on Antigravity with its own model and effort ("" for none) and drops
// its first-run turn.
func (h *harness) newAgyBot(t *testing.T, name, model, effort string) core.Bot {
	t.Helper()
	return h.newEngineBot(t, core.EngineAntigravity, name, model, effort)
}

// newEngineBot creates a bot on engine with its own model and effort ("" for none) and drops its
// first-run turn.
func (h *harness) newEngineBot(t *testing.T, engine, name, model, effort string) core.Bot {
	t.Helper()
	ctx := context.Background()
	bot, err := h.svc.CreateBotWithSettings(ctx, name, "", model, effort, engine)
	if err != nil {
		t.Fatal(err)
	}
	turns, err := h.svc.QueuedTurns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range turns {
		if err := h.svc.FinishTurn(ctx, tr.ID, "done", ""); err != nil {
			t.Fatal(err)
		}
	}
	return bot
}

// turnEnd waits until turn id ends and returns its status and error.
func (h *harness) turnEnd(t *testing.T, id string) (string, string) {
	t.Helper()
	var status, errText string
	waitFor(t, "the turn to end", func() bool {
		if err := h.conn.QueryRowContext(t.Context(), `SELECT status, error FROM turns WHERE id = ?`, id).Scan(&status, &errText); err != nil {
			t.Fatal(err)
		}
		return status != "queued" && status != "running"
	})
	return status, errText
}

// agyTurn sends text to the bot's chat and waits until the turn it starts ends.
func (h *harness) agyTurn(t *testing.T, botID, text string) (string, string) {
	t.Helper()
	id, _, err := h.svc.SubmitUserMessage(context.Background(), botID, text, "n-"+text)
	if err != nil {
		t.Fatal(err)
	}
	return h.turnEnd(t, id)
}

// acpLog is what the fake engine logged, a line each.
func (h *harness) acpLog(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dir, "acp.log"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// sent returns the params of each message that Handful sent with method, in order.
func (h *harness) sent(t *testing.T, method string) []map[string]any {
	t.Helper()
	var params []map[string]any
	for _, line := range h.acpLog(t) {
		raw, ok := strings.CutPrefix(line, "<- ")
		if !ok {
			continue
		}
		var m struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("Handful sent %q, which is not JSON: %v", raw, err)
		}
		if m.Method == method {
			params = append(params, m.Params)
		}
	}
	return params
}

// answers returns Handful's answers to the fake engine's requests, in order: "<method> <JSON>".
func (h *harness) answers(t *testing.T) []string {
	t.Helper()
	var answers []string
	for _, line := range h.acpLog(t) {
		if a, ok := strings.CutPrefix(line, "answer "); ok {
			answers = append(answers, a)
		}
	}
	return answers
}

func (h *harness) lastBotText(t *testing.T, botID string) string {
	t.Helper()
	entries, err := h.svc.Entries(context.Background(), botID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range slices.Backward(entries) {
		if e.Kind == core.KindBot {
			text, _ := bodyField(e, "text").(string)
			return text
		}
	}
	return ""
}

// events returns the text of each event entry of kind in the transcript.
func (h *harness) events(t *testing.T, transcript, kind string) []string {
	t.Helper()
	entries, err := h.svc.Entries(context.Background(), transcript, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, e := range entries {
		if e.Kind == core.KindEvent && bodyField(e, "type") == kind {
			text, _ := bodyField(e, "text").(string)
			texts = append(texts, text)
		}
	}
	return texts
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// M1, M5, M16, AC20, AC24, AC27, AC30: a turn of a bot on Antigravity runs over ACP. Handful
// names itself, brings its MCP server with the turn's token and its instructions in the session
// setup, sends the message, posts the answer and stores the session and the tokens; the next turn
// resumes the session with the instructions again.
func TestABotOnAntigravityRunsItsTurnOverACP(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "reply")
	bot := h.newAgyBot(t, "Glider", "", "")
	if err := os.WriteFile(h.svc.InstructionsFile(bot.ID), []byte("Be brief."), 0o600); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 64<<10)
	if err := os.WriteFile(filepath.Join(h.dir, "AGENTS.md"), []byte(long), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dir, "CLAUDE.md"), []byte(long+"y"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	if status, errText := h.agyTurn(t, bot.ID, "hi"); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	if got := h.lastBotText(t, bot.ID); got != "Hello, world." {
		t.Errorf("answer = %q; want %q", got, "Hello, world.")
	}
	home := filepath.Join(h.dir, "bots", bot.ID, "antigravity")
	if got := h.acpLog(t)[0]; got != "args acp --add-dir "+filepath.Join(h.dir, "bots", bot.ID, "engine", turnIDs(t, h, bot.ID)[0])+" --gemini-dir "+home {
		t.Errorf("program arguments: %s", got)
	}
	if info, err := os.Stat(home); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("Antigravity's folder %s: %v, %v; want a folder only the user can open", home, info, err)
	}
	workspace, err := filepath.EvalSymlinks(h.svc.Workspace(bot.ID))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := h.acpLog(t)[1], "cwd "+workspace; got != want {
		t.Errorf("working folder: %s; want %s", got, want)
	}
	init := h.sent(t, "initialize")[0]
	if got := jsonOf(t, init["clientInfo"]); got != `{"name":"handful","title":"Handful","version":"9.9.9"}` {
		t.Errorf("clientInfo = %s", got)
	}
	if got := jsonOf(t, init["clientCapabilities"]); got != `{"fs":{"readTextFile":true,"writeTextFile":false},"terminal":false}` {
		t.Errorf("clientCapabilities = %s", got)
	}
	setup := h.sent(t, "session/new")[0]
	assertHandfulServer(t, h, setup)
	appended := appendedText(t, setup)
	for _, want := range []string{
		"Antigravity loads AGENTS.md and GEMINI.md from your working directory",
		"Contents of " + h.svc.InstructionsFile(bot.ID) + ":\n\nBe brief.",
		"Contents of " + filepath.Join(h.dir, "AGENTS.md") + ":\n\n" + long,
		"Contents of " + filepath.Join(h.dir, "CLAUDE.md") + ":\n\n" + long + "\n[Handful cut this file at 64 KiB.]",
	} {
		if !strings.Contains(appended, want) {
			t.Errorf("the appended system prompt lacks %q:\n%s", want, appended)
		}
	}
	if got := strings.Count(appended, "[Handful cut this file at 64 KiB.]"); got != 1 {
		t.Errorf("%d files were cut; want only CLAUDE.md, which is over 64 KiB", got)
	}
	if blocks := h.sent(t, "session/prompt")[0]["prompt"].([]any); len(blocks) != 1 {
		t.Errorf("prompt = %s; want one text block", jsonOf(t, blocks))
	}
	if got := h.events(t, bot.ID, "connector-sign-in"); got != nil {
		t.Errorf("sign-in notes = %q; want none for a bot with no connectors", got)
	}
	if got := h.sent(t, "session/prompt")[0]["sessionId"]; got != "s-new" {
		t.Errorf("prompt session = %v; want s-new", got)
	}
	if h.sent(t, "authenticate") != nil || h.sent(t, "session/set_config_option") != nil {
		t.Errorf("Handful called authenticate or set a config option for a bot with no model or effort")
	}
	stored, err := h.svc.GetBot(context.Background(), bot.ID)
	if err != nil || stored.ClaudeSessionID != "s-new" {
		t.Fatalf("stored session = %q, %v; want s-new", stored.ClaudeSessionID, err)
	}
	_, models := storedSpend(t, h, bot.ID)
	want := map[string]core.ModelSpend{"gemini-4-neon": {InputTokens: 1200, OutputTokens: 80, CacheReadTokens: 300, CacheWriteTokens: 40}}
	if !reflect.DeepEqual(models, want) {
		t.Errorf("stored spend = %+v; want %+v", models, want)
	}

	if status, errText := h.agyTurn(t, bot.ID, "again"); status != "done" {
		t.Fatalf("second turn = %s %q; want done", status, errText)
	}
	resumes := h.sent(t, "session/resume")
	if len(resumes) != 1 || resumes[0]["sessionId"] != "s-new" || len(h.sent(t, "session/new")) != 1 {
		t.Fatalf("second turn: resumes %v, new sessions %d; want one resume of s-new", resumes, len(h.sent(t, "session/new")))
	}
	if again := appendedText(t, resumes[0]); again != appended {
		t.Errorf("the resume appended another text:\n%s\nwant:\n%s", again, appended)
	}
	prompt := h.sent(t, "session/prompt")[1]["prompt"].([]any)
	if text := prompt[0].(map[string]any)["text"].(string); strings.Contains(text, "<context-update>") || !strings.HasSuffix(text, "again") {
		t.Errorf("second prompt = %q; want the message with no context update", text)
	}
	for _, id := range turnIDs(t, h, bot.ID) {
		if _, err := os.Stat(filepath.Join(h.dir, "bots", bot.ID, "engine", id)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the engine folder of turn %s stayed: %v", id, err)
		}
	}
}

// turnIDs are the ids of the bot's turns, oldest first.
func turnIDs(t *testing.T, h *harness, botID string) []string {
	t.Helper()
	rows, err := h.conn.QueryContext(t.Context(), `SELECT id FROM turns WHERE bot_id = ? AND source = 'user' ORDER BY rowid`, botID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// assertHandfulServer checks that a session setup brings Handful's MCP server with a turn token.
func assertHandfulServer(t *testing.T, h *harness, setup map[string]any) {
	t.Helper()
	servers, _ := setup["mcpServers"].([]any)
	if len(servers) == 0 {
		t.Fatalf("setup has no MCP servers: %v", setup)
	}
	s := servers[0].(map[string]any)
	headers := jsonOf(t, s["headers"])
	if s["type"] != "http" || s["name"] != "handful" || s["url"] != h.runner.cfg.MCPURL || !regexp.MustCompile(`^\[\{"name":"Authorization","value":"Bearer [0-9a-f]{64}"\}\]$`).MatchString(headers) {
		t.Errorf("Handful's server = %s", jsonOf(t, s))
	}
}

func appendedText(t *testing.T, setup map[string]any) string {
	t.Helper()
	var meta struct {
		Antigravity struct {
			SystemPrompt struct {
				Append string `json:"append"`
			} `json:"systemPrompt"`
		} `json:"antigravity"`
	}
	if err := json.Unmarshal([]byte(jsonOf(t, setup["_meta"])), &meta); err != nil {
		t.Fatal(err)
	}
	return meta.Antigravity.SystemPrompt.Append
}

// A connector of the bot goes in the session setup beside Handful's server, with its headers.
func TestAnAntigravitySessionGetsTheBotsConnectors(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "reply")
	bot := h.newAgyBot(t, "Glider", "", "")
	other := h.newAgyBot(t, "Other", "", "")
	file := `{"servers": {"docs": {"url": "https://docs.example/mcp", "headers": {"X-Key": "k1", "Accept": "json"}, "bots": ["` + bot.ID + `"]}, "mail": {"url": "https://mail.example/mcp", "headers": {"X-Key": "k2"}, "bots": ["` + other.ID + `"]}}}`
	if err := os.WriteFile(filepath.Join(h.dir, "connectors.json"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	if status, errText := h.agyTurn(t, bot.ID, "hi"); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	servers := h.sent(t, "session/new")[0]["mcpServers"].([]any)
	if len(servers) != 2 {
		t.Fatalf("servers = %s; want docs and handful", jsonOf(t, servers))
	}
	want := `{"headers":[{"name":"Accept","value":"json"},{"name":"X-Key","value":"k1"}],"name":"docs","type":"http","url":"https://docs.example/mcp"}`
	if got := jsonOf(t, servers[0]); got != want {
		t.Errorf("docs server = %s; want %s", got, want)
	}
}

// M7, AC24: a session that the engine can't resume gives way to a new one, and the chat says so.
func TestAnAntigravityTurnStartsAFreshSessionWhenTheStoredOneIsGone(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "reply")
	bot := h.newAgyBot(t, "Glider", "", "")
	if err := h.svc.SetSession(context.Background(), bot.ID, "s-gone"); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	if status, errText := h.agyTurn(t, bot.ID, "hi"); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	want := []string{"Started a fresh session: Antigravity could not resume the last one (Session s-gone not found)."}
	if got := h.events(t, bot.ID, "fresh-session"); !slices.Equal(got, want) {
		t.Errorf("fresh-session events = %q; want %q", got, want)
	}
	if setup := h.sent(t, "session/new"); len(setup) != 1 || setup[0]["sessionId"] != nil {
		t.Errorf("new sessions = %v; want one with no session id", setup)
	}
	stored, err := h.svc.GetBot(context.Background(), bot.ID)
	if err != nil || stored.ClaudeSessionID != "s-new" {
		t.Fatalf("stored session = %q, %v; want s-new", stored.ClaudeSessionID, err)
	}
}

// M6, M17, M18, AC15, AC16, AC18, AC28: the engine's tool calls become Handful's cards and
// activity rows; reads, Handful's own tools and files read through Handful need no card, and
// Handful's secrets stay closed.
func TestAnAntigravityTurnAsksForToolsAndReadsFilesThroughHandful(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "tools")
	bot := h.newAgyBot(t, "Glider", "", "")
	secret := filepath.Join(h.dir, "connectors.json")
	h.env = append(h.env, "FAKE_ACP_SECRET="+secret)
	if err := os.WriteFile(filepath.Join(h.svc.Workspace(bot.ID), "notes.txt"), []byte("one\ntwo\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	id, _, err := h.svc.SubmitUserMessage(context.Background(), bot.ID, "work", "n1")
	if err != nil {
		t.Fatal(err)
	}
	card := func(tool string) core.Entry {
		return h.waitEntry(t, bot.ID, func(e core.Entry) bool {
			return e.Kind == core.KindApproval && bodyField(e, "tool") == tool && bodyField(e, "status") == "pending"
		})
	}
	write := card("Write")
	if got := jsonOf(t, bodyField(write, "input")); got != `{"content":"hi\n","file_path":"out.txt"}` {
		t.Errorf("Write card input = %s", got)
	}
	if err := h.svc.ResolveApproval(context.Background(), write.ID, core.DecisionAlways); err != nil {
		t.Fatal(err)
	}
	bash := card("Bash")
	if got := jsonOf(t, bodyField(bash, "input")); got != `{"command":"rm -rf build","description":"Clean the build"}` {
		t.Errorf("Bash card input = %s", got)
	}
	if err := h.svc.ResolveApproval(context.Background(), bash.ID, core.DecisionDeny); err != nil {
		t.Fatal(err)
	}
	if status, errText := h.turnEnd(t, id); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	want := []string{
		`session/request_permission {"outcome":{"optionId":"allow","outcome":"selected"}}`,
		`session/request_permission {"outcome":{"optionId":"deny","outcome":"selected"}}`,
		`fs/read_text_file {"content":"two\n"}`,
		`fs/read_text_file {"code":-32603,"message":"Handful does not let bots read ` + secret + `: it holds Handful's secrets."}`,
		`fs/read_text_file {"code":-32603,"message":"open ` + filepath.Join(h.dir, "missing.txt") + `: no such file or directory"}`,
		`fs/read_text_file {"code":-32602,"message":"Handful could not read the request: json: cannot unmarshal number into Go struct field .path of type string"}`,
		`session/request_permission {"code":-32602,"message":"Handful could not read the permission request: json: cannot unmarshal string into Go struct field acpPermission.toolCall of type agent.acpToolCall"}`,
		`terminal/create {"code":-32601,"message":"Handful does not handle terminal/create"}`,
		`session/request_permission {"outcome":{"optionId":"allow","outcome":"selected"}}`,
		`session/request_permission {"outcome":{"optionId":"allow","outcome":"selected"}}`,
		`session/request_permission {"outcome":{"optionId":"allow","outcome":"selected"}}`,
		`session/request_permission {"outcome":{"optionId":"deny","outcome":"selected"}}`,
	}
	if got := h.answers(t); !slices.Equal(got, want) {
		t.Errorf("answers =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	grants, err := h.svc.ToolGrants(context.Background(), bot.ID)
	if err != nil || !slices.Equal(grants, []string{"Write"}) {
		t.Errorf("grants = %q, %v; want Write, kept by Handful", grants, err)
	}
	if got := h.lastBotText(t, bot.ID); got != "Done." {
		t.Errorf("answer = %q; want the text after the last tool call", got)
	}
	var rows []string
	entries, err := h.svc.Entries(context.Background(), bot.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Kind == core.KindActivity {
			rows = append(rows, string(e.Body))
		}
	}
	wantRows := []string{
		`{"tool":"read_file","summary":"README.md","status":"done","subagent":false,"output":"# Readme"}`,
		`{"tool":"write_file","summary":"out.txt","status":"done","subagent":false,"output":"Wrote out.txt"}`,
		`{"tool":"run_command","summary":"Clean the build: rm -rf build","status":"error","subagent":false,"output":"The user denied it."}`,
	}
	if !slices.Equal(rows, wantRows) {
		t.Errorf("activity rows =\n%s\nwant\n%s", strings.Join(rows, "\n"), strings.Join(wantRows, "\n"))
	}
}

// AC28: the row of a connector's tool names the server and the tool, as its card does.
func TestAnAntigravityConnectorRowNamesTheServerAndTool(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "connectors")
	bot := h.newAgyBot(t, "Glider", "", "")
	h.start(t)
	id, _, err := h.svc.SubmitUserMessage(context.Background(), bot.ID, "work", "n1")
	if err != nil {
		t.Fatal(err)
	}
	if status, errText := h.turnEnd(t, id); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	want := map[string]string{
		`mcp__probe__spike_codeword {}`: `{"tool":"mcp__probe__spike_codeword","summary":"{}","status":"done","subagent":false,"output":"found"}`,
		`mcp__docs__search {"q":"x"}`:   `{"tool":"mcp__docs__search","summary":"{\"q\":\"x\"}","status":"done","subagent":false,"output":"found"}`,
		`call_mcp_tool MCP Tool`:        `{"tool":"call_mcp_tool","summary":"MCP Tool","status":"done","subagent":false,"output":"found"}`,
	}
	if got := activityRows(t, h.svc, bot.ID); !maps.Equal(got, want) {
		t.Errorf("activity rows = %q; want %q", got, want)
	}
}

// A read or a search runs without a card only when it names what it reads and can't reach
// Handful's secrets; one that names nothing goes to the user.
func TestAnAntigravityTurnSearchesOnlyWhereHandfulLetsIt(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "search")
	h.env = append(h.env, "FAKE_ACP_DATA="+h.dir)
	bot := h.newAgyBot(t, "Glider", "", "")
	h.start(t)
	id, _, err := h.svc.SubmitUserMessage(context.Background(), bot.ID, "look", "n1")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ input, decision string }{
		{`{"file_path":""}`, core.DecisionOnce},
		{`{"file_path":"~/notes.txt"}`, core.DecisionDeny},
	} {
		card := h.waitEntry(t, bot.ID, func(e core.Entry) bool {
			return e.Kind == core.KindApproval && bodyField(e, "status") == "pending"
		})
		if got := jsonOf(t, bodyField(card, "input")); bodyField(card, "tool") != "Read" || got != c.input {
			t.Errorf("card = %v %s; want Read %s", bodyField(card, "tool"), got, c.input)
		}
		if err := h.svc.ResolveApproval(context.Background(), card.ID, c.decision); err != nil {
			t.Fatal(err)
		}
	}
	if status, errText := h.turnEnd(t, id); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	allow := `session/request_permission {"outcome":{"optionId":"allow","outcome":"selected"}}`
	deny := `session/request_permission {"outcome":{"optionId":"deny","outcome":"selected"}}`
	want := []string{deny, deny, deny, deny, allow, allow, allow, deny}
	if got := h.answers(t); !slices.Equal(got, want) {
		t.Errorf("answers =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// M2, M3, M8, AC17, AC23: a turn that can't run on the engine fails with a line that says why and
// what to do, and sends no prompt.
func TestAnAntigravityTurnThatCantRunSaysWhy(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		scenario, program, want string
	}{
		{scenario: "old", want: "<agy> 1.4.9 is too old for Handful. Update it to 1.5.1 or later, then try again."},
		{scenario: "noversion", want: "<agy> is too old for Handful. Update it to 1.5.1 or later, then try again."},
		{scenario: "noappend", want: "<agy> 1.5.23 does not take Handful's instructions for the session. Update it, then try again."},
		{scenario: "plan", want: "Handful stopped this turn: Antigravity did not start in a mode that asks you before it changes files or uses the network. Antigravity reported mode 'accept-edits'."},
		{scenario: "signedout", want: "This bot is not signed in to Antigravity. Run agy in a terminal and sign in, then try again. With a Gemini API key, set modelProvider to gemini in <home>/antigravity-cli/settings.json and set GEMINI_API_KEY in the environment that starts Handful. Antigravity said: Authentication required"},
		{scenario: "crash", want: "<agy> ended before the turn did: agy: the config file is broken"},
		{scenario: "reply", program: "handful-test-no-such-agy", want: "Antigravity is not installed: Handful could not find the program 'handful-test-no-such-agy'. Install the Antigravity CLI, sign in to it in a terminal, then try again, or switch this bot's engine in its Settings."},
	} {
		t.Run(c.scenario+c.program, func(t *testing.T) {
			t.Parallel()
			h := newAgyHarness(t, c.scenario)
			if c.program != "" {
				h.runner.cfg.AgyPath = c.program
			}
			bot := h.newAgyBot(t, "Glider", "", "")
			h.start(t)
			status, errText := h.agyTurn(t, bot.ID, "hi")
			want := strings.NewReplacer("<agy>", h.runner.cfg.AgyPath, "<home>", filepath.Join(h.dir, "bots", bot.ID, "antigravity")).Replace(c.want)
			if status != "failed" || errText != want {
				t.Fatalf("turn = %s %q; want failed %q", status, errText, want)
			}
			if got := h.events(t, bot.ID, "turn-failed"); !slices.Equal(got, []string{want}) {
				t.Errorf("failure lines = %q", got)
			}
			if c.program == "" && h.sent(t, "session/prompt") != nil {
				t.Errorf("Handful sent a prompt to an engine it can't run")
			}
		})
	}
}

// AC23: Stop sends session/cancel, the turn ends as stopped, and what the engine started ends
// with it.
func TestStoppingAnAntigravityTurnCancelsItsSession(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "wait")
	bot := h.newAgyBot(t, "Glider", "", "")
	h.start(t)
	id, _, err := h.svc.SubmitUserMessage(context.Background(), bot.ID, "work", "n1")
	if err != nil {
		t.Fatal(err)
	}
	h.waitEntry(t, bot.ID, func(e core.Entry) bool { return e.Kind == core.KindActivity })
	if !h.runner.StopTurn(bot.ID) {
		t.Fatal("StopTurn found no running turn")
	}
	if status, _ := h.turnEnd(t, id); status != "interrupted" {
		t.Fatalf("turn = %s; want interrupted", status)
	}
	if got := h.sent(t, "session/cancel"); len(got) != 1 || got[0]["sessionId"] != "s-new" {
		t.Errorf("cancels = %v; want one of s-new", got)
	}
	var child int
	for _, line := range h.acpLog(t) {
		if pid, ok := strings.CutPrefix(line, "child "); ok {
			if child, err = strconv.Atoi(pid); err != nil {
				t.Fatal(err)
			}
		}
	}
	if child == 0 {
		t.Fatal("the fake engine started no command")
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	waitFor(t, "the engine's command ends", func() bool { return syscall.Kill(child, 0) != nil })
}

// A stop ends the turn after stopWait even when the engine does not answer session/cancel.
func TestStoppingAnAntigravityTurnEndsItWhenTheEngineIgnoresTheCancel(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "mute")
	h.runner.stopWait = 100 * time.Millisecond
	bot := h.newAgyBot(t, "Glider", "", "")
	h.start(t)
	id, _, err := h.svc.SubmitUserMessage(context.Background(), bot.ID, "work", "n1")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the prompt", func() bool {
		_, err := os.Stat(filepath.Join(h.dir, "acp.log"))
		return err == nil && h.sent(t, "session/prompt") != nil
	})
	h.runner.StopTurn(bot.ID)
	if status, _ := h.turnEnd(t, id); status != "interrupted" {
		t.Fatalf("turn = %s; want interrupted", status)
	}
}

// An engine that sends nothing for the output timeout fails the turn.
func TestAnAntigravityTurnFailsWhenTheEngineGoesSilent(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "mute")
	h.runner.outputTimeout = 500 * time.Millisecond
	bot := h.newAgyBot(t, "Glider", "", "")
	h.start(t)
	if status, errText := h.agyTurn(t, bot.ID, "hi"); status != "failed" || errText != "no output from Antigravity for 0 minutes" {
		t.Fatalf("turn = %s %q; want failed with no output", status, errText)
	}
}

// M21, AC8, AC10: the bot's own model and effort go to the session after every setup; the
// global ones, which name Claude models, never do.
func TestAnAntigravityTurnSetsTheBotsOwnModelAndEffort(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "reply")
	bot := h.newAgyBot(t, "Glider", "gemini-4-carbon", "xhigh")
	h.start(t)
	for _, text := range []string{"hi", "again"} {
		if status, errText := h.agyTurn(t, bot.ID, text); status != "done" {
			t.Fatalf("turn %q = %s %q; want done", text, status, errText)
		}
	}
	var got []string
	for _, p := range h.sent(t, "session/set_config_option") {
		got = append(got, p["configId"].(string)+"="+p["value"].(string))
	}
	want := []string{"model=gemini-4-carbon", "thought_level=xhigh", "model=gemini-4-carbon", "thought_level=xhigh"}
	if !slices.Equal(got, want) {
		t.Errorf("config options set = %q; want %q", got, want)
	}
	if id, mismatch := h.runner.ModelReport(bot.ID, ""); id != "gemini-4-carbon" || mismatch {
		t.Errorf("model report = %q, %v; want gemini-4-carbon, no mismatch", id, mismatch)
	}
	if msgs := h.events(t, bot.ID, "model-mismatch"); msgs != nil {
		t.Errorf("mismatch notes = %q", msgs)
	}
	_, models := storedSpend(t, h, bot.ID)
	if _, ok := models["gemini-4-carbon"]; !ok {
		t.Errorf("spend models = %v; want gemini-4-carbon", models)
	}
}

// The engine decides on a model and an effort when it lists no values for them.
func TestAnAntigravityTurnSetsAModelAndEffortTheEngineDoesNotList(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "unlisted")
	bot := h.newAgyBot(t, "Glider", "gemini-4-carbon", "xhigh")
	h.start(t)
	if status, errText := h.agyTurn(t, bot.ID, "hi"); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	if got := h.sent(t, "session/set_config_option"); len(got) != 2 {
		t.Errorf("config options set = %v; want the model and the effort", got)
	}
}

// AC9: a model or an effort that the engine refuses fails the turn with a line that says where
// the value comes from; a model that the engine swaps gets a note.
func TestAnAntigravityTurnReportsAModelOrEffortItCantRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, scenario, model, effort string
		status, failure, note, kind   string
	}{
		{
			name: "model not offered", scenario: "reply", model: "claude-opus-4-1", status: "failed", kind: "model-error",
			note: "Antigravity couldn't run model `claude-opus-4-1` (set on this bot): it offers only gemini-4-neon, gemini-4-carbon, gemini-refused.",
		},
		{
			name: "model refused", scenario: "reply", model: "gemini-refused", status: "failed", kind: "model-error",
			note: "Antigravity couldn't run model `gemini-refused` (set on this bot): gemini-refused is not available on your plan",
		},
		{
			name: "effort not offered", scenario: "reply", effort: "max", status: "failed",
			failure: "Antigravity couldn't use effort `max` (set on this bot): it offers only low, medium, high, xhigh.",
		},
		{
			name: "model swapped", scenario: "swap", model: "gemini-4-carbon", status: "done", kind: "model-mismatch",
			note: "Asked for `gemini-4-carbon` (set on this bot), Antigravity ran `gemini-4-neon`. Check the model in Settings.",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newAgyHarness(t, c.scenario)
			bot := h.newAgyBot(t, "Glider", c.model, c.effort)
			h.start(t)
			status, errText := h.agyTurn(t, bot.ID, "hi")
			if status != c.status || c.failure != "" && errText != c.failure {
				t.Fatalf("turn = %s %q; want %s %q", status, errText, c.status, c.failure)
			}
			if c.kind != "" && !slices.Equal(h.events(t, bot.ID, c.kind), []string{c.note}) {
				t.Errorf("%s notes = %q; want %q", c.kind, h.events(t, bot.ID, c.kind), c.note)
			}
			if c.status == "failed" && h.sent(t, "session/prompt") != nil {
				t.Errorf("Handful sent the prompt after the engine refused a setting")
			}
		})
	}
}

// AC21: the bot's skills are copied into the engine's skills folder for the turn, its own skill
// in place of a shared one of the same name, and the copy goes with the turn. The user's skill
// command is a text block of its own.
func TestAnAntigravityTurnGetsCopiesOfTheBotsSkills(t *testing.T) {
	t.Parallel()
	h := newAgyHarness(t, "reply")
	bot := h.newAgyBot(t, "Glider", "", "")
	ctx := context.Background()
	for _, s := range []struct{ owner, name, body string }{
		{core.SharedSkills, "deploy", "Shared deploy."},
		{core.SharedSkills, "notes", "Shared notes."},
		{bot.ID, "deploy", "Own deploy."},
	} {
		if _, err := h.svc.WriteSkill(ctx, s.owner, s.name, "Use it.", s.body); err != nil {
			t.Fatal(err)
		}
	}
	h.start(t)
	if status, errText := h.agyTurn(t, bot.ID, "/deploy staging"); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	blocks := h.sent(t, "session/prompt")[0]["prompt"].([]any)
	if got := jsonOf(t, blocks[len(blocks)-1]); len(blocks) != 2 || got != `{"text":"/deploy staging","type":"text"}` {
		t.Errorf("prompt = %s; want the skill command as its second block", jsonOf(t, blocks))
	}
	var skills []string
	for _, line := range h.acpLog(t) {
		if s, ok := strings.CutPrefix(line, "skill "); ok {
			skills = append(skills, s)
		}
	}
	re := regexp.MustCompile(`^(deploy|notes)/SKILL\.md ".*(Own deploy|Shared notes)\.\\n"$`)
	if len(skills) != 2 || !re.MatchString(skills[0]) || !strings.Contains(skills[0], "Own deploy") || !re.MatchString(skills[1]) || !strings.Contains(skills[1], "Shared notes") {
		t.Errorf("skills the engine found =\n%s\nwant the own deploy and the shared notes", strings.Join(skills, "\n"))
	}
	if _, err := os.Stat(filepath.Join(h.dir, "bots", bot.ID, "engine")); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(h.dir, "bots", bot.ID, "engine")); len(entries) != 0 {
		t.Errorf("engine folders after the turn: %v", entries)
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
