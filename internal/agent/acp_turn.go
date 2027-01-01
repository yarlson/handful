package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"handful/internal/core"
)

const (
	// maxEngineInstructions bounds the text of one instruction file in a session setup.
	maxEngineInstructions = 64 << 10
	// maxEngineRead bounds a file that the engine reads through Handful.
	maxEngineRead = 8 << 20
)

// acpCancelled answers a permission request of a turn that was stopped.
var acpCancelled = map[string]any{"outcome": map[string]string{"outcome": "cancelled"}}

// acpTurn is one turn of a bot on an ACP engine, in a process of its own: the session it runs
// and what the turn records while it runs.
type acpTurn struct {
	r       *Runner
	e       acpEngine
	program string
	bot     core.Bot
	t       core.Turn
	key     sessionKey
	rc      runContext
	cwd     string
	// root is the turn's engine folder, whose .agents/skills holds the bot's skills.
	root string
	// env is the environment of the engine's program.
	env []string
	// calls are the turn's tool calls as their tool_call updates started them, by id: a
	// permission request may name its call by id alone.
	calls map[string]acpToolCall
	// terminal is what the command of each tool call printed, by id, as far as its activity row
	// shows it.
	terminal map[string]string
	conn     *acpConn
	session  string
	act      *activityRecorder
	// answer is the agent's text since its last tool call: the turn's final text.
	answer strings.Builder
	// compacts is set when the engine lists the command "compact".
	compacts bool
	// costBefore and cost are the session's cost in US dollars before the turn and now, as the
	// engine reports it; costKnown is set once costBefore is.
	costBefore, cost float64
	costKnown        bool
}

// runACPTurn runs turn t of bot on engine e. run.SessionID is the engine's session to resume
// when run.Resume is set; it holds the turn's session afterwards.
func (r *Runner) runACPTurn(ctx context.Context, e acpEngine, bot core.Bot, t core.Turn, run *claudeRun) (outcome, error) {
	key := turnKey(bot.ID, t)
	cwd, err := r.svc.TurnWorkspace(ctx, bot.ID, key.roomID)
	if err != nil {
		return outcome{}, err
	}
	rc := runContextOf(bot, t, key.roomID, run.Flags)
	token, err := r.tokens.issue(rc)
	if err != nil {
		return outcome{}, err
	}
	defer r.tokens.revoke(token)
	servers, signIn, err := r.mcpServers(ctx, bot.ID, token)
	if err != nil {
		return outcome{}, err
	}
	if len(signIn) > 0 {
		r.noteSignIn(ctx, t, signIn)
	}
	root := r.engineFolder(bot.ID, t.ID)
	defer r.removeEngineFolder(root)
	if err := r.copySkills(ctx, bot.ID, root); err != nil {
		return outcome{}, err
	}
	instructions, err := r.engineInstructions(bot.ID, run.SystemPrompt)
	if err != nil {
		return outcome{}, err
	}
	p, err := r.startACP(e, bot.ID, cwd, root)
	if err != nil {
		return outcome{}, err
	}
	act := newActivityRecorder(r.svc, key.transcript(), t.ID, r.log)
	if key.roomID != "" {
		act.botName = bot.Name
	}
	a := &acpTurn{r: r, e: e, program: e.program(r.cfg), bot: bot, t: t, key: key, rc: rc, cwd: cwd, root: root, env: p.cmd.Env, calls: map[string]acpToolCall{}, terminal: map[string]string{}, act: act}
	a.conn = &acpConn{w: p.stdin, in: p.in, silence: r.outputTimeout, handle: func(m acpMessage) { a.handle(ctx, m) }}
	out, err := a.run(ctx, run, acpServers(servers), instructions)
	act.closeOpen(context.WithoutCancel(ctx), nil)
	// The stop waits for the program, so its stderr is complete for the failure text.
	r.stopACP(p)
	return out, a.failure(err, p.stderr)
}

// runContextOf is the run of turn t of bot in roomID ("" for its own chat), as its MCP token
// knows it.
func runContextOf(bot core.Bot, t core.Turn, roomID string, flags runFlags) runContext {
	return runContext{BotID: bot.ID, BotName: bot.Name, TurnID: t.ID, RoomID: roomID, Hops: t.Hops, BoardRole: t.BoardRole, UserPost: t.FromUserPost(), UserChat: fromUserChat(t, roomID), Post: flags.post, Event: flags.event}
}

func (a *acpTurn) run(ctx context.Context, run *claudeRun, servers []acpServer, instructions string) (outcome, error) {
	if err := a.initialize(ctx); err != nil {
		return outcome{}, err
	}
	if a.e.confirm != nil {
		if err := a.e.confirm(a, ctx, a.env); err != nil {
			return outcome{}, err
		}
	}
	setup, err := a.setup(ctx, run, servers, instructions)
	if err != nil {
		return outcome{}, err
	}
	if setup.Modes.CurrentModeID != a.e.mode {
		return outcome{}, fmt.Errorf(a.e.modeNotPinned, fmt.Sprintf("mode '%s'", setup.Modes.CurrentModeID))
	}
	model, refused, err := a.configure(ctx, run.Flags, setup.ConfigOptions)
	if err != nil || refused.failed() {
		return refused, err
	}
	usage, err := a.prompt(ctx, run)
	if err != nil {
		return outcome{}, err
	}
	a.recordSpend(ctx, model, usage)
	return outcome{resultText: a.answer.String(), compactIsText: !a.compacts}, nil
}

