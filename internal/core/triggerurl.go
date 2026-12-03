package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"handful/internal/db"
)

// A routine's trigger URL lets a program on this computer start an event run of the routine with
// the routine's own token. Handful keeps only the token's SHA-256, so the token shows once, when
// the user makes it.

// ErrBadToken is a request to fire a routine without that routine's token. Its text names no
// routine, since the caller may hold no token at all.
var ErrBadToken = errors.New("this needs the routine's token, in an Authorization: Bearer header")

// triggerURL is what a fire of the trigger URL starts an event run as.
var triggerURL = EventTrigger{StartedBy: "the trigger URL", LastRunBy: "the trigger URL"}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// hasToken reports whether routine id has a trigger URL, read with q.
func hasToken(ctx context.Context, q *db.Queries, id string) (bool, error) {
	_, err := q.GetRoutineTokenHash(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get the token of routine %s: %w", id, err)
	}
	return true, nil
}

// NewRoutineToken gives routine id a trigger URL with a new token and returns the token. The
// routine's old token stops working. It refuses a routine whose bot runs on Codex or
// Antigravity (ErrConflict).
func (s *Service) NewRoutineToken(ctx context.Context, id string) (string, error) {
	r, err := s.GetRoutine(ctx, id)
	if err != nil {
		return "", err
	}
	if err := needsClaudeCode(ctx, s.q, r, "can't get a trigger URL", "Trigger URLs"); err != nil {
		return "", err
	}
	token := rand.Text()
	if err := s.q.SetRoutineToken(ctx, db.SetRoutineTokenParams{RoutineID: id, TokenHash: tokenHash(token), CreatedAt: s.nowMs()}); err != nil {
		return "", fmt.Errorf("save the token of routine %s: %w", id, err)
	}
	return token, nil
}

// DeleteRoutineToken removes the trigger URL of routine id; its token stops working.
func (s *Service) DeleteRoutineToken(ctx context.Context, id string) error {
	if _, err := s.GetRoutine(ctx, id); err != nil {
		return err
	}
	if err := s.q.DeleteRoutineToken(ctx, id); err != nil {
		return fmt.Errorf("delete the token of routine %s: %w", id, err)
	}
	return nil
}

// FireRoutine starts an event run of routine id, with text, for a caller that holds token. It
// refuses an unknown routine (ErrNotFound), a token that is not the routine's (ErrBadToken) and
// what StartEventRun refuses. It returns the run's id and the routine's bot.
func (s *Service) FireRoutine(ctx context.Context, id, token, text string) (runID, botID string, err error) {
	r, err := s.GetRoutine(ctx, id)
	if err != nil {
		return "", "", err
	}
	stored, err := s.q.GetRoutineTokenHash(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrBadToken
	}
	if err != nil {
		return "", "", fmt.Errorf("get the token of routine %s: %w", id, err)
	}
	if subtle.ConstantTimeCompare([]byte(stored), []byte(tokenHash(token))) != 1 {
		return "", "", ErrBadToken
	}
	runID, err = s.StartEventRun(ctx, id, triggerURL, text)
	return runID, r.BotID, err
}
