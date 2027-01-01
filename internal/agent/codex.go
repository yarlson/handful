package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// codexProfile is the id of Handful's Codex permission profile: read-only, no network, approvals
// by the user, and no access to handfulSecrets.
const codexProfile = "handful"

// codexMode is the session mode of codexProfile, "permission-profile:<id>".
const codexMode = "permission-profile:handful"

var codex = acpEngine{
	name:    "Codex",
	program: func(c Config) string { return c.CodexAcpPath },
	home:    "codex",
	args:    func(string, string) []string { return nil },
	// 2.13.0 is the first codex-acp that keeps INITIAL_AGENT_MODE on a resumed session.
	minVersion: "2.13.0",
	appendsPrompt: func(capabilities json.RawMessage) bool {
		var c struct {
			SessionCapabilities struct {
				SystemPrompt          json.RawMessage `json:"systemPrompt"`
				AdditionalDirectories json.RawMessage `json:"additionalDirectories"`
			} `json:"sessionCapabilities"`
		}
		return json.Unmarshal(capabilities, &c) == nil && c.SessionCapabilities.SystemPrompt != nil && c.SessionCapabilities.AdditionalDirectories != nil
	},
	// Codex finds skills in .agents/skills under the working folder and each additional folder.
	setupParams: func(instructions, skillsRoot string) map[string]any {
		return map[string]any{
			"systemPrompt":          map[string]any{"mode": "append", "content": []map[string]string{{"type": "text", "text": instructions}}},
			"additionalDirectories": []string{skillsRoot},
		}
	},
	input:         codexInput,
	launch:        (*Runner).launchCodex,
	confirm:       (*acpTurn).confirmCodexProfile,
	mode:          codexMode,
	modelOption:   "model",
	effortOption:  "reasoning_effort",
	skillPrefix:   "$",
	notFound:      "Codex is not set up: Handful could not find the program '%s'. Install it with npm install -g @agentclientprotocol/codex-acp, sign in with codex login, then try again, or switch this bot's engine in its Settings.",
	signedOut:     "This bot is not signed in to Codex. Run codex login in a terminal, then try again. With an API key, run printenv OPENAI_API_KEY | codex login --with-api-key. Bots can't use a login that Codex keeps in the keychain: if yours is there, set cli_auth_credentials_store = \"file\" in ~/.codex/config.toml and run codex login again. Codex said: %[2]s",
	modeNotPinned: "Handful stopped this turn: Codex did not start in Handful's permission profile, which asks you before it changes files or uses the network and keeps Handful's secret files unreadable. Codex reported: %s. Check the sandbox, approval and permission settings in your Codex config in ~/.codex, or switch this bot's engine in its Settings.",
	prompt: enginePrompt{
		instructionFiles: "Codex loads AGENTS.md from ~/.codex and from the repository root down to your working directory; when you work in a repository elsewhere, read its CLAUDE.md and AGENTS.md first.",
		standing:         antigravity.prompt.standing,
		renamedTools:     acpRenamedTools,
		longCommands:     acpLongCommands,
		commandAccess:    "- A command has no network and can't write files until the user allows it. Ask with sandbox_permissions \"with_additional_permissions\", and name in additional_permissions all that the command needs: network.enabled, and in file_system.write each folder it writes to. To write to a Git repository, name its .git folder too. A command with \"require_escalated\" can write files but still has no network.\n",
	},
}

// codexLauncher is the name of the program in the bot's Codex folder that codex-acp starts as
// Codex (CODEX_PATH): the Codex that codex-acp brings, with Handful's profile in its settings.
const codexLauncher = "codex"

// codexSessionConfig is the CODEX_CONFIG of codex-acp, which gives it to each session. codex-acp
// sends a features table of its own, and that one takes the place of the launcher's features.
const codexSessionConfig = `{"features":{"exec_permission_approvals":true,"write_stdin_approval":true}}`