// failure is the turn's error for err, in words for the user; stderr is the program's output.
func (a *acpTurn) failure(err error, stderr *limitedBuffer) error {
	var ae *acpError
	if errors.As(err, &ae) && ae.needsSignIn() {
		return fmt.Errorf(a.e.signedOut, a.r.engineHome(a.e, a.bot.ID), ae.Message)
	}
	if ae != nil {
		return fmt.Errorf("%s failed: %s", a.e.name, ae.Message)
	}
	if errors.Is(err, errACPSilent) {
		return fmt.Errorf("no output from %s for %.0f minutes", a.e.name, a.r.outputTimeout.Minutes())
	}
	if errors.Is(err, errACPEnded) {
		return fmt.Errorf("%s ended before the turn did: %s", a.program, stderrTail(stderr))
	}
	return err
}

// stderrTail is the end of a program's error output.
func stderrTail(stderr *limitedBuffer) string {
	text := strings.TrimSpace(stderr.String())
	if text == "" {
		return "it wrote nothing to stderr"
	}
	return strings.ToValidUTF8(text[max(0, len(text)-1000):], "")
}

// initialize opens the connection and checks that the engine is new enough for Handful.
func (a *acpTurn) initialize(ctx context.Context) error {
	params := map[string]any{
		"protocolVersion":    1,
		"clientInfo":         map[string]string{"name": "handful", "title": "Handful", "version": a.r.cfg.Version},
		"clientCapabilities": map[string]any{"fs": map[string]bool{"readTextFile": true, "writeTextFile": false}, "terminal": false},
	}
	var res struct {
		AgentCapabilities json.RawMessage `json:"agentCapabilities"`
		AgentInfo         struct {
			Version string `json:"version"`
		} `json:"agentInfo"`
	}
	if err := a.conn.call(ctx, "initialize", params, &res); err != nil {
		return err
	}
	version := res.AgentInfo.Version
	if !versionAtLeast(version, a.e.minVersion) {
		name := strings.TrimSpace(a.program + " " + version)
		return fmt.Errorf("%s is too old for Handful. Update it to %s or later, then try again.", name, a.e.minVersion) //nolint:staticcheck // the chat shows this sentence as it is
	}
	if !a.e.appendsPrompt(res.AgentCapabilities) {
		return fmt.Errorf("%s %s does not take Handful's instructions for the session. Update it, then try again.", a.program, version) //nolint:staticcheck // the chat shows this sentence as it is
	}
	return nil
}

// acpSetup is the engine's answer to a session setup.
type acpSetup struct {
	SessionID string `json:"sessionId"`
	Modes     struct {
		CurrentModeID string `json:"currentModeId"`
	} `json:"modes"`
	ConfigOptions []acpOption `json:"configOptions"`
}

// acpOption is one of a session's config options, such as its model.
type acpOption struct {
	ID           string `json:"id"`
	CurrentValue any    `json:"currentValue"`
	Options      []struct {
		Value string `json:"value"`
	} `json:"options"`
}

// acpServer is an MCP server of a session setup.
type acpServer struct {
	Type    string      `json:"type"`
	Name    string      `json:"name"`
	URL     string      `json:"url"`
	Headers []acpHeader `json:"headers"`
}

type acpHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// acpServers lists servers in ACP's form, by name.
func acpServers(servers map[string]mcpServer) []acpServer {
	list := make([]acpServer, 0, len(servers))
	for name, s := range servers {
		headers := make([]acpHeader, 0, len(s.Headers))
		for k, v := range s.Headers {
			headers = append(headers, acpHeader{Name: k, Value: v})
		}
		slices.SortFunc(headers, func(x, y acpHeader) int { return strings.Compare(x.Name, y.Name) })
		list = append(list, acpServer{Type: s.Type, Name: name, URL: s.URL, Headers: headers})
	}
	slices.SortFunc(list, func(x, y acpServer) int { return strings.Compare(x.Name, y.Name) })
	return list
}

