package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"handful/internal/db"
)

// The engines a bot runs its turns on. A bot with no stored engine runs on
// Claude Code; rooms and teams have none.
const (
	EngineClaude      = "claude"
	EngineCodex       = "codex"
	EngineAntigravity = "antigravity"
)

// EngineName is the name the user sees for an engine.
func EngineName(engine string) string {
	return map[string]string{EngineClaude: "Claude Code", EngineCodex: "Codex", EngineAntigravity: "Antigravity"}[engine]
}

// OnClaudeCode reports whether engine, as stored on a bot or a member, is Claude Code: the default
// models and efforts and the usage limit of the Claude plan hold only for its turns.
func OnClaudeCode(engine string) bool { return engine == "" || engine == EngineClaude }

// validEngine returns engine, with "" as Claude Code, or an error that names
// an unknown value.
func validEngine(engine string) (string, error) {
	if engine == "" {
		return EngineClaude, nil
	}
	if EngineName(engine) == "" {
		return "", invalid("Unknown engine %q; use claude, codex or antigravity.", engine)
	}
	return engine, nil
}

// engineOf returns the stored engine of a bot, or Claude Code when it has none, read with q.
func engineOf(ctx context.Context, q *db.Queries, id string) (string, error) {
	engine, err := q.GetBotEngine(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return EngineClaude, nil
	}
	if err != nil {
		return "", fmt.Errorf("get the engine of bot %s: %w", id, err)
	}
	return engine, nil
}

// BotEngine returns the engine that bot id runs on.
func (s *Service) BotEngine(ctx context.Context, id string) (string, error) {
	return engineOf(ctx, s.q, id)
}

// engines maps each bot to its engine; rooms and teams are not in it.
func (s *Service) engines(ctx context.Context) (map[string]string, error) {
	rows, err := s.q.ListBotEngines(ctx)
	if err != nil {
		return nil, fmt.Errorf("list bot engines: %w", err)
	}
	engineOf := make(map[string]string, len(rows))
	for _, r := range rows {
		engineOf[r.BotID] = r.Engine
	}
	return engineOf, nil
}

// engineChanged is the error text of an event run that a change of its bot's engine cancelled.
const engineChanged = "the engine changed"

// storeEngine saves a bot's engine when it changed, and ends the bot's
// sessions in its chat, its rooms and its steps, so that its next turn
// starts a new session on the new engine. It also cancels the bot's queued
// event runs, which only Claude Code holds to their limits, and returns
// their ids.
func (s *Service) storeEngine(ctx context.Context, q *db.Queries, id, old, engine string) ([]string, error) {
	if engine == old {
		return nil, nil
	}
	if err := q.SetBotEngine(ctx, db.SetBotEngineParams{BotID: id, Engine: engine}); err != nil {
		return nil, fmt.Errorf("set the engine of bot %s: %w", id, err)
	}
	if err := q.SetBotSession(ctx, db.SetBotSessionParams{ClaudeSessionID: "", UpdatedAt: s.nowMs(), ID: id}); err != nil {
		return nil, fmt.Errorf("end the session of bot %s: %w", id, err)
	}
	if err := q.ClearBotRoomSessions(ctx, id); err != nil {
		return nil, fmt.Errorf("end the room sessions of bot %s: %w", id, err)
	}
	if err := q.DeleteBotStepSessions(ctx, id); err != nil {
		return nil, fmt.Errorf("end the step sessions of bot %s: %w", id, err)
	}
	cancelled, err := q.CancelQueuedEventRuns(ctx, db.CancelQueuedEventRunsParams{Reason: engineChanged, At: sql.NullInt64{Int64: s.nowMs(), Valid: true}, BotID: id})
	if err != nil {
		return nil, fmt.Errorf("cancel the queued event runs of bot %s: %w", id, err)
	}
	return cancelled, nil
}

// engineRefusal is a conflict whose text is the whole answer.
type engineRefusal string

func (e engineRefusal) Error() string        { return string(e) }
func (e engineRefusal) Is(target error) bool { return target == ErrConflict }

// needsClaudeCode refuses, as a conflict, what routine r can't do while its
// bot runs on Codex or Antigravity: their protocol has no turn or spending
// limit, so an event run can't hold to the routine's limits. refused says what
// did not happen, needs what needs Claude Code. Read with q.
func needsClaudeCode(ctx context.Context, q *db.Queries, r Routine, refused, needs string) error {
	engine, err := engineOf(ctx, q, r.BotID)
	if err != nil || engine == EngineClaude {
		return err
	}
	bot, err := q.GetBot(ctx, r.BotID)
	if err != nil {
		return fmt.Errorf("get bot %s: %w", r.BotID, err)
	}
	return engineRefusal(fmt.Sprintf("Routine %q %s: its bot %q runs on %s. %s need a bot on Claude Code.", r.Name, refused, bot.Name, EngineName(engine), needs))
}
