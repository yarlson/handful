package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"handful/internal/core"
)

// acpEngine is an engine that Handful runs over ACP (acp.go): how its program starts, what its
// session setup needs, and the texts that name it.
type acpEngine struct {
	name    string // as the chat names it
	program func(Config) string
	// home is the engine's own folder in the bot's folder, one of handfulSecrets: the engine
	// keeps its settings and sessions there.
	home string
	// args are the program's arguments; skillsRoot is the folder whose .agents/skills holds the
	// bot's skills, and home the absolute path of the engine's folder.
	args       func(skillsRoot, home string) []string
	minVersion string
	// appendsPrompt reports whether initialize's agentCapabilities let a session setup append
	// to the engine's system prompt and add skillsRoot; setupParams are the setup's params that
	// do both.
	appendsPrompt func(capabilities json.RawMessage) bool
	setupParams   func(instructions, skillsRoot string) map[string]any
	// asksToRead reports whether the engine asks before it only reads. Another engine's request
	// about a read is for a command that wants more than the engine's limits allow.
	asksToRead bool
	// input reads a tool call's raw input.
	input func(tc acpToolCall) acpInput
	// launch, when set, prepares the program's start in home and returns its environment for
	// env; confirm, when set, checks the engine's setup before the session starts.
	launch  func(r *Runner, home string, env []string) ([]string, error)
	confirm func(a *acpTurn, ctx context.Context, env []string) error
	// mode is the only session mode a turn runs in: the engine asks before it acts.
	mode string
	// modelOption and effortOption are the ids of the session config options of the model and
	// the effort.
	modelOption, effortOption string
	// skillPrefix starts the command that runs a skill, where the user types "/".
	skillPrefix string
	// notFound, signedOut and modeNotPinned are the turn's failure texts: %s is the program;
	// %[1]s the home and %[2]s the engine's own text; and the mode or setting that differs.
	notFound, signedOut, modeNotPinned string
	prompt                             enginePrompt
}

// skillCommand is the user's "/<skill> <text>" in the form that runs the skill on e.
func (e acpEngine) skillCommand(command string) string {
	return e.skillPrefix + strings.TrimPrefix(command, "/")
}

// acpEngines are the engines that run over ACP, by engine id.
var acpEngines = map[string]acpEngine{core.EngineAntigravity: antigravity, core.EngineCodex: codex}

var antigravity = acpEngine{
	name:    "Antigravity",
	program: func(c Config) string { return c.AgyPath },
	home:    "antigravity",
	// agy finds skills in .agents/skills under the working folder and each added folder.
	args: func(skillsRoot, home string) []string {
		return []string{"acp", "--add-dir", skillsRoot, "--gemini-dir", home}
	},
	minVersion: "1.5.1",
	appendsPrompt: func(capabilities json.RawMessage) bool {
		var c struct {
			Meta struct {
				Antigravity struct {
					SystemPrompt struct {
						Append bool `json:"append"`
					} `json:"systemPrompt"`
				} `json:"antigravity"`
			} `json:"_meta"`
		}
		return json.Unmarshal(capabilities, &c) == nil && c.Meta.Antigravity.SystemPrompt.Append
	},
	setupParams: func(instructions, _ string) map[string]any {
		return map[string]any{"_meta": map[string]any{"antigravity": map[string]any{"systemPrompt": map[string]string{"append": instructions}}}}
	},
	asksToRead:    true,
	input:         antigravityInput,
	mode:          "default",
	modelOption:   "model",
	effortOption:  "thought_level",
	skillPrefix:   "/",
	notFound:      "Antigravity is not installed: Handful could not find the program '%s'. Install the Antigravity CLI, sign in to it in a terminal, then try again, or switch this bot's engine in its Settings.",
	signedOut:     "This bot is not signed in to Antigravity. Run agy in a terminal and sign in, then try again. With a Gemini API key, set modelProvider to gemini in %[1]s/antigravity-cli/settings.json and set GEMINI_API_KEY in the environment that starts Handful. Antigravity said: %[2]s",
	modeNotPinned: "Handful stopped this turn: Antigravity did not start in a mode that asks you before it changes files or uses the network. Antigravity reported %s.",
	prompt: enginePrompt{
		instructionFiles: "Antigravity loads AGENTS.md and GEMINI.md from your working directory and its parent folders; when you work in a repository elsewhere, read its CLAUDE.md and AGENTS.md first.",
		standing:         "Your standing instructions (your profile description) are the file %s, which Handful gives you in every turn. When it is empty or missing, learn what the user wants and save them with update_profile.",
		renamedTools:     acpRenamedTools,
		longCommands:     acpLongCommands,
	},
}

// antigravityMCPCall is the name of the tool through which agy 1.5.29 and later calls every MCP
// tool; its input names the server.
const antigravityMCPCall = "call_mcp_tool"

// antigravityInput reads a tool call of agy. agy calls an MCP tool through antigravityMCPCall,
// and before 1.5.29 called a tool of Handful's server mcp_handful_<tool>.
func antigravityInput(tc acpToolCall) acpInput {
	var read acpInput
	if tool, ok := strings.CutPrefix(tc.Name, "mcp_"+mcpServerName+"_"); ok {
		read.MCP = acpMCPCall{Server: mcpServerName, Tool: tool}
	}
	var in struct {
		ServerName  string          `json:"ServerName"`
		ToolName    string          `json:"ToolName"`
		Arguments   json.RawMessage `json:"Arguments"`
		CommandLine string          `json:"CommandLine"`
		ToolSummary string          `json:"toolSummary"`
		Content     string          `json:"Content"`
	}
	if json.Unmarshal(tc.RawInput, &in) != nil {
		return read
	}
	read.Command, read.Summary, read.Content = in.CommandLine, in.ToolSummary, in.Content
	if tc.Name == antigravityMCPCall && in.ServerName != "" && in.ToolName != "" {
		read.MCP = acpMCPCall{Server: in.ServerName, Tool: in.ToolName, Arguments: in.Arguments}
	}
	return read
}

// versionAtLeast reports whether the dotted version v is min or later. A version that is not
// dotted numbers counts as older.
func versionAtLeast(v, min string) bool {
	have, want := versionParts(v), versionParts(min)
	if have == nil {
		return false
	}
	// A part that v leaves out is 0.
	have = append(have, make([]int, len(want))...)
	return slices.Compare(have[:len(want)], want) >= 0
}

// versionParts returns the numbers of a version such as "1.5.23" or "1.5.23-beta", or nil when
// v does not start with one.
func versionParts(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	rest := strings.TrimLeft(v, ".0123456789")
	fields := strings.Split(strings.TrimSuffix(v, rest), ".")
	parts := make([]int, len(fields))
	for i, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil {
			return nil
		}
		parts[i] = n
	}
	return parts
}
