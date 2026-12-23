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
	"slices"
	"strings"
	"testing"
)

// TestMain runs the test binary as a fake ACP engine when FAKE_ACP names a scenario, so that the
// tests start it as a bot's engine program.
func TestMain(m *testing.M) {
	if scenario := os.Getenv("FAKE_ACP"); scenario != "" {
		os.Exit(runFakeACP(scenario, os.Args[1:], os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}

// fakeACP is an ACP engine for tests. It writes each line it gets to FAKE_ACP_LOG with "<- "
// first, and Handful's answer to each of its own requests as "answer <method> <JSON>".
//
// Scenarios: "reply" answers "Hello, world."; "tools" makes the tool calls of
// TestAnAntigravityTurnAsksForToolsAndReadsFilesThroughHandful; "search" makes those of
// TestAnAntigravityTurnSearchesOnlyWhereHandfulLetsIt; "wait" runs a command until
// session/cancel; "mute" never answers a prompt; "crash" ends at initialize; "old" reports
// version 1.4.9; "noversion" reports none; "noappend" can't append to its system prompt; "plan" starts in another mode;
// "signedout" refuses a session; "swap" runs gemini-4-neon whatever model is set; "unlisted"
// lists no values for its options; "compact" lists the commands compact and deploy, and runs
// /compact; "commands" lists deploy only; "quota" fails each prompt with a quota error; "cost"
// reports a session cost of $0.50 more after each prompt.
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
		SessionID string `json:"sessionId"`
		ConfigID  string `json:"configId"`
		Value     string `json:"value"`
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
		if f.scenario == "signedout" {
			f.fail(m.ID, -32000, "Authentication required")
			return -1
		}
		f.session = "s-new"
		f.logSkills()
		f.respond(m.ID, f.setup())
		f.listCommands()
	case "session/resume":
		if p.SessionID == "s-gone" {
			f.fail(m.ID, -32002, "Session s-gone not found")
			return -1
		}
		f.session = p.SessionID
		f.logSkills()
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
	if f.scenario == "plan" {
		mode = "accept-edits"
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
	if option == "thought_level" {
		f.effort = value
	}
	f.respond(id, map[string]any{"configOptions": f.options()})
}

// logSkills logs each file in the skills folder of the --add-dir folder, with its text.
func (f *fakeACP) logSkills() {
	i := slices.Index(f.args, "--add-dir")
	if i < 0 || i+1 >= len(f.args) {
		return
	}
	root := filepath.Join(f.args[i+1], ".agents", "skills")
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
