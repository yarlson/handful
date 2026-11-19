package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// A routine from before event runs has no limits row, so it gets the defaults, and running the
// migration again keeps the limits saved after the first run.
func TestTheRoutineRunsMigrationLeavesRoutinesWithoutLimitsAndRunsAgain(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "handful.db")
	old := openAt(t, path, 32)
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
	q := New(conn)
	if limits, err := q.GetRoutineLimits(ctx, "r1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("limits = %+v, %v; want none", limits, err)
	}
	if err := q.SetRoutineLimits(ctx, SetRoutineLimitsParams{RoutineID: "r1", MaxTurns: 20, MaxBudgetUsd: 1.5, AllowGrants: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA user_version = 32"); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	again, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open after migration 033 ran: %v", err)
	}
	defer again.Close()
	want := RoutineLimit{RoutineID: "r1", MaxTurns: 20, MaxBudgetUsd: 1.5, AllowGrants: 1}
	if limits, err := New(again).GetRoutineLimits(ctx, "r1"); err != nil || limits != want {
		t.Fatalf("limits after a second run = %+v, %v; want %+v", limits, err, want)
	}
}
