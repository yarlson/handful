package agent

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"handful/internal/core"
)

// writeFile makes file with text, and its folder.
func writeFile(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// codexFiles lists what is in folder dir: each file with its text, and each link with "-> " and its
// target.
func codexFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if d.Type() == fs.ModeSymlink {
			target, err := os.Readlink(p)
			files[name] = "-> " + target
			return err
		}
		data, err := os.ReadFile(p)
		files[name] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A bot's Codex runs on a home of its own: it shares the user's settings, login, instructions and
// skills through links, follows their changes, and never has rules. Handful changes nothing in the
// user's home.
func TestABotsCodexHomeSharesTheUsersWithoutItsRules(t *testing.T) {
	t.Parallel()
	h, _ := newCodexHarness(t, "codex")
	user, _ := envValue(h.env, "CODEX_HOME")
	for name, text := range map[string]string{
		"config.toml": "model = 1", "auth.json": "login", "AGENTS.md": "Be brief.", "skills/mine/SKILL.md": "Mine.",
		"rules/default.rules": "allow", "hooks.json": "{}", "sessions/s.jsonl": "{}",
	} {
		writeFile(t, filepath.Join(user, name), text)
	}
	before := codexFiles(t, user)
	writeFile(t, filepath.Join(h.dir, "etc", "rules", "README.md"), "No rules here.")
	bot := h.newEngineBot(t, core.EngineCodex, "Coder", "", "")
	home := filepath.Join(h.dir, "bots", bot.ID, "codex-home")
	h.start(t)
	link := func(name string) string { return "-> " + filepath.Join(user, name) }
	turn := func(text string, want map[string]string) {
		t.Helper()
		if status, errText := h.agyTurn(t, bot.ID, text); status != "done" {
			t.Fatalf("turn = %s %q; want done", status, errText)
		}
		if got := codexFiles(t, home); !maps.Equal(got, want) {
			t.Errorf("the bot's Codex home = %q; want %q", got, want)
		}
	}
	turn("one", map[string]string{"config.toml": link("config.toml"), "auth.json": link("auth.json"), "AGENTS.md": link("AGENTS.md"), "skills": link("skills")})
	if info, err := os.Stat(home); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the bot's Codex home: %v, %v; want a folder only the user can open", info, err)
	}
	if got := codexFiles(t, user); !maps.Equal(got, before) {
		t.Errorf("the user's Codex home = %q; want it unchanged: %q", got, before)
	}

	// The user deletes AGENTS.md and adds a plugin; the bot's Codex made files of its own, and a
	// command that the user allowed left rules.
	if err := os.Remove(filepath.Join(user, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(user, "plugins", "pal", "plugin.json"), "{}")
	for _, name := range []string{"plugins/own.json", "prompts/own.md", "rules/default.rules", "sessions/b.jsonl"} {
		writeFile(t, filepath.Join(home, name), "bot")
	}
	turn("two", map[string]string{
		"config.toml": link("config.toml"), "auth.json": link("auth.json"), "skills": link("skills"), "plugins": link("plugins"),
		"prompts/own.md": "bot", "sessions/b.jsonl": "bot",
	})
}

// Handful started by a command of the bot gets the bot's home as the user's, and keeps its files.
func TestABotsCodexHomeDoesNotLinkToItself(t *testing.T) {
	t.Parallel()
	bot := t.TempDir()
	home := filepath.Join(bot, "codex-home")
	writeFile(t, filepath.Join(home, "config.toml"), "model = 1")
	got, err := (&Runner{}).codexHome(bot, []string{"CODEX_HOME=" + home})
	if files := codexFiles(t, home); err != nil || got != home || files["config.toml"] != "model = 1" {
		t.Errorf("codexHome = %q, %v with files %q; want %q with its config.toml kept", got, err, files, home)
	}
}

// Without CODEX_HOME, or with an empty one, the user's Codex home is ~/.codex.
func TestUserCodexHome(t *testing.T) {
	t.Parallel()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		env  []string
		want string
	}{
		{[]string{"HOME=/home/ana"}, "/home/ana/.codex"},
		{[]string{"HOME=/home/ana", "CODEX_HOME="}, "/home/ana/.codex"},
		{[]string{"HOME=/home/ana", "CODEX_HOME=/srv/codex"}, "/srv/codex"},
		{[]string{"HOME=/home/ana", "CODEX_HOME=codex"}, filepath.Join(wd, "codex")},
	} {
		if got := userCodexHome(c.env); got != c.want {
			t.Errorf("userCodexHome(%q) = %q; want %q", c.env, got, c.want)
		}
	}
}

// A rules folder that Handful can't read stops the turn: it may hold rules.
func TestAnUnreadableCodexRulesFolderIsAnError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "rules"), "")
	var read codexConfigRead
	read.Layers = slices.Grow(read.Layers, 1)[:1]
	read.Layers[0].Name.Type, read.Layers[0].Name.File = "user", filepath.Join(dir, "config.toml")
	if folder, err := read.rulesFolder(); folder != "" || err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("rulesFolder with a file in the folder's place = %q, %v; want its error", folder, err)
	}
}
