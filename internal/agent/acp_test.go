package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSecretPathMatchesHandfulsSecretsByPathAndByLink(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	cwd := filepath.Join(data, "bots", "b1", "workspace")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "ui-key"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(data, "ui-key"), filepath.Join(cwd, "key-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(data, filepath.Join(cwd, "data-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(data, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(data, "run"), filepath.Join(cwd, "run-link")); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		file string
		want bool
	}{
		{filepath.Join(data, "ui-key"), true},
		{filepath.Join(data, "run", "mcp-1.json"), true},
		{filepath.Join(data, "run"), true},
		{filepath.Join(data, "oauth", "a", "token"), true},
		{filepath.Join(data, "connectors.json"), true},
		{filepath.Join(data, "handful.db-wal"), true},
		{filepath.Join(data, "backup", "x.db"), true},
		{filepath.Join(data, "bots", "b2", "antigravity", "antigravity-cli", "conversations", "c1.db"), true},
		{filepath.Join(data, "bots", "b1", "antigravity"), true},
		{filepath.Join(data, "bots", "b1", "antigravity-notes"), false},
		{filepath.Join(data, "bots", "antigravity", "x"), false},
		{"../../../ui-key", true},
		{"key-link", true},
		{"notes.txt", false},
		{filepath.Join(data, "runs", "x"), false},
		{filepath.Join(data, "bots", "b1", "workspace", "handful.db"), false},
		{filepath.Join(filepath.Dir(data), "ui-key"), false},
		{filepath.Join(filepath.Dir(data), "other"), false},
		{filepath.Join(data, "UI-KEY"), true},
		{filepath.Join(data, "Connectors.json"), true},
		{filepath.Join(data, "connector\u017f.json"), true},
		{filepath.Join(data, "bots", "b1", "Antigravity", "conversations", "x.db"), true},
		{filepath.Join(strings.ToUpper(data), "ui-key"), true},
		{data, true},
		{filepath.Dir(data), true},
		{"/", true},
		{filepath.Join(data, "bots"), true},
		{filepath.Join(data, "bots", "b1"), true},
		{"..", true},
		{".", false},
		{"data-link", true},
		{"run-link/../ui-key", true},
		{filepath.Join(data, "bots", "b2", "codex", "codex"), true},
		{filepath.Join(data, "bots", "b1", "engine"), false},
		{filepath.Join(data, "teams"), false},
		{"/System/Volumes/Data" + filepath.Join(real, "ui-key"), true},
		{"/System/Volumes/Data", true},
		{"/.vol/1/2", true},
	} {
		if got := secretPath(data, cwd, c.file); got != c.want {
			t.Errorf("secretPath(%q) = %v; want %v", c.file, got, c.want)
		}
	}
}

// A data folder named through a link still guards its secrets.
func TestSecretPathFollowsALinkedDataFolder(t *testing.T) {
	t.Parallel()
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if !secretPath(link, real, filepath.Join(real, "connectors.json")) {
		t.Error("the real path of a linked data folder's connectors.json is not a secret")
	}
}

func TestLineRangeTakesLimitLinesFromALine(t *testing.T) {
	t.Parallel()
	text := "one\ntwo\nthree\n"
	for _, c := range []struct {
		line, limit int
		want        string
	}{
		{0, 0, text},
		{1, 0, text},
		{2, 0, "two\nthree\n"},
		{2, 1, "two\n"},
		{3, 5, "three\n"},
		{9, 1, ""},
		{0, 1, "one\n"},
	} {
		if got := lineRange(text, c.line, c.limit); got != c.want {
			t.Errorf("lineRange(%d, %d) = %q; want %q", c.line, c.limit, got, c.want)
		}
	}
}

