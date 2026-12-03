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

// engineOf returns the stored engine of a bot, or Claude Code when it has none.
func (s *Service) engineOf(ctx context.Context, id string) (string, error) {
	engine, err := s.q.GetBotEngine(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return EngineClaude, nil
	}
	if err != nil {
		return "", fmt.Errorf("get the engine of bot %s: %w", id, err)
	}
	return engine, nil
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

// storeEngine saves a bot's engine when it changed, and ends the bot's
// sessions in its chat, its rooms and its steps, so that its next turn
// starts a new session on the new engine.
func (s *Service) storeEngine(ctx context.Context, q *db.Queries, id, old, engine string) error {
	if engine == old {
		return nil
	}
	if err := q.SetBotEngine(ctx, db.SetBotEngineParams{BotID: id, Engine: engine}); err != nil {
		return fmt.Errorf("set the engine of bot %s: %w", id, err)
	}
	if err := q.SetBotSession(ctx, db.SetBotSessionParams{ClaudeSessionID: "", UpdatedAt: s.nowMs(), ID: id}); err != nil {
		return fmt.Errorf("end the session of bot %s: %w", id, err)
	}
	if err := q.ClearBotRoomSessions(ctx, id); err != nil {
		return fmt.Errorf("end the room sessions of bot %s: %w", id, err)
	}
	if err := q.DeleteBotStepSessions(ctx, id); err != nil {
		return fmt.Errorf("end the step sessions of bot %s: %w", id, err)
	}
	return nil
}