// setup resumes the turn's stored session, or starts a new one when there is none or the engine
// can't resume it; a compaction runs only on the stored one. Every setup brings the MCP servers
// and Handful's instructions again: the engine keeps neither from an earlier process.
func (a *acpTurn) setup(ctx context.Context, run *claudeRun, servers []acpServer, instructions string) (acpSetup, error) {
	params := a.e.setupParams(instructions, a.root)
	params["cwd"], params["mcpServers"] = a.cwd, servers
	var res acpSetup
	if run.Resume {
		params["sessionId"] = run.SessionID
		err := a.conn.call(ctx, "session/resume", params, &res)
		var ae *acpError
		if !errors.As(err, &ae) || ae.needsSignIn() || a.t.Source == core.SourceCompact {
			a.session = run.SessionID
			return res, err
		}
		delete(params, "sessionId")
		if err := a.freshSession(ctx, ae.Message); err != nil {
			return acpSetup{}, err
		}
	}
	if err := a.conn.call(ctx, "session/new", params, &res); err != nil {
		return acpSetup{}, err
	}
	a.session, run.SessionID, run.Resume = res.SessionID, res.SessionID, false
	a.costKnown = true // a new session has cost nothing
	return res, a.r.saveSession(ctx, a.key, res.SessionID)
}

// freshSession tells the chat that the engine could not resume the stored session, for reason.
func (a *acpTurn) freshSession(ctx context.Context, reason string) error {
	text := fmt.Sprintf("Started a fresh session: %s could not resume the last one (%s).", a.e.name, truncate(reason, 300))
	_, err := a.r.svc.AppendEntry(ctx, a.t.Transcript(), core.KindEvent, a.t.ID, map[string]string{"type": "fresh-session", "text": text})
	return err
}

// configure sets the bot's own model and effort on the session; the engine forgets both on a
// resume. It returns the model the session runs. A model the engine refuses fails the turn as
// refused; an effort it refuses fails it with an error.
func (a *acpTurn) configure(ctx context.Context, flags runFlags, options []acpOption) (string, outcome, error) {
	if flags.model != "" {
		updated, reason, err := a.setOption(ctx, a.e.modelOption, flags.model, options)
		if err != nil || reason != "" {
			return "", outcome{resultError: true, modelNotFound: true, resultText: reason}, err
		}
		options = updated
	}
	if flags.effort != "" {
		updated, reason, err := a.setOption(ctx, a.e.effortOption, flags.effort, options)
		if err == nil && reason != "" {
			err = fmt.Errorf("%s couldn't use effort `%s` (%s): %s", a.e.name, flags.effort, sourcePhrase(core.SourceBot, a.e.name), reason)
		}
		if err != nil {
			return "", outcome{}, err
		}
		options = updated
	}
	model := optionValue(options, a.e.modelOption)
	if model != "" {
		rep := modelReport{requested: flags.model, id: model, mismatch: flags.model != "" && model != flags.model}
		a.r.noteModel(ctx, a.key, a.bot.Name, a.t.ID, rep, mismatchText(a.e.name, flags, model))
	}
	return model, outcome{}, nil
}

// setOption sets the session's config option id to value and returns the options after it. It
// returns why the engine refused the value, or "" when it took it.
func (a *acpTurn) setOption(ctx context.Context, id, value string, options []acpOption) ([]acpOption, string, error) {
	if offered := offeredValues(options, id); len(offered) > 0 && !slices.Contains(offered, value) {
		return nil, "it offers only " + strings.Join(offered, ", ") + ".", nil
	}
	var res struct {
		ConfigOptions []acpOption `json:"configOptions"`
	}
	err := a.conn.call(ctx, "session/set_config_option", map[string]string{"sessionId": a.session, "configId": id, "value": value}, &res)
	var ae *acpError
	if errors.As(err, &ae) && !ae.needsSignIn() {
		return nil, ae.Message, nil
	}
	return res.ConfigOptions, "", err
}

// offeredValues are the values that option id lists; none when the engine doesn't list them.
func offeredValues(options []acpOption, id string) []string {
	var values []string
	for _, o := range options {
		if o.ID != id {
			continue
		}
		for _, v := range o.Options {
			values = append(values, v.Value)
		}
	}
	if slices.Contains(values, "") {
		return nil
	}
	return values
}

// optionValue is the current value of option id; "" when the engine doesn't report one.
func optionValue(options []acpOption, id string) string {
	for _, o := range options {
		if v, ok := o.CurrentValue.(string); ok && o.ID == id {
			return v
		}
	}
	return ""
}

// acpUsage is the token use that a prompt's response reports. Its thoughtTokens are part of
// outputTokens.
type acpUsage struct {
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	CachedReadTokens  int64 `json:"cachedReadTokens"`
	CachedWriteTokens int64 `json:"cachedWriteTokens"`
}

// prompt sends the turn's message and waits for the engine to finish it. A stop sends
// session/cancel, and the engine then has stopWait to end the turn.
func (a *acpTurn) prompt(ctx context.Context, run *claudeRun) (*acpUsage, error) {
	blocks := []map[string]string{{"type": "text", "text": run.Prompt}}
	if run.Command != "" {
		blocks = append(blocks, map[string]string{"type": "text", "text": a.e.skillCommand(run.Command)})
	}
	a.conn.onCancel = func() {
		if err := a.conn.notify("session/cancel", map[string]string{"sessionId": a.session}); err != nil {
			a.r.log.Warn("send session/cancel", "turn", a.t.ID, "err", err)
		}
	}
	a.conn.grace = a.r.stopWait
	var res struct {
		Usage *acpUsage `json:"usage"`
	}
	err := a.conn.call(ctx, "session/prompt", map[string]any{"sessionId": a.session, "prompt": blocks}, &res)
	return res.Usage, err
}

