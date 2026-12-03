package db

import (
	"context"
	"path/filepath"
	"testing"
)

// Running the GitHub triggers migration again keeps the triggers, repositories and events
// saved after its first run.
func TestTheGitHubTriggersMigrationRunsAgainAndKeepsItsRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "handful.db")
	old := openAt(t, path, 33)
	old.Close()

	conn, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO bots (id, name, instructions, claude_session_id, kind, created_at, updated_at) VALUES ('ana', 'Ana', '', '', 'agent', 1, 1)`,
		`INSERT INTO routines (id, bot_id, name, prompt, schedule, enabled, created_at, updated_at) VALUES ('r1', 'ana', 'Digest', 'Sum up', '@daily', 1, 1, 1)`,
		`INSERT INTO github_repos (repo, etag) VALUES ('Owner/Repo', 'W/"v1"')`,
		`INSERT INTO github_triggers (id, routine_id, repo, category, action, filters, skip_mine, skip_bots, after_id, since, created_at) VALUES ('t1', 'r1', 'Owner/Repo', 'issue', '', '[]', 1, 1, 7, 1, 1)`,
		`INSERT INTO github_events (trigger_id, event_id, routine_id, outcome, started_by, created_at) VALUES ('t1', 7, 'r1', 'limit', 'a GitHub event', 1)`,
		`PRAGMA user_version = 33`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	conn.Close()

	again, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open after migration 034 ran: %v", err)
	}
	defer again.Close()
	var etag string
	var afterID, events int64
	err = again.QueryRowContext(ctx, `SELECT r.etag, t.after_id, (SELECT count(*) FROM github_events) FROM github_triggers t JOIN github_repos r ON r.repo = t.repo`).Scan(&etag, &afterID, &events)
	if err != nil || etag != `W/"v1"` || afterID != 7 || events != 1 {
		t.Fatalf("after a second run: etag %q, after_id %d, events %d, %v; want W/\"v1\", 7, 1", etag, afterID, events, err)
	}
}