func TestReadTextRefusesAFileOverTheLimit(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(file, make([]byte, maxEngineRead+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readText(file); err == nil || !strings.Contains(err.Error(), "is larger than 8 MiB") {
		t.Fatalf("readText of a file over the limit = %v", err)
	}
	if err := os.Truncate(file, maxEngineRead); err != nil {
		t.Fatal(err)
	}
	if text, err := readText(file); err != nil || len(text) != maxEngineRead {
		t.Fatalf("readText of a file at the limit = %d bytes, %v", len(text), err)
	}
}

func toolCall(t *testing.T, raw string) acpToolCall {
	t.Helper()
	var tc acpToolCall
	if err := json.Unmarshal([]byte(raw), &tc); err != nil {
		t.Fatal(err)
	}
	tc.In = antigravity.input(tc)
	return tc
}

// Each kind of tool call reaches the card and the reviewer rule as the tool they know.
func TestCardFormMapsToolCallsToHandfulsTools(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		call, tool, input string
	}{
		{`{"name":"read_file","kind":"read","locations":[{"path":"a.go"}]}`, "Read", `{"file_path":"a.go"}`},
		{`{"name":"grep","kind":"search","rawInput":{"SearchPath":"src"}}`, "Read", `{"file_path":"src"}`},
		{`{"name":"find","kind":"search","rawInput":{"Pattern":"*.go","SearchDirectory":"src"}}`, "Read", `{"file_path":"src"}`},
		{`{"name":"grep","kind":"search","locations":[{"path":""}],"rawInput":{"Query":"x"}}`, "Read", `{"file_path":""}`},
		{`{"name":"run_command","kind":"execute","title":"ls","rawInput":{"CommandLine":"ls -la","toolSummary":"List"}}`, "Bash", `{"command":"ls -la","description":"List"}`},
		{`{"name":"run","kind":"execute","title":"make test"}`, "Bash", `{"command":"make test","description":""}`},
		{`{"name":"edit_file","kind":"edit","content":[{"type":"diff","path":"/w/a.go","oldText":"x","newText":"y"}]}`, "Edit", `{"file_path":"/w/a.go","new_string":"y","old_string":"x"}`},
		{`{"name":"write_file","kind":"edit","rawInput":{"Path":"b.txt","Content":"hi"}}`, "Write", `{"content":"hi","file_path":"b.txt"}`},
		{`{"name":"write_file","kind":"edit","content":[{"type":"diff","path":"/w/c.txt","newText":"new"}]}`, "Write", `{"content":"new","file_path":"/w/c.txt"}`},
		{`{"name":"delete_file","kind":"delete","locations":[{"path":"d.txt"}]}`, "Write", `{"content":"","file_path":"d.txt"}`},
		{`{"name":"move_file","kind":"move","rawInput":{"SourcePath":"e.txt"}}`, "Write", `{"content":"","file_path":"e.txt"}`},
		{`{"name":"browse","kind":"fetch","rawInput":{"Url":"https://x"}}`, "browse", `{"Url":"https://x"}`},
		{`{"name":"call_mcp_tool","kind":"execute","title":"MCP Tool search","rawInput":{"ServerName":"docs","ToolName":"search","Arguments":{"q":"x"}}}`, "mcp__docs__search", `{"q":"x"}`},
		{`{"name":"call_mcp_tool","kind":"execute","title":"MCP Tool list","rawInput":{"ServerName":"docs","ToolName":"list"}}`, "mcp__docs__list", `{}`},
		{`{"name":"call_mcp_tool","kind":"execute","title":"MCP Tool ?","rawInput":{"ServerName":"docs"}}`, "Bash", `{"command":"MCP Tool ?","description":""}`},
	} {
		tool, input := cardForm(toolCall(t, c.call))
		if tool != c.tool || string(input) != c.input {
			t.Errorf("cardForm(%s) = %s %s; want %s %s", c.call, tool, input, c.tool, c.input)
		}
	}
}

func TestActivitySummaryNamesTheCall(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ call, want string }{
		{`{"name":"read_file","kind":"read","locations":[{"path":"a.go"}]}`, "a.go"},
		{`{"name":"browse","kind":"fetch","title":"Open x","rawInput":{"toolSummary":"Look up x"}}`, "Look up x"},
		{`{"name":"browse","kind":"fetch","title":"Open x"}`, "Open x"},
		{`{"name":"browse","kind":"fetch","title":"` + strings.Repeat("t", 250) + `"}`, strings.Repeat("t", 200) + "…"},
	} {
		if got := activitySummary(toolCall(t, c.call)); got != c.want {
			t.Errorf("activitySummary(%.60s) = %q; want %q", c.call, got, c.want)
		}
	}
}

