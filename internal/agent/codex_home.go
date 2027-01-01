package agent

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const envCodexHome = "CODEX_HOME"

// codexHomeFolder is the folder in a bot's folder where its Codex keeps its own files, such as
// sessions. It is outside the bot's Codex folder, which commands can't read: skills are in here.
const codexHomeFolder = "codex-home"

// codexRulesFolder is the folder of a Codex home whose allow rules run a command without asking.
const codexRulesFolder = "rules"

// codexShared are the files and folders of the user's Codex home that a bot's Codex uses too.
// Left out on purpose: codexRulesFolder; hooks.json, whose hooks Codex trusts only in the home where
// the user trusted them; and .credentials.json, which Codex does not write through a link.
var codexShared = []string{"config.toml", "auth.json", "AGENTS.md", "AGENTS.override.md", "skills", "prompts", "agents", "plugins", ".tmp", "mcp-oauth-locks"}

// codexHome brings the bot's own Codex home up to date with the user's, and returns its path. bot is
// the bot's folder and env the server's environment. The home holds a link to each of codexShared,
// and no rules.
func (r *Runner) codexHome(bot string, env []string) (string, error) {
	r.codexHomes.Lock()
	defer r.codexHomes.Unlock()
	home := filepath.Join(bot, codexHomeFolder)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", fmt.Errorf("create the bot's Codex home: %w", err)
	}
	// A command that the user allowed to write here can have left rules.
	if err := os.RemoveAll(filepath.Join(home, codexRulesFolder)); err != nil {
		return "", fmt.Errorf("remove the rules from the bot's Codex home: %w", err)
	}
	user := userCodexHome(env)
	if user == home {
		return home, nil // a command of this bot started Handful; a link here would name itself
	}
	for _, name := range codexShared {
		if err := shareFile(filepath.Join(user, name), filepath.Join(home, name)); err != nil {
			return "", fmt.Errorf("link %s of your Codex home into the bot's: %w", name, err)
		}
	}
	return home, nil
}

// userCodexHome is the absolute path of the Codex home that the user's own codex uses with
// environment env.
func userCodexHome(env []string) string {
	dir, _ := envValue(env, envCodexHome)
	home, _ := envValue(env, "HOME")
	return absolute(cmp.Or(dir, filepath.Join(home, ".codex")))
}

// shareFile makes link a link to target, in place of what is there. Without a target, it removes the
// link, but keeps a file or folder that Codex made itself.
func shareFile(target, link string) error {
	have, err := os.Readlink(link)
	linked := err == nil
	_, err = os.Stat(target)
	if errors.Is(err, fs.ErrNotExist) {
		if linked {
			return os.Remove(link)
		}
		return nil
	}
	if err != nil || have == target {
		return err
	}
	if err := os.RemoveAll(link); err != nil {
		return err
	}
	return os.Symlink(target, link)
}
