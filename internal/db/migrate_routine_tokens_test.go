package db

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Running migration 035 again keeps the tokens saved after its first run; deleting a routine
// deletes its token; a value that is not a SHA-256 in hex is refused.
func TestTheRoutineTokensMigrationRunsAgainAndKeepsTheTokens(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "handful.db")
	old := openAt(t, path, 34)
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
	hash := strings.Repeat("a", 64)
	if _, err := conn.ExecContext(ctx, `INSERT INTO routine_tokens (routine_id, token_hash, created_at) VALUES ('r1', ?, 5)`, hash); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO routine_tokens (routine_id, token_hash, created_at) VALUES ('r1', 'plain-token', 5)`); err == nil {
		t.Fatal("saved a token_hash of 11 characters; want the 64-character check to refuse it")
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA user_version = 34"); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	again, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open after migration 035 ran: %v", err)
	}
	defer again.Close()
	var got string
	if err := again.QueryRowContext(ctx, `SELECT token_hash FROM routine_tokens WHERE routine_id = 'r1'`).Scan(&got); err != nil || got != hash {
		t.Fatalf("token after a second run = %q, %v; want %q", got, err, hash)
	}
	if _, err := again.ExecContext(ctx, `DELETE FROM routines WHERE id = 'r1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := again.QueryRowContext(ctx, `SELECT COUNT(*) FROM routine_tokens`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("tokens after the routine was deleted = %d, %v; want 0", n, err)
	}
}
