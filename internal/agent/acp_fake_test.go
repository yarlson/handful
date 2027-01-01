package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestMain runs the test binary as a fake ACP engine when FAKE_ACP names a scenario, so that the
// tests start it as a bot's engine program.
func TestMain(m *testing.M) {
	if scenario := os.Getenv("FAKE_ACP"); scenario != "" {
		// Codex's launcher starts node <bin/codex.js> app-server.
		if len(os.Args) > 2 && os.Args[2] == "app-server" {
			os.Exit(runFakeAppServer(scenario, os.Args[3:], os.Stdin, os.Stdout))
		}
		os.Exit(runFakeACP(scenario, os.Args[1:], os.Stdin, os.Stdout))
	}
	// An engine program that lost FAKE_ACP must not run the tests: each run would start the next.
	if len(os.Args) < 2 || !strings.HasPrefix(os.Args[1], "-test.") {
		fmt.Fprintln(os.Stderr, "FAKE_ACP is not set; run the tests with go test")
		os.Exit(2)
	}
	os.Exit(m.Run())
}

// fakeACP is an ACP engine for tests. It writes each line it gets to FAKE_ACP_LOG with "<- "
// first, and Handful's answer to each of its own requests as "answer <method> <JSON>".
//
// Scenarios: "reply" answers "Hello, world."; "tools" makes the tool calls of
// TestAnAntigravityTurnAsksForToolsAndReadsFilesThroughHandful; "search" makes those of
// TestAnAntigravityTurnSearchesOnlyWhereHandfulLetsIt; "connectors" makes those of
// TestAnAntigravityConnectorRowNamesTheServerAndTool; "wait" runs a command until
// session/cancel; "mute" never answers a prompt; "crash" ends at initialize; "old" reports
// version 1.4.9; "noversion" reports none; "noappend" can't append to its system prompt; "plan" starts in another mode;
// "signedout" refuses a session; "swap" runs gemini-4-neon whatever model is set; "unlisted"
// lists no values for its options; "compact" lists the commands compact and deploy, and runs
// /compact; "commands" lists deploy only; "quota" fails each prompt with a quota error; "cost"
// reports a session cost of $0.50 more after each prompt.
//
// A scenario that starts with "codex" is codex-acp 2.16.1: "codex" answers as "reply";
// "codex-tools" makes the tool calls of TestACodexTurnAsksForToolsThroughHandful; "codex-long"
// runs a command that prints 2001 characters, the last one on its own; "codex-standalone" makes the
// requests of TestACodexMCPRequestWithoutACallIsNamedByItsServer; "codex-old"
// reports version 2.12.1; "codex-agentmode" starts in mode "agent"; "codex-signedout" refuses a
// session. Its app-server is runFakeAppServer.
type fakeACP struct {
	scenario string
	args     []string
	in       *bufio.Scanner
	out      io.Writer
	log      io.Writer
	lastID   int
	session  string
	model    string
	effort   string
	cost     float64
}

type fakeMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func runFakeACP(scenario string, args []string, in io.Reader, out io.Writer) int {
	log, err := os.OpenFile(os.Getenv("FAKE_ACP_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer log.Close()
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 16<<20)
	f := &fakeACP{scenario: scenario, args: args, in: lines, out: out, log: log, model: "gemini-4-neon", effort: "high"}
	cwd, _ := os.Getwd()
	f.logf("args %s", strings.Join(args, " "))
	f.logf("cwd %s", cwd)
	if f.codex() {
		f.logf("env CODEX_HOME=%s CODEX_PATH=%s INITIAL_AGENT_MODE=%s CODEX_CONFIG=%s", os.Getenv("CODEX_HOME"), os.Getenv("CODEX_PATH"), os.Getenv("INITIAL_AGENT_MODE"), os.Getenv("CODEX_CONFIG"))
		f.model = "gpt-6.2-sol"
	}
	for {
		m, ok := f.read()
		if !ok {
			return 0
		}
		if m.Method == "" || len(m.ID) == 0 {
			continue
		}
		if code := f.serve(m); code >= 0 {
			return code
		}
	}
}

func (f *fakeACP) codex() bool {
	return strings.HasPrefix(f.scenario, "codex")
}

func (f *fakeACP) logf(format string, args ...any) {
	fmt.Fprintf(f.log, format+"\n", args...)
}

func (f *fakeACP) read() (fakeMessage, bool) {
	if !f.in.Scan() {
		return fakeMessage{}, false
	}
	f.logf("<- %s", f.in.Text())
	var m fakeMessage
	if err := json.Unmarshal(f.in.Bytes(), &m); err != nil {
		f.logf("bad line: %v", err)
	}
	return m, true
}

func (f *fakeACP) send(m map[string]any) {
	m["jsonrpc"] = "2.0"
	data, _ := json.Marshal(m)
	fmt.Fprintf(f.out, "%s\n", data)
}

func (f *fakeACP) respond(id json.RawMessage, result any) {
	f.send(map[string]any{"id": id, "result": result})
}

func (f *fakeACP) fail(id json.RawMessage, code int, message string) {
	f.send(map[string]any{"id": id, "error": map[string]any{"code": code, "message": message}})
}

func (f *fakeACP) update(u map[string]any) {
	f.send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": f.session, "update": u}})
}

func (f *fakeACP) chunk(text string) {
	f.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": text}})
}

// request sends the request method and logs Handful's answer to it.
func (f *fakeACP) request(method string, params map[string]any) {
	f.lastID++
	id := fmt.Sprintf(`"f%d"`, f.lastID)
	params["sessionId"] = f.session
	f.send(map[string]any{"id": json.RawMessage(id), "method": method, "params": params})
	for {
		m, ok := f.read()
		if !ok {
			return
		}
		if m.Method == "" && string(m.ID) == id {
			f.logf("answer %s %s", method, string(m.Result)+string(m.Error))
			return
		}
	}
}

// serve answers request m, and returns the exit code when the program ends with it, else -1.
func (f *fakeACP) serve(m fakeMessage) int {
	var p struct {
		SessionID             string   `json:"sessionId"`
		ConfigID              string   `json:"configId"`
		Value                 string   `json:"value"`
		AdditionalDirectories []string `json:"additionalDirectories"`
	}
	_ = json.Unmarshal(m.Params, &p)
	switch m.Method {
	case "initialize":
		if f.scenario == "crash" {
			fmt.Fprintln(os.Stderr, "agy: the config file is broken")
			return 3
		}
		f.respond(m.ID, f.initialize())
	case "session/new":
		if f.scenario == "signedout" || f.scenario == "codex-signedout" {
			f.fail(m.ID, -32000, "Authentication required")
			return -1
		}
		f.session = "s-new"
		f.logSkills(p.AdditionalDirectories)
		f.respond(m.ID, f.setup())
		f.listCommands()
	case "session/resume":
		if p.SessionID == "s-gone" {
			f.fail(m.ID, -32002, "Session s-gone not found")
			return -1
		}
		f.session = p.SessionID
		f.logSkills(p.AdditionalDirectories)
		f.respond(m.ID, f.setup())
		f.listCommands()
		if f.scenario == "cost" {
			f.reportCost(0.5, "USD")
		}
	case "session/set_config_option":
		f.setOption(m.ID, p.ConfigID, p.Value)
	case "session/prompt":
		f.prompt(m)
	default:
		f.fail(m.ID, -32601, "unknown method "+m.Method)
	}
	return -1
}

func (f *fakeACP) initialize() map[string]any {
	if f.codex() {
		version := "2.16.1"
		if f.scenario == "codex-old" {
			version = "2.12.1"
		}
		return map[string]any{
			"protocolVersion":   1,
			"agentInfo":         map[string]string{"name": "@agentclientprotocol/codex-acp", "title": "Codex", "version": version},
			"agentCapabilities": map[string]any{"sessionCapabilities": map[string]any{"resume": map[string]any{}, "additionalDirectories": map[string]any{}, "systemPrompt": map[string]any{}}},
		}
	}
	version := "1.5.23"
	if f.scenario == "old" {
		version = "1.4.9"
	}
	if f.scenario == "noversion" {
		version = ""
	}
	return map[string]any{
		"protocolVersion": 1,
		"agentInfo":       map[string]string{"name": "Antigravity ACP Server", "version": version},
		"agentCapabilities": map[string]any{
			"_meta":               map[string]any{"antigravity": map[string]any{"systemPrompt": map[string]bool{"append": f.scenario != "noappend"}}},
			"sessionCapabilities": map[string]any{"resume": map[string]any{}},
		},
	}
}

func (f *fakeACP) setup() map[string]any {
	mode := "default"
	switch f.scenario {
	case "plan":
		mode = "accept-edits"
	case "codex-agentmode":
		mode = "agent"
	default:
		if f.codex() {
			mode = "permission-profile:handful"
		}
	}
	return map[string]any{"sessionId": f.session, "modes": map[string]any{"currentModeId": mode}, "configOptions": f.options()}
}

func (f *fakeACP) options() []any {
	option := func(id, current string, values ...string) map[string]any {
		var options []map[string]string
		if f.scenario == "unlisted" {
			values = nil
		}
		for _, v := range values {
			options = append(options, map[string]string{"value": v, "name": v})
		}
		return map[string]any{"id": id, "type": "select", "currentValue": current, "options": options}
	}
	if f.codex() {
		return []any{
			option("model", f.model, "gpt-6.2-sol", "gpt-6.2-mini"),
			option("reasoning_effort", f.effort, "low", "medium", "high", "xhigh", "max"),
		}
	}
	return []any{
		option("model", f.model, "gemini-4-neon", "gemini-4-carbon", "gemini-refused"),
		option("thought_level", f.effort, "low", "medium", "high", "xhigh"),
	}
}

func (f *fakeACP) setOption(id json.RawMessage, option, value string) {
	if value == "gemini-refused" {
		f.fail(id, -32602, "gemini-refused is not available on your plan")
		return
	}
	if option == "model" && f.scenario != "swap" {
		f.model = value
	}
	if option == "thought_level" || option == "reasoning_effort" {
		f.effort = value
	}
	f.respond(id, map[string]any{"configOptions": f.options()})
}

// logSkills logs each file in the skills folder of the --add-dir folder, or else of the first of
// the session's additional folders, with its text.
func (f *fakeACP) logSkills(additional []string) {
	var dir string
	if i := slices.Index(f.args, "--add-dir"); i >= 0 && i+1 < len(f.args) {
		dir = f.args[i+1]
	} else if len(additional) > 0 {
		dir = additional[0]
	} else {
		return
	}
	root := filepath.Join(dir, ".agents", "skills")
	_ = filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, _ := os.ReadFile(file)
		rel, _ := filepath.Rel(root, file)
		f.logf("skill %s %q", filepath.ToSlash(rel), data)
		return nil
	})
}

