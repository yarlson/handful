-- bot_engines holds the engine of a bot; a bot with no row runs on Claude
-- Code. A table, not a column, so running the migration again changes nothing.
CREATE TABLE IF NOT EXISTS bot_engines (
  bot_id TEXT PRIMARY KEY REFERENCES bots(id) ON DELETE CASCADE,
  engine TEXT NOT NULL CHECK (engine IN ('claude', 'codex', 'antigravity'))
) STRICT;
