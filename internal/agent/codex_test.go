package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"handful/internal/core"
)

// newCodexHarness makes a harness whose Codex ACP adapter is the fake ACP engine
// (acp_fake_test.go) in scenario, installed as npm installs codex-acp: the program is a link to
// the package's file, and the Codex it brings is in the node_modules folder above it. A fake node
// on PATH runs the fake app-server. It returns the harness and the file of the Codex it brings.
func newCodexHarness(t *testing.T, scenario string) (*harness, string) {
	t.Helper()
	h := newAgyHarness(t, scenario)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	modules := filepath.Join(root, "lib", "node_modules")
	adapter := filepath.Join(modules, "@agentclientprotocol", "codex-acp", "dist", "index.js")
	bundled := filepath.Join(modules, "@openai", "codex", "bin", "codex.js")
	bin := filepath.Join(root, "bin")
	run := "#!/bin/sh\nexec " + shellQuote(exe) + ` "$@"` + "\n"
	for _, f := range []struct{ file, text string }{{adapter, run}, {bundled, ""}, {filepath.Join(bin, "node"), run}} {
		if err := os.MkdirAll(filepath.Dir(f.file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.file, []byte(f.text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(adapter, filepath.Join(bin, "codex-acp")); err != nil {
		t.Fatal(err)
	}
	h.runner.cfg.CodexAcpPath = filepath.Join(bin, "codex-acp")
	h.env = append(h.env, "CODEX_HOME="+filepath.Join(root, "user-codex"), "PATH="+bin+":"+os.Getenv("PATH"), `CODEX_CONFIG={"approval_policy":"never"}`, "CODEX_PATH=/usr/bin/false", "INITIAL_AGENT_MODE=agent")
	return h, bundled
}

// appLog is what the fake app-server got: its arguments, then each line, a line each.
func (h *harness) appLog(t *testing.T) []string {
	t.Helper()
	var lines []string
	for _, line := range h.acpLog(t) {
		if strings.HasPrefix(line, "app-server args ") || strings.HasPrefix(line, "app <- ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// M1, M5, M16, AC14, AC17, AC20, AC21, AC27, AC33: a turn of a bot on Codex starts codex-acp with
// Handful's launcher as its Codex and in Handful's profile, with none of the user's Codex
// settings from the environment. Before each session, new or resumed, Handful asks an app-server
// started through the launcher about the profile. The session gets the instructions, the bot's
// skills folder, its model and effort; the tokens are stored as Codex counts them. The user's
// "/<skill>" goes as "$<skill>".
func TestABotOnCodexRunsItsTurnInHandfulsProfile(t *testing.T) {
	t.Parallel()
	h, bundled := newCodexHarness(t, "codex")
	bot := h.newEngineBot(t, core.EngineCodex, "Coder", "gpt-6.2-mini", "max")
	if _, err := h.svc.WriteSkill(context.Background(), bot.ID, "deploy", "Use it.", "Own deploy."); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	if status, errText := h.agyTurn(t, bot.ID, "hi"); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	if got := h.lastBotText(t, bot.ID); got != "Hello, world." {
		t.Errorf("answer = %q; want %q", got, "Hello, world.")
	}

	launcher := filepath.Join(h.dir, "bots", bot.ID, "codex", "codex")
	roots := []string{h.dir}
	if real, err := filepath.EvalSymlinks(h.dir); err == nil && real != h.dir {
		roots = append(roots, real)
	}
	var denied []string
	for _, root := range roots {
		for _, p := range []string{"ui-key", "run", "oauth", "connectors.json", "*.db*", "backup", "bots/*/antigravity", "bots/*/codex"} {
			denied = append(denied, `"`+root+"/"+p+`"="deny"`)
		}
	}
	want := "#!/bin/sh\nexec node '" + bundled + `' "$@"` +
		` -c 'permissions.handful.description="Handful bot profile"'` +
		` -c 'permissions.handful.extends=":read-only"'` +
		` -c 'permissions.handful.network.enabled=false'` +
		` -c 'permissions.handful.filesystem={` + strings.Join(denied, ",") + `}'` +
		` -c 'default_permissions="handful"'` +
		` -c 'approval_policy="on-request"'` +
		` -c 'approvals_reviewer="user"'` +
		` -c 'features.exec_permission_approvals=true'` +
		` -c 'features.write_stdin_approval=true'` +
		` -c 'suppress_unstable_features_warning=true'` +
		` -c 'cli_auth_credentials_store="file"'` + "\n"
	data, err := os.ReadFile(launcher)
	if err != nil || string(data) != want {
		t.Errorf("launcher = %q, %v; want %q", data, err, want)
	}
	if info, err := os.Stat(launcher); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("launcher %s: %v, %v; want a program only the user can run", launcher, info, err)
	}
	if got, want := h.acpLog(t)[2], "env CODEX_HOME="+filepath.Join(h.dir, "bots", bot.ID, "codex-home")+" CODEX_PATH="+launcher+" INITIAL_AGENT_MODE=permission-profile:handful CODEX_CONFIG="+`{"features":{"exec_permission_approvals":true,"write_stdin_approval":true}}`; got != want {
		t.Errorf("codex-acp environment: %s; want %s", got, want)
	}

	workspace := h.svc.Workspace(bot.ID)
	app := h.appLog(t)
	trusted := `app-server args -c projects={"` + workspace + `"={trust_level="trusted"}} -c permissions.handful.description=`
	if len(app) != 4 || !strings.HasPrefix(app[0], trusted) {
		t.Fatalf("app-server log =\n%s\nwant %s… and three requests", strings.Join(app, "\n"), trusted)
	}
	var methods []string
	for _, line := range app[1:] {
		var m struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "app <- ")), &m); err != nil {
			t.Fatal(err)
		}
		methods = append(methods, m.Method+" "+string(m.Params))
	}
	wantMethods := []string{
		`initialize {"capabilities":{"experimentalApi":true},"clientInfo":{"name":"handful","title":"Handful","version":"9.9.9"}}`,
		`config/read {"cwd":"` + workspace + `","includeLayers":true}`,
		`thread/start {"cwd":"` + workspace + `","ephemeral":true}`,
	}
	if !slices.Equal(methods, wantMethods) {
		t.Errorf("app-server requests =\n%s\nwant\n%s", strings.Join(methods, "\n"), strings.Join(wantMethods, "\n"))
	}
	log := h.acpLog(t)
	if last, setup := slices.Index(log, app[3]), slices.IndexFunc(log, func(l string) bool { return strings.Contains(l, `"session/new"`) }); last > setup {
		t.Errorf("Handful set up the session before it checked the profile:\n%s", strings.Join(log, "\n"))
	}

	setup := h.sent(t, "session/new")[0]
	assertHandfulServer(t, h, setup)
	var params struct {
		SystemPrompt struct {
			Mode    string `json:"mode"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"systemPrompt"`
		AdditionalDirectories []string `json:"additionalDirectories"`
		Meta                  any      `json:"_meta"`
	}
	if err := json.Unmarshal([]byte(jsonOf(t, setup)), &params); err != nil {
		t.Fatal(err)
	}
	if p := params.SystemPrompt; p.Mode != "append" || len(p.Content) != 1 || p.Content[0].Type != "text" ||
		!strings.Contains(p.Content[0].Text, "Codex loads AGENTS.md from ~/.codex and from the repository root down to your working directory;") {
		t.Errorf("system prompt = %s; want the instructions appended as one text", jsonOf(t, setup["systemPrompt"]))
	}
	engine := filepath.Join(h.dir, "bots", bot.ID, "engine", turnIDs(t, h, bot.ID)[0])
	if !slices.Equal(params.AdditionalDirectories, []string{engine}) || params.Meta != nil {
		t.Errorf("additional folders = %q, _meta = %v; want the turn's engine folder and no _meta", params.AdditionalDirectories, params.Meta)
	}
	if !slices.ContainsFunc(log, func(l string) bool {
		return strings.HasPrefix(l, "skill deploy/SKILL.md ") && strings.Contains(l, "Own deploy.")
	}) {
		t.Errorf("Codex found no deploy skill:\n%s", strings.Join(log, "\n"))
	}
	var options []string
	for _, p := range h.sent(t, "session/set_config_option") {
		options = append(options, p["configId"].(string)+"="+p["value"].(string))
	}
	if want := []string{"model=gpt-6.2-mini", "reasoning_effort=max"}; !slices.Equal(options, want) {
		t.Errorf("config options set = %q; want %q", options, want)
	}
	if h.sent(t, "authenticate") != nil {
		t.Errorf("Handful called authenticate")
	}
	_, models := storedSpend(t, h, bot.ID)
	wantSpend := map[string]core.ModelSpend{"gpt-6.2-mini": {InputTokens: 1200, OutputTokens: 80, CacheReadTokens: 300, CacheWriteTokens: 40}}
	if !reflect.DeepEqual(models, wantSpend) {
		t.Errorf("stored spend = %+v; want %+v, whose output holds the reasoning", models, wantSpend)
	}

	if status, errText := h.agyTurn(t, bot.ID, "/deploy staging"); status != "done" {
		t.Fatalf("second turn = %s %q; want done", status, errText)
	}
	blocks := h.sent(t, "session/prompt")[1]["prompt"].([]any)
	if got := jsonOf(t, blocks[len(blocks)-1]); len(blocks) != 2 || got != `{"text":"$deploy staging","type":"text"}` {
		t.Errorf("prompt = %s; want the skill command as its second block, in Codex's form", jsonOf(t, blocks))
	}
	if resumes, checks := h.sent(t, "session/resume"), strings.Count(strings.Join(h.appLog(t), "\n"), `"thread/start"`); len(resumes) != 1 || checks != 2 {
		t.Errorf("second turn: %d resumes, %d profile checks; want one resume after its own check", len(resumes), checks)
	}
}

// M6, M17, AC15, AC16, AC28: Codex's tool calls become Handful's cards and activity rows. A
// permission request that names its call by id alone is decided on what the call showed when it
// started: Handful's own tool runs without a card, a connector's tool and a command go to the
// user, and "Always allow" stays Handful's grant. A command that Codex announced as a read goes to
// the user too, and its card shows the command line and the access it asks for. A command's row shows
// what it printed, not its exit code, and a listing that names no folder is titled as Codex titles it.
func TestACodexTurnAsksForToolsThroughHandful(t *testing.T) {
	t.Parallel()
	h, _ := newCodexHarness(t, "codex-tools")
	bot := h.newEngineBot(t, core.EngineCodex, "Coder", "", "")
	h.start(t)
	id, _, err := h.svc.SubmitUserMessage(context.Background(), bot.ID, "work", "n1")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ tool, input, decision string }{
		{"mcp__docs__search", `{"query":"notes"}`, core.DecisionAlways},
		{"Bash", `{"command":"rm -rf build","description":""}`, core.DecisionDeny},
		{"Bash", `{"command":"cat notes.txt","description":"Asks for access: network, write /srv/app, read {\"pattern\":\"/srv/*.md\",\"type\":\"glob_pattern\"}"}`, core.DecisionOnce},
		{"Read", `{"file_path":"/srv/notes.txt"}`, core.DecisionDeny},
	} {
		card := h.waitEntry(t, bot.ID, func(e core.Entry) bool {
			return e.Kind == core.KindApproval && bodyField(e, "status") == "pending"
		})
		if got := jsonOf(t, bodyField(card, "input")); bodyField(card, "tool") != c.tool || got != c.input {
			t.Errorf("card = %v %s; want %s %s", bodyField(card, "tool"), got, c.tool, c.input)
		}
		if err := h.svc.ResolveApproval(context.Background(), card.ID, c.decision); err != nil {
			t.Fatal(err)
		}
	}
	if status, errText := h.turnEnd(t, id); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	want := []string{
		`session/request_permission {"outcome":{"optionId":"allow_once","outcome":"selected"}}`,
		`session/request_permission {"outcome":{"optionId":"allow_once","outcome":"selected"}}`,
		`session/request_permission {"outcome":{"optionId":"cancel","outcome":"selected"}}`,
		`session/request_permission {"outcome":{"optionId":"allow_once","outcome":"selected"}}`,
		`session/request_permission {"outcome":{"optionId":"cancel","outcome":"selected"}}`,
	}
	if got := h.answers(t); !slices.Equal(got, want) {
		t.Errorf("answers =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	grants, err := h.svc.ToolGrants(context.Background(), bot.ID)
	if err != nil || !slices.Equal(grants, []string{"mcp__docs__search"}) {
		t.Errorf("grants = %q, %v; want mcp__docs__search, kept by Handful", grants, err)
	}
	if got := h.lastBotText(t, bot.ID); got != "Done." {
		t.Errorf("answer = %q; want the text after the last tool call", got)
	}
	entries, err := h.svc.Entries(context.Background(), bot.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, e := range entries {
		if e.Kind == core.KindActivity {
			rows = append(rows, string(e.Body))
		}
	}
	wantRows := []string{
		`{"tool":"mcp__docs__search","summary":"{\"query\":\"notes\"}","status":"done","subagent":false,"output":"found"}`,
		`{"tool":"Bash","summary":"ls","status":"done","subagent":false,"output":"notes.txt\nout.txt"}`,
		`{"tool":"exec_command","summary":"List files","status":"done","subagent":false,"output":"notes.txt"}`,
		`{"tool":"Bash","summary":"rm -rf build","status":"error","subagent":false}`,
		`{"tool":"exec_command","summary":"/srv/notes.txt","status":"done","subagent":false}`,
		`{"tool":"exec_command","summary":"/srv/notes.txt","status":"done","subagent":false}`,
	}
	if !slices.Equal(rows, wantRows) {
		t.Errorf("activity rows =\n%s\nwant\n%s", strings.Join(rows, "\n"), strings.Join(wantRows, "\n"))
	}
}

// An approval of an MCP tool that names no call is shown under its server's name, even for a bot
// that may use Bash: Handful's own server needs no card. A question from an MCP server, and an
// approval whose server is unknown, name no tool, so Handful refuses them without a card.
func TestACodexMCPRequestWithoutACallIsNamedByItsServer(t *testing.T) {
	t.Parallel()
	h, _ := newCodexHarness(t, "codex-standalone")
	bot := h.newEngineBot(t, core.EngineCodex, "Coder", "", "")
	h.start(t)
	id, _, err := h.svc.SubmitUserMessage(context.Background(), bot.ID, "work", "n1")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ tool, input, decision string }{
		{"Bash", `{"command":"make","description":""}`, core.DecisionAlways},
		{"mcp__docs__", `{"description":"Allow docs to run tool \"write\"?","schema":{},"serverName":"docs"}`, core.DecisionDeny},
	} {
		card := h.waitEntry(t, bot.ID, func(e core.Entry) bool {
			return e.Kind == core.KindApproval && bodyField(e, "status") == "pending"
		})
		if got := jsonOf(t, bodyField(card, "input")); bodyField(card, "tool") != c.tool || got != c.input {
			t.Errorf("card = %v %s; want %s %s", bodyField(card, "tool"), got, c.tool, c.input)
		}
		if err := h.svc.ResolveApproval(context.Background(), card.ID, c.decision); err != nil {
			t.Fatal(err)
		}
	}
	if status, errText := h.turnEnd(t, id); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	allowed, refused := `session/request_permission {"outcome":{"optionId":"allow","outcome":"selected"}}`, `session/request_permission {"outcome":{"optionId":"deny","outcome":"selected"}}`
	want := []string{allowed, allowed, refused, refused, refused, refused}
	if got := h.answers(t); !slices.Equal(got, want) {
		t.Errorf("answers =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	entries, err := h.svc.Entries(context.Background(), bot.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var cards, rows []string
	for _, e := range entries {
		if e.Kind == core.KindApproval {
			cards = append(cards, bodyField(e, "tool").(string))
		}
		if e.Kind == core.KindActivity {
			rows = append(rows, bodyField(e, "tool").(string))
		}
	}
	if want := []string{"Bash", "mcp__docs__"}; !slices.Equal(cards, want) {
		t.Errorf("cards = %q; want %q", cards, want)
	}
	if want := []string{"mcp__docs__", "Question from MCP server"}; !slices.Equal(rows, want) {
		t.Errorf("activity rows = %q; want %q", rows, want)
	}
}

// A command that prints one character more than a row holds ends its output with "…".
func TestACodexCommandsLongOutputIsMarkedAsCut(t *testing.T) {
	t.Parallel()
	h, _ := newCodexHarness(t, "codex-long")
	bot := h.newEngineBot(t, core.EngineCodex, "Coder", "", "")
	h.start(t)
	if status, errText := h.agyTurn(t, bot.ID, "work"); status != "done" {
		t.Fatalf("turn = %s %q; want done", status, errText)
	}
	row := h.waitEntry(t, bot.ID, func(e core.Entry) bool { return e.Kind == core.KindActivity })
	if got, want := bodyField(row, "output"), strings.Repeat("x", 2000)+"…"; got != want {
		t.Errorf("output = %v; want 2000 characters and an ellipsis", got)
	}
}

// M2, M3, M8, AC13, AC14, AC17, AC33: a Codex turn that can't run, or that would run outside
// Handful's profile, fails with a line that says why and what to do, and sends no prompt. A
// profile setting that differs stops the turn before its session.
func TestACodexTurnThatCantRunSaysWhy(t *testing.T) {
	t.Parallel()
	projectSettings := "Handful stopped this turn: the folder <workspace>/.codex holds Codex settings, and they can change what Codex does without asking you. Handful runs Codex only with your own settings in ~/.codex. Move or delete that folder, then try again, or switch this bot's engine in its Settings."
	notPinned := "Handful stopped this turn: Codex did not start in Handful's permission profile, which asks you before it changes files or uses the network and keeps Handful's secret files unreadable. Codex reported: %s. Check the sandbox, approval and permission settings in your Codex config in ~/.codex, or switch this bot's engine in its Settings."
	for _, c := range []struct {
		scenario, program, want string
		noBundled, noSession    bool
		// projectFile is a file in the .codex folder of the bot's working folder.
		projectFile string
		// systemFile is a file in the folder of the system's Codex settings.
		systemFile string
	}{
		{scenario: "codex-old", want: "<codex-acp> 2.12.1 is too old for Handful. Update it to 2.13.0 or later, then try again.", noSession: true},
		{scenario: "codex-signedout", want: "This bot is not signed in to Codex. Run codex login in a terminal, then try again. With an API key, run printenv OPENAI_API_KEY | codex login --with-api-key. Bots can't use a login that Codex keeps in the keychain: if yours is there, set cli_auth_credentials_store = \"file\" in ~/.codex/config.toml and run codex login again. Codex said: Authentication required"},
		{scenario: "codex", program: "handful-test-no-such-codex-acp", want: "Codex is not set up: Handful could not find the program 'handful-test-no-such-codex-acp'. Install it with npm install -g @agentclientprotocol/codex-acp, sign in with codex login, then try again, or switch this bot's engine in its Settings.", noSession: true},
		{scenario: "codex", noBundled: true, want: "Codex is not set up: Handful could not find the Codex that <adapter> brings (@openai/codex in a node_modules folder above it). Handful needs the codex-acp that npm install -g @agentclientprotocol/codex-acp installs. If yours starts through a version manager, set Codex ACP adapter in Handful's Settings to the full path of the installed program. Then try again, or switch this bot's engine in its Settings.", noSession: true},
		{scenario: "codex-agentmode", want: strings.Replace(notPinned, "%s", "mode 'agent'", 1)},
		{scenario: "codex-never", want: strings.Replace(notPinned, "%s", `approval_policy "never"`, 1), noSession: true},
		{scenario: "codex-missing", want: strings.Replace(notPinned, "%s", `permissions.handful.filesystem "<data>/ui-key" null`, 1), noSession: true},
		{scenario: "codex-write", want: strings.Replace(notPinned, "%s", `permissions.handful.filesystem "/" "write"`, 1), noSession: true},
		{scenario: "codex-table", want: strings.Replace(notPinned, "%s", `permissions.handful.filesystem "/srv" {"notes":"read"}`, 1), noSession: true},
		{scenario: "codex", projectFile: "config.toml", want: projectSettings, noSession: true},
		{scenario: "codex", projectFile: "rules/default.rules", want: projectSettings, noSession: true},
		{scenario: "codex", systemFile: "rules/team.rules", want: "Handful stopped this turn: the folder <data>/etc/rules holds Codex rules, and they can let a command use the network or change files without asking you. Move or delete that folder, then try again, or switch this bot's engine in its Settings.", noSession: true},
		{scenario: "codex-noaccess", want: strings.Replace(notPinned, "%s", "features.exec_permission_approvals false", 1), noSession: true},
		{scenario: "codex-notyping", want: strings.Replace(notPinned, "%s", "features.write_stdin_approval false", 1), noSession: true},
		{scenario: "codex-keychain", want: strings.Replace(notPinned, "%s", `cli_auth_credentials_store "auto"`, 1), noSession: true},
		{scenario: "codex-nolayers", want: "Handful stopped this turn: it could not check that Codex runs in Handful's permission profile: Codex did not say which settings files it reads", noSession: true},
		{scenario: "codex-sandbox", want: strings.Replace(notPinned, "%s", `thread sandbox type "workspaceWrite"`, 1), noSession: true},
		{scenario: "codex-network", want: strings.Replace(notPinned, "%s", "permissions.handful.network.enabled true", 1), noSession: true},
		{scenario: "codex-broken", want: "Handful stopped this turn: it could not check that Codex runs in Handful's permission profile: codex: config.toml is broken", noSession: true},
	} {
		t.Run(c.scenario+c.program+c.projectFile+c.systemFile, func(t *testing.T) {
			t.Parallel()
			h, bundled := newCodexHarness(t, c.scenario)
			adapter, err := filepath.EvalSymlinks(h.runner.cfg.CodexAcpPath)
			if err != nil {
				t.Fatal(err)
			}
			if c.program != "" {
				h.runner.cfg.CodexAcpPath = c.program
			}
			if c.noBundled {
				if err := os.Remove(bundled); err != nil {
					t.Fatal(err)
				}
			}
			bot := h.newEngineBot(t, core.EngineCodex, "Coder", "", "")
			workspace := h.svc.Workspace(bot.ID)
			if c.projectFile != "" {
				writeFile(t, filepath.Join(workspace, ".codex", c.projectFile), "")
			}
			if c.systemFile != "" {
				writeFile(t, filepath.Join(h.dir, "etc", c.systemFile), "")
			}
			h.start(t)
			status, errText := h.agyTurn(t, bot.ID, "hi")
			want := strings.NewReplacer("<codex-acp>", h.runner.cfg.CodexAcpPath, "<adapter>", adapter, "<data>", h.dir, "<workspace>", workspace).Replace(c.want)
			if status != "failed" || errText != want {
				t.Fatalf("turn = %s %q; want failed %q", status, errText, want)
			}
			if got := h.events(t, bot.ID, "turn-failed"); !slices.Equal(got, []string{want}) {
				t.Errorf("failure lines = %q", got)
			}
			if c.program != "" || c.noBundled {
				return // codex-acp did not start
			}
			if h.sent(t, "session/prompt") != nil {
				t.Errorf("Handful sent a prompt to Codex it can't run")
			}
			if c.noSession && h.sent(t, "session/new") != nil {
				t.Errorf("Handful set up a session before it knew that Codex can run in its profile")
			}
			if c.projectFile+c.systemFile != "" && strings.Contains(strings.Join(h.appLog(t), "\n"), `"thread/start"`) {
				t.Errorf("Handful started a thread, which starts the MCP servers of the settings")
			}
		})
	}
}

// Handful refuses to start Codex for a data folder whose name a Codex deny entry would read as a
// pattern, since the entry would not name the folder.
func TestCodexRefusesADataFolderThatNoDenyEntryCanName(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "data[1]")
	_, err := codexProfileFlags(dir)
	want := `Handful can't keep Codex out of its secret files: the data folder "` + dir + `" has a name that a Codex permission entry can't hold. Move the data folder, or switch this bot's engine in its Settings.`
	if got := errorText(err); got != want {
		t.Errorf("profile settings for %s: %q; want %q", dir, got, want)
	}
}

// Codex's profile denies the secrets of a data folder named through a link under both names.
func TestCodexProfileDeniesTheSecretsOfALinkedDataFolder(t *testing.T) {
	t.Parallel()
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	denied, err := codexDenied(link)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{filepath.Join(link, "connectors.json"), filepath.Join(real, "connectors.json")} {
		if !slices.Contains(denied, want) {
			t.Errorf("denied paths = %q; want %s among them", denied, want)
		}
	}
}