// launchCodex writes the bot's Codex launcher in home and returns env for codex-acp: it starts
// the launcher in Handful's profile, on the bot's own Codex home. The user's CODEX_CONFIG goes, since
// codex-acp gives it to each session after the launcher's settings.
func (r *Runner) launchCodex(home string, env []string) ([]string, error) {
	program, err := exec.LookPath(r.cfg.CodexAcpPath)
	if err != nil {
		return nil, err
	}
	bundled, err := bundledCodex(program)
	if err != nil {
		return nil, err
	}
	flags, err := codexProfileFlags(r.svc.DataDir())
	if err != nil {
		return nil, err
	}
	// codex-acp runs its own Codex as node <bin/codex.js>; the launcher does the same.
	var script strings.Builder
	script.WriteString("#!/bin/sh\nexec node " + shellQuote(bundled) + ` "$@"`)
	for _, f := range flags {
		script.WriteString(" -c " + shellQuote(f))
	}
	launcher := filepath.Join(home, codexLauncher)
	if err := replaceFile(launcher, script.String()+"\n"); err != nil {
		return nil, fmt.Errorf("write the Codex launcher %s: %w", launcher, err)
	}
	codexHome, err := r.codexHome(filepath.Dir(home), env)
	if err != nil {
		return nil, err
	}
	env = slices.DeleteFunc(env, func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return name == "CODEX_CONFIG" || name == "CODEX_PATH" || name == "INITIAL_AGENT_MODE" || name == envCodexHome
	})
	return append(env, "CODEX_PATH="+launcher, "INITIAL_AGENT_MODE="+codexMode, "CODEX_CONFIG="+codexSessionConfig, envCodexHome+"="+codexHome), nil
}

