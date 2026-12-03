package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

// AC 7: the database holds the token's SHA-256, never the token.
func TestTheDatabaseHoldsOnlyTheTokensHash(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	token, err := f.svc.NewRoutineToken(ctx, f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(token) < 26 {
		t.Fatalf("token %q has %d characters; want at least 26 (128 bits)", token, len(token))
	}
	var routineID, hash string
	var createdAt int64
	if err := f.svc.sqlDB.QueryRowContext(ctx, `SELECT routine_id, token_hash, created_at FROM routine_tokens`).Scan(&routineID, &hash, &createdAt); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(token))
	if routineID != f.routine.ID || hash != hex.EncodeToString(sum[:]) || createdAt != f.at.UnixMilli() {
		t.Fatalf("row = %s, %s, %d; want %s, the token's SHA-256, %d", routineID, hash, createdAt, f.routine.ID, f.at.UnixMilli())
	}
	if strings.Contains(hash, token) {
		t.Fatalf("row holds the token %q", token)
	}
}

func TestANewTokenReplacesTheOldOne(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	old, err := f.svc.NewRoutineToken(ctx, f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := f.svc.NewRoutineToken(ctx, f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if old == fresh {
		t.Fatalf("both tokens are %q; want a new one", old)
	}
	if _, _, err := f.svc.FireRoutine(ctx, f.routine.ID, old, "X"); !errors.Is(err, ErrBadToken) {
		t.Fatalf("fire with the old token: %v; want ErrBadToken", err)
	}
	runID, botID, err := f.svc.FireRoutine(ctx, f.routine.ID, fresh, "X")
	if err != nil || botID != f.bot.ID {
		t.Fatalf("fire with the new token = %s, %s, %v; want a run of bot %s", runID, botID, err, f.bot.ID)
	}
	if turn := f.queued(t, runID); !strings.Contains(turn.Prompt, "was started by the trigger URL") {
		t.Fatalf("prompt = %q; want it started by the trigger URL", turn.Prompt)
	}
}

func TestFireRefusesARoutineWithoutATriggerURL(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	if _, _, err := f.svc.FireRoutine(ctx, f.routine.ID, "", "X"); !errors.Is(err, ErrBadToken) {
		t.Fatalf("fire a routine without a token, with an empty token: %v; want ErrBadToken", err)
	}
	token, err := f.svc.NewRoutineToken(ctx, f.routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DeleteRoutineToken(ctx, f.routine.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.FireRoutine(ctx, f.routine.ID, token, "X"); !errors.Is(err, ErrBadToken) {
		t.Fatalf("fire after Delete token: %v; want ErrBadToken", err)
	}
	if r, err := f.svc.GetRoutine(ctx, f.routine.ID); err != nil || r.TriggerURL {
		t.Fatalf("routine = %+v, %v; want no trigger URL", r, err)
	}
}

func TestTokenActionsRefuseAMissingRoutine(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	if _, err := f.svc.NewRoutineToken(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("new token: %v; want ErrNotFound", err)
	}
	if err := f.svc.DeleteRoutineToken(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete token: %v; want ErrNotFound", err)
	}
	if _, _, err := f.svc.FireRoutine(ctx, "missing", "x", "X"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fire: %v; want ErrNotFound", err)
	}
}

func TestRoutinesShowWhichHaveATriggerURL(t *testing.T) {
	f := newEventFixture(t)
	ctx := context.Background()
	other, err := f.svc.CreateRoutine(ctx, f.bot.ID, "Other", "Do other things.", "0 9 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.NewRoutineToken(ctx, f.routine.ID); err != nil {
		t.Fatal(err)
	}
	routines, err := f.svc.ListRoutines(ctx, f.bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range routines {
		got[r.ID] = r.TriggerURL
	}
	if !got[f.routine.ID] || got[other.ID] || len(got) != 2 {
		t.Fatalf("trigger URLs = %v; want only %s", got, f.routine.ID)
	}
	name := "Digest 2"
	updated, err := f.svc.UpdateRoutine(ctx, f.routine.ID, RoutinePatch{Name: &name}, "")
	if err != nil || !updated.TriggerURL {
		t.Fatalf("updated = %+v, %v; want it with its trigger URL", updated, err)
	}
}

func TestATooLongTextIsErrTooLargeAndErrInvalid(t *testing.T) {
	f := newEventFixture(t)
	_, err := f.svc.StartEventRun(context.Background(), f.routine.ID, triggerURL, strings.Repeat("x", MaxEventText+1))
	if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrInvalid) || errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v; want ErrTooLarge and ErrInvalid only", err)
	}
	if want := "invalid input: the text for this run must be at most 65536 characters"; err.Error() != want {
		t.Fatalf("err = %q; want %q", err, want)
	}
}