// recordSpend records the turn's tokens under model, and its cost when the engine reports one.
func (a *acpTurn) recordSpend(ctx context.Context, model string, u *acpUsage) {
	if u == nil {
		return
	}
	if model == "" {
		model = a.e.name
	}
	spend := core.TurnSpend{Models: map[string]core.ModelSpend{model: {
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CachedReadTokens, CacheWriteTokens: u.CachedWriteTokens,
		CostUSD: max(0, a.cost-a.costBefore),
	}}}
	if err := a.r.svc.RecordTurnSpend(context.WithoutCancel(ctx), a.bot.ID, a.t.ID, spend); err != nil {
		a.r.log.Error("record turn spend", "turn", a.t.ID, "err", err)
	}
}

// handle takes the engine's message that came while a call of Handful's waited: a session
// update, or a request that Handful answers.
func (a *acpTurn) handle(ctx context.Context, m acpMessage) {
	if m.Method == "session/update" {
		a.update(ctx, m.Params)
		return
	}
	// A notification, or the response to a call that ended early, needs no answer.
	if m.Method == "" || len(m.ID) == 0 {
		return
	}
	result, failure := a.answerRequest(ctx, m)
	if err := a.conn.reply(m.ID, result, failure); err != nil {
		a.r.log.Warn("answer the engine", "turn", a.t.ID, "method", m.Method, "err", err)
	}
}

func (a *acpTurn) answerRequest(ctx context.Context, m acpMessage) (any, *acpError) {
	if m.Method == "session/request_permission" {
		return a.permission(ctx, m.Params)
	}
	if m.Method == "fs/read_text_file" {
		return a.readFile(m.Params)
	}
	return nil, &acpError{Code: -32601, Message: "Handful does not handle " + m.Method}
}

