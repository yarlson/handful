-- routine_runs holds a routine's event runs: the runs that came with text, such as Run now with
-- text. Each is a turn of the routine's bot that runs in a Claude session of its own. The row
-- keeps what the run was started with: the routine's name, who started it (started_by, the
-- words of the run's header), and the routine's limits at that time (max_turns and
-- max_budget_usd, 0 for off; allow_grants). session_id is the run's Claude session; stop is
-- the limit that stopped the run ('' for none); reported is 1 once the bot's main session was
-- told that the run ended. routine_id has no foreign key: the hourly limit counts the runs of
-- a deleted routine too.
-- routine_limits holds the limits of a routine's event runs; a routine without a row has the
-- defaults (100 agent turns, no spending limit, no use of the bot's grants).
-- Tables, not columns, so running the migration again changes nothing.
CREATE TABLE IF NOT EXISTS routine_runs (
  turn_id TEXT PRIMARY KEY REFERENCES turns(id) ON DELETE CASCADE,
  bot_id TEXT NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
  routine_id TEXT NOT NULL,
  routine_name TEXT NOT NULL,
  started_by TEXT NOT NULL,
  max_turns INTEGER NOT NULL,
  max_budget_usd REAL NOT NULL,
  allow_grants INTEGER NOT NULL CHECK (allow_grants IN (0, 1)),
  session_id TEXT NOT NULL DEFAULT '',
  stop TEXT NOT NULL DEFAULT '' CHECK (stop IN ('', 'turns', 'budget')),
  reported INTEGER NOT NULL DEFAULT 0 CHECK (reported IN (0, 1)),
  created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS routine_runs_by_time ON routine_runs(created_at);
CREATE INDEX IF NOT EXISTS routine_runs_by_routine ON routine_runs(routine_id, created_at);
CREATE INDEX IF NOT EXISTS routine_runs_unreported ON routine_runs(bot_id) WHERE reported = 0;
CREATE TABLE IF NOT EXISTS routine_limits (
  routine_id TEXT PRIMARY KEY REFERENCES routines(id) ON DELETE CASCADE,
  max_turns INTEGER NOT NULL CHECK (max_turns BETWEEN 0 AND 500),
  max_budget_usd REAL NOT NULL CHECK (max_budget_usd >= 0),
  allow_grants INTEGER NOT NULL CHECK (allow_grants IN (0, 1))
) STRICT;
