-- routine_tokens holds the token of a routine's trigger URL: a routine with a row has a trigger
-- URL. token_hash is the hex SHA-256 of the token; the token itself is never stored, so a reader
-- of the database cannot fire the routine. Deleting the routine deletes its token.
-- IF NOT EXISTS, so running the migration again changes nothing.
CREATE TABLE IF NOT EXISTS routine_tokens (
  routine_id TEXT PRIMARY KEY REFERENCES routines(id) ON DELETE CASCADE,
  token_hash TEXT NOT NULL CHECK (length(token_hash) = 64),
  created_at INTEGER NOT NULL
) STRICT;
