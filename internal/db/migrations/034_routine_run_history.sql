-- routine_skips holds the events that a routine's hourly limit dropped, so that the routine's
-- run history lists them as "skipped: hourly limit". started_by is the trigger, in the words of
-- an event run's header. A routine keeps its newest 100 skips.
-- entries_by_turn finds a turn's entries: an event run's transcript, and the approval cards
-- that set its status.
-- Both use IF NOT EXISTS, so running the migration again changes nothing.
CREATE TABLE IF NOT EXISTS routine_skips (
  id TEXT PRIMARY KEY,
  routine_id TEXT NOT NULL REFERENCES routines(id) ON DELETE CASCADE,
  started_by TEXT NOT NULL,
  created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS routine_skips_by_routine ON routine_skips(routine_id, created_at);
CREATE INDEX IF NOT EXISTS entries_by_turn ON entries(turn_id, seq) WHERE turn_id <> '';