// acpToolCall is a tool call as a session update or a permission request shows it.
type acpToolCall struct {
	ID        string `json:"toolCallId"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Locations []struct {
		Path string `json:"path"`
	} `json:"locations"`
	RawInput  json.RawMessage  `json:"rawInput"`
	RawOutput json.RawMessage  `json:"rawOutput"`
	Content   []acpToolContent `json:"content"`
	// In is RawInput as the engine's input reads it.
	In acpInput `json:"-"`
	// MCPApproval marks a call that a permission request asks about as a call of an MCP tool.
	MCPApproval bool `json:"-"`
	Meta        struct {
		// IsMCPToolCall marks a call of an MCP tool, whose input names the server and the tool.
		IsMCPToolCall bool `json:"is_mcp_tool_call"`
		// TerminalOutputDelta is the next part of what the call's command printed.
		TerminalOutputDelta struct {
			Data string `json:"data"`
		} `json:"terminal_output_delta"`
	} `json:"_meta"`
}

// acpToolContent is one part of a tool call's content: text ("content") or a file change ("diff").
type acpToolContent struct {
	Type    string `json:"type"`
	Content struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Path    string  `json:"path"`
	OldText *string `json:"oldText"`
	NewText string  `json:"newText"`
}

// acpInput is what a tool call's raw input says, in the engine's own field names.
type acpInput struct {
	// MCP is the MCP tool that the call calls; its Server is empty for any other call.
	MCP acpMCPCall
	// Command is the command line of a call that runs one.
	Command string
	// Summary is the engine's own line for the call.
	Summary string
	// Content is the content of a file that the call writes.
	Content string
}

// acpMCPCall is a call of tool Tool of MCP server Server.
type acpMCPCall struct {
	Server, Tool string
	Arguments    json.RawMessage
}

// handfuls reports whether tc calls a tool of Handful's MCP server.
func (tc acpToolCall) handfuls() bool {
	return tc.In.MCP.Server == mcpServerName
}

// update records a session update: the agent's text, its tool calls as activity rows, the commands
// it lists and the session's cost.
func (a *acpTurn) update(ctx context.Context, params json.RawMessage) {
	var p struct {
		Update json.RawMessage `json:"update"`
	}
	var u struct {
		SessionUpdate string `json:"sessionUpdate"`
	}
	if json.Unmarshal(params, &p) != nil || json.Unmarshal(p.Update, &u) != nil {
		return
	}
	switch u.SessionUpdate {
	case "agent_message_chunk":
		a.answerChunk(p.Update)
		return
	case "available_commands_update":
		a.commands(p.Update)
		return
	case "usage_update":
		a.sessionCost(p.Update)
		return
	}
	var tc acpToolCall
	if !strings.HasPrefix(u.SessionUpdate, "tool_call") || json.Unmarshal(p.Update, &tc) != nil {
		return
	}
	if u.SessionUpdate == "tool_call" {
		a.answer.Reset()
		a.calls[tc.ID] = tc
	}
	if d := tc.Meta.TerminalOutputDelta.Data; d != "" && len(a.terminal[tc.ID]) <= maxActivityText {
		a.terminal[tc.ID] += d
	}
	a.toolActivity(ctx, a.known(tc))
}

// answerChunk adds the text of an agent_message_chunk update to the turn's answer.
func (a *acpTurn) answerChunk(update json.RawMessage) {
	var u struct {
		Content struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(update, &u) == nil && u.Content.Type == "text" {
		a.answer.WriteString(u.Content.Text)
	}
}

// commands records whether the commands that update lists hold "compact".
func (a *acpTurn) commands(update json.RawMessage) {
	var u struct {
		Commands []struct {
			Name string `json:"name"`
		} `json:"availableCommands"`
	}
	if json.Unmarshal(update, &u) != nil {
		return
	}
	a.compacts = false
	for _, c := range u.Commands {
		a.compacts = a.compacts || c.Name == "compact"
	}
	a.r.noteCompacts(a.bot.Engine, a.compacts)
}

// sessionCost records the cost that a usage_update reports: that of the whole session so far. For
// a resumed session, the first report is taken as the cost before the turn, so a turn never
// counts what earlier turns cost. An engine must send that report after session/resume and before
// the prompt: one that reports the cost only at the end records 0 for every resumed turn.
func (a *acpTurn) sessionCost(update json.RawMessage) {
	var u struct {
		Cost *struct {
			Amount   float64 `json:"amount"`
			Currency string  `json:"currency"`
		} `json:"cost"`
	}
	if json.Unmarshal(update, &u) != nil || u.Cost == nil || u.Cost.Currency != "USD" {
		return
	}
	a.cost = u.Cost.Amount
	if !a.costKnown {
		a.costBefore, a.costKnown = a.cost, true
	}
}

// toolActivity records tool call tc as an activity row, or updates its row. Handful's own tools
// make their own entries.
func (a *acpTurn) toolActivity(ctx context.Context, tc acpToolCall) {
	if tc.handfuls() {
		return
	}
	// An MCP call, and a call with no tool name, is named as its card would be.
	tool, _ := cardForm(tc)
	if tc.In.MCP.Server == "" {
		tool = cmp.Or(tc.Name, tool, tc.Title)
	}
	body := activityBody{Bot: a.act.botName, Tool: tool, Summary: activitySummary(tc), Status: activityStatus(tc.Status)}
	if body.Status != "running" {
		body.Output = truncate(cmp.Or(a.terminal[tc.ID], tc.output()), maxActivityText)
	}
	prev, ok := a.act.entries[tc.ID]
	if !ok {
		a.act.start(ctx, tc.ID, body)
		return
	}
	// An update may leave out what did not change.
	body.Tool, body.Summary = cmp.Or(body.Tool, prev.Tool), cmp.Or(body.Summary, prev.Summary)
	if body != prev {
		a.act.update(ctx, tc.ID, body)
	}
}

func activityStatus(status string) string {
	if status == "completed" {
		return "done"
	}
	if status == "failed" {
		return "error"
	}
	return "running"
}

// activitySummary is a tool call's line in its activity row.
func activitySummary(tc acpToolCall) string {
	if tool, input := cardForm(tc); tool != tc.Name {
		if summary := summarizeToolUse(tool, input); summary != "" {
			return summary
		}
	}
	return truncate(cmp.Or(tc.In.Summary, tc.Title), 200)
}

// output is the text that a finished tool call returned.
func (tc acpToolCall) output() string {
	var parts []string
	for _, c := range tc.Content {
		if c.Type == "content" && c.Content.Type == "text" {
			parts = append(parts, c.Content.Text)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	var text string
	if json.Unmarshal(tc.RawOutput, &text) == nil {
		return text
	}
	return string(tc.RawOutput)
}

// paths are the files and folders that tool call tc names: its locations and the path and
// directory fields of its input, in the order of their names.
func (tc acpToolCall) paths() []string {
	var paths []string
	for _, l := range tc.Locations {
		paths = append(paths, l.Path)
	}
	var in map[string]any
	if json.Unmarshal(tc.RawInput, &in) != nil {
		in = nil
	}
	for _, k := range slices.Sorted(maps.Keys(in)) {
		name := strings.ToLower(k)
		if s, ok := in[k].(string); ok && (strings.HasSuffix(name, "path") || strings.HasSuffix(name, "directory")) {
			paths = append(paths, s)
		}
	}
	return slices.DeleteFunc(paths, func(p string) bool { return p == "" })
}

// diff is the file change that tool call tc shows; nil for none.
func (tc acpToolCall) diff() *acpToolContent {
	for i, c := range tc.Content {
		if c.Type == "diff" {
			return &tc.Content[i]
		}
	}
	return nil
}

// cardForm is tool call tc as Handful's approval card and the reviewer rule know it: a read as
// Read, a command as Bash, a file change as Edit or Write, and any other call by its own name. An
// MCP call whose server is not known has no name, whatever its kind.
func cardForm(tc acpToolCall) (string, json.RawMessage) {
	if c := tc.In.MCP; c.Server != "" {
		// A connector's tool, under the name that the grants of Claude Code bots use.
		if len(c.Arguments) == 0 {
			c.Arguments = json.RawMessage("{}")
		}
		return "mcp__" + c.Server + "__" + c.Tool, c.Arguments
	}
	if tc.MCPApproval {
		return "", tc.RawInput
	}
	// Codex gives a command that it takes for a read or a search that kind.
	if tc.Kind == "execute" || tc.In.Command != "" {
		return "Bash", mustJSON(map[string]string{"command": cmp.Or(tc.In.Command, tc.Title), "description": tc.In.Summary})
	}
	file := cmp.Or(tc.paths()...)
	if tc.Kind == "read" || tc.Kind == "search" {
		return "Read", mustJSON(map[string]string{"file_path": file})
	}
	if tc.Kind == "edit" || tc.Kind == "delete" || tc.Kind == "move" {
		return fileChangeCard(tc, file)
	}
	return tc.Name, tc.RawInput
}

// fileChangeCard is a file change as Edit, when the engine shows the text it replaces, or else
// as Write with the file's new content.
func fileChangeCard(tc acpToolCall, file string) (string, json.RawMessage) {
	d := tc.diff()
	if d != nil && d.OldText != nil {
		return "Edit", mustJSON(map[string]string{"file_path": cmp.Or(d.Path, file), "old_string": *d.OldText, "new_string": d.NewText})
	}
	content := tc.In.Content
	if d != nil {
		file, content = cmp.Or(d.Path, file), d.NewText
	}
	return "Write", mustJSON(map[string]string{"file_path": file, "content": content})
}

// mustJSON encodes v, whose type always encodes.
func mustJSON(v map[string]string) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

type acpPermission struct {
	ToolCall acpToolCall `json:"toolCall"`
	Options  []struct {
		OptionID string `json:"optionId"`
		Kind     string `json:"kind"`
	} `json:"options"`
	Meta struct {
		IsMCPToolApproval bool `json:"is_mcp_tool_approval"`
	} `json:"_meta"`
}

// permission answers the engine's request to run a tool call, with a once option only: an
// "always" answer is the user's grant, which Handful keeps itself.
func (a *acpTurn) permission(ctx context.Context, params json.RawMessage) (any, *acpError) {
	var p acpPermission
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &acpError{Code: -32602, Message: "Handful could not read the permission request: " + err.Error()}
	}
	p.ToolCall.MCPApproval = p.Meta.IsMCPToolApproval
	// A request can be the first to show its call, and later updates name the call by id alone.
	if _, ok := a.calls[p.ToolCall.ID]; !ok {
		a.calls[p.ToolCall.ID] = p.ToolCall
	}
	allow, err := a.permits(ctx, a.known(p.ToolCall))
	select {
	case <-ctx.Done():
		return acpCancelled, nil
	default:
	}
	if err != nil {
		a.r.log.Error("decide on a tool call", "turn", a.t.ID, "tool", p.ToolCall.Name, "err", err)
	}
	want := "reject_once"
	if allow && err == nil {
		want = "allow_once"
	}
	for _, o := range p.Options {
		if o.Kind == want {
			return map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": o.OptionID}}, nil
		}
	}
	return acpCancelled, nil
}

// known is tool call tc, of an update or a permission request, with what its tool_call update
// showed and tc leaves out, and its input read.
func (a *acpTurn) known(tc acpToolCall) acpToolCall {
	tc = a.merged(tc)
	tc.In = a.e.input(tc)
	return tc
}

// merged is tc with what its tool_call update showed and tc leaves out.
func (a *acpTurn) merged(tc acpToolCall) acpToolCall {
	start, ok := a.calls[tc.ID]
	if !ok {
		return tc
	}
	start.MCPApproval = start.MCPApproval || tc.MCPApproval
	start.Kind, start.Title, start.Status = cmp.Or(tc.Kind, start.Kind), cmp.Or(tc.Title, start.Title), cmp.Or(tc.Status, start.Status)
	if len(tc.RawInput) > 0 {
		start.RawInput = tc.RawInput
	}
	if len(tc.Locations) > 0 {
		start.Locations = tc.Locations
	}
	if len(tc.Content) > 0 {
		start.Content = tc.Content
	}
	if len(tc.RawOutput) > 0 {
		start.RawOutput = tc.RawOutput
	}
	return start
}

// permits decides on tool call tc. Handful's own tools need no card. On an engine that asks to
// read, a read or a search needs none either when it names what it reads, and is refused when it
// can reach Handful's secrets.
// A call with no tool name, such as a question from an MCP server, is refused: a card for it would
// not say what it allows. Any other call goes to the user's card, under the reviewer rule and the
// user's grants.
func (a *acpTurn) permits(ctx context.Context, tc acpToolCall) (bool, error) {
	if tc.handfuls() {
		return true, nil
	}
	if a.e.asksToRead && (tc.Kind == "read" || tc.Kind == "search") {
		paths := tc.paths()
		if slices.ContainsFunc(paths, a.secret) {
			return false, nil
		}
		// Whether the engine expands "~" is its own choice, so such a path names no known file.
		home := slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(p, "~") })
		if len(paths) > 0 && !home {
			return true, nil
		}
	}
	tool, input := cardForm(tc)
	if tool == "" {
		return false, nil
	}
	allow, _, err := tools{svc: a.r.svc}.decide(ctx, a.rc, tool, input)
	return allow, err
}

// secret reports whether file, absolute or relative to the turn's working folder, is one of
// handfulSecrets or a folder that can hold one.
func (a *acpTurn) secret(file string) bool {
	return secretPath(a.r.svc.DataDir(), a.cwd, file)
}

// readFile answers fs/read_text_file: the file's text, from line (1-based) for at most limit
// lines when they are set. Handful's secrets are refused.
func (a *acpTurn) readFile(params json.RawMessage) (any, *acpError) {
	var p struct {
		Path  string `json:"path"`
		Line  int    `json:"line"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &acpError{Code: -32602, Message: "Handful could not read the request: " + err.Error()}
	}
	if a.secret(p.Path) {
		return nil, &acpError{Code: -32603, Message: "Handful does not let bots read " + p.Path + ": it holds Handful's secrets."}
	}
	file := p.Path
	if !filepath.IsAbs(file) {
		file = filepath.Join(a.cwd, file)
	}
	text, err := readText(file)
	if err != nil {
		return nil, &acpError{Code: -32603, Message: err.Error()}
	}
	return map[string]string{"content": lineRange(text, p.Line, p.Limit)}, nil
}