// listCommands sends the session's commands in the scenarios that list some.
func (f *fakeACP) listCommands() {
	names := map[string][]string{"compact": {"compact", "deploy"}, "commands": {"deploy"}}[f.scenario]
	if names == nil {
		return
	}
	var commands []map[string]string
	for _, name := range names {
		commands = append(commands, map[string]string{"name": name, "description": "Runs " + name})
	}
	f.update(map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": commands})
}

// reportCost adds amount to the session's cost and reports the sum.
func (f *fakeACP) reportCost(amount float64, currency string) {
	f.cost += amount
	f.update(map[string]any{"sessionUpdate": "usage_update", "used": 1500, "size": 1000000, "cost": map[string]any{"amount": f.cost, "currency": currency}})
}

func (f *fakeACP) prompt(m fakeMessage) {
	id := m.ID
	switch f.scenario {
	case "quota":
		f.fail(id, -32603, "You've hit your session limit: quota exceeded for gemini-4-neon")
		return
	case "compact":
		if !strings.Contains(string(m.Params), `"prompt":[{"text":"/compact","type":"text"}]`) {
			f.chunk("Hello, world.")
		}
	case "cost":
		f.chunk("Hello, world.")
		f.reportCost(0.5, "USD")
	case "tools":
		f.tools()
	case "search":
		f.search()
	case "connectors":
		f.connectors()
	case "codex-tools":
		f.codexTools()
	case "codex-standalone":
		f.codexStandalone()
	case "codex-long":
		f.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "l1", "kind": "execute", "title": "seq", "status": "in_progress", "rawInput": map[string]any{"command": "seq"}})
		for _, part := range []string{strings.Repeat("x", 2000), "y"} {
			f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "l1", "_meta": map[string]any{"terminal_output_delta": map[string]string{"data": part}}})
		}
		f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "l1", "status": "completed"})
		f.chunk("Done.")
	case "wait":
		child := exec.CommandContext(context.Background(), "sleep", "60")
		if err := child.Start(); err != nil {
			f.logf("start the command: %v", err)
			return
		}
		f.logf("child %d", child.Process.Pid)
		f.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "w1", "name": "run_command", "kind": "execute", "status": "in_progress", "title": "sleep 60", "rawInput": map[string]any{"CommandLine": "sleep 60"}})
		for {
			m, ok := f.read()
			if !ok {
				return
			}
			if m.Method == "session/cancel" {
				f.respond(id, map[string]any{"stopReason": "cancelled"})
				return
			}
		}
	case "mute":
		for {
			if _, ok := f.read(); !ok {
				return
			}
		}
	default:
		f.chunk("Hello")
		f.chunk(", world.")
	}
	f.respond(id, map[string]any{"stopReason": "end_turn", "usage": map[string]int{
		"inputTokens": 1200, "outputTokens": 80, "thoughtTokens": 20, "cachedReadTokens": 300, "cachedWriteTokens": 40, "totalTokens": 1640,
	}})
}

