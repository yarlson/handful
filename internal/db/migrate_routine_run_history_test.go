package db

import (
	"context"
	"path/filepath"
	"testing"
)

// Running migration 034 again keeps the skips saved after its first run.
func TestTheRunHistoryMigrationRunsAgainAndKeepsTheSkips(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "handful.db")
	old := openAt(t, path, 33)
	for _, stmt := range []string{
		`INSERT INTO bots (id, name, instructions, claude_session_id, kind, created_at, updated_at) VALUES ('ana', 'Ana', '', '', 'agent', 1, 1)`,
		`INSERT INTO routines (id, bot_id, name, prompt, schedule, enabled, created_at, updated_at) VALUES ('r1', 'ana', 'Digest', 'Sum up', '@daily', 1, 1, 1)`,
	} {
		if _, err := old.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("prepare the database: %v", err)
		}
	}
	old.Close()

	conn, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO routine_skips (id, routine_id, started_by, created_at) VALUES ('s1', 'r1', 'a GitHub event', 5)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA user_version = 33"); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	again, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open after migration 034 ran: %v", err)
	}
	defer again.Close()
	var n int
	if err := again.QueryRowContext(ctx, `SELECT COUNT(*) FROM routine_skips WHERE routine_id = 'r1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("skips after a second run = %d, %v; want 1", n, err)
	}
}