// replaceFile puts an executable file with text at file in one step: another turn of the bot may
// start the file meanwhile.
func replaceFile(file, text string) error {
	f, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(text)
	err = cmp.Or(err, f.Chmod(0o700), f.Close())
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

// bundledCodex is the Codex that codex-acp at program runs: the bin/codex.js of the @openai/codex
// package that Node finds from codex-acp's own file, in the nearest node_modules folder above it.
func bundledCodex(program string) (string, error) {
	real, err := filepath.EvalSymlinks(program)
	if err != nil {
		return "", err
	}
	for dir := filepath.Dir(real); ; dir = filepath.Dir(dir) {
		file := filepath.Join(dir, "node_modules", "@openai", "codex", "bin", "codex.js")
		_, err := os.Stat(file)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if filepath.Dir(dir) == dir {
			return "", fmt.Errorf("Codex is not set up: Handful could not find the Codex that %s brings (@openai/codex in a node_modules folder above it). Handful needs the codex-acp that npm install -g @agentclientprotocol/codex-acp installs. If yours starts through a version manager, set Codex ACP adapter in Handful's Settings to the full path of the installed program. Then try again, or switch this bot's engine in its Settings.", real) //nolint:staticcheck // the chat shows this sentence as it is
		}
	}
}

// codexProfileFlags are the -c settings that define Handful's profile and make it the one that
// Codex uses, for the data folder dataDir. They win over every Codex config file.
//
// A command that the user allows keeps the profile's network and deny entries, so it gets network
// access only when it asks for it by name (exec_permission_approvals), and typing into such a
// command while it runs asks too (write_stdin_approval). Codex would show its warning about the
// first feature, which is in development, as the bot's words.
func codexProfileFlags(dataDir string) ([]string, error) {
	denied, err := codexDenied(dataDir)
	if err != nil {
		return nil, err
	}
	entries := make([]string, len(denied))
	for i, p := range denied {
		entries[i] = tomlString(p) + `="deny"`
	}
	profile := "permissions." + codexProfile + "."
	return []string{
		profile + `description="Handful bot profile"`,
		profile + `extends=":read-only"`,
		profile + "network.enabled=false",
		profile + "filesystem={" + strings.Join(entries, ",") + "}",
		"default_permissions=" + tomlString(codexProfile),
		`approval_policy="on-request"`,
		`approvals_reviewer="user"`,
		"features.exec_permission_approvals=true",
		"features.write_stdin_approval=true",
		"suppress_unstable_features_warning=true",
		// A login that Codex renews must go to the user's own auth.json, not to a keychain entry of the bot's.
		`cli_auth_credentials_store="file"`,
	}, nil
}

// codexDenied are the paths of handfulSecrets in dataDir, under its path and its real path, as
// Codex deny entries: a folder's entry covers what it holds, and "*" is a pattern.
func codexDenied(dataDir string) ([]string, error) {
	roots := []string{absolute(dataDir)}
	if real, err := filepath.EvalSymlinks(dataDir); err == nil && real != roots[0] {
		roots = append(roots, real)
	}
	var denied []string
	for _, root := range roots {
		// A deny entry is a pattern, and its text must be the folder's exact name.
		if !utf8.ValidString(root) || strings.ContainsAny(root, "*?[]{}") {
			return nil, fmt.Errorf("Handful can't keep Codex out of its secret files: the data folder %q has a name that a Codex permission entry can't hold. Move the data folder, or switch this bot's engine in its Settings.", root) //nolint:staticcheck // the chat shows this sentence as it is
		}
		for _, p := range handfulSecrets {
			denied = append(denied, filepath.Join(root, strings.TrimSuffix(p, "/**")))
		}
	}
	return denied, nil
}

// tomlString is s as a TOML basic string. JSON's string escapes are all TOML escapes too.
func tomlString(s string) string {
	data, err := json.Marshal(s)
	if err != nil {
		panic(err) // a string always encodes
	}
	return string(data)
}

// shellQuote is s as one word of a sh command line.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// codexProjectSettings is the failure text of a turn whose folder holds Codex settings, for the
// .codex folder that holds them.
const codexProjectSettings = "Handful stopped this turn: the folder %s holds Codex settings, and they can change what Codex does without asking you. Handful runs Codex only with your own settings in ~/.codex. Move or delete that folder, then try again, or switch this bot's engine in its Settings."

// codexRules is the failure text of a turn that Codex rules apply to, for the folder that holds them.
const codexRules = "Handful stopped this turn: the folder %s holds Codex rules, and they can let a command use the network or change files without asking you. Move or delete that folder, then try again, or switch this bot's engine in its Settings."

// confirmCodexProfile asks a Codex app-server, started through the bot's launcher, whether a
// session in the turn's folder runs in Handful's profile: the config that Codex reads there,
// with every config file and the launcher's settings, and the policy of a thread that it would
// start. It fails the turn when the folder has Codex settings of its own (codexProjectSettings),
// when Codex reads rules (codexRules) and when a setting differs (modeNotPinned).
func (a *acpTurn) confirmCodexProfile(ctx context.Context, env []string) error {
	launcher := filepath.Join(a.r.engineHome(a.e, a.bot.ID), codexLauncher)
	// codex-acp starts each session with its folder trusted, so the check reads what a trusted
	// folder adds. The dotted form of the setting can't name a path with a dot in it.
	trust := "projects={" + tomlString(a.cwd) + `={trust_level="trusted"}}`
	p, err := a.r.startProgram(launcher, []string{"app-server", "-c", trust}, a.cwd, env)
	if err != nil {
		return err
	}
	conn := &acpConn{w: p.stdin, in: p.in, silence: a.r.outputTimeout, handle: func(acpMessage) {}}
	problem, err := a.codexProfileProblem(ctx, conn)
	a.r.stopACP(p)
	if err != nil {
		if errors.Is(err, errACPEnded) {
			err = errors.New(stderrTail(p.stderr))
		}
		// The check's error is not the turn's engine error: failure must not read it as one.
		return fmt.Errorf("Handful stopped this turn: it could not check that Codex runs in Handful's permission profile: %w", err) //nolint:staticcheck // the chat shows this sentence as it is
	}
	if problem != "" {
		return errors.New(problem)
	}
	return nil
}

// codexProfileProblem asks the app-server on conn about a session in the turn's folder, and
// returns why Handful does not run it, as the chat shows it; "" when it runs in Handful's profile.
func (a *acpTurn) codexProfileProblem(ctx context.Context, conn *acpConn) (string, error) {
	var ignored json.RawMessage
	initialize := map[string]any{"clientInfo": map[string]string{"name": "handful", "title": "Handful", "version": a.r.cfg.Version}, "capabilities": map[string]bool{"experimentalApi": true}}
	if err := conn.call(ctx, "initialize", initialize, &ignored); err != nil {
		return "", err
	}
	var read codexConfigRead
	if err := conn.call(ctx, "config/read", map[string]any{"cwd": a.cwd, "includeLayers": true}, &read); err != nil {
		return "", err
	}
	if len(read.Layers) == 0 {
		return "", errors.New("Codex did not say which settings files it reads") //nolint:staticcheck // Codex is a name
	}
	// This comes before the thread: a thread in a folder with settings starts their MCP servers.
	if folder, ok := read.projectFolder(); ok {
		return fmt.Sprintf(codexProjectSettings, folder), nil
	}
	rules, err := read.rulesFolder()
	if err != nil {
		return "", err
	}
	if rules != "" {
		return fmt.Sprintf(codexRules, rules), nil
	}
	var thread codexThread
	if err := conn.call(ctx, "thread/start", map[string]any{"cwd": a.cwd, "ephemeral": true}, &thread); err != nil {
		return "", err
	}
	denied, err := codexDenied(a.r.svc.DataDir())
	if err != nil {
		return "", err
	}
	if differs := codexProfileDiffers(read.Config, thread, denied); differs != "" {
		return fmt.Sprintf(a.e.modeNotPinned, differs), nil
	}
	return "", nil
}

// codexConfigRead is a Codex app-server's answer to config/read: the settings in effect, and the
// layers that they come from.
type codexConfigRead struct {
	Config codexConfig `json:"config"`
	Layers []struct {
		Name struct {
			Type           string `json:"type"`
			DotCodexFolder string `json:"dotCodexFolder"`
			// File is the config.toml of a user or system layer. It may not exist.
			File string `json:"file"`
		} `json:"name"`
		// DisabledReason is nil for a layer that Codex uses.
		DisabledReason any `json:"disabledReason"`
	} `json:"layers"`
}

// projectFolder returns the first .codex folder of a project that Codex uses, if there is one. Its
// layer is there even when the folder has no config.toml: rules and hooks count too.
func (r codexConfigRead) projectFolder() (string, bool) {
	for _, l := range r.Layers {
		if l.Name.Type == "project" && l.DisabledReason == nil {
			return l.Name.DotCodexFolder, true
		}
	}
	return "", false
}

// rulesFolder returns the first folder with Codex rules beside a user or system settings file, or
// "" when there is none.
func (r codexConfigRead) rulesFolder() (string, error) {
	for _, l := range r.Layers {
		if l.Name.Type != "user" && l.Name.Type != "system" {
			continue
		}
		folder := filepath.Join(filepath.Dir(l.Name.File), codexRulesFolder)
		files, err := os.ReadDir(folder)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if slices.ContainsFunc(files, func(f fs.DirEntry) bool { return filepath.Ext(f.Name()) == ".rules" }) {
			return folder, nil
		}
	}
	return "", nil
}

// codexConfig is what a Codex app-server's config/read reports of the settings of Handful's
// profile.
type codexConfig struct {
	ApprovalPolicy     any `json:"approval_policy"`
	ApprovalsReviewer  any `json:"approvals_reviewer"`
	DefaultPermissions any `json:"default_permissions"`
	CredentialsStore   any `json:"cli_auth_credentials_store"`
	Features           struct {
		ExecPermissionApprovals any `json:"exec_permission_approvals"`
		WriteStdinApproval      any `json:"write_stdin_approval"`
	} `json:"features"`
	Permissions map[string]struct {
		Extends        any            `json:"extends"`
		WorkspaceRoots any            `json:"workspace_roots"`
		Filesystem     map[string]any `json:"filesystem"`
		Network        struct {
			Enabled any `json:"enabled"`
		} `json:"network"`
	} `json:"permissions"`
}

// codexThread is what a Codex app-server's thread/start reports of a thread's policy.
type codexThread struct {
	ApprovalPolicy    any `json:"approvalPolicy"`
	ApprovalsReviewer any `json:"approvalsReviewer"`
	Sandbox           struct {
		Type          any `json:"type"`
		NetworkAccess any `json:"networkAccess"`
	} `json:"sandbox"`
	ActivePermissionProfile struct {
		ID any `json:"id"`
	} `json:"activePermissionProfile"`
}

// codexProfileDiffers returns the first setting of c or thread that differs from Handful's profile
// with a deny of each path in denied, with the value that Codex reported; "" when none does.
func codexProfileDiffers(c codexConfig, thread codexThread, denied []string) string {
	profile := c.Permissions[codexProfile]
	settings := []struct {
		name       string
		have, want any
	}{
		{"approval_policy", c.ApprovalPolicy, "on-request"},
		{"approvals_reviewer", c.ApprovalsReviewer, "user"},
		{"default_permissions", c.DefaultPermissions, codexProfile},
		{"features.exec_permission_approvals", c.Features.ExecPermissionApprovals, true},
		{"features.write_stdin_approval", c.Features.WriteStdinApproval, true},
		{"cli_auth_credentials_store", c.CredentialsStore, "file"},
		{"permissions.handful.extends", profile.Extends, ":read-only"},
		{"permissions.handful.workspace_roots", profile.WorkspaceRoots, nil},
		{"permissions.handful.network.enabled", profile.Network.Enabled, false},
		{"thread approvalPolicy", thread.ApprovalPolicy, "on-request"},
		{"thread approvalsReviewer", thread.ApprovalsReviewer, "user"},
		{"thread sandbox type", thread.Sandbox.Type, "readOnly"},
		{"thread sandbox networkAccess", thread.Sandbox.NetworkAccess, false},
		{"thread activePermissionProfile", thread.ActivePermissionProfile.ID, codexProfile},
	}
	for _, s := range settings {
		if have := jsonText(s.have); have != jsonText(s.want) {
			return s.name + " " + truncate(have, 200)
		}
	}
	return filesystemDiffers(profile.Filesystem, denied)
}

// filesystemDiffers returns the first entry of the profile's filesystem table that differs from
// a deny of each path in denied, or that is anything but a deny of another path, such as a table of
// the access to what a folder holds; "" when none does. "glob_scan_max_depth" is not a path.
func filesystemDiffers(filesystem map[string]any, denied []string) string {
	for _, p := range denied {
		if filesystem[p] != "deny" {
			return fmt.Sprintf("permissions.handful.filesystem %q %s", p, jsonText(filesystem[p]))
		}
	}
	for _, p := range slices.Sorted(maps.Keys(filesystem)) {
		if p != "glob_scan_max_depth" && filesystem[p] != "deny" {
			return fmt.Sprintf("permissions.handful.filesystem %q %s", p, truncate(jsonText(filesystem[p]), 200))
		}
	}
	return ""
}

// jsonText is v as JSON, for comparing and quoting what Codex reported.
func jsonText(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(data)
}

// codexAccess is the access beyond the profile that a command asks for.
type codexAccess struct {
	Network struct {
		Enabled bool `json:"enabled"`
	} `json:"network"`
	FileSystem struct {
		Entries []struct {
			Path   json.RawMessage `json:"path"`
			Access string          `json:"access"`
		} `json:"entries"`
	} `json:"fileSystem"`
}

// summary says on the command's card what the command asks for; "" for no access.
func (c codexAccess) summary() string {
	var asks []string
	if c.Network.Enabled {
		asks = append(asks, "network")
	}
	for _, e := range c.FileSystem.Entries {
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(e.Path, &p) // a pattern or a named place shows as Codex wrote it
		asks = append(asks, e.Access+" "+cmp.Or(p.Path, string(e.Path)))
	}
	if len(asks) == 0 {
		return ""
	}
	return "Asks for access: " + strings.Join(asks, ", ")
}

// codexInput reads a tool call of codex-acp: a command in command, with the access that it asks for,
// or a call of an MCP tool, marked in _meta, whose input names the server, the tool and its
// arguments. An approval that names no call names only the server; its whole input, with the
// question, stands for the arguments.
func codexInput(tc acpToolCall) acpInput {
	var in struct {
		Command    string          `json:"command"`
		Server     string          `json:"server"`
		Tool       string          `json:"tool"`
		Arguments  json.RawMessage `json:"arguments"`
		ServerName string          `json:"serverName"`
		Access     codexAccess     `json:"additionalPermissions"`
	}
	if json.Unmarshal(tc.RawInput, &in) != nil {
		return acpInput{}
	}
	if tc.Meta.IsMCPToolCall && in.Server != "" && in.Tool != "" {
		return acpInput{MCP: acpMCPCall{Server: in.Server, Tool: in.Tool, Arguments: in.Arguments}}
	}
	if tc.MCPApproval && in.ServerName != "" {
		return acpInput{MCP: acpMCPCall{Server: in.ServerName, Arguments: tc.RawInput}}
	}
	return acpInput{Command: in.Command, Summary: in.Access.summary()}
}