// tools makes the tool calls of the "tools" scenario, in order.
func (f *fakeACP) tools() {
	secret := os.Getenv("FAKE_ACP_SECRET")
	f.chunk("Checking. ")
	read := map[string]any{"toolCallId": "t1", "name": "read_file", "kind": "read", "status": "pending", "title": "Read README.md", "locations": []any{map[string]string{"path": "README.md"}}, "rawInput": map[string]string{"Path": "README.md"}}
	f.update(toolCallUpdate(read))
	f.request("session/request_permission", permissionParams(read))
	f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": "completed", "content": []any{textContent("# Readme")}})
	f.request("session/request_permission", permissionParams(map[string]any{"toolCallId": "t2", "name": "read_file", "kind": "read", "title": "Read the key", "rawInput": map[string]string{"Path": secret}}))
	f.request("fs/read_text_file", map[string]any{"path": "notes.txt", "line": 2, "limit": 1})
	f.request("fs/read_text_file", map[string]any{"path": secret})
	f.request("fs/read_text_file", map[string]any{"path": filepath.Join(filepath.Dir(secret), "missing.txt")})
	f.request("fs/read_text_file", map[string]any{"path": 5})
	f.request("session/request_permission", map[string]any{"toolCall": "t7"})
	f.request("terminal/create", map[string]any{"command": "ls"})
	send := map[string]any{"toolCallId": "t3", "name": "mcp_handful_send_to_user", "kind": "other", "status": "pending", "title": "Run mcp_handful_send_to_user", "rawInput": map[string]string{"toolSummary": "Tell the user"}}
	f.update(toolCallUpdate(send))
	f.request("session/request_permission", permissionParams(send))
	recall := map[string]any{"toolCallId": "t6", "name": "call_mcp_tool", "kind": "execute", "status": "pending", "title": "MCP Tool recall_memory", "rawInput": map[string]any{"ServerName": "handful", "ToolName": "recall_memory", "Arguments": map[string]string{"query": "notes"}}}
	f.update(toolCallUpdate(recall))
	f.request("session/request_permission", permissionParams(recall))
	write := map[string]any{"toolCallId": "t4", "name": "write_file", "kind": "edit", "status": "pending", "title": "Write out.txt", "rawInput": map[string]any{"Path": "out.txt", "Content": "hi\n", "Overwrite": false}, "content": []any{map[string]string{"type": "diff", "path": "out.txt", "newText": "hi\n"}}}
	f.update(toolCallUpdate(write))
	f.request("session/request_permission", permissionParams(write))
	f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t4", "status": "completed", "content": []any{textContent("Wrote out.txt")}})
	command := map[string]any{"toolCallId": "t5", "name": "run_command", "kind": "execute", "status": "pending", "title": "rm -rf build", "rawInput": map[string]any{"CommandLine": "rm -rf build", "toolSummary": "Clean the build"}}
	f.update(toolCallUpdate(command))
	f.request("session/request_permission", permissionParams(command))
	f.chunk("Done")
	f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t5", "status": "failed", "content": []any{textContent("The user denied it.")}})
	f.chunk(".")
}