func TestToolOutputPrefersTextContent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ call, want string }{
		{`{"content":[{"type":"content","content":{"type":"text","text":"a"}},{"type":"diff","newText":"x"},{"type":"content","content":{"type":"text","text":"b"}}]}`, "a\nb"},
		{`{"rawOutput":"plain"}`, "plain"},
		{`{"rawOutput":{"exit":1}}`, `{"exit":1}`},
	} {
		if got := toolCall(t, c.call).output(); got != c.want {
			t.Errorf("output(%s) = %q; want %q", c.call, got, c.want)
		}
	}
}

func TestVersionAtLeastComparesDottedNumbers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		v    string
		want bool
	}{
		{"1.5.1", true},
		{"1.5.23", true},
		{"v1.6", true},
		{"2.0.0-beta", true},
		{"1.5.1.1", true},
		{"1.5.0", false},
		{"1.4.99", false},
		{"1.5", false},
		{"", false},
		{"unknown", false},
		{"1.x", false},
	} {
		if got := versionAtLeast(c.v, "1.5.1"); got != c.want {
			t.Errorf("versionAtLeast(%q, 1.5.1) = %v; want %v", c.v, got, c.want)
		}
	}
}

func TestOfferedValuesAndOptionValue(t *testing.T) {
	t.Parallel()
	var options []acpOption
	if err := json.Unmarshal([]byte(`[
		{"id":"model","currentValue":"m1","options":[{"value":"m1"},{"value":"m2"}]},
		{"id":"grouped","currentValue":"g1","options":[{"group":"A","options":[{"value":"g1"}]}]},
		{"id":"flag","currentValue":true}
	]`), &options); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(offeredValues(options, "model"), ","); got != "m1,m2" {
		t.Errorf("offered models = %q", got)
	}
	if got := offeredValues(options, "grouped"); got != nil {
		t.Errorf("offered values of a grouped option = %q; want none", got)
	}
	if got := offeredValues(options, "missing"); got != nil {
		t.Errorf("offered values of a missing option = %q", got)
	}
	for id, want := range map[string]string{"model": "m1", "grouped": "g1", "flag": "", "missing": ""} {
		if got := optionValue(options, id); got != want {
			t.Errorf("optionValue(%s) = %q; want %q", id, got, want)
		}
	}
}

func TestStderrTailKeepsTheEnd(t *testing.T) {
	t.Parallel()
	b := &limitedBuffer{}
	if got := stderrTail(b); got != "it wrote nothing to stderr" {
		t.Errorf("empty stderr = %q", got)
	}
	_, _ = b.Write([]byte(strings.Repeat("a", 10) + strings.Repeat("b", 1000) + "\n"))
	if got := stderrTail(b); got != strings.Repeat("b", 1000) {
		t.Errorf("stderr tail = %.20q… (%d bytes); want the last 1000 bytes", got, len(got))
	}
}

// newTestConn is a connection whose engine side the test plays: it writes the engine's lines and
// reads Handful's.
func newTestConn(t *testing.T) (*acpConn, io.Writer, *json.Decoder) {
	t.Helper()
	engineOut, handfulIn := io.Pipe()
	handfulOut, engineIn := io.Pipe()
	in, done := make(chan acpMessage), make(chan struct{})
	go readACP(engineOut, in, done)
	t.Cleanup(func() { close(done); handfulIn.Close(); engineIn.Close() })
	return &acpConn{w: engineIn, in: in, silence: time.Minute, handle: func(acpMessage) {}}, handfulIn, json.NewDecoder(handfulOut)
}

