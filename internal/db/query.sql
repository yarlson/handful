-- name: CreateBot :one
INSERT INTO bots (id, name, instructions, kind, model, effort, position, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, (SELECT COALESCE(MAX(b.position), 0) + 1 FROM bots b), ?, ?)
RETURNING *;

-- name: GetBot :one
SELECT * FROM bots WHERE id = ?;

-- name: ListBots :many
SELECT * FROM bots ORDER BY position, created_at, rowid;

-- name: SetBotRole :exec
UPDATE bots SET role = ? WHERE id = ?;

-- name: UpdateBotProfile :one
-- A room's purpose is this column; a bot's instructions are a file, and its
-- column keeps the text it had before they moved.
UPDATE bots SET name = sqlc.arg(name),
  instructions = CASE WHEN kind = 'room' THEN sqlc.arg(instructions) ELSE instructions END,
  model = sqlc.arg(model), effort = sqlc.arg(effort), updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: ListInstructionsToMove :many
SELECT id, instructions FROM bots
WHERE kind = 'agent' AND instructions <> ''
  AND id NOT IN (SELECT bot_id FROM instructions_moved)
ORDER BY id;

-- name: MarkInstructionsMoved :exec
INSERT OR IGNORE INTO instructions_moved (bot_id) VALUES (?);

-- name: SetBotSession :exec
UPDATE bots SET claude_session_id = ?, updated_at = ? WHERE id = ?;

-- name: DeleteBot :exec
DELETE FROM bots WHERE id = ?;

-- name: AppendEntry :one
INSERT INTO entries (bot_id, seq, rev, id, kind, turn_id, body, created_at)
VALUES (
  sqlc.arg(bot_id),
  (SELECT COALESCE(MAX(e.seq), 0) + 1 FROM entries e WHERE e.bot_id = sqlc.arg(bot_id)),
  (SELECT COALESCE(MAX(e.rev), 0) + 1 FROM entries e WHERE e.bot_id = sqlc.arg(bot_id)),
  sqlc.arg(id), sqlc.arg(kind), sqlc.arg(turn_id), sqlc.arg(body), sqlc.arg(created_at)
)
RETURNING *;

-- name: UpdateEntryBody :one
UPDATE entries
SET body = sqlc.arg(body),
    rev = (SELECT MAX(e.rev) + 1 FROM entries e WHERE e.bot_id = entries.bot_id)
WHERE entries.id = sqlc.arg(id)
RETURNING *;

-- name: GetEntry :one
SELECT * FROM entries WHERE id = ?;

-- name: ListEntriesBeforeSeq :many
-- A chat's newest entries below a seq, newest first. The tool calls and events of an event run
-- show only in the run's transcript.
SELECT * FROM entries
WHERE entries.bot_id = ? AND entries.seq < ?
  AND NOT (kind IN ('activity', 'event') AND EXISTS (SELECT 1 FROM routine_runs rr WHERE rr.turn_id = entries.turn_id))
ORDER BY seq DESC
LIMIT ?;

-- name: SearchEntries :many
-- A chat's newest user, bot and agent messages whose text contains a query,
-- with no case, newest first. contains_fold is Handful's function (search.go).
SELECT * FROM entries
WHERE bot_id = sqlc.arg(bot_id) AND kind IN ('user', 'bot', 'agent')
  AND contains_fold(json_extract(body, '$.text'), CAST(sqlc.arg(query) AS TEXT))
ORDER BY seq DESC
LIMIT sqlc.arg(limit);

-- name: ListEntriesAfterRev :many
-- A chat's entries changed after a rev, without an event run's tool calls and events.
SELECT * FROM entries
WHERE entries.bot_id = ? AND entries.rev > ?
  AND NOT (kind IN ('activity', 'event') AND EXISTS (SELECT 1 FROM routine_runs rr WHERE rr.turn_id = entries.turn_id))
ORDER BY rev
LIMIT ?;

-- name: ListTurnEntries :many
-- One page of a turn's entries after a seq, in chat order.
SELECT * FROM entries
WHERE bot_id = sqlc.arg(bot_id) AND turn_id = sqlc.arg(turn_id) AND seq > sqlc.arg(after)
ORDER BY seq
LIMIT sqlc.arg(page);

-- name: CountTurnReplies :one
SELECT COUNT(*) FROM entries WHERE turn_id = ? AND kind = 'bot';

-- name: GetTurnUserEntryBody :one
SELECT body FROM entries WHERE bot_id = ? AND turn_id = ? AND kind = 'user' LIMIT 1;