// connectors makes the calls of the "connectors" scenario through call_mcp_tool, in agy 1.6.6's
// shape: one of Handful's own tools, two of connectors, and one that names no tool.
func (f *fakeACP) connectors() {
	for i, input := range []map[string]any{
		{"Arguments": map[string]any{"query": "notes"}, "ServerName": "handful", "ToolName": "recall_memory"},
		{"Arguments": map[string]any{}, "ServerName": "probe", "ToolName": "spike_codeword"},
		{"Arguments": map[string]any{"q": "x"}, "ServerName": "docs", "ToolName": "search"},
		{"ServerName": "docs"},
	} {
		call := map[string]any{"toolCallId": fmt.Sprintf("m%d", i), "name": "call_mcp_tool", "kind": "execute", "status": "in_progress", "title": "MCP Tool", "rawInput": input}
		f.update(toolCallUpdate(call))
		call["sessionUpdate"], call["status"], call["rawOutput"] = "tool_call_update", "completed", "found"
		f.update(call)
	}
	f.chunk("Done.")
}

// codexTools makes the tool calls of the "codex-tools" scenario, in codex-acp's shapes, in order:
// a permission request of an MCP tool names its call by id alone.
func (f *fakeACP) codexTools() {
	cwd, _ := os.Getwd()
	mcp := func(id, server, tool string) {
		f.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "kind": "execute", "title": "mcp." + server + "." + tool, "status": "in_progress", "rawInput": map[string]any{"server": server, "tool": tool, "arguments": map[string]string{"query": "notes"}}, "_meta": map[string]bool{"is_mcp_tool_call": true}})
		f.request("session/request_permission", map[string]any{"toolCall": map[string]string{"toolCallId": id, "kind": "execute", "status": "pending"}, "_meta": map[string]bool{"is_mcp_tool_approval": true}, "options": []any{
			map[string]string{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"},
			map[string]string{"optionId": "allow_session", "name": "Allow for this session", "kind": "allow_always"},
			map[string]string{"optionId": "allow_always", "name": "Always allow", "kind": "allow_always"},
			map[string]string{"optionId": "cancel", "name": "Cancel", "kind": "reject_once"},
		}})
		f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed", "rawOutput": "found"})
	}
	f.chunk("Checking. ")
	mcp("c1", "handful", "recall_memory")
	mcp("c2", "docs", "search")
	ls := map[string]any{"sessionUpdate": "tool_call", "toolCallId": "c3", "kind": "execute", "title": "ls", "status": "in_progress", "rawInput": map[string]any{"command": "ls", "cwd": cwd}}
	f.update(ls)
	f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c3", "_meta": map[string]any{"terminal_output_delta": map[string]string{"data": "notes.txt\n", "terminal_id": "c3"}}})
	f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c3", "status": "completed", "rawOutput": map[string]int{"exit_code": 0}, "_meta": map[string]any{"terminal_output_delta": map[string]string{"data": "out.txt\n", "terminal_id": "c3"}}})
	f.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "c5", "name": "exec_command", "kind": "read", "title": "List files", "status": "in_progress"})
	f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c5", "status": "completed", "rawOutput": map[string]int{"exit_code": 0}, "_meta": map[string]any{"terminal_output_delta": map[string]string{"data": "notes.txt\n", "terminal_id": "c5"}}})
	command := map[string]any{"toolCallId": "c4", "kind": "execute", "title": "rm -rf build", "status": "pending", "rawInput": map[string]any{"command": "rm -rf build", "cwd": cwd}}
	f.update(toolCallUpdate(command))
	f.request("session/request_permission", map[string]any{"toolCall": command, "options": []any{
		map[string]string{"optionId": "allow_once", "name": "Yes, proceed", "kind": "allow_once"},
		map[string]string{"optionId": "accept_execpolicy_amendment", "name": "Yes, and don't ask again for commands that start with `rm -rf build`", "kind": "allow_always"},
		map[string]string{"optionId": "cancel", "name": "No, and tell Codex what to do differently", "kind": "reject_once"},
	}})
	f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c4", "status": "failed"})
	// A command that reads one file is announced as a read, without its command line.
	read := func(id string, input map[string]any) {
		f.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "name": "exec_command", "kind": "read", "title": "Read file 'notes.txt'", "status": "in_progress", "locations": []any{map[string]string{"path": "/srv/notes.txt"}}})
		f.request("session/request_permission", map[string]any{"toolCall": map[string]any{"toolCallId": id, "title": "Read file 'notes.txt'", "rawInput": input}, "options": []any{
			map[string]string{"optionId": "allow_once", "name": "Yes, proceed", "kind": "allow_once"},
			map[string]string{"optionId": "cancel", "name": "No, and tell Codex what to do differently", "kind": "reject_once"},
		}})
		f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed"})
	}
	read("c6", map[string]any{"command": "cat notes.txt", "cwd": cwd, "additionalPermissions": map[string]any{
		"network": map[string]bool{"enabled": true},
		"fileSystem": map[string]any{"read": nil, "write": []string{"/srv/app"}, "entries": []any{
			map[string]any{"path": map[string]string{"type": "path", "path": "/srv/app"}, "access": "write"},
			map[string]any{"path": map[string]string{"type": "glob_pattern", "pattern": "/srv/*.md"}, "access": "read"},
		}},
	}})
	read("c7", map[string]any{"cwd": cwd})
	f.chunk("Done.")
}