// readText reads a file of at most maxEngineRead bytes.
func readText(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxEngineRead+1))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", file, err)
	}
	if len(data) > maxEngineRead {
		return "", fmt.Errorf("%s is larger than %d MiB", file, maxEngineRead>>20)
	}
	return string(data), nil
}

// lineRange is limit lines of text from line, 1-based; 0 for either means from the start or to
// the end.
func lineRange(text string, line, limit int) string {
	lines := strings.SplitAfter(text, "\n")
	start := min(max(line-1, 0), len(lines))
	end := len(lines)
	if limit > 0 {
		end = min(start+limit, end)
	}
	return strings.Join(lines[start:end], "")
}

// secretPath reports whether file, absolute or relative to cwd, is one of handfulSecrets in
// dataDir or a folder that can hold one, by its path or by the real path it links to.
func secretPath(dataDir, cwd, file string) bool {
	if !filepath.IsAbs(file) {
		// Not filepath.Join: it removes "link/.." before EvalSymlinks can follow the link.
		file = cwd + string(filepath.Separator) + file
	}
	files := []string{filepath.Clean(file)}
	if real, err := filepath.EvalSymlinks(file); err == nil {
		files = append(files, real)
	}
	roots := []string{absolute(dataDir)}
	if real, err := filepath.EvalSymlinks(dataDir); err == nil {
		// macOS also shows its data volume here, with no link that EvalSymlinks could follow.
		roots = append(roots, real, filepath.Join("/System/Volumes/Data", real))
	}
	for _, f := range files {
		// macOS opens any file under /.vol, /.nofollow and /.resolve too.
		if strings.HasPrefix(f, "/.") {
			return true
		}
		for _, root := range roots {
			rel, err := filepath.Rel(foldCase(root), foldCase(f))
			if err == nil && reachesSecret(filepath.ToSlash(rel)) {
				return true
			}
		}
	}
	return false
}