// A call skips lines that are not JSON, hands other messages to handle and returns its own
// response, or its error.
func TestACPCallWaitsForItsOwnResponse(t *testing.T) {
	t.Parallel()
	conn, engine, handful := newTestConn(t)
	var handled []string
	conn.handle = func(m acpMessage) { handled = append(handled, m.Method+string(m.ID)) }
	go func() {
		var req map[string]any
		_ = handful.Decode(&req)
		_, _ = io.WriteString(engine, "agy: starting\n")
		_, _ = io.WriteString(engine, `{"jsonrpc":"2.0","method":"session/update","params":{}}`+"\n")
		_, _ = io.WriteString(engine, `{"jsonrpc":"2.0","id":"7","result":{}}`+"\n")
		_, _ = io.WriteString(engine, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`+"\n")
		_ = handful.Decode(&req)
		_, _ = io.WriteString(engine, `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"sign in"}}`+"\n")
	}()
	var res struct{ OK bool }
	if err := conn.call(context.Background(), "initialize", map[string]any{}, &res); err != nil || !res.OK {
		t.Fatalf("call = %v, %+v", err, res)
	}
	if strings.Join(handled, ",") != `session/update,"7"` {
		t.Errorf("handled = %q", handled)
	}
	var ae *acpError
	if err := conn.call(context.Background(), "session/new", map[string]any{}, &res); !errors.As(err, &ae) || !ae.needsSignIn() || ae.Message != "sign in" {
		t.Fatalf("call = %v; want the engine's error", err)
	}
}

func TestACPCallFailsWhenTheEngineIsSilentOrEnds(t *testing.T) {
	t.Parallel()
	conn, engine, handful := newTestConn(t)
	conn.silence = 50 * time.Millisecond
	go func() {
		var req map[string]any
		_ = handful.Decode(&req)
		_ = handful.Decode(&req)
		engine.(io.Closer).Close()
	}()
	if err := conn.call(context.Background(), "initialize", nil, &struct{}{}); !errors.Is(err, errACPSilent) {
		t.Fatalf("call to a silent engine = %v", err)
	}
	conn.silence = time.Minute
	if err := conn.call(context.Background(), "initialize", nil, &struct{}{}); !errors.Is(err, errACPEnded) {
		t.Fatalf("call to an ended engine = %v", err)
	}
}

// A cancelled call with no onCancel ends at once with the context's cause.
func TestACPCallEndsWithItsContext(t *testing.T) {
	t.Parallel()
	conn, _, handful := newTestConn(t)
	go func() {
		var req map[string]any
		_ = handful.Decode(&req)
	}()
	cause := errors.New("stopped")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	if err := conn.call(ctx, "initialize", nil, &struct{}{}); !errors.Is(err, cause) {
		t.Fatalf("cancelled call = %v; want %v", err, cause)
	}
}

// agy names a tool of Handful's MCP server mcp_handful_<tool>, or from 1.5.29 on calls it through
// call_mcp_tool with the server's name in the input.
func TestHandfulsToolsAreKnownInBothForms(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, input string
		want        bool
	}{
		{"mcp_handful_send_to_user", `{}`, true},
		{"mcp_handful_send_to_user", ``, true},
		{"call_mcp_tool", `{"ServerName":"handful","ToolName":"send_to_user"}`, true},
		{"call_mcp_tool", `{"ServerName":"docs","ToolName":"search"}`, false},
		{"call_mcp_tool", `{"ServerName":"handful"}`, false},
		{"call_mcp_tool", `not json`, false},
		{"mcp_docs_search", `{}`, false},
		{"run_command", `{"ServerName":"handful"}`, false},
	} {
		tc := acpToolCall{Name: c.name, RawInput: json.RawMessage(c.input)}
		tc.In = antigravity.input(tc)
		if got := tc.handfuls(); got != c.want {
			t.Errorf("handfuls(%s %s) = %v; want %v", c.name, c.input, got, c.want)
		}
	}
}

// A later update of a tool call changes only what it names.
func TestAToolCallUpdateChangesOnlyWhatItNames(t *testing.T) {
	t.Parallel()
	const started = `{"toolCallId":"t1","kind":"read","title":"Read a","status":"in_progress","locations":[{"path":"a"}],"rawInput":{"path":"a"},"content":[{"type":"diff","path":"a","newText":"x"}],"rawOutput":"one"}`
	const changed = `{"toolCallId":"t1","kind":"edit","title":"Edit b","status":"completed","locations":[{"path":"b"}],"rawInput":{"path":"b"},"content":[{"type":"diff","path":"b","newText":"y"}],"rawOutput":"two"}`
	for _, c := range []struct{ name, update, want string }{
		{"names nothing", `{"toolCallId":"t1"}`, started},
		{"names everything", changed, changed},
		{"unknown call", `{"toolCallId":"t2","title":"Other"}`, `{"toolCallId":"t2","title":"Other"}`},
	} {
		a := &acpTurn{calls: map[string]acpToolCall{"t1": toolCall(t, started)}}
		if got, want := a.merged(toolCall(t, c.update)), toolCall(t, c.want); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: call = %+v; want %+v", c.name, got, want)
		}
	}
}
