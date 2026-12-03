-- github_triggers holds the GitHub triggers of routines: the repository (owner/name, as
-- GitHub spells it), the category ('pull_request', 'issue' or 'release'), the action ('' for
-- any action), the filter rows as a JSON array of {field, op, value}, and the two skips.
-- mark is a JSON array of the ids of the newest events that the trigger read: the first page
-- of the repository's events at its last poll or at its save. GitHub lists events in the order
-- it adds them, not by id or creation time, so a trigger handles the events listed above the
-- first of them. It handles only events created at or after since (Unix ms: the newest event
-- at its save, or the routine's last resume). missed_at is when a poll found that GitHub no
-- longer had every event since the trigger's last poll.
-- github_repos holds one row per watched repository, shared by the triggers on it: the ETag
-- of its last events page, the earliest time of its next poll, the end of a rate limit
-- (Unix ms, 0 for none), the time of its last poll and its last error ('' for none).
-- github_events records each event that a trigger handled: it started a run ('run'), an
-- hourly limit skipped it ('limit'), or the skips or filters dropped it ('filtered').
-- started_by is the run's "started by" words. trigger_id has no foreign key, so a skipped
-- event stays in the routine's history after its trigger is deleted.
-- Tables, not columns, so running the migration again changes nothing.
CREATE TABLE IF NOT EXISTS github_triggers (
  id TEXT PRIMARY KEY,
  routine_id TEXT NOT NULL REFERENCES routines(id) ON DELETE CASCADE,
  repo TEXT NOT NULL,
  category TEXT NOT NULL CHECK (category IN ('pull_request', 'issue', 'release')),
  action TEXT NOT NULL,
  filters TEXT NOT NULL,
  skip_mine INTEGER NOT NULL CHECK (skip_mine IN (0, 1)),
  skip_bots INTEGER NOT NULL CHECK (skip_bots IN (0, 1)),
  mark TEXT NOT NULL DEFAULT '[]',
  since INTEGER NOT NULL,
  missed_at INTEGER,
  created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS github_triggers_by_routine ON github_triggers(routine_id);
CREATE INDEX IF NOT EXISTS github_triggers_by_repo ON github_triggers(repo);
CREATE TABLE IF NOT EXISTS github_repos (
  repo TEXT PRIMARY KEY,
  etag TEXT NOT NULL DEFAULT '',
  next_poll_at INTEGER NOT NULL DEFAULT 0,
  limited_until INTEGER NOT NULL DEFAULT 0,
  checked_at INTEGER,
  error TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE TABLE IF NOT EXISTS github_events (
  trigger_id TEXT NOT NULL,
  event_id INTEGER NOT NULL,
  routine_id TEXT NOT NULL REFERENCES routines(id) ON DELETE CASCADE,
  outcome TEXT NOT NULL CHECK (outcome IN ('run', 'limit', 'filtered')),
  started_by TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (trigger_id, event_id)
) STRICT;
CREATE INDEX IF NOT EXISTS github_events_by_routine ON github_events(routine_id, event_id);
CREATE INDEX IF NOT EXISTS github_events_by_time ON github_events(created_at);