// foldCase maps names that a case-insensitive disk takes for the same file to one name.
// Lowercase alone leaves letters such as "ſ", whose uppercase is "S".
func foldCase(name string) string {
	return strings.ToLower(strings.ToUpper(name))
}

// reachesSecret reports whether rel, a path relative to the data folder with its case folded, is
// one of handfulSecrets, is below one, or is a folder that can hold one: the data folder, a
// folder above it, or the start of a pattern. "*" stays in one folder.
func reachesSecret(rel string) bool {
	if strings.Trim(rel, "./") == "" {
		return true
	}
	parts := strings.Split(rel, "/")
	return slices.ContainsFunc(handfulSecrets, func(pattern string) bool {
		for i, name := range strings.Split(strings.TrimSuffix(pattern, "/**"), "/") {
			if i == len(parts) {
				return true
			}
			if ok, _ := path.Match(name, parts[i]); !ok {
				return false
			}
		}
		return true
	})
}

// engineFolder is the Handful-owned folder of one turn's engine files: its .agents/skills holds
// the bot's skills.
func (r *Runner) engineFolder(botID, turnID string) string {
	return filepath.Join(r.botFolder(botID), "engine", turnID)
}

// engineHome is the absolute path of engine e's own folder for the bot: one folder per bot, so
// that a bot's engine never opens another bot's sessions.
func (r *Runner) engineHome(e acpEngine, botID string) string {
	return filepath.Join(r.botFolder(botID), e.home)
}