// codexStandalone asks to run a command, and then makes the requests that codex-acp makes for an MCP
// server without naming a call: approvals of a tool, and questions as a form and as a URL.
func (f *fakeACP) codexStandalone() {
	f.request("session/request_permission", permissionParams(map[string]any{"toolCallId": "c1", "kind": "execute", "title": "make", "status": "pending", "rawInput": map[string]string{"command": "make"}}))
	ask := func(id, kind, title string, approval bool, input map[string]any) {
		p := permissionParams(map[string]any{"toolCallId": id, "kind": kind, "title": title, "status": "pending", "rawInput": input})
		if approval {
			p["_meta"] = map[string]bool{"is_mcp_tool_approval": true}
		}
		f.request("session/request_permission", p)
	}
	approval := func(id, server, tool string) {
		ask(id, "execute", "MCP tool call approval", true, map[string]any{"serverName": server, "description": "Allow " + server + ` to run tool "` + tool + `"?`, "schema": map[string]any{}})
		f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "completed"})
	}
	approval("s1", "handful", "recall_memory")
	approval("s2", "docs", "write")
	ask("s3", "execute", "MCP tool call approval", true, map[string]any{"description": "Allow it?"})
	ask("s4", "other", "Question from MCP server", false, map[string]any{"serverName": "docs", "description": "Which one?", "schema": map[string]any{}})
	f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "s4", "status": "completed"})
	ask("s5", "fetch", "MCP server requests to open a URL", false, map[string]any{"serverName": "docs", "description": "Sign in", "url": "https://docs.example"})
	f.chunk("Done.")
}

