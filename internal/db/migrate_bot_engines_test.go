package db

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// The bot engines migration leaves every bot without an engine, runs again
// without losing a stored engine, refuses an unknown engine and drops a deleted
// bot's engine.
func TestTheBotEnginesMigrationStartsEmptyRunsAgainAndRefusesUnknownEngines(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "handful.db")
	old := openAt(t, path, 36)
	if _, err := old.ExecContext(ctx, `INSERT INTO bots (id, name, instructions, claude_session_id, kind, created_at, updated_at) VALUES ('ana', 'Ana', '', 's1', 'agent', 1, 1), ('bo', 'Bo', '', '', 'agent', 1, 1)`); err != nil {
		t.Fatalf("insert bots: %v", err)
	}
	old.Close()

	conn, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	var stored int64
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM bot_engines`).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("engines after the first run: %d, %v; want 0", stored, err)
	}
	for _, stmt := range []string{
		`INSERT INTO bot_engines (bot_id, engine) VALUES ('ana', 'codex')`,
		`INSERT INTO bot_engines (bot_id, engine) VALUES ('bo', 'antigravity')`,
		`PRAGMA user_version = 36`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	conn.Close()

	again, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open after migration 037 ran: %v", err)
	}
	defer again.Close()
	var engine string
	if err := again.QueryRowContext(ctx, `SELECT engine FROM bot_engines WHERE bot_id = 'ana'`).Scan(&engine); err != nil || engine != "codex" {
		t.Fatalf("Ana's engine after a second run: %q, %v; want codex", engine, err)
	}
	_, err = again.ExecContext(ctx, `UPDATE bot_engines SET engine = 'gemini' WHERE bot_id = 'ana'`)
	if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("store engine gemini: %v; want a CHECK constraint error", err)
	}
	if _, err := again.ExecContext(ctx, `DELETE FROM bots WHERE id = 'bo'`); err != nil {
		t.Fatalf("delete Bo: %v", err)
	}
	if err := again.QueryRowContext(ctx, `SELECT count(*) FROM bot_engines`).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("engines after Bo is deleted: %d, %v; want 1", stored, err)
	}
}