// botFolder is the absolute path of the bot's folder in the data folder, which goes when the bot
// does.
func (r *Runner) botFolder(botID string) string {
	return absolute(filepath.Dir(r.svc.BotConfigDir(botID)))
}

func (r *Runner) removeEngineFolder(root string) {
	if err := os.RemoveAll(root); err != nil {
		r.log.Warn("remove the engine folder", "path", root, "err", err)
	}
}

// copySkills copies the skills that the bot uses into root's .agents/skills: its own skills and
// the shared ones that none of its own replaces. The engine does not follow links there.
func (r *Runner) copySkills(ctx context.Context, botID, root string) error {
	skills, err := r.svc.ListSkills(ctx, botID)
	if err != nil {
		return err
	}
	dst := filepath.Join(root, ".agents", "skills")
	for _, s := range skills {
		if s.Replaced {
			continue
		}
		src := filepath.Join(r.svc.SkillsDir(), s.ID)
		if s.Layer == core.LayerBot {
			src = filepath.Join(r.svc.BotConfigDir(botID), "skills", s.ID)
		}
		if err := os.CopyFS(filepath.Join(dst, s.ID), os.DirFS(src)); err != nil {
			return fmt.Errorf("copy the skill %s for the engine: %w", s.ID, err)
		}
	}
	return nil
}

// engineInstructions is the text that a session setup appends to the engine's system prompt:
// Handful's system prompt, then the bot's standing instructions and the user's instructions for
// every bot, which the engine does not load itself.
func (r *Runner) engineInstructions(botID, system string) (string, error) {
	dataDir := absolute(r.svc.DataDir())
	files := []string{r.svc.InstructionsFile(botID), filepath.Join(dataDir, "CLAUDE.md"), filepath.Join(dataDir, "AGENTS.md")}
	parts := []string{system}
	for _, file := range files {
		ok, err := holdsText(file)
		if err != nil {
			return "", fmt.Errorf("read the instructions %s: %w", file, err)
		}
		if !ok {
			continue
		}
		text, err := readText(file)
		if err != nil {
			return "", fmt.Errorf("read the instructions %s: %w", file, err)
		}
		if len(text) > maxEngineInstructions {
			text = strings.ToValidUTF8(text[:maxEngineInstructions], "") + "\n[Handful cut this file at 64 KiB.]"
		}
		parts = append(parts, fmt.Sprintf("Contents of %s:\n\n%s", file, text))
	}
	return strings.Join(parts, "\n\n"), nil
}

// acpProcess is an engine's program, started for one turn.
type acpProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	in     chan acpMessage
	done   chan struct{}
	read   sync.WaitGroup
	stderr *limitedBuffer
	kill   context.CancelFunc
}

// startACP starts engine e's program in cwd for one turn of the bot. skillsRoot holds the bot's
// skills.
func (r *Runner) startACP(e acpEngine, botID, cwd, skillsRoot string) (*acpProcess, error) {
	home := r.engineHome(e, botID)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, fmt.Errorf("create the folder of %s: %w", e.name, err)
	}
	program := e.program(r.cfg)
	env, err := r.environ(), error(nil)
	if e.launch != nil {
		env, err = e.launch(r, home, env)
	}
	var p *acpProcess
	if err == nil {
		p, err = r.startProgram(program, e.args(skillsRoot, home), cwd, env)
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf(e.notFound, program)
	}
	return p, err
}

// startProgram starts program with args in cwd and env, and reads its messages, a line each.
func (r *Runner) startProgram(program string, args []string, cwd string, env []string) (*acpProcess, error) {
	ctx, kill := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = processWaitDelay
	p := &acpProcess{cmd: cmd, in: make(chan acpMessage), done: make(chan struct{}), stderr: &limitedBuffer{}, kill: kill}
	cmd.Stderr = p.stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		kill()
		return nil, fmt.Errorf("open the stdin of %s: %w", program, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		kill()
		return nil, fmt.Errorf("open the stdout of %s: %w", program, err)
	}
	if err := cmd.Start(); err != nil {
		kill()
		return nil, fmt.Errorf("start %s: %w", program, err)
	}
	// The record lets the next server end this process group if this one crashes.
	r.recordProcess(cmd.Process.Pid)
	p.stdin = stdin
	p.read.Go(func() { readACP(stdout, p.in, p.done) })
	return p, nil
}

// stopACP ends the program of p and waits for it. The engine keeps the session on disk, so the
// next turn resumes it.
func (r *Runner) stopACP(p *acpProcess) {
	close(p.done)
	p.kill()
	// The turn has its outcome already; the stop itself ends the program with an error.
	_ = p.cmd.Wait()
	p.read.Wait()
	r.forgetProcess(p.cmd.Process.Pid)
}