// runFakeAppServer is a Codex app-server for tests: it answers initialize, config/read and
// thread/start with Handful's profile, whose filesystem table is the one in the -c settings of
// args. As Codex does, it lists the .codex folder of the working folder as a layer, disabled unless
// args trust the folder; its config.toml adds an entry for "/outside". The user's layer is in
// CODEX_HOME, and the system's in the folder etc beside the log. A feature is on, and the login in a
// file, when args say so. It logs its arguments as "app-server args <args>" and each line it gets
// as "app <- ".
//
// Scenarios that change one setting: "codex-never" (approval_policy "never"), "codex-missing"
// (no deny entry for the first path), "codex-write" (a write entry for "/"), "codex-table" (a table
// of entries for "/srv"), "codex-sandbox" (a workspace-write thread), "codex-network" (network on),
// "codex-noaccess" and "codex-notyping" (a feature off), "codex-keychain" (the login in the keychain);
// "codex-nolayers" lists no layers; "codex-broken" ends at initialize.
func runFakeAppServer(scenario string, args []string, in io.Reader, out io.Writer) int {
	log, err := os.OpenFile(os.Getenv("FAKE_ACP_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer log.Close()
	fmt.Fprintf(log, "app-server args %s\n", strings.Join(args, " "))
	filesystem := map[string]any{"glob_scan_max_depth": nil}
	for _, a := range args {
		table, ok := strings.CutPrefix(a, "permissions.handful.filesystem=")
		if !ok {
			continue
		}
		for _, m := range regexp.MustCompile(`("(?:[^"\\]|\\.)*")="deny"`).FindAllStringSubmatch(table, -1) {
			var p string
			_ = json.Unmarshal([]byte(m[1]), &p)
			filesystem[p] = "deny"
		}
		if scenario == "codex-missing" {
			first := regexp.MustCompile(`^\{("(?:[^"\\]|\\.)*")`).FindStringSubmatch(table)
			var p string
			_ = json.Unmarshal([]byte(first[1]), &p)
			delete(filesystem, p)
		}
	}
	if scenario == "codex-write" {
		filesystem["/"] = "write"
	}
	if scenario == "codex-table" {
		filesystem["/srv"] = map[string]string{"notes": "read"}
	}
	approval, sandbox := "on-request", "readOnly"
	if scenario == "codex-never" {
		approval = "never"
	}
	if scenario == "codex-sandbox" {
		sandbox = "workspaceWrite"
	}
	network := scenario == "codex-network"
	store := "auto"
	if slices.Contains(args, `cli_auth_credentials_store="file"`) && scenario != "codex-keychain" {
		store = "file"
	}
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 16<<20)
	for lines.Scan() {
		fmt.Fprintf(log, "app <- %s\n", lines.Text())
		var m fakeMessage
		if err := json.Unmarshal(lines.Bytes(), &m); err != nil || len(m.ID) == 0 {
			continue
		}
		var result any
		switch m.Method {
		case "initialize":
			if scenario == "codex-broken" {
				fmt.Fprintln(os.Stderr, "codex: config.toml is broken")
				return 3
			}
			result = map[string]any{"userAgent": "codex/0.180.0"}
		case "config/read":
			var p struct {
				Cwd           string `json:"cwd"`
				IncludeLayers bool   `json:"includeLayers"`
			}
			_ = json.Unmarshal(m.Params, &p)
			layers := []any{
				map[string]any{"name": map[string]any{"type": "sessionFlags"}, "disabledReason": nil},
				map[string]any{"name": map[string]any{"type": "user", "file": filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")}, "disabledReason": nil},
				map[string]any{"name": map[string]any{"type": "system", "file": filepath.Join(filepath.Dir(log.Name()), "etc", "config.toml")}, "disabledReason": nil},
			}
			folder := filepath.Join(p.Cwd, ".codex")
			if _, err := os.Stat(folder); err == nil {
				layer := map[string]any{"name": map[string]any{"type": "project", "dotCodexFolder": folder}, "disabledReason": "the folder is not trusted"}
				if slices.Contains(args, "projects={"+tomlString(p.Cwd)+`={trust_level="trusted"}}`) {
					layer["disabledReason"] = nil
					if _, err := os.Stat(filepath.Join(folder, "config.toml")); err == nil {
						filesystem["/outside"] = "write"
					}
				}
				layers = append(layers, layer)
			}
			if !p.IncludeLayers || scenario == "codex-nolayers" {
				layers = nil
			}
			result = map[string]any{"layers": layers, "config": map[string]any{
				"approval_policy": approval, "approvals_reviewer": "user", "sandbox_mode": nil, "default_permissions": "handful",
				"cli_auth_credentials_store": store,
				"features": map[string]bool{
					"exec_permission_approvals": slices.Contains(args, "features.exec_permission_approvals=true") && scenario != "codex-noaccess",
					"write_stdin_approval":      slices.Contains(args, "features.write_stdin_approval=true") && scenario != "codex-notyping",
				},
				"permissions": map[string]any{"handful": map[string]any{
					"description": "Handful bot profile", "extends": ":read-only", "workspace_roots": nil, "filesystem": filesystem,
					"network": map[string]any{"enabled": network, "proxy_url": nil},
				}},
			}}
		case "thread/start":
			result = map[string]any{
				"approvalPolicy": approval, "approvalsReviewer": "user",
				"sandbox":                 map[string]any{"type": sandbox, "networkAccess": network},
				"activePermissionProfile": map[string]any{"id": "handful", "extends": ":read-only"},
			}
		}
		data, _ := json.Marshal(map[string]any{"id": m.ID, "result": result})
		fmt.Fprintf(out, "%s\n", data)
	}
	return 0
}

// search asks for the reads and searches of the "search" scenario, in order. FAKE_ACP_DATA is
// the data folder.
func (f *fakeACP) search() {
	data := os.Getenv("FAKE_ACP_DATA")
	cwd, _ := os.Getwd()
	ask := func(kind string, input map[string]string) {
		f.request("session/request_permission", permissionParams(map[string]any{"toolCallId": "s", "name": "find", "kind": kind, "title": "Find", "rawInput": input}))
	}
	ask("search", map[string]string{"SearchPath": data})
	ask("search", map[string]string{"SearchDirectory": filepath.Dir(data)})
	ask("search", map[string]string{"SearchPath": filepath.Dir(cwd)})
	ask("read", map[string]string{"Path": filepath.Join(data, "UI-KEY")})
	ask("read", map[string]string{"Path": filepath.Join(cwd, "notes.txt")})
	ask("search", map[string]string{"SearchPath": cwd})
	ask("search", map[string]string{"Query": "no path"})
	ask("read", map[string]string{"Path": "~/notes.txt"})
	f.chunk("Done.")
}

// toolCallUpdate is the session/update that starts call.
func toolCallUpdate(call map[string]any) map[string]any {
	u := map[string]any{"sessionUpdate": "tool_call"}
	maps.Copy(u, call)
	return u
}

func permissionParams(call map[string]any) map[string]any {
	return map[string]any{"toolCall": call, "options": []any{
		map[string]string{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
		map[string]string{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
	}}
}

func textContent(text string) map[string]any {
	return map[string]any{"type": "content", "content": map[string]string{"type": "text", "text": text}}
}