-- name: InsertTurn :one
INSERT INTO turns (id, bot_id, source, client_nonce, prompt, status, room_id, hops, goal_id, item_id, board_role, decision, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: InsertRunningTurn :one
INSERT INTO turns (id, bot_id, source, prompt, status, room_id, hops, goal_id, item_id, created_at, started_at)
VALUES (?, ?, ?, ?, 'running', ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetTurnTask :one
-- The task and step a turn works on, and what kind of board turn it is.
SELECT goal_id, item_id, board_role, decision FROM turns WHERE id = ?;

-- name: InsertUserTurn :one
-- Inserts the turn of a user's message, unless the bot has a turn with the same client
-- nonce: then it returns no row, and the message is a duplicate.
INSERT INTO turns (id, bot_id, source, client_nonce, prompt, status, room_id, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (bot_id, client_nonce) DO NOTHING
RETURNING *;

-- name: HasQueuedRoutineTurn :one
-- Whether a scheduled or on-demand run of the routine waits in the queue; its event runs do not count.
SELECT EXISTS (
  SELECT 1 FROM routine_turns rt JOIN turns t ON t.id = rt.turn_id
  WHERE rt.routine_id = ? AND t.status = 'queued'
    AND NOT EXISTS (SELECT 1 FROM routine_runs rr WHERE rr.turn_id = t.id)
) AS queued;

-- name: LinkRoutineTurn :exec
INSERT INTO routine_turns (turn_id, routine_id) VALUES (?, ?);

-- name: CancelQueuedRoutineTurns :many
UPDATE turns SET status = 'interrupted', error = sqlc.arg(reason), finished_at = sqlc.arg(at)
WHERE status = 'queued' AND id IN (SELECT turn_id FROM routine_turns WHERE routine_id = sqlc.arg(routine_id))
RETURNING id;

-- name: CancelQueuedEventRuns :many
UPDATE turns SET status = 'interrupted', error = sqlc.arg(reason), finished_at = sqlc.arg(at)
WHERE status = 'queued' AND id IN (SELECT rr.turn_id FROM routine_runs rr WHERE rr.bot_id = sqlc.arg(bot_id))
RETURNING id;

-- name: ListQueuedTurnsPage :many
-- One page of the queued turns in queue order: the leads' board turns when leads is 1, the
-- others when it is 0. Event runs of routines come after every other turn.
SELECT sqlc.embed(turns), EXISTS (SELECT 1 FROM routine_runs rr WHERE rr.turn_id = turns.id) AS event
FROM turns
WHERE status = 'queued' AND (board_role IN ('lead', 'retro')) = CAST(sqlc.arg(leads) AS INTEGER)
ORDER BY event, created_at, turns.rowid
LIMIT sqlc.arg(page) OFFSET sqlc.arg(skip);

-- name: InsertRoutineRun :exec
INSERT INTO routine_runs (turn_id, bot_id, routine_id, routine_name, started_by, max_turns, max_budget_usd, allow_grants, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetRoutineRun :one
SELECT * FROM routine_runs WHERE turn_id = ?;

-- name: EventRunTimeAtRank :one
-- The start of the event run at rank skip (0 is the newest) among the runs since since, of
-- routine routine_id, or of every routine when routine_id is empty. No row: fewer runs than skip+1.
SELECT created_at FROM routine_runs
WHERE created_at > sqlc.arg(since) AND (CAST(sqlc.arg(routine_id) AS TEXT) = '' OR routine_id = sqlc.arg(routine_id))
ORDER BY created_at DESC
LIMIT 1 OFFSET sqlc.arg(skip);

-- name: SetRoutineRunSession :exec
UPDATE routine_runs SET session_id = ? WHERE turn_id = ?;

-- name: SetRoutineRunStop :exec
UPDATE routine_runs SET stop = ? WHERE turn_id = ?;

-- name: ListUnreportedRoutineRuns :many
-- The bot's event runs that ended and that its main session was not told of, oldest first.
SELECT rr.turn_id, rr.routine_id, rr.routine_name, rr.started_by, rr.max_turns, rr.stop, t.status, t.error,
  (SELECT COUNT(*) FROM entries e WHERE e.turn_id = rr.turn_id AND e.kind = 'approval'
     AND json_extract(e.body, '$.status') IN ('denied', 'expired')) AS refused
FROM routine_runs rr JOIN turns t ON t.id = rr.turn_id
WHERE rr.bot_id = ? AND rr.reported = 0 AND t.status IN ('done', 'failed', 'interrupted')
ORDER BY rr.created_at, rr.rowid
LIMIT sqlc.arg(page);

-- name: IsEventRun :one
SELECT EXISTS (SELECT 1 FROM routine_runs WHERE turn_id = ?) AS event;

-- name: GetEventRunState :one
-- What event run turn_id's status is made of: its turn's state, the limit that stopped it, and
-- its approval cards that wait (pending) or that refused a tool call (refused).
SELECT rr.turn_id, rr.bot_id, rr.routine_id, rr.routine_name, rr.started_by, rr.max_turns, rr.stop, rr.created_at,
  t.status, t.error, t.started_at, t.finished_at,
  (SELECT COUNT(*) FROM entries e WHERE e.turn_id = rr.turn_id AND e.kind = 'approval'
     AND json_extract(e.body, '$.status') = 'pending') AS pending,
  (SELECT COUNT(*) FROM entries e WHERE e.turn_id = rr.turn_id AND e.kind = 'approval'
     AND json_extract(e.body, '$.status') IN ('denied', 'expired')) AS refused
FROM routine_runs rr JOIN turns t ON t.id = rr.turn_id
WHERE rr.turn_id = ?;

-- name: ListRoutineRunHistory :many
-- The newest event runs of routine routine_id, newest first, with what their status is made of.
SELECT rr.turn_id, rr.started_by, rr.max_turns, rr.stop, rr.created_at,
  t.status, t.error, t.started_at, t.finished_at,
  (SELECT COUNT(*) FROM entries e WHERE e.turn_id = rr.turn_id AND e.kind = 'approval'
     AND json_extract(e.body, '$.status') = 'pending') AS pending,
  (SELECT COUNT(*) FROM entries e WHERE e.turn_id = rr.turn_id AND e.kind = 'approval'
     AND json_extract(e.body, '$.status') IN ('denied', 'expired')) AS refused
FROM routine_runs rr JOIN turns t ON t.id = rr.turn_id
WHERE rr.routine_id = sqlc.arg(routine_id)
ORDER BY rr.created_at DESC, rr.rowid DESC
LIMIT sqlc.arg(page);

-- name: GetTurnPrompt :one
SELECT prompt FROM turns WHERE id = ?;

-- name: InsertRoutineSkip :exec
INSERT INTO routine_skips (id, routine_id, started_by, created_at) VALUES (?, ?, ?, ?);

-- name: TrimRoutineSkips :exec
-- Deletes routine routine_id's skips but the newest keep.
DELETE FROM routine_skips
WHERE routine_skips.routine_id = sqlc.arg(routine_id) AND routine_skips.id NOT IN (
  SELECT kept.id FROM routine_skips kept WHERE kept.routine_id = sqlc.arg(routine_id)
  ORDER BY kept.created_at DESC, kept.rowid DESC LIMIT sqlc.arg(keep)
);

-- name: ListRoutineSkips :many
SELECT * FROM routine_skips WHERE routine_id = sqlc.arg(routine_id)
ORDER BY created_at DESC, rowid DESC
LIMIT sqlc.arg(page);

-- name: MarkRoutineRunsReported :exec
UPDATE routine_runs SET reported = 1 WHERE turn_id IN (sqlc.slice(ids));

-- name: GetRoutineLimits :one
SELECT * FROM routine_limits WHERE routine_id = ?;

-- name: ListRoutineLimitsOfBot :many
SELECT l.* FROM routine_limits l JOIN routines r ON r.id = l.routine_id WHERE r.bot_id = ?;

-- name: SetRoutineLimits :exec
INSERT INTO routine_limits (routine_id, max_turns, max_budget_usd, allow_grants) VALUES (?, ?, ?, ?)
ON CONFLICT (routine_id) DO UPDATE SET max_turns = excluded.max_turns, max_budget_usd = excluded.max_budget_usd, allow_grants = excluded.allow_grants;

-- name: GetRoutineTokenHash :one
SELECT token_hash FROM routine_tokens WHERE routine_id = ?;

-- name: ListRoutineTokensOfBot :many
SELECT t.routine_id FROM routine_tokens t JOIN routines r ON r.id = t.routine_id WHERE r.bot_id = ?;

-- name: SetRoutineToken :exec
INSERT INTO routine_tokens (routine_id, token_hash, created_at) VALUES (?, ?, ?)
ON CONFLICT (routine_id) DO UPDATE SET token_hash = excluded.token_hash, created_at = excluded.created_at;

-- name: DeleteRoutineToken :exec
DELETE FROM routine_tokens WHERE routine_id = ?;

-- name: CreateGitHubTrigger :one
-- The count and the insert are one statement, so concurrent saves cannot pass the limit
-- together. No row comes back when the routine is at the limit.
INSERT INTO github_triggers (id, routine_id, repo, category, action, filters, skip_mine, skip_bots, mark, since, created_at)
SELECT sqlc.arg(id), sqlc.arg(routine_id), sqlc.arg(repo), sqlc.arg(category), sqlc.arg(action), sqlc.arg(filters), sqlc.arg(skip_mine), sqlc.arg(skip_bots), sqlc.arg(mark), sqlc.arg(since), sqlc.arg(created_at)
WHERE (SELECT COUNT(*) FROM github_triggers AS g WHERE g.routine_id = sqlc.arg(routine_id)) < CAST(sqlc.arg(max_triggers) AS INTEGER)
RETURNING *;

-- name: WatchGitHubRepo :exec
INSERT INTO github_repos (repo) VALUES (?) ON CONFLICT (repo) DO NOTHING;

-- name: ListGitHubTriggers :many
-- The triggers of routine routine_id, with their repository's poll state and the count of
-- the events that they dropped since day_start.
SELECT t.id, t.routine_id, t.repo, t.category, t.action, t.filters, t.skip_mine, t.skip_bots, t.missed_at, t.created_at,
  r.limited_until, r.checked_at, r.error,
  (SELECT COUNT(*) FROM github_events e WHERE e.trigger_id = t.id AND e.outcome = 'filtered' AND e.created_at >= sqlc.arg(day_start)) AS filtered
FROM github_triggers t JOIN github_repos r ON r.repo = t.repo
WHERE t.routine_id = sqlc.arg(routine_id)
ORDER BY t.created_at, t.rowid;

-- name: ListGitHubTriggersOfBot :many
-- ListGitHubTriggers for every routine of bot bot_id.
SELECT t.id, t.routine_id, t.repo, t.category, t.action, t.filters, t.skip_mine, t.skip_bots, t.missed_at, t.created_at,
  r.limited_until, r.checked_at, r.error,
  (SELECT COUNT(*) FROM github_events e WHERE e.trigger_id = t.id AND e.outcome = 'filtered' AND e.created_at >= sqlc.arg(day_start)) AS filtered
FROM github_triggers t JOIN github_repos r ON r.repo = t.repo JOIN routines ro ON ro.id = t.routine_id
WHERE ro.bot_id = sqlc.arg(bot_id)
ORDER BY t.created_at, t.rowid;

-- name: DeleteGitHubTrigger :execrows
DELETE FROM github_triggers WHERE id = ? AND routine_id = ?;

-- name: ListPolledGitHubTriggers :many
-- The triggers of the routines that are not paused, by repository, with their repository's
-- poll state.
SELECT t.id, t.routine_id, t.repo, t.category, t.action, t.filters, t.skip_mine, t.skip_bots, t.mark, t.since,
  ro.bot_id, ro.name AS routine_name, r.etag, r.next_poll_at, r.limited_until, r.checked_at
FROM github_triggers t JOIN routines ro ON ro.id = t.routine_id JOIN github_repos r ON r.repo = t.repo
WHERE ro.enabled = 1
ORDER BY t.repo, t.created_at, t.rowid;

-- name: SetGitHubRepo :exec
UPDATE github_repos SET etag = ?, next_poll_at = ?, limited_until = ?, checked_at = ?, error = ? WHERE repo = ?;

-- name: FailGitHubRepo :exec
-- A read of repo failed: it waits until next_poll_at, and error, when set, is its state.
UPDATE github_repos SET next_poll_at = ?, limited_until = ?, error = ? WHERE repo = ?;

-- name: ForgetUnwatchedGitHubRepos :exec
DELETE FROM github_repos WHERE repo NOT IN (SELECT repo FROM github_triggers);

-- name: SetGitHubTriggerRead :exec
-- Trigger id read the events down to mark; missed_at, when set, is when it found that some
-- events were gone from GitHub before it read them.
UPDATE github_triggers SET mark = sqlc.arg(mark), missed_at = COALESCE(sqlc.narg(missed_at), missed_at)
WHERE id = sqlc.arg(id);

-- name: RestartPausedGitHubTriggers :exec
-- The triggers of routine routine_id on repo start from since and mark, if the routine is
-- paused: it resumes. A null mark keeps each trigger's mark.
UPDATE github_triggers SET since = sqlc.arg(since), mark = COALESCE(sqlc.narg(mark), mark)
WHERE routine_id = sqlc.arg(routine_id) AND repo = sqlc.arg(repo) AND (SELECT enabled FROM routines WHERE id = sqlc.arg(routine_id)) = 0;

-- name: GitHubEventHandled :one
-- Whether trigger trigger_id handled event event_id, or another trigger of routine routine_id
-- ran it or skipped it at an hourly limit.
SELECT EXISTS (
  SELECT 1 FROM github_events
  WHERE routine_id = sqlc.arg(routine_id) AND event_id = sqlc.arg(event_id) AND (trigger_id = sqlc.arg(trigger_id) OR outcome <> 'filtered')
);

-- name: InsertGitHubEvent :exec
INSERT INTO github_events (trigger_id, event_id, routine_id, outcome, created_at) VALUES (?, ?, ?, ?, ?);

-- name: PruneGitHubEvents :exec
DELETE FROM github_events WHERE created_at < ?;

-- name: GetTurnByNonce :one
SELECT * FROM turns WHERE bot_id = ? AND client_nonce = ?;

-- name: ListQueuedTurns :many
SELECT * FROM turns WHERE status = 'queued' ORDER BY created_at, rowid LIMIT ?;

-- name: StartTurn :execrows
UPDATE turns SET status = 'running', started_at = ? WHERE id = ? AND status = 'queued';

-- name: FinishTurn :exec
UPDATE turns SET status = ?, error = ?, finished_at = ? WHERE id = ?;

-- name: RequeueTurn :execrows
UPDATE turns SET status = 'queued', error = '', started_at = NULL, finished_at = NULL
WHERE id = ? AND status = 'running';

-- name: AbandonRunningTurns :many
UPDATE turns SET status = 'interrupted', error = 'server restarted', finished_at = ?
WHERE status = 'running'
RETURNING *;

-- name: InsertMemory :execrows
INSERT INTO memories (id, scope_key, tier, fact, learned_by, created_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (scope_key, fact) DO NOTHING;

-- name: DeleteMemoryByFact :execrows
DELETE FROM memories WHERE scope_key = ? AND fact = ?;

-- name: DeleteMemory :execrows
DELETE FROM memories WHERE id = ?;

-- name: ListMemoriesForBot :many
SELECT * FROM memories
WHERE scope_key IN (sqlc.arg(bot_id), 'user', sqlc.arg(team_key))
ORDER BY created_at DESC;

-- name: DeleteMemoriesInScope :exec
DELETE FROM memories WHERE scope_key = ?;

-- name: PruneNotes :execrows
DELETE FROM memories WHERE tier = 'note' AND created_at < ?;

-- name: CreateRoutine :one
-- The count and the insert are one statement, so concurrent creates cannot
-- pass the limit together. No row comes back when the bot is at the limit.
INSERT INTO routines (id, bot_id, name, prompt, schedule, enabled, next_run_at, created_at, updated_at)
SELECT sqlc.arg(id), sqlc.arg(bot_id), sqlc.arg(name), sqlc.arg(prompt), sqlc.arg(schedule), sqlc.arg(enabled), sqlc.arg(next_run_at), sqlc.arg(created_at), sqlc.arg(updated_at)
WHERE (SELECT COUNT(*) FROM routines AS r WHERE r.bot_id = sqlc.arg(bot_id)) < CAST(sqlc.arg(max_routines) AS INTEGER)
RETURNING *;

-- name: GetRoutine :one
SELECT * FROM routines WHERE id = ?;

-- name: ListRoutines :many
SELECT * FROM routines WHERE bot_id = ? ORDER BY created_at, rowid;

-- name: UpdateRoutine :one
UPDATE routines
SET name = ?, prompt = ?, schedule = ?, enabled = ?, next_run_at = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteRoutine :execrows
DELETE FROM routines WHERE id = ?;

-- name: ListDueRoutines :many
SELECT * FROM routines WHERE enabled = 1 AND next_run_at IS NOT NULL AND next_run_at <= ?;

-- name: ListUpcomingRoutines :many
SELECT * FROM routines WHERE enabled = 1 AND next_run_at > ?;

-- name: MarkRoutineFired :exec
UPDATE routines SET last_run_at = ?, last_run_by = ?, next_run_at = ? WHERE id = ?;

-- name: SetRoutineNextRun :exec
UPDATE routines SET next_run_at = ? WHERE id = ?;

-- name: SetRoutineLastRun :exec
UPDATE routines SET last_run_at = ?, last_run_by = ? WHERE id = ?;

-- name: AddToolGrant :exec
INSERT INTO tool_grants (bot_id, tool_name, created_at) VALUES (?, ?, ?)
ON CONFLICT (bot_id, tool_name) DO NOTHING;

-- name: ListToolGrants :many
SELECT tool_name FROM tool_grants WHERE bot_id = ? ORDER BY tool_name;

-- name: DeleteToolGrant :execrows
DELETE FROM tool_grants WHERE bot_id = ? AND tool_name = ?;

-- name: ListOpenEntries :many
SELECT * FROM entries
WHERE (kind = 'approval' AND json_extract(body, '$.status') = 'pending')
   OR (kind = 'activity' AND json_extract(body, '$.status') = 'running');

-- name: CancelQueuedRoomTurns :exec
UPDATE turns SET status = 'interrupted', error = 'stopped by the user', finished_at = ?
WHERE room_id = ? AND status = 'queued';

-- name: CancelQueuedTurnsOf :exec
UPDATE turns SET status = 'interrupted', error = 'the bot was deleted', finished_at = ?
WHERE (bot_id = sqlc.arg(id) OR room_id = sqlc.arg(id)) AND status = 'queued';

-- name: AddRoomMember :exec
INSERT INTO room_members (room_id, bot_id) VALUES (?, ?)
ON CONFLICT (room_id, bot_id) DO NOTHING;

-- name: RemoveRoomMember :exec
DELETE FROM room_members WHERE room_id = ? AND bot_id = ?;

-- name: ListRoomMembers :many
SELECT rm.room_id, rm.bot_id, rm.claude_session_id, rm.last_seen_seq, b.name, b.model, b.effort,
  CAST(COALESCE(e.engine, 'claude') AS TEXT) AS engine
FROM room_members rm JOIN bots b ON b.id = rm.bot_id LEFT JOIN bot_engines e ON e.bot_id = b.id
WHERE rm.room_id = ?
ORDER BY b.position, b.created_at, b.rowid;

-- name: ListAllRoomMembers :many
SELECT rm.room_id, rm.bot_id, b.name, b.model, b.effort, CAST(COALESCE(e.engine, 'claude') AS TEXT) AS engine
FROM room_members rm JOIN bots b ON b.id = rm.bot_id LEFT JOIN bot_engines e ON e.bot_id = b.id
ORDER BY b.position, b.created_at, b.rowid;

-- name: ListRoomsOfBot :many
SELECT b.* FROM bots b JOIN room_members rm ON rm.room_id = b.id
WHERE rm.bot_id = ?
ORDER BY b.position, b.created_at, b.rowid;

-- name: SetRoomMemberSession :exec
UPDATE room_members SET claude_session_id = ? WHERE room_id = ? AND bot_id = ?;

-- name: SetRoomMemberSeen :exec
UPDATE room_members SET last_seen_seq = ? WHERE room_id = ? AND bot_id = ?;

-- name: GetStepSession :one
SELECT claude_session_id, last_seen_seq, prompt_session_id, prompt FROM step_sessions WHERE item_id = ? AND bot_id = ? AND role = ?;

-- name: SetStepSession :exec
INSERT INTO step_sessions (item_id, bot_id, role, claude_session_id) VALUES (?, ?, ?, ?)
ON CONFLICT (item_id, bot_id, role) DO UPDATE SET claude_session_id = excluded.claude_session_id;

-- name: SetStepSessionSeen :exec
UPDATE step_sessions SET last_seen_seq = ? WHERE item_id = ? AND bot_id = ? AND role = ?;

-- name: SetStepSessionPrompt :exec
UPDATE step_sessions SET prompt_session_id = ?, prompt = ? WHERE item_id = ? AND bot_id = ? AND role = ?;

-- name: ReplaceStepSessionPrompt :execrows
UPDATE step_sessions SET prompt_session_id = sqlc.arg(session_id), prompt = sqlc.arg(prompt)
WHERE item_id = sqlc.arg(item_id) AND bot_id = sqlc.arg(bot_id) AND role = sqlc.arg(role)
  AND prompt_session_id = sqlc.arg(was_session_id) AND prompt = sqlc.arg(was_prompt);

-- name: DeleteTeamStepSessions :exec
DELETE FROM step_sessions WHERE item_id IN (SELECT id FROM items WHERE team_id = ?);

-- name: ListConversationAfterSeq :many
SELECT * FROM entries
WHERE bot_id = ? AND seq > ? AND kind IN ('user', 'bot', 'agent')
ORDER BY seq
LIMIT ?;

-- name: ListLatestConversation :many
SELECT * FROM entries
WHERE bot_id = ? AND seq < ? AND kind IN ('user', 'bot', 'agent')
ORDER BY seq DESC
LIMIT ?;

-- name: InsertInboxMessage :exec
INSERT INTO agent_inbox (id, bot_id, from_bot_id, from_name, text, created_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: ListInbox :many
SELECT * FROM agent_inbox WHERE bot_id = ? ORDER BY created_at, rowid;

-- name: DeleteInboxMessage :exec
DELETE FROM agent_inbox WHERE id = ?;

-- name: ListBotsWithPendingApprovals :many
SELECT DISTINCT bot_id FROM entries
WHERE kind = 'approval' AND json_extract(body, '$.status') = 'pending';

-- name: CountOpenQuestions :many
-- How many open questions each bot or room has.
SELECT bot_id, COUNT(*) AS n FROM entries
WHERE kind = 'bot' AND json_extract(body, '$.questionState') = 'open'
GROUP BY bot_id;

-- name: ListOpenQuestionEntries :many
SELECT * FROM entries
WHERE bot_id = ? AND kind = 'bot' AND json_extract(body, '$.questionState') = 'open'
ORDER BY seq;

-- name: ListAllOpenQuestionEntries :many
SELECT * FROM entries
WHERE kind = 'bot' AND json_extract(body, '$.questionState') = 'open'
ORDER BY bot_id, seq;

-- name: ListClosedQuestionEntries :many
-- The questions of a chat that closed in the given way after a time (ms).
SELECT * FROM entries
WHERE bot_id = sqlc.arg(bot_id) AND kind = 'bot'
  AND json_extract(body, '$.questionState') = sqlc.arg(state)
  AND json_extract(body, '$.closedAt') > CAST(sqlc.arg(after) AS INTEGER)
ORDER BY seq;

-- name: ListClosedQuestionsSince :many
-- The questions of every chat that closed at or after a time (ms), newest first.
SELECT * FROM entries
WHERE kind = 'bot'
  AND json_extract(body, '$.questionState') IN ('answered', 'dismissed', 'withdrawn')
  AND json_extract(body, '$.closedAt') >= CAST(sqlc.arg(since) AS INTEGER)
ORDER BY json_extract(body, '$.closedAt') DESC, seq DESC;

-- name: SetBotPosition :exec
UPDATE bots SET position = ? WHERE id = ?;

-- name: InsertArtifact :one
INSERT INTO artifacts (id, kind, title, content, links, author_id, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetArtifact :one
SELECT * FROM artifacts WHERE id = ?;

-- name: UpdateArtifact :one
UPDATE artifacts
SET kind = ?, title = ?, content = ?, links = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteArtifact :execrows
DELETE FROM artifacts WHERE id = ?;

-- name: ListArtifactTags :many
SELECT tag FROM artifact_tags WHERE artifact_id = ? ORDER BY tag;

-- name: DeleteArtifactTags :exec
DELETE FROM artifact_tags WHERE artifact_id = ?;

-- name: InsertArtifactTag :exec
INSERT INTO artifact_tags (artifact_id, tag) VALUES (?, ?);

-- name: SearchArtifacts :many
SELECT id, kind, title, links, author_id, created_at, updated_at FROM artifacts a
WHERE (sqlc.narg(kind) IS NULL OR a.kind = sqlc.narg(kind))
  AND (sqlc.narg(author_id) IS NULL OR a.author_id = sqlc.narg(author_id))
  AND (sqlc.narg(tag) IS NULL OR EXISTS (SELECT 1 FROM artifact_tags t WHERE t.artifact_id = a.id AND t.tag = sqlc.narg(tag)))
  AND (sqlc.narg(query) IS NULL OR instr(lower(a.title), lower(sqlc.narg(query))) > 0 OR instr(lower(a.content), lower(sqlc.narg(query))) > 0)
ORDER BY a.updated_at DESC, a.rowid DESC
LIMIT sqlc.arg(max_rows);

-- name: ListTagsForArtifacts :many
SELECT artifact_id, tag FROM artifact_tags
WHERE artifact_id IN (sqlc.slice(ids))
ORDER BY artifact_id, tag;

-- name: CreateTeam :exec
INSERT INTO teams (team_id, lead_bot_id, agreement, goal_budget, default_model, default_effort, inbox_max, inbox_per_sender, decision_minutes, daily_budget, budget_since) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetTeam :one
SELECT * FROM teams WHERE team_id = ?;

-- name: ListTeams :many
SELECT * FROM teams;

-- name: UpdateTeam :exec
-- A wait and a pause note belong to one limit: a changed daily_budget
-- clears both, so reaching the new limit the same day notes and asks again.
UPDATE teams SET lead_bot_id = sqlc.arg(lead_bot_id), agreement = sqlc.arg(agreement), goal_budget = sqlc.arg(goal_budget),
  default_model = sqlc.arg(default_model), default_effort = sqlc.arg(default_effort),
  inbox_max = sqlc.arg(inbox_max), inbox_per_sender = sqlc.arg(inbox_per_sender), decision_minutes = sqlc.arg(decision_minutes),
  budget_noted_on = CASE WHEN daily_budget = sqlc.arg(daily_budget) THEN budget_noted_on ELSE '' END,
  budget_waited_on = CASE WHEN daily_budget = sqlc.arg(daily_budget) THEN budget_waited_on ELSE '' END,
  daily_budget = sqlc.arg(daily_budget)
WHERE team_id = sqlc.arg(team_id);

-- name: GetTeamReviewer :one
SELECT bot_id FROM team_reviewers WHERE team_id = ?;

-- name: ListTeamReviewers :many
SELECT * FROM team_reviewers;

-- name: SetTeamReviewer :exec
INSERT INTO team_reviewers (team_id, bot_id) VALUES (?, ?)
ON CONFLICT (team_id) DO UPDATE SET bot_id = excluded.bot_id;

-- name: DeleteTeamReviewer :exec
DELETE FROM team_reviewers WHERE team_id = ?;

-- name: CountTeamTurnsBetween :one
-- The turns that count against a team's daily budget and started in
-- [from_ms, to_ms): every turn in the team's room (chat, inherited and board
-- work), or of a task of the team outside any room. Left out: the lead's
-- decisions and its other board wakes on no task, which are free.
SELECT COUNT(*) FROM turns t
WHERE t.started_at >= CAST(sqlc.arg(from_ms) AS INTEGER) AND t.started_at < CAST(sqlc.arg(to_ms) AS INTEGER)
  AND t.decision = 0 AND NOT (t.board_role = 'lead' AND t.goal_id = '')
  AND (t.room_id = sqlc.arg(team_id)
    OR (t.room_id = '' AND t.goal_id IN (SELECT g.id FROM goals g WHERE g.team_id = sqlc.arg(team_id))));

-- name: NoteTeamBudgetPause :execrows
-- Marks the local day whose budget pause the team's channel was told of; no
-- row changes when it was told already.
UPDATE teams SET budget_noted_on = sqlc.arg(day) WHERE team_id = sqlc.arg(team_id) AND budget_noted_on <> sqlc.arg(day);

-- name: DismissOffTask :exec
-- The user puts away the team's turns on no task up to now (ms). The time
-- never goes back, so a second call keeps the later of the two.
INSERT INTO off_task_dismissals (team_id, dismissed_at) VALUES (sqlc.arg(team_id), sqlc.arg(at))
ON CONFLICT (team_id) DO UPDATE SET dismissed_at = MAX(dismissed_at, excluded.dismissed_at);

-- name: DismissGoal :execrows
-- The user puts away a task that its lead pushed back. A second call keeps
-- the first time.
INSERT INTO goal_dismissals (goal_id, dismissed_at) VALUES (sqlc.arg(id), sqlc.arg(at)) ON CONFLICT (goal_id) DO NOTHING;

-- name: GetGoalDismissal :one
-- When the user put task id away, or 0.
SELECT CAST(COALESCE((SELECT dismissed_at FROM goal_dismissals WHERE goal_id = sqlc.arg(id)), 0) AS INTEGER) AS dismissed_at;

-- name: ListSentDismissals :many
-- When the user put away each task that team from_team_id sent since a time (ms).
SELECT d.goal_id, d.dismissed_at FROM goal_dismissals d JOIN goals g ON g.id = d.goal_id
WHERE g.origin = 'handoff' AND g.from_team_id = sqlc.arg(from_team_id) AND g.created_at >= sqlc.arg(since);

-- name: WaitTeamBudget :execrows
-- The user waits out the team's budget pause until the local day ends.
UPDATE teams SET budget_waited_on = sqlc.arg(day) WHERE team_id = sqlc.arg(team_id);

-- name: InsertGoal :one
INSERT INTO goals (id, team_id, text, state, budget, queue_pos, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: InsertTask :one
-- A task that arrives in its team's inbox, or that the user starts at once.
INSERT INTO goals (id, team_id, text, state, budget, queue_pos, created_at, origin, from_team_id, from_bot_id, from_goal_id, brief, artifact_ids, depth, waits_on_item_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: ListIncomingGoals :many
SELECT * FROM goals WHERE team_id = ? AND state = 'incoming' ORDER BY created_at, rowid;

-- name: ListInboxGoals :many
-- The tasks in a team's inbox: waiting for a decision, asked, or deferred.
SELECT * FROM goals WHERE team_id = ? AND state IN ('incoming', 'later') ORDER BY created_at, rowid;

-- name: ListDoneGoals :many
-- A team's tasks that are done and wait for approval.
SELECT * FROM goals WHERE team_id = ? AND state = 'delivered' ORDER BY created_at, rowid;

-- name: SetGoalLater :execrows
UPDATE goals SET state = 'later', later_until = sqlc.arg(later_until), intake_note = sqlc.arg(intake_note), asked_at = 0,
  decision_ms = 0, decision_tick = 0, missed_at = 0
WHERE id = sqlc.arg(id) AND state = 'incoming';

-- name: ListDueLaterGoals :many
SELECT * FROM goals WHERE state = 'later' AND later_until <= sqlc.arg(now) ORDER BY later_until, rowid;

-- name: ReturnToInbox :execrows
-- A deferred task that came due, or a stopped one that is reopened, goes back to the inbox.
UPDATE goals SET state = 'incoming', later_until = 0, queue_pos = 0, pinned = 0, decision_ms = 0, decision_tick = 0, missed_at = 0
WHERE id = sqlc.arg(id) AND state = sqlc.arg(from_state);

-- name: PassGoal :execrows
UPDATE goals SET team_id = sqlc.arg(team_id), passes = passes + 1, passed_by = sqlc.arg(passed_by), intake_note = sqlc.arg(intake_note), asked_at = 0,
  decision_ms = 0, decision_tick = 0, missed_at = 0
WHERE id = sqlc.arg(id) AND state = 'incoming' AND team_id = sqlc.arg(from_team_id);

-- name: ListClockedGoals :many
-- The tasks whose decision clock may run: in an inbox, with no question to
-- the sender waiting, and not yet left to the user.
SELECT * FROM goals WHERE state = 'incoming' AND asked_at = 0 AND missed_at = 0
ORDER BY team_id, created_at, rowid;

-- name: SetDecisionClock :execrows
UPDATE goals SET decision_ms = sqlc.arg(decision_ms), decision_tick = sqlc.arg(decision_tick)
WHERE id = sqlc.arg(id) AND state = 'incoming' AND missed_at = 0;

-- name: MissDecision :execrows
UPDATE goals SET decision_ms = sqlc.arg(decision_ms), decision_tick = 0, missed_at = sqlc.arg(missed_at)
WHERE id = sqlc.arg(id) AND state = 'incoming' AND missed_at = 0;

-- name: ListNeedsUserGoals :many
-- The tasks that only the user decides on now: a missed decision, or asked
-- or passed on too often.
SELECT * FROM goals WHERE state = 'incoming' AND (missed_at > 0 OR ask_rounds > sqlc.arg(max_ask_rounds) OR passes > sqlc.arg(max_passes))
ORDER BY created_at, rowid;

-- name: ListDeliveredUserGoals :many
-- The tasks that are done and wait for the user's approval: the user's own,
-- and those the user handed over, which have no sending lead
-- (Goal.userApproves holds the same rule).
SELECT * FROM goals WHERE state = 'delivered' AND (origin = 'user' OR (origin = 'handoff' AND from_bot_id = ''))
ORDER BY created_at, rowid;

-- name: SetGoalPinned :execrows
UPDATE goals SET pinned = ? WHERE id = ? AND state = 'queued';

-- name: InsertGoalEvent :exec
INSERT INTO goal_events (id, goal_id, kind, actor_id, actor_name, text, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: LatestGoalEventAt :one
-- When the latest decision on a task was made (ms), or 0.
SELECT CAST(COALESCE(MAX(created_at), 0) AS INTEGER) FROM goal_events WHERE goal_id = ?;

-- name: ListGoalEvents :many
SELECT * FROM goal_events WHERE goal_id = ? ORDER BY created_at, rowid;

-- name: CountQueuedDecisionTurns :one
SELECT COUNT(*) FROM turns
WHERE bot_id = ? AND room_id = ? AND goal_id = ? AND board_role = 'lead' AND decision = 1 AND status = 'queued';

-- name: CountIncomingGoals :many
SELECT team_id, COUNT(*) AS n FROM goals WHERE state = 'incoming' GROUP BY team_id;

-- name: ListStoppedGoals :many
-- The stopped tasks of a team that were stopped since a time (ms), the one
-- stopped last first.
SELECT * FROM goals
WHERE team_id = sqlc.arg(team_id) AND state = 'stopped'
  AND (SELECT MAX(ev.created_at) FROM goal_events ev WHERE ev.goal_id = goals.id AND ev.kind = 'stopped') >= sqlc.arg(since)
ORDER BY (SELECT MAX(ev.created_at) FROM goal_events ev WHERE ev.goal_id = goals.id AND ev.kind = 'stopped') DESC, rowid DESC;

-- name: ListHandedOverGoals :many
-- The handoffs of a team since a time (ms), newest first.
SELECT * FROM goals WHERE origin = 'handoff' AND from_team_id = sqlc.arg(from_team_id) AND created_at >= sqlc.arg(since)
ORDER BY created_at DESC, rowid DESC;

-- name: AcceptHandoffGoal :execrows
UPDATE goals SET state = sqlc.arg(state), budget = sqlc.arg(budget), queue_pos = sqlc.arg(queue_pos), asked_at = 0
WHERE id = sqlc.arg(id) AND state = 'incoming';

-- name: AskAboutHandoff :execrows
UPDATE goals SET intake_note = sqlc.arg(intake_note), asked_at = sqlc.arg(asked_at), ask_rounds = sqlc.arg(ask_rounds), decision_tick = 0
WHERE id = sqlc.arg(id) AND state = 'incoming' AND ask_rounds = sqlc.arg(from_rounds);

-- name: AnswerHandoffGoal :execrows
UPDATE goals SET brief = sqlc.arg(brief), asked_at = 0
WHERE id = sqlc.arg(id) AND state = 'incoming' AND brief = sqlc.arg(from_brief);

-- name: DeclineHandoffGoal :execrows
UPDATE goals SET state = 'declined', intake_note = sqlc.arg(intake_note), asked_at = 0
WHERE id = sqlc.arg(id) AND state = 'incoming';

-- name: ListQueuedGoals :many
SELECT * FROM goals WHERE team_id = ? AND state = 'queued' ORDER BY queue_pos, rowid;

-- name: ActivateGoal :execrows
UPDATE goals SET state = 'active', budget = sqlc.arg(budget), queue_pos = 0
WHERE id = sqlc.arg(id) AND state = 'queued';

-- name: SetQueuePos :exec
UPDATE goals SET queue_pos = ? WHERE id = ? AND state = 'queued';

-- name: GetGoal :one
SELECT * FROM goals WHERE id = ?;

-- name: GetLatestGoal :one
-- A goal that never started (queued, incoming, declined, or one withdrawn
-- or cancelled before it started, which left its budget 0) is not the
-- team's latest goal, whoever sent it.
SELECT * FROM goals WHERE team_id = ? AND state NOT IN ('queued', 'incoming', 'later', 'declined')
  AND NOT (state = 'ended' AND budget = 0)
ORDER BY state IN ('active', 'paused') DESC, state = 'delivered' DESC, created_at DESC, rowid DESC
LIMIT 1;

-- name: ListOpenGoals :many
SELECT * FROM goals WHERE state IN ('active', 'delivered', 'paused') ORDER BY created_at, rowid;

-- name: SetGoalState :execrows
UPDATE goals SET state = sqlc.arg(state), queue_pos = 0
WHERE id = sqlc.arg(id) AND state = sqlc.arg(from_state);

-- name: SetGoalBudget :exec
UPDATE goals SET budget = ? WHERE id = ?;

-- name: GetTurnGoal :one
SELECT goal_id FROM turns WHERE id = ?;

-- name: CountGoalTurns :one
-- The goal's turns so far: its board turns in its own team's room. Another
-- team's work on a request of the goal counts on that team's daily budget.
SELECT COUNT(*) FROM turns
WHERE goal_id = sqlc.arg(goal_id) AND started_at IS NOT NULL AND board_role NOT IN ('', 'retro') AND decision = 0
  AND room_id = (SELECT g.team_id FROM goals g WHERE g.id = sqlc.arg(goal_id));

-- name: CancelQueuedGoalTurns :exec
UPDATE turns SET status = 'interrupted', error = 'the goal ended', finished_at = ?
WHERE goal_id = ? AND status = 'queued' AND board_role <> '';

-- name: InsertItem :one
INSERT INTO items (id, team_id, goal_id, title, brief, acceptance, state, owner_id, reviewer_id, depends_on, created_by, position, created_at, updated_at)
VALUES (
  sqlc.arg(id), sqlc.arg(team_id), sqlc.arg(goal_id), sqlc.arg(title), sqlc.arg(brief), sqlc.arg(acceptance), 'todo',
  sqlc.arg(owner_id), sqlc.arg(reviewer_id), sqlc.arg(depends_on), sqlc.arg(created_by),
  (SELECT COALESCE(MAX(i.position), 0) + 1 FROM items i WHERE i.goal_id = sqlc.arg(goal_id)),
  sqlc.arg(created_at), sqlc.arg(updated_at)
)
RETURNING *;

-- name: GetItem :one
SELECT * FROM items WHERE id = ?;

-- name: ListGoalItems :many
SELECT * FROM items WHERE goal_id = ? ORDER BY position;

-- name: UpdateItem :execrows
UPDATE items
SET state = sqlc.arg(state), owner_id = sqlc.arg(owner_id), reviewer_id = sqlc.arg(reviewer_id),
    result = sqlc.arg(result), note = sqlc.arg(note), blocked_from = sqlc.arg(blocked_from),
    review_rounds = sqlc.arg(review_rounds), updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND state = sqlc.arg(from_state);

-- name: StartItem :execrows
UPDATE items SET state = 'doing', updated_at = ?
WHERE id = ? AND owner_id = ? AND state IN ('todo', 'doing');

-- name: ListMemberItems :many
SELECT i.* FROM items i JOIN goals g ON g.id = i.goal_id
WHERE i.team_id = sqlc.arg(team_id) AND (i.owner_id = sqlc.arg(bot_id) OR i.reviewer_id = sqlc.arg(bot_id))
  AND i.state NOT IN ('done', 'dropped') AND g.state IN ('active', 'delivered', 'paused')
ORDER BY i.created_at, i.rowid;

-- name: ListReviewsBy :many
SELECT i.title FROM items i JOIN goals g ON g.id = i.goal_id
WHERE i.team_id = ? AND i.reviewer_id = ? AND i.state = 'review' AND g.state IN ('active', 'delivered', 'paused')
ORDER BY i.rowid;

-- name: CancelQueuedTurnsOfBotInRoom :exec
UPDATE turns SET status = 'interrupted', error = 'the bot left the team', finished_at = ?
WHERE bot_id = ? AND room_id = ? AND status = 'queued';

-- name: CountOpenGoalTurns :one
SELECT COUNT(*) FROM turns WHERE goal_id = ? AND status IN ('queued', 'running') AND board_role <> '';

-- name: LastGoalTurnStatus :one
SELECT status FROM turns WHERE goal_id = ? AND status NOT IN ('queued', 'running') AND board_role <> ''
ORDER BY created_at DESC, rowid DESC LIMIT 1;

-- name: FailedLeadTurnsSinceDone :one
-- The lead's failed board turns on the goal since the last turn that ended
-- well, of the goal or of the lead in the team, and the id of the last
-- failed one. Insertion order (rowid) orders them: turns queued in the same
-- millisecond have the same created_at.
SELECT COUNT(*) AS failed,
  CAST(COALESCE((SELECT l.id FROM turns l WHERE l.goal_id = sqlc.arg(goal_id) AND l.bot_id = sqlc.arg(lead_id) AND l.board_role <> '' AND l.status = 'failed'
    ORDER BY l.rowid DESC LIMIT 1), '') AS TEXT) AS last_failed_id
FROM turns f
WHERE f.goal_id = sqlc.arg(goal_id) AND f.bot_id = sqlc.arg(lead_id) AND f.board_role <> '' AND f.status = 'failed'
  AND f.rowid > COALESCE((SELECT MAX(d.rowid) FROM turns d WHERE d.status = 'done'
    AND (d.goal_id = sqlc.arg(goal_id) OR (d.bot_id = sqlc.arg(lead_id) AND d.room_id = sqlc.arg(team_id)))), 0);

-- name: CountTurnNotes :one
-- Board notes in a team's channel with text about one turn.
SELECT COUNT(*) FROM entries
WHERE bot_id = sqlc.arg(team_id) AND turn_id = sqlc.arg(turn_id) AND kind = 'event' AND json_extract(body, '$.text') = sqlc.arg(text);

-- name: CountOpenTurnsOfBotInRoom :one
SELECT COUNT(*) FROM turns WHERE bot_id = ? AND room_id = ? AND status IN ('queued', 'running');

-- name: CountOpenSessionTurns :one
SELECT COUNT(*) FROM turns
WHERE bot_id = sqlc.arg(bot_id) AND room_id = sqlc.arg(room_id) AND status IN ('queued', 'running')
  AND (CASE WHEN board_role IN ('work', 'review') THEN board_role ELSE '' END) = sqlc.arg(role)
  AND (CASE WHEN board_role IN ('work', 'review') THEN item_id ELSE '' END) = sqlc.arg(item_id);

-- name: CancelTurn :execrows
UPDATE turns SET status = 'interrupted', error = ?, finished_at = ? WHERE id = ? AND status = 'queued';

-- name: CancelQueuedItemTurns :exec
UPDATE turns SET status = 'interrupted', error = 'the item changed', finished_at = ?
WHERE item_id = ? AND status = 'queued' AND board_role <> '';

-- name: CountOpenItemTurns :one
SELECT COUNT(*) FROM turns
WHERE item_id = ? AND bot_id = ? AND status IN ('queued', 'running') AND board_role <> '';

-- name: CountQueuedLeadTurns :one
SELECT COUNT(*) FROM turns
WHERE bot_id = ? AND room_id = ? AND item_id = '' AND status = 'queued'
  AND (goal_id = ? OR goal_id = '') AND board_role <> 'retro';

-- name: ListTeamsWithPausedGoals :many
SELECT team_id FROM goals WHERE state = 'paused';

-- name: QueueUserPostTurn :execrows
-- Queues the room turn that a user's post gives a member, unless one waits
-- already: that turn sees every post that came before it starts.
INSERT INTO turns (id, bot_id, source, prompt, status, room_id, hops, goal_id, item_id, board_role, created_at)
SELECT sqlc.arg(id), sqlc.arg(bot_id), 'room', sqlc.arg(prompt), 'queued', sqlc.arg(room_id), 0, sqlc.arg(goal_id), '', '', sqlc.arg(created_at)
WHERE NOT EXISTS (
  SELECT 1 FROM turns
  WHERE bot_id = sqlc.arg(bot_id) AND room_id = sqlc.arg(room_id) AND source = 'room' AND status = 'queued'
    AND hops = 0 AND item_id = '' AND board_role = ''
);

-- name: InsertItemEvent :exec
INSERT INTO item_events (id, item_id, kind, actor_id, actor_name, round, text, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListItemEvents :many
SELECT * FROM item_events WHERE item_id = ? ORDER BY created_at, rowid;

-- name: PreviousTurnStart :one
SELECT CAST(COALESCE(MAX(started_at), 0) AS INTEGER) AS started FROM turns
WHERE bot_id = ? AND room_id = ? AND id != ? AND started_at IS NOT NULL;

-- name: ListOffTaskTurns :many
-- The turns of a team since a time (ms) that are on no task (spec 9cf81412
-- section 5 point 4), oldest first, with the first post of the bot in the
-- turn. Left out: the lead's board turns (decisions and its other wakes),
-- retros, and the turns of the lead that a user post woke, which are the
-- talk of the lead with the user. Turns that started before the user put
-- the team's turns on no task away (off_task_dismissals) are left out too.
SELECT t.id, t.bot_id, b.name, CAST(t.started_at AS INTEGER) AS started_at, t.prompt,
  CAST(COALESCE((SELECT json_extract(e.body, '$.text') FROM entries e
    WHERE e.bot_id = t.room_id AND e.turn_id = t.id AND e.kind = 'bot' AND json_extract(e.body, '$.speakerId') = t.bot_id
    ORDER BY e.seq LIMIT 1), '') AS TEXT) AS first_post
FROM turns t JOIN bots b ON b.id = t.bot_id
WHERE t.room_id = sqlc.arg(team_id) AND t.goal_id = '' AND t.board_role NOT IN ('lead', 'retro')
  AND t.started_at >= CAST(sqlc.arg(since) AS INTEGER)
  AND t.started_at > COALESCE((SELECT d.dismissed_at FROM off_task_dismissals d WHERE d.team_id = sqlc.arg(team_id)), 0)
  AND NOT (t.source = 'room' AND t.hops = 0 AND t.board_role = '' AND t.bot_id = sqlc.arg(lead_id))
ORDER BY t.started_at, t.rowid;

-- name: AttachOffTaskTurn :execrows
-- Attaches a turn of a team that is on no task to the task made from it. It
-- stays a conversation turn, with no board role, so it does not count
-- against the budget of the task.
UPDATE turns SET goal_id = sqlc.arg(goal_id)
WHERE id = sqlc.arg(id) AND room_id = sqlc.arg(team_id) AND goal_id = '' AND board_role NOT IN ('lead', 'retro')
  AND started_at IS NOT NULL;

-- name: OffTaskShare :many
-- The measure of acceptance criterion 21; docs/measures/off-task-share.sql
-- holds the same SELECT, and a test keeps them equal.
SELECT tm.team_id,
  CAST(COALESCE(SUM(t.goal_id = ''), 0) AS INTEGER) AS off_task,
  COUNT(t.id) AS total
FROM teams tm JOIN turns t ON t.room_id = tm.team_id
WHERE t.started_at >= sqlc.arg(from_ms) AND t.started_at < sqlc.arg(to_ms) AND t.board_role <> 'lead'
  AND NOT (t.source = 'room' AND t.hops = 0 AND t.board_role = '' AND t.bot_id = COALESCE(
    (SELECT rm.bot_id FROM room_members rm WHERE rm.room_id = tm.team_id AND rm.bot_id = tm.lead_bot_id),
    (SELECT rm.bot_id FROM room_members rm JOIN bots b ON b.id = rm.bot_id WHERE rm.room_id = tm.team_id
     ORDER BY b.position, b.created_at, b.rowid LIMIT 1),
    ''))
GROUP BY tm.team_id
ORDER BY tm.team_id;

-- name: CountChatMessagesSince :one
SELECT count(*) FROM entries WHERE kind IN ('user', 'bot', 'agent') AND created_at > ?;

-- name: CountMemoriesSince :one
SELECT count(*) FROM memories WHERE created_at > ?;

-- name: CountRoutinesChangedSince :one
SELECT count(*) FROM routines WHERE updated_at > ?;

-- name: InsertPhoneSession :exec
INSERT INTO phone_sessions (id, name, scope, token_hash, paired_by, created_at, last_seen_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetPhoneSessionByHash :one
SELECT * FROM phone_sessions WHERE token_hash = ?;

-- name: GetPhoneSession :one
SELECT * FROM phone_sessions WHERE id = ?;

-- name: ListPhoneSessions :many
SELECT * FROM phone_sessions ORDER BY created_at, rowid;

-- name: TouchPhoneSession :exec
UPDATE phone_sessions SET last_seen_at = sqlc.arg(at) WHERE id = sqlc.arg(id) AND last_seen_at < sqlc.arg(at);

-- name: RevokePhoneSession :execrows
UPDATE phone_sessions SET revoked_at = sqlc.arg(at) WHERE id = sqlc.arg(id) AND revoked_at = 0;

-- name: RevokeAllPhoneSessions :execrows
UPDATE phone_sessions SET revoked_at = sqlc.arg(at) WHERE revoked_at = 0;

-- name: GetSessionPrompt :one
SELECT session_id, prompt FROM session_prompts WHERE bot_id = ? AND chat_id = ?;

-- name: ReplaceSessionPrompt :execrows
UPDATE session_prompts SET session_id = sqlc.arg(session_id), prompt = sqlc.arg(prompt)
WHERE bot_id = sqlc.arg(bot_id) AND chat_id = sqlc.arg(chat_id) AND session_id = sqlc.arg(was_session_id) AND prompt = sqlc.arg(was_prompt);

-- name: AddSessionPrompt :execrows
INSERT INTO session_prompts (bot_id, chat_id, session_id, prompt) VALUES (?, ?, ?, ?)
ON CONFLICT (bot_id, chat_id) DO NOTHING;

-- name: SetSessionPrompt :exec
INSERT INTO session_prompts (bot_id, chat_id, session_id, prompt) VALUES (?, ?, ?, ?)
ON CONFLICT (bot_id, chat_id) DO UPDATE SET session_id = excluded.session_id, prompt = excluded.prompt;

-- name: SetTurnUsage :exec
INSERT INTO turn_usage (turn_id, bot_id, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, calls, context_tokens, cold, recorded_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (turn_id) DO UPDATE SET input_tokens = excluded.input_tokens, cache_read_tokens = excluded.cache_read_tokens,
  cache_write_tokens = excluded.cache_write_tokens, output_tokens = excluded.output_tokens, calls = excluded.calls,
  context_tokens = excluded.context_tokens, cold = excluded.cold, recorded_at = excluded.recorded_at;

-- name: LastTurnUsage :one
SELECT * FROM turn_usage WHERE bot_id = ? ORDER BY recorded_at DESC, rowid DESC LIMIT 1;

-- name: SetTurnSpend :exec
INSERT INTO turn_spend (turn_id, bot_id, cost_usd, helpers, recorded_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (turn_id) DO UPDATE SET cost_usd = excluded.cost_usd, helpers = excluded.helpers, recorded_at = excluded.recorded_at;

-- name: DeleteTurnModelSpend :exec
DELETE FROM turn_model_spend WHERE turn_id = ?;

-- name: AddTurnModelSpend :exec
INSERT INTO turn_model_spend (turn_id, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: SpendByBot :many
-- Each bot's cost, helpers and tokens in the turns recorded from since (ms), the largest cost
-- first, and the most tokens first among equal costs.
SELECT s.bot_id, CAST(SUM(s.cost_usd) AS REAL) AS cost_usd, CAST(SUM(s.helpers) AS INTEGER) AS helpers,
  CAST(COALESCE(SUM((SELECT SUM(m.input_tokens + m.output_tokens + m.cache_read_tokens + m.cache_write_tokens)
    FROM turn_model_spend m WHERE m.turn_id = s.turn_id)), 0) AS INTEGER) AS tokens
FROM turn_spend s WHERE s.recorded_at >= sqlc.arg(since)
GROUP BY s.bot_id ORDER BY 2 DESC, 4 DESC, s.bot_id;

-- name: SetPlanWindow :exec
INSERT INTO plan_windows (name, status, utilization, resets_at, surpassed_threshold, received_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (name) DO UPDATE SET status = excluded.status, utilization = excluded.utilization,
  resets_at = excluded.resets_at, surpassed_threshold = excluded.surpassed_threshold, received_at = excluded.received_at;

-- name: ListPlanWindows :many
SELECT * FROM plan_windows ORDER BY name;

-- name: AssignLeastUsedHue :one
-- Gives a bot the hue that the fewest bots have; a tie goes to the first hue in palette order.
INSERT INTO bot_hues (bot_id, hue)
SELECT sqlc.arg(bot_id), h.name FROM hues h
ORDER BY (SELECT COUNT(*) FROM bot_hues bh WHERE bh.hue = h.name), h.position
LIMIT 1
RETURNING hue;

-- name: SetBotHue :exec
INSERT INTO bot_hues (bot_id, hue) VALUES (?, ?)
ON CONFLICT (bot_id) DO UPDATE SET hue = excluded.hue;

-- name: GetBotHue :one
SELECT hue FROM bot_hues WHERE bot_id = ?;

-- name: ListBotHues :many
SELECT * FROM bot_hues;

-- name: HueExists :one
SELECT EXISTS (SELECT 1 FROM hues WHERE name = ?);

-- name: SetBotEngine :exec
INSERT INTO bot_engines (bot_id, engine) VALUES (?, ?)
ON CONFLICT (bot_id) DO UPDATE SET engine = excluded.engine;

-- name: GetBotEngine :one
SELECT engine FROM bot_engines WHERE bot_id = ?;

-- name: ListBotEngines :many
-- The engine of every bot, Claude Code where none is stored. Rooms have none.
SELECT b.id AS bot_id, CAST(COALESCE(e.engine, 'claude') AS TEXT) AS engine
FROM bots b LEFT JOIN bot_engines e ON e.bot_id = b.id
WHERE b.kind = 'agent';

-- name: ClearBotRoomSessions :exec
UPDATE room_members SET claude_session_id = '' WHERE bot_id = ?;

-- name: DeleteBotStepSessions :exec
DELETE FROM step_sessions WHERE bot_id = ?;
