// Package agent runs bot turns as local Claude Code CLI processes and serves
// the MCP tools those processes call back into.
package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"handful/internal/core"
)

type Config struct {
	ClaudePath  string // claude executable
	MCPURL      string // URL of this server's MCP endpoint
	MaxParallel int    // turns that may run at once across all bots
	// HelperModel is the model of the executor helper, or core.HelperModelInherit (or "")
	// for the bot's model and effort.
	HelperModel string
	// OAuthCallbackURL is the redirect URI of connector sign-ins. It must
	// match the address the server listens on.
	OAuthCallbackURL string
	// IdleCompaction reports whether the Idle compaction setting is on, when an idle compaction
	// is due; nil stands for on.
	IdleCompaction func() bool
	// AgyPath is the Antigravity program.
	AgyPath string
	// CodexAcpPath is the Codex ACP adapter program.
	CodexAcpPath string
	// Version is Handful's version, which it names to an ACP engine.
	Version string
}

const (
	routineTick      = 20 * time.Second
	maxStreamLine    = 16 << 20
	maxStderr        = 64 << 10
	maxActivityText  = 2000
	processWaitDelay = 5 * time.Second
	// MCP calls may wait for a user's approval; give them longer than the approval timeout.
	mcpToolTimeoutMs = "900000"
	// Longer than any silence of a working turn: an approval wait, an MCP call, a Bash command.
	turnOutputTimeout = 30 * time.Minute
)

// Runner takes queued turns from the service and runs each one in the claude
// process of its Claude session. Turns of one bot run one at a time, in order.
// Conversation turns in one room also run one at a time, so each member sees
// the replies before its own; idle members go before members that are busy
// elsewhere. The work and the reviews of a team's items run beside them.
type Runner struct {
	svc    *core.Service
	cfg    Config
	tokens *tokenRegistry
	oauth  *signIns
	log    *slog.Logger

	outputTimeout time.Duration // turnOutputTimeout; tests shorten it
	// stopWait is how long a stopped run may go on before its process stops; Claude Code ends a
	// run within milliseconds of an interrupt. Tests shorten it.
	stopWait time.Duration
	// environ is the environment that claude processes start from:
	// os.Environ, which tests replace because they run in parallel.
	environ func() []string
	// publish sends a working state; tests watch it.
	publish func(id string, running, chatTurn bool)

	mu       sync.Mutex
	running  map[string]runningTurn // bot id -> its running turn
	held     map[string]int         // bots and rooms that a deletion or an engine change holds; none of their turns starts
	sessions map[sessionKey]*session
	models   map[sessionKey]modelReport // the model each session's process reported
	wg       sync.WaitGroup
	done     chan struct{}

	codexHomes sync.Mutex // held while a turn brings its bot's Codex home up to date

	// compacts holds the engines whose latest session listed the command "compact"; guarded by mu.
	compacts map[string]bool

	// After a Claude usage limit, dispatch starts no turn of a Claude Code bot until resume fires.
	pausedUntil   time.Time       // guarded by mu; zero when not paused
	runDone       <-chan struct{} // guarded by mu; Run's context's Done, closed when the server stops
	resume        *time.Timer     // Run receives from it and ends the pause
	maxLimitPause time.Duration

	idle map[sessionKey]*idlePlan // guarded by mu: the planned or running idle compaction of each session
	// now and after are the clock of idle compactions; tests replace them.
	now   func() time.Time
	after func(time.Duration) <-chan time.Time
	// An idle compaction is due idleDelay after the last request of a session whose context was
	// at least idleMinContext tokens, and lapses idleGrace after that.
	idleMinContext int64
	idleDelay      time.Duration
	idleGrace      time.Duration
}

type runningTurn struct {
	id     string
	cancel context.CancelCauseFunc // with errStoppedByUser when the user stops the turn
	roomID string
	work   bool   // a work or review turn on a step: not conversation
	goalID string // set for a board turn: the goal it works for
	board  bool   // a board turn: it counts toward the background turns' cap
	event  bool   // an event run of a routine: it counts toward the background turns' cap
	since  time.Time
}

// leadDecision reports whether t is a lead's board turn: a wake to decide on
// or plan the team's work. It doesn't wait for the room's chat and goes
// ahead of other queued turns, so the lead's decisions don't queue behind
// conversation.
func leadDecision(t core.Turn) bool { return t.BoardRole == core.RoleLead }

// boardTurn reports whether t counts toward the cap on board turns: a turn
// with a board role (work, review, a lead's wake or a retro). A conversation
// turn that only inherits a task (spec §5) stays conversation.
func boardTurn(t core.Turn) bool { return t.BoardRole != "" }

// stepTurn reports whether t works on or reviews a step, so it runs beside
// the room's conversation.
func stepTurn(t core.Turn) bool {
	return t.BoardRole == core.RoleWork || t.BoardRole == core.RoleReview
}

// leadsTurn reports whether t is one of a lead's board turns, which dispatch
// tries first (core.Service.QueuedTurnsPage): a decision, or the retro of an
// accepted goal. The retro stays among them, so that it keeps its place
// before the planning of the next goal, which is queued after it.
func leadsTurn(t core.Turn) bool { return leadDecision(t) || t.BoardRole == core.RoleRetro }

func NewRunner(svc *core.Service, cfg Config, log *slog.Logger) *Runner {
	if cfg.MaxParallel <= 0 {
		cfg.MaxParallel = 3
	}
	if cfg.IdleCompaction == nil {
		cfg.IdleCompaction = func() bool { return true }
	}
	resume := time.NewTimer(0)
	resume.Stop()
	return &Runner{
		svc: svc, cfg: cfg, tokens: newTokenRegistry(log), oauth: newSignIns(), log: log, outputTimeout: turnOutputTimeout, stopWait: 15 * time.Second, running: make(map[string]runningTurn), held: make(map[string]int), sessions: make(map[sessionKey]*session), models: make(map[sessionKey]modelReport), compacts: make(map[string]bool), done: make(chan struct{}, 1),
		resume: resume, maxLimitPause: limitPauseMax, publish: svc.PublishState, environ: os.Environ,
		// The prompt cache lives 1 hour after its last read; the compaction goes at 90% of that.
		idle: make(map[sessionKey]*idlePlan), now: time.Now, after: time.After, idleMinContext: 100_000, idleDelay: 54 * time.Minute, idleGrace: time.Minute,
	}
}

// Run dispatches turns and fires due routines until ctx ends, then stops all
// running turns and claude processes and waits for them.
func (r *Runner) Run(ctx context.Context) {
	r.mu.Lock()
	r.runDone = ctx.Done()
	r.mu.Unlock()
	r.stopLeftoverProcesses()
	r.removeLeftoverRunFiles()
	ticker := time.NewTicker(routineTick)
	defer ticker.Stop()
	defer r.resume.Stop()
	r.fireRoutines(ctx)
	r.settleItems(ctx)
	r.dispatch(ctx)
	for {
		select {
		case <-ctx.Done():
			r.stopSessions()
			r.wg.Wait()
			return
		case <-r.svc.TurnsReady():
		case <-r.done:
		case <-r.resume.C:
			r.endPause()
		case <-ticker.C:
			r.fireRoutines(ctx)
		}
		r.settleItems(ctx)
		r.dispatch(ctx)
	}
}

// settleItems blocks the items whose owner or reviewer stopped without
// handing them on, so that the lead learns of them.
func (r *Runner) settleItems(ctx context.Context) {
	if err := r.svc.SettleItems(ctx, r.hasSession, r.leadState()); err != nil && ctx.Err() == nil {
		r.log.Error("settle board items", "err", err)
	}
}

// leadState is what the decision clock needs to know of the leads: whether
// turns of Claude Code bots wait for a usage limit, and which bots run a turn. It copies the
// busy bots under r.mu, so SettleItems never takes r.mu inside a database
// transaction, the reverse of dispatch's order.
func (r *Runner) leadState() core.LeadState {
	r.mu.Lock()
	defer r.mu.Unlock()
	paused := r.pausedUntil.After(time.Now())
	busy := map[string]bool{}
	for id := range r.running {
		busy[id] = true
	}
	for _, s := range r.sessions {
		if s.waking {
			busy[s.key.botID] = true
		}
	}
	return core.LeadState{Paused: paused, Busy: busy}
}

// hasSession reports whether a claude process runs for the bot in a room: for its seat, or for
// one of its steps there.
func (r *Runner) hasSession(botID, roomID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.sessions {
		if key.botID == botID && key.roomID == roomID {
			return true
		}
	}
	return false
}

func (r *Runner) fireRoutines(ctx context.Context) {
	if _, err := r.svc.FireDueRoutines(ctx); err != nil && ctx.Err() == nil {
		r.log.Error("fire due routines", "err", err)
	}
	if err := r.svc.PruneNotes(ctx); err != nil && ctx.Err() == nil {
		r.log.Error("prune notes", "err", err)
	}
}

// Running reports whether the bot, or a member in the room, has a turn in
// progress, including a task turn.
func (r *Runner) Running(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.botBusyLocked(id) || r.roomBusyLocked(id)
}

func (r *Runner) botBusyLocked(botID string) bool {
	if _, ok := r.running[botID]; ok {
		return true
	}
	for _, s := range r.sessions {
		if s.waking && s.key.botID == botID {
			return true
		}
	}
	return r.compactingLocked(func(k sessionKey) bool { return k.botID == botID })
}

// chatBusyLocked reports whether a conversation turn runs in the room: a
// turn that works on no item. Work and reviews of items run beside it.
func (r *Runner) chatBusyLocked(roomID string) bool {
	for _, rt := range r.running {
		if rt.roomID == roomID && !rt.work {
			return true
		}
	}
	for _, s := range r.sessions {
		if s.waking && s.key.roomID == roomID {
			return true
		}
	}
	return false
}

func (r *Runner) roomBusyLocked(roomID string) bool {
	for _, rt := range r.running {
		if rt.roomID == roomID {
			return true
		}
	}
	for _, s := range r.sessions {
		if s.waking && s.key.roomID == roomID {
			return true
		}
	}
	return r.compactingLocked(func(k sessionKey) bool { return k.roomID == roomID })
}

// Active reports whether a turn or a claude process of the bot or room still runs.
func (r *Runner) Active(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.workingLocked(id)
}

func (r *Runner) workingLocked(id string) bool {
	for _, s := range r.sessions {
		if s.key.botID == id || s.key.roomID == id {
			return true
		}
	}
	return r.botBusyLocked(id) || r.roomBusyLocked(id)
}

// BeginDelete starts the deletion of a bot or a room: until done is called,
// none of its turns starts, and its queued turns are cancelled now.
func (r *Runner) BeginDelete(ctx context.Context, id string) (done func(), err error) {
	r.mu.Lock()
	r.held[id]++
	r.mu.Unlock()
	done = func() { r.release(id) }
	if err := r.svc.CancelQueuedTurnsOf(ctx, id); err != nil {
		done()
		return nil, err
	}
	return done, nil
}

// HoldIdle keeps the turns of a bot from starting, in its chat, its rooms
// and its steps, until release is called. It holds nothing, and returns
// false, while a turn or a claude process of the bot runs.
func (r *Runner) HoldIdle(id string) (release func(), ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.workingLocked(id) {
		return nil, false
	}
	r.held[id]++
	return func() {
		r.release(id)
		r.signalDone()
	}, true
}

// release ends one hold on the turns of a bot or a room.
func (r *Runner) release(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held[id]--
	if r.held[id] == 0 {
		delete(r.held, id)
	}
}

// FinishDelete deletes the bot or the room once it has stopped. Posts
// during the wait may have queued turns, for example of a room's members,
// so it cancels them again first.
func (r *Runner) FinishDelete(ctx context.Context, id string) error {
	if err := r.svc.CancelQueuedTurnsOf(ctx, id); err != nil {
		return err
	}
	return r.svc.DeleteBot(ctx, id)
}

// Interrupt stops the bot's running turn and ends its claude processes, with
// their background tasks. For a room it does the same for the members' turns
// and processes in the room, and drops the member turns still queued there.
// It returns false when nothing was running.
func (r *Runner) Interrupt(ctx context.Context, id string) (bool, error) {
	// A team's board stops first, so that no item counts as left behind
	// meanwhile; the turns stop even when that fails.
	stopErr := r.svc.StopTeam(ctx, id)
	r.mu.Lock()
	var cancels []context.CancelCauseFunc
	for botID, rt := range r.running {
		if botID == id || rt.roomID == id {
			cancels = append(cancels, rt.cancel)
		}
	}
	var sessions []*session
	for _, s := range r.sessions {
		if s.key.botID == id || s.key.roomID == id {
			sessions = append(sessions, s)
		}
	}
	r.mu.Unlock()
	for _, c := range cancels {
		c(errStoppedByUser)
	}
	for _, s := range sessions {
		r.stopSession(s)
	}
	stopped := len(cancels) > 0 || len(sessions) > 0
	return stopped, errors.Join(stopErr, r.svc.CancelQueuedRoomTurns(ctx, id))
}

// StopTurn stops only the turns that the chat of a bot or a room shows: its
// conversation turn and its task turns. The claude processes and their
// background tasks go on, and so do the board's turns and the queued turns.
// It returns false when no such turn was running.
func (r *Runner) StopTurn(id string) bool {
	r.mu.Lock()
	cancels, waking := r.chatTurnsLocked(id)
	for _, s := range waking {
		s.taskStopped = true
	}
	r.mu.Unlock()
	for _, c := range cancels {
		c(errTurnStopped)
	}
	for _, s := range waking {
		r.publishState(s.key.botID, s.key.roomID)
		r.stopTaskTurn(s)
	}
	return len(cancels) > 0 || len(waking) > 0
}

// ChatTurn reports whether StopTurn has a turn to stop in the chat of a bot or a room.
func (r *Runner) ChatTurn(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.chatTurnLocked(id)
}

func (r *Runner) chatTurnLocked(id string) bool {
	cancels, waking := r.chatTurnsLocked(id)
	return len(cancels) > 0 || len(waking) > 0
}

// chatTurnsLocked returns the turns that StopTurn stops in the chat of a bot or a room: the
// cancel functions of its conversation turns, and the sessions whose task turn no StopTurn has
// stopped yet. r.mu is held.
func (r *Runner) chatTurnsLocked(id string) (cancels []context.CancelCauseFunc, waking []*session) {
	for botID, rt := range r.running {
		if !rt.board && (rt.roomID == id || rt.roomID == "" && botID == id) {
			cancels = append(cancels, rt.cancel)
		}
	}
	for _, s := range r.sessions {
		if s.waking && !s.taskStopped && s.key.transcript() == id {
			waking = append(waking, s)
		}
	}
	return cancels, waking
}

// StopRun ends event run id at once: a queued run is cancelled, and a running run's turn and
// claude process stop. It returns false when the run had already ended.
func (r *Runner) StopRun(ctx context.Context, id string) (bool, error) {
	r.mu.Lock()
	var cancel context.CancelCauseFunc
	for _, rt := range r.running {
		if rt.event && rt.id == id {
			cancel = rt.cancel
		}
	}
	stopped, err := true, error(nil)
	if cancel == nil {
		// Under r.mu, so dispatch cannot start the run between the check and the cancel.
		stopped, err = r.svc.CancelEventRun(ctx, id)
	}
	r.mu.Unlock()
	if cancel != nil {
		cancel(errStoppedByUser)
	}
	return stopped, err
}

// CancelGoal stops the running turns that work for a goal, in every team,
// and returns how many it stopped.
func (r *Runner) CancelGoal(goalID string) int {
	r.mu.Lock()
	var cancels []context.CancelCauseFunc
	for _, rt := range r.running {
		if rt.board && rt.goalID == goalID {
			cancels = append(cancels, rt.cancel)
		}
	}
	r.mu.Unlock()
	for _, c := range cancels {
		c(errStoppedByUser)
	}
	return len(cancels)
}

// stopSessions ends every claude process. Run calls it at shutdown; the
// processes of running turns also end when their turns are cancelled.
func (r *Runner) stopSessions() {
	r.mu.Lock()
	var sessions []*session
	for _, s := range r.sessions {
		sessions = append(sessions, s)
	}
	r.mu.Unlock()
	for _, s := range sessions {
		r.stopSession(s)
	}
}

// publishState sends the working state of the bot and of the room it works in.
// It publishes under mu, as dispatch does, so a state that a turn which
// ended read cannot arrive after the next turn has published that it runs.
func (r *Runner) publishState(botID, roomID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.publishStateLocked(botID, roomID)
}

func (r *Runner) publishStateLocked(botID, roomID string) {
	r.publish(botID, r.botBusyLocked(botID) || r.roomBusyLocked(botID), r.chatTurnLocked(botID))
	if roomID != "" {
		r.publish(roomID, r.botBusyLocked(roomID) || r.roomBusyLocked(roomID), r.chatTurnLocked(roomID))
	}
}

// signalDone makes Run dispatch again: a bot or a room may be free.
func (r *Runner) signalDone() {
	select {
	case r.done <- struct{}{}:
	default:
	}
}

// dispatchPage is how many queued turns dispatch reads at a time.
const dispatchPage = 100

// dispatch starts the queued turns that may start, until MaxParallel runs are active. It reads
// the whole queue a page at a time, the leads' board turns first, so a busy bot's many turns
// never hide an idle bot's. It starts none while the server drains for an update; the turns stay
// queued, and leaving drain mode signals TurnsReady.
func (r *Runner) dispatch(ctx context.Context) {
	if draining, _ := r.svc.Draining(); draining || ctx.Err() != nil {
		return
	}
	// held holds the bots with a queued turn that may not start now; their event runs wait
	// behind it.
	held := map[string]bool{}
	for _, leads := range []bool{true, false} {
		// The turns this pass starts leave the queue, so the next page starts that many earlier.
		for skip := 0; ; {
			turns, err := r.svc.QueuedTurnsPage(ctx, leads, skip, dispatchPage)
			if err != nil {
				r.log.Error("list queued turns", "err", err)
				return
			}
			started, full := r.startTurns(ctx, turns, held)
			if full {
				return
			}
			if len(turns) < dispatchPage {
				break
			}
			skip += len(turns) - started
		}
	}
}

// startTurns starts the turns that may start now, in order, until MaxParallel runs are active.
// An event run does not start while its bot is in held: an earlier turn of the bot waits for its
// busy bot or room. A turn that waits for those puts its bot in held; a turn held for another
// reason, such as its team's spent daily budget, does not, because event runs do not wait on it.
// It returns how many it started, and true when it stopped at MaxParallel.
func (r *Runner) startTurns(ctx context.Context, turns []core.Turn, held map[string]bool) (int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	started := 0
	for _, t := range turns {
		if r.activeLocked() >= r.cfg.MaxParallel {
			return started, true
		}
		if t.Event && held[t.BotID] {
			continue
		}
		if !r.mayStartLocked(ctx, t) {
			if r.waitsForBotOrRoomLocked(t) {
				held[t.BotID] = true
			}
			continue
		}
		ok, err := r.svc.StartTurn(ctx, t.ID)
		if err != nil {
			r.log.Error("start turn", "turn", t.ID, "err", err)
		}
		// A turn that a board change cancelled after the list was read does not start.
		if !ok {
			continue
		}
		started++
		r.startLocked(ctx, t)
	}
	return started, false
}

// activeLocked counts the claude runs going on: the turns dispatch started, and the task
// turns that Claude Code started on its own. r.mu is held.
func (r *Runner) activeLocked() int {
	n := len(r.running)
	for _, s := range r.sessions {
		if s.waking {
			n++
		}
	}
	return n
}

// startLocked runs turn t, which StartTurn marked running. r.mu is held.
func (r *Runner) startLocked(ctx context.Context, t core.Turn) {
	turnCtx, cancel := context.WithCancelCause(ctx)
	r.running[t.BotID] = runningTurn{id: t.ID, cancel: cancel, roomID: t.RoomID, work: stepTurn(t), goalID: t.GoalID, board: boardTurn(t), event: t.Event, since: time.Now()}
	r.publishStateLocked(t.BotID, t.RoomID)
	r.wg.Go(func() {
		defer cancel(nil)
		r.execute(turnCtx, t)
		r.mu.Lock()
		delete(r.running, t.BotID)
		r.mu.Unlock()
		r.publishState(t.BotID, t.RoomID)
		r.signalDone()
	})
}

// mayStartLocked reports whether turn t may start now. r.mu is held.
func (r *Runner) mayStartLocked(ctx context.Context, t core.Turn) bool {
	if r.held[t.BotID] > 0 || r.held[t.RoomID] > 0 || r.usageLimitHoldsLocked(ctx, t.BotID) {
		return false
	}
	if r.waitsForBotOrRoomLocked(t) {
		return false
	}
	if !r.teamAllows(ctx, t) {
		return false
	}
	if !boardTurn(t) && !t.Event {
		return true
	}
	// Board turns and event runs leave a slot for the user's other chats.
	if r.backgroundTurnsLocked() >= max(1, r.cfg.MaxParallel-1) {
		return false
	}
	if t.GoalID == "" {
		return true
	}
	ok, err := r.svc.GoalAllows(ctx, t)
	if err != nil {
		r.log.Error("check the goal of a turn", "turn", t.ID, "goal", t.GoalID, "err", err)
	}
	return ok
}

// usageLimitHoldsLocked reports whether the bot's turns wait for the reset of a Claude usage
// limit: those of the bots on Claude Code do. r.mu is held.
func (r *Runner) usageLimitHoldsLocked(ctx context.Context, botID string) bool {
	if r.pausedUntil.IsZero() {
		return false
	}
	engine, err := r.svc.BotEngine(ctx, botID)
	if err != nil {
		r.log.Error("check the usage limit of a turn's bot", "bot", botID, "err", err)
		return true
	}
	return core.OnClaudeCode(engine)
}

// waitsForBotOrRoomLocked reports whether turn t waits for its bot or its room. r.mu is held.
func (r *Runner) waitsForBotOrRoomLocked(t core.Turn) bool {
	// A bot runs one turn at a time. A member busy elsewhere does not hold
	// up the room: the next idle member in queue order goes first, and the
	// busy member answers when it is free.
	if r.botBusyLocked(t.BotID) {
		return true
	}
	// A room runs one conversation turn at a time, so each member sees the
	// replies before its own. A lead's board turn doesn't wait for it, so a
	// retro keeps its place ahead of the next goal's planning.
	return t.RoomID != "" && !stepTurn(t) && !leadsTurn(t) && r.chatBusyLocked(t.RoomID)
}

// teamAllows reports whether turn t may start under its team's daily
// budget: a team that used today's turns starts only its lead's decisions.
// The check only reads, so it may run under r.mu.
func (r *Runner) teamAllows(ctx context.Context, t core.Turn) bool {
	ok, err := r.svc.TeamAllows(ctx, t)
	if err != nil {
		r.log.Error("check the daily budget of a turn's team", "turn", t.ID, "room", t.RoomID, "goal", t.GoalID, "err", err)
	}
	return ok
}

// backgroundTurnsLocked counts the running board turns and event runs. r.mu is held.
func (r *Runner) backgroundTurnsLocked() int {
	n := 0
	for _, rt := range r.running {
		if rt.board || rt.event {
			n++
		}
	}
	return n
}

// outcome is what Claude Code reported for one message.
type outcome struct {
	compacted *compactMetadata // set when the session was compacted
	// recorded is set when Claude Code compacted the session and so recorded its process's
	// system prompt again (onCompacted).
	recorded    bool
	calls       callTokens     // the model calls of the turn's main thread
	spend       core.TurnSpend // the spend of the turn's result events
	resultText  string
	resultError bool
	exitErr     error
	stderr      string

	compactIsText bool // the engine does not list /compact as a command, so it reads it as text

	modelNotFound bool  // the engine could not run the requested model
	authFailed    bool  // Claude Code found no valid login
	usageLimit    bool  // Claude Code reported the usage_limit_reached API error
	limitResetsAt int64 // Unix seconds when the usage limit resets; 0 when not reported
	// stop is the limit of an event run that ended it, core.StopTurns or core.StopBudget; ""
	// for none. A run that a limit ends did not fail.
	stop string
}

func (o outcome) failed() bool { return o.exitErr != nil || o.resultError && o.stop == "" }

// noteAPIError records a usage limit error of an assistant or result event,
// a model that Claude Code could not run, and a failed login.
func (o *outcome) noteAPIError(ev streamEvent) {
	o.modelNotFound = o.modelNotFound || ev.Error == modelNotFound
	o.authFailed = o.authFailed || ev.Error == authenticationFailed
	if ev.APIError != usageLimitError {
		return
	}
	o.usageLimit = true
	if p := ev.APIErrorParams; p != nil && p.RateLimitInfo != nil {
		o.limitResetsAt = p.RateLimitInfo.ResetsAt
	}
}

// hitUsageLimit reports whether the result failed on a usage limit. The
// message text is the check when Claude Code sends no api_error, which it
// marks as internal. A refused model is no usage limit, whatever its engine says of it.
func (o outcome) hitUsageLimit() bool {
	return o.resultError && !o.modelNotFound && (o.usageLimit || strings.HasPrefix(o.resultText, usageLimitPrefix))
}

func (o outcome) errorText() string {
	for _, s := range []string{o.resultText, o.stderr} {
		if s = strings.TrimSpace(s); s != "" {
			return notLoggedInHint(o.authFailed) + truncate(s, 1000)
		}
	}
	if o.exitErr != nil {
		return o.exitErr.Error()
	}
	return "unknown error"
}

func (o outcome) sessionMissing() bool {
	return strings.Contains(o.resultText+o.stderr, "No conversation found")
}

func (r *Runner) execute(ctx context.Context, t core.Turn) {
	// Bookkeeping after the turn uses its own context: an interrupt cancels ctx.
	bg := context.WithoutCancel(ctx)
	status, errText := "done", ""
	defer func() { r.endTurn(bg, t.ID, status, errText) }()
	transcript := t.Transcript()
	// An error after the turn was stopped, for example while its prompt was built, is the
	// stop's doing: the turn is interrupted, not failed.
	fail := func(err error) {
		if ctx.Err() != nil {
			status, errText = r.recordInterrupt(bg, t, transcript, context.Cause(ctx))
			return
		}
		status, errText = "failed", err.Error()
		r.recordFailure(bg, t, transcript, err)
	}

	bot, err := r.svc.GetBot(ctx, t.BotID)
	if err != nil {
		fail(err)
		return
	}
	// Approval waits run in the MCP session, which outlives the turn; end them with it.
	defer r.svc.ExpireTurnApprovals(t.ID)
	if t.Source == core.SourceCompact {
		status, errText = r.compact(ctx, bot, t, transcript, fail)
		return
	}
	run, delivered, err := r.prepare(ctx, bot, t)
	if err != nil {
		fail(err)
		return
	}
	out, err := r.runOnEngine(ctx, bot, t, &run)
	switch {
	case ctx.Err() != nil:
		status, errText = r.recordInterrupt(bg, t, transcript, context.Cause(ctx))
	case err != nil:
		fail(err)
	case out.hitUsageLimit():
		// The pause has started (session.go); the turn runs again after it, with its inbox
		// and room messages still unread.
		status = turnQueued
	case out.failed():
		status, errText = r.turnFailed(bg, bot, t, run.Flags, out, fail)
	default:
		r.finishDelivery(bg, bot, t, run, delivered, out)
	}
}

// runOnEngine runs turn t of bot on the bot's engine.
func (r *Runner) runOnEngine(ctx context.Context, bot core.Bot, t core.Turn, run *claudeRun) (outcome, error) {
	if e, ok := acpEngines[bot.Engine]; ok {
		return r.runACPTurn(ctx, e, bot, t, run)
	}
	return r.runTurnOnce(ctx, bot, t, run)
}

// turnQueued is the status of a turn that goes back to the queue, after a usage limit.
const turnQueued = "queued"

// endTurn records how turn id ended: its final status, or, for turnQueued, back in the queue.
func (r *Runner) endTurn(ctx context.Context, id, status, errText string) {
	end := func() error { return r.svc.FinishTurn(ctx, id, status, errText) }
	if status == turnQueued {
		end = func() error { return r.svc.RequeueTurn(ctx, id) }
	}
	if err := end(); err != nil {
		r.log.Error("finish turn", "turn", id, "status", status, "err", err)
	}
}

// recordFailure logs a failed turn and writes its turn-failed entry.
func (r *Runner) recordFailure(ctx context.Context, t core.Turn, transcript string, err error) {
	r.log.Error("turn failed", "bot", t.BotID, "turn", t.ID, "err", err)
	if _, aerr := r.svc.AppendEntry(ctx, transcript, core.KindEvent, t.ID, map[string]string{"type": "turn-failed", "text": err.Error()}); aerr != nil {
		r.log.Error("record turn failure", "turn", t.ID, "err", aerr)
	}
}

// errStoppedByUser is the cause of a turn's cancel when the user stops it. Any other cancel
// is the server stopping.
var errStoppedByUser = errors.New("stopped by the user")

// errTurnStopped is the cause when the user stops only the turn (StopTurn): its claude process
// and background tasks go on.
var errTurnStopped = fmt.Errorf("%w, only the turn", errStoppedByUser)

// interruption names why a turn was stopped, from cause, the cause of its context's end: the
// user stopped it, or the server stopped. It returns the turn's error text and the line its chat
// shows.
func interruption(cause error) (string, string) {
	if errors.Is(cause, errTurnStopped) {
		return errStoppedByUser.Error(), "Stopped this turn."
	}
	if errors.Is(cause, errStoppedByUser) {
		return errStoppedByUser.Error(), "Stopped."
	}
	return core.ServerStopped, "The server stopped while this turn was running."
}

// recordInterrupt writes the entry of a turn that was stopped, by the user or by the server
// stopping, as cause says, and returns its status and error.
func (r *Runner) recordInterrupt(ctx context.Context, t core.Turn, transcript string, cause error) (string, string) {
	errText, line := interruption(cause)
	if _, err := r.svc.AppendEntry(ctx, transcript, core.KindEvent, t.ID, map[string]string{"type": "interrupted", "text": line}); err != nil {
		r.log.Error("record interrupt", "turn", t.ID, "err", err)
	}
	return "interrupted", errText
}

// runTurnOnce runs the turn, and once more on a new Claude session when the
// stored one is gone: deleted on disk, or not found under the data folder's
// new name after the move to Handful. The chat says so, and run then holds the new session.
func (r *Runner) runTurnOnce(ctx context.Context, bot core.Bot, t core.Turn, run *claudeRun) (outcome, error) {
	out, err := r.runTurn(ctx, bot, t, *run)
	if err != nil || !out.failed() || !run.Resume || !out.sessionMissing() || ctx.Err() != nil {
		return out, err
	}
	run.Resume, run.SessionID = false, uuid.NewString()
	if err := r.saveSession(ctx, turnKey(bot.ID, t), run.SessionID); err != nil {
		return out, err
	}
	if _, err := r.svc.AppendEntry(ctx, t.Transcript(), core.KindEvent, t.ID, map[string]string{"type": "fresh-session", "text": "Started a fresh session after the move."}); err != nil {
		return out, err
	}
	return r.runTurn(ctx, bot, t, *run)
}

// finishDelivery marks what a successful turn delivered as handled, and
// delivers the final text when a user wrote and the bot sent nothing.
// The session then knows the turn's system prompt, from Claude Code's record
// or the turn's context update, unless a compaction made the record anew: in
// this turn, or in a task turn after this one was prepared.
func (r *Runner) finishDelivery(ctx context.Context, bot core.Bot, t core.Turn, run claudeRun, delivered delivery, out outcome) {
	if t.Event {
		r.finishEventRun(ctx, t, out)
		return
	}
	if err := r.svc.MarkEventRunsReported(ctx, delivered.eventRuns); err != nil {
		r.log.Error("mark event runs reported", "turn", t.ID, "err", err)
	}
	if err := r.svc.AckInbox(ctx, delivered.inbox); err != nil {
		r.log.Error("acknowledge inbox", "turn", t.ID, "err", err)
	}
	key := turnKey(bot.ID, t)
	if !out.recorded {
		if _, err := r.svc.ReplaceKnownPrompt(ctx, bot.ID, key.transcript(), key.step, delivered.known, run.SessionID, run.SystemPrompt); err != nil {
			r.log.Error("record the known prompt", "turn", t.ID, "err", err)
		}
	}
	if t.RoomID != "" {
		if err := r.svc.MarkRoomSeen(ctx, t.RoomID, bot.ID, key.step, delivered.roomSeq); err != nil {
			r.log.Error("mark room seen", "turn", t.ID, "err", err)
		}
	}
	if t.Source == core.SourceUser && strings.TrimSpace(out.resultText) != "" {
		r.deliverFinalText(ctx, bot, t, run, out)
	}
}

// finishEventRun records event run t's final text in its transcript, and the limit that ended
// it, if one did. An event run has no inbox, room or known prompt to mark.
func (r *Runner) finishEventRun(ctx context.Context, t core.Turn, out outcome) {
	if text := strings.TrimSpace(out.resultText); text != "" {
		if _, err := r.svc.AppendEntry(ctx, t.BotID, core.KindEvent, t.ID, map[string]string{"type": "run-result", "text": text}); err != nil {
			r.log.Error("record the final text of an event run", "turn", t.ID, "err", err)
		}
	}
	if out.stop == "" {
		return
	}
	if err := r.svc.StopEventRun(ctx, t.ID, out.stop); err != nil {
		r.log.Error("record the stop of an event run", "turn", t.ID, "err", err)
	}
}

// deliverFinalText posts the turn's final text when the bot sent nothing:
// a user who wrote something must get an answer even if the model forgot
// send_to_user.
func (r *Runner) deliverFinalText(ctx context.Context, bot core.Bot, t core.Turn, run claudeRun, out outcome) {
	n, err := r.svc.TurnReplyCount(ctx, t.ID)
	if err != nil {
		r.log.Error("count replies", "turn", t.ID, "err", err)
		return
	}
	if n > 0 {
		return
	}
	if _, err := r.svc.AppendBotMessageWith(ctx, bot.ID, t.ID, out.resultText, nil, true, false, r.postMeta(runContext{BotID: bot.ID, Post: run.Flags.post})); err != nil {
		r.log.Error("deliver final text", "turn", t.ID, "err", err)
	}
}

// delivery is what a turn delivers to the bot. The runner marks it handled
// only after the turn succeeds, so a failed turn delivers it again.
type delivery struct {
	inbox   []core.InboxMessage // held direct messages
	roomSeq int64               // seq of the last room message, for a room turn
	known   core.KnownPrompt    // what was stored for the session when the turn was prepared
	// eventRuns are the ended event runs that the turn tells the bot's main session of.
	eventRuns []string
}

// prepare builds the claude invocation for the turn. It starts a new Claude
// session on the bot's first turn, and on its first turn in each room. It
// also returns what the turn delivers.
func (r *Runner) prepare(ctx context.Context, bot core.Bot, t core.Turn) (claudeRun, delivery, error) {
	now := time.Now().In(r.svc.Location())
	flags, err := r.runSettings(ctx, bot, t)
	if err != nil {
		return claudeRun{}, delivery{}, err
	}
	if t.Event {
		run, err := r.prepareEventRun(ctx, bot, t, flags, now)
		return run, delivery{}, err
	}
	// The item is being done from now on, so the prompt shows it that way.
	if t.BoardRole == core.RoleWork {
		if err := r.svc.StartItemWork(ctx, t.ItemID, bot.ID); err != nil {
			return claudeRun{}, delivery{}, err
		}
	}
	prompt, command, update, err := r.turnPrompt(ctx, bot, t)
	if err != nil {
		return claudeRun{}, delivery{}, err
	}
	pc, err := r.loadPromptContext(ctx, bot, update.Room, now)
	if err != nil {
		return claudeRun{}, delivery{}, err
	}
	held, err := r.heldMessages(ctx, bot, update.Room)
	if err != nil {
		return claudeRun{}, delivery{}, err
	}
	inbox, more := capHeld(held)
	questions, err := r.questionNotes(ctx, bot, t)
	if err != nil {
		return claudeRun{}, delivery{}, err
	}
	ended, err := r.endedEventRuns(ctx, bot, t)
	if err != nil {
		return claudeRun{}, delivery{}, err
	}
	key := turnKey(bot.ID, t)
	known, err := r.svc.KnownPrompt(ctx, bot.ID, key.transcript(), key.step)
	if err != nil {
		return claudeRun{}, delivery{}, err
	}
	delivered := delivery{inbox: inbox, roomSeq: update.LastSeq, known: known, eventRuns: eventRunIDs(ended)}
	sessionID := bot.ClaudeSessionID
	if t.RoomID != "" {
		sessionID = update.Seat.ClaudeSessionID
	}
	system := systemPrompt(pc)
	changes := promptUpdate(bot, known, sessionID, system)
	run := claudeRun{
		Prompt:       timestampLine(now) + changes + questions + eventRunNotes(ended) + inboxBlock(inbox) + heldOverflow(more) + prompt,
		Command:      command,
		SystemPrompt: system,
		SessionID:    sessionID,
		Resume:       sessionID != "",
		BotName:      bot.Name,
		DataDir:      r.svc.DataDir(),
		Flags:        flags,
		HelperModel:  r.cfg.HelperModel,
	}
	if err := r.newSession(ctx, key, bot.Engine, &run); err != nil {
		return claudeRun{}, delivery{}, err
	}
	return run, delivered, nil
}

// newSession gives run a new Claude Code session, and stores it, when run resumes none. An
// ACP engine names its session when the turn starts it, so run gets none here.
func (r *Runner) newSession(ctx context.Context, key sessionKey, engine string, run *claudeRun) error {
	if _, acp := acpEngines[engine]; run.Resume || acp {
		return nil
	}
	run.SessionID = uuid.NewString()
	return r.saveSession(ctx, key, run.SessionID)
}

// prepareEventRun builds the claude invocation of event run t: a new Claude session with the
// bot's system prompt outside any room, which only this run uses, and t's prompt alone.
func (r *Runner) prepareEventRun(ctx context.Context, bot core.Bot, t core.Turn, flags runFlags, now time.Time) (claudeRun, error) {
	event, err := r.svc.EventRunOf(ctx, t.ID)
	if err != nil {
		return claudeRun{}, err
	}
	flags.event = &event
	pc, err := r.loadPromptContext(ctx, bot, core.Bot{}, now)
	if err != nil {
		return claudeRun{}, err
	}
	pc.EventRun = true
	run := claudeRun{
		Prompt:       timestampLine(now) + t.Prompt,
		SystemPrompt: systemPrompt(pc),
		SessionID:    uuid.NewString(),
		BotName:      bot.Name,
		DataDir:      r.svc.DataDir(),
		Flags:        flags,
		HelperModel:  r.cfg.HelperModel,
	}
	return run, r.svc.SetEventRunSession(ctx, t.ID, run.SessionID)
}

// endedEventRuns returns the bot's ended event runs that turn t tells its main session of; none
// for a turn in another session.
func (r *Runner) endedEventRuns(ctx context.Context, bot core.Bot, t core.Turn) ([]core.EventRunEnd, error) {
	if turnKey(bot.ID, t) != (sessionKey{botID: bot.ID}) {
		return nil, nil
	}
	return r.svc.EndedEventRuns(ctx, bot.ID)
}

func eventRunIDs(ends []core.EventRunEnd) []string {
	ids := make([]string, 0, len(ends))
	for _, e := range ends {
		ids = append(ids, e.ID)
	}
	return ids
}

// promptUpdate is contextUpdate for bot's session. An ACP engine gets the whole system prompt at
// every session setup, so its turns need no update.
func promptUpdate(bot core.Bot, stored core.KnownPrompt, sessionID, prompt string) string {
	if _, ok := acpEngines[bot.Engine]; ok {
		return ""
	}
	return contextUpdate(stored, sessionID, prompt)
}

// contextUpdate returns the block of the turn message that brings the Claude session sessionID,
// for which stored is what Handful stored, up to date with prompt, the turn's system prompt. A
// new session ("") records prompt itself, and so does a session that holds no Handful prompt,
// after /compact in a process of its own. When Handful does not know what the session holds,
// every section goes once.
func contextUpdate(stored core.KnownPrompt, sessionID, prompt string) string {
	if sessionID == "" {
		return ""
	}
	known, ok := stored.For(sessionID)
	if ok && known == "" {
		return ""
	}
	return promptChanges(known, prompt)
}

// onCompacted handles Claude Code's compaction of session s: the active turn cur, if any, reports
// it with meta, and the session knows the system prompt its process started with, which Claude
// Code records again. An update that an earlier message brought may now be only in the summary,
// so the next turn brings it again; so does an instructions update.
func (r *Runner) onCompacted(s *session, cur *activeTurn, meta *compactMetadata) {
	if cur != nil {
		cur.out.recorded = true
		if meta != nil {
			cur.out.compacted = meta
		}
	}
	r.mu.Lock()
	s.instructions = s.startInstructions
	r.mu.Unlock()
	if err := r.svc.SetKnownPrompt(context.Background(), s.key.botID, s.key.transcript(), s.key.step, s.claudeID, s.prompt); err != nil {
		r.log.Error("record the known prompt after compaction", "bot", s.key.botID, "err", err)
	}
}

// runSettings resolves and checks the model and effort of the turn. A value
// that fails the check marks the bot, and the run does not start.
func (r *Runner) runSettings(ctx context.Context, bot core.Bot, t core.Turn) (runFlags, error) {
	var room core.Bot
	if t.RoomID != "" {
		var err error
		if room, err = r.svc.GetBot(ctx, t.RoomID); err != nil {
			return runFlags{}, err
		}
	}
	flags, err := r.settings(bot, room)
	if err != nil {
		r.svc.SetModelAttention(bot.ID, true)
	}
	return flags, err
}

// turnPrompt returns the message of the turn, and for a turn in a room the room update that the
// message carries. command is the user's skill command, which goes after the message (see
// skillCommand); a bot chat's message then holds only what Handful adds.
func (r *Runner) turnPrompt(ctx context.Context, bot core.Bot, t core.Turn) (prompt, command string, update core.RoomUpdate, err error) {
	if t.RoomID != "" {
		update, err = r.svc.PendingRoomUpdate(ctx, t.RoomID, bot.ID, core.StepOf(t))
		if err != nil {
			return "", "", core.RoomUpdate{}, err
		}
		board, err := r.teamBoard(ctx, update.Room, t)
		if err != nil {
			return "", "", core.RoomUpdate{}, err
		}
		changes, err := r.itemChanges(ctx, t)
		if err != nil {
			return "", "", core.RoomUpdate{}, err
		}
		onTask, err := r.inheritedTask(ctx, t)
		if err != nil {
			return "", "", core.RoomUpdate{}, err
		}
		prompt = roomPrompt(bot, update, t.Prompt, r.svc.MediaDir()) + boardPrompt(bot, update.Room, board, t, changes, time.Now().In(r.svc.Location())) + onTask
		command, _ = r.teamCommand(ctx, update, t)
		return prompt, command, update, nil
	}
	prompt = t.Prompt
	if t.Source == core.SourceUser {
		if c, ok := r.skillCommand(ctx, t.Prompt, []string{bot.ID, core.SharedSkills}, nil); ok {
			prompt, command = "", c
		}
		files, err := r.svc.TurnAttachments(ctx, bot.ID, t.ID)
		if err != nil {
			return "", "", core.RoomUpdate{}, err
		}
		prompt += attachmentLine(files)
	}
	return prompt, command, core.RoomUpdate{}, nil
}

// inheritedTask names the task, and the step, that a conversation turn
// inherited from the turn that woke it; "" for a turn on no task or a
// board turn, whose brief names its work.
func (r *Runner) inheritedTask(ctx context.Context, t core.Turn) (string, error) {
	if t.GoalID == "" || t.BoardRole != "" {
		return "", nil
	}
	board, err := r.svc.GoalBoard(ctx, t.GoalID)
	if err != nil || board.Goal == nil {
		return "", err
	}
	return onTaskLine(board, t.ItemID), nil
}

// onTaskLine tells a member which task, and step, its turn is for.
func onTaskLine(board core.Board, itemID string) string {
	if it, ok := findItem(board, itemID); ok {
		return fmt.Sprintf("\nThis turn is on the task %q (task id %s), step %q (id %s).\n", board.Goal.Text, board.Goal.ID, it.Title, it.ID)
	}
	return fmt.Sprintf("\nThis turn is on the task %q (task id %s).\n", board.Goal.Text, board.Goal.ID)
}

// itemChanges returns the change requests of the item of a work or review
// turn, oldest first.
func (r *Runner) itemChanges(ctx context.Context, t core.Turn) ([]core.ItemEvent, error) {
	if t.BoardRole != core.RoleWork && t.BoardRole != core.RoleReview {
		return nil, nil
	}
	return r.svc.ChangeRequests(ctx, t.ItemID)
}

// questionNotes says what the bot needs to know about its questions in the
// chat of turn t: what the user's message answers (in a direct chat), what
// the user dismissed since its previous turn there, and what is still open.
func (r *Runner) questionNotes(ctx context.Context, bot core.Bot, t core.Turn) (string, error) {
	chat := t.Transcript()
	var answered []core.OpenQuestion
	if t.RoomID == "" && t.Source == core.SourceUser {
		var err error
		if answered, err = r.svc.TurnAnswers(ctx, bot.ID, t.ID); err != nil {
			return "", err
		}
	}
	since, err := r.svc.PreviousTurnStart(ctx, bot.ID, t.RoomID, t.ID)
	if err != nil {
		return "", err
	}
	dismissed, err := r.svc.DismissalsSince(ctx, chat, bot.ID, since)
	if err != nil {
		return "", err
	}
	open, err := r.svc.OpenQuestionsOf(ctx, chat, bot.ID)
	if err != nil {
		return "", err
	}
	return questionNotes(answered, dismissed, open, r.svc.Location()), nil
}

// heldMessages returns the messages held for the bot that its turn delivers.
// A turn in a team delivers none, since the bot answers only its team there:
// they wait for its next turn outside the team.
func (r *Runner) heldMessages(ctx context.Context, bot, room core.Bot) ([]core.InboxMessage, error) {
	if room.IsTeam() {
		return nil, nil
	}
	return r.svc.Inbox(ctx, bot.ID)
}

// teamBoard returns the board that a turn in a team shows: the team's open
// goal, and the requests of other teams to it. A retro turn shows the goal
// that it looks back on; a turn for another team's goal shows no goal of the
// team.
func (r *Runner) teamBoard(ctx context.Context, room core.Bot, t core.Turn) (core.Board, error) {
	if !room.IsTeam() {
		return core.Board{}, nil
	}
	if t.BoardRole == core.RoleRetro {
		return r.svc.GoalBoard(ctx, t.GoalID)
	}
	board, err := r.svc.Board(ctx, room.ID)
	if err != nil || board.Goal == nil {
		return board, err
	}
	// A turn for another goal (work on a request, or its lead's wake for
	// it) shows no goal of the team; a lead's decision on an inbox task
	// shows the Now task beside the inbox.
	if !board.Goal.Open() || (t.GoalID != "" && t.GoalID != board.Goal.ID && !t.Decision) {
		board.Goal, board.Items = nil, nil
	}
	return board, nil
}

// loadPromptContext gathers what the system prompt describes. room is the
// room of a turn in a room, else the zero Bot; in a team the bot works in the
// team's folder and sees the team's memory.
func (r *Runner) loadPromptContext(ctx context.Context, bot, room core.Bot, now time.Time) (promptContext, error) {
	pc := promptContext{Bot: bot, Workspace: r.svc.Workspace(bot.ID), Now: now, InRoom: room.ID != "", Defaults: r.svc.Defaults()}
	teamID := ""
	if room.IsTeam() {
		pc.Team, pc.OwnWorkspace, pc.Workspace = &room, pc.Workspace, r.svc.TeamWorkspace(room.ID)
		teamID = room.ID
	}
	var err error
	if pc.Profile, pc.Recent, err = r.svc.PromptMemory(ctx, bot.ID, teamID); err != nil {
		return promptContext{}, err
	}
	if pc.Routines, err = r.svc.ListRoutines(ctx, bot.ID); err != nil {
		return promptContext{}, err
	}
	if pc.Teammates, err = r.svc.Teammates(ctx, bot.ID); err != nil {
		return promptContext{}, err
	}
	if pc.Rooms, err = r.svc.RoomsOf(ctx, bot.ID); err != nil {
		return promptContext{}, err
	}
	pc.InstructionsFile = r.svc.InstructionsFile(bot.ID)
	if pc.Shared, err = sharedInstructionFiles(r.svc.DataDir(), loadedInstructions(r.svc.DataDir(), pc.Workspace, r.svc.BotConfigDir(bot.ID))); err != nil {
		return promptContext{}, err
	}
	if pc.OtherTeams, err = r.otherTeams(ctx, room); err != nil {
		return promptContext{}, err
	}
	if pc.Groups, err = r.builderGroups(ctx, bot); err != nil {
		return promptContext{}, err
	}
	return pc, nil
}

// builderGroups returns the user's rooms and teams when bot is Builder, whose
// new names must differ from theirs.
func (r *Runner) builderGroups(ctx context.Context, bot core.Bot) ([]core.Bot, error) {
	if bot.Role != core.RoleBuilder {
		return nil, nil
	}
	all, err := r.svc.ListBots(ctx)
	if err != nil {
		return nil, err
	}
	var groups []core.Bot
	for _, b := range all {
		if b.IsRoom() {
			groups = append(groups, b)
		}
	}
	return groups, nil
}

// otherTeams returns the user's teams other than room, when room is a team.
func (r *Runner) otherTeams(ctx context.Context, room core.Bot) ([]core.Bot, error) {
	if !room.IsTeam() {
		return nil, nil
	}
	all, err := r.svc.ListBots(ctx)
	if err != nil {
		return nil, err
	}
	var teams []core.Bot
	for _, b := range all {
		if b.IsTeam() && b.ID != room.ID {
			teams = append(teams, b)
		}
	}
	return teams, nil
}

// compact runs the engine's /compact on the bot's session (its seat's session
// for a room turn) and records the result. It returns the turn status and error.
func (r *Runner) compact(ctx context.Context, bot core.Bot, t core.Turn, transcript string, fail func(error)) (string, string) {
	bg := context.WithoutCancel(ctx)
	who := ""
	if t.RoomID != "" {
		who = bot.Name + ": "
	}
	note := func(text string) {
		if _, err := r.svc.AppendEntry(bg, transcript, core.KindEvent, t.ID, map[string]string{"type": "context-compacted", "text": text}); err != nil {
			r.log.Error("record compaction", "turn", t.ID, "err", err)
		}
	}
	sessionID, err := r.compactSession(ctx, bot, t.RoomID)
	if err != nil {
		fail(err)
		return "failed", err.Error()
	}
	if sessionID == "" {
		note(who + "nothing to compact yet; the context is empty.")
		return "done", ""
	}
	// With background tasks running, the bot's process is still alive and compacts its own session.
	out, err := r.runCompact(ctx, bot, t, sessionID)
	if ctx.Err() != nil {
		errText, _ := interruption(context.Cause(ctx))
		note(who + "compaction stopped.")
		return "interrupted", errText
	}
	return r.compactResult(bg, bot, t, who, out, err, note, fail)
}

// compactSession is the engine's session that /compact runs on: the bot's
// own, or its seat's in a room; "" when there is none yet.
func (r *Runner) compactSession(ctx context.Context, bot core.Bot, roomID string) (string, error) {
	if roomID == "" {
		return bot.ClaudeSessionID, nil
	}
	seats, err := r.svc.RoomSeats(ctx, roomID)
	if err != nil {
		return "", err
	}
	for _, seat := range seats {
		if seat.ID == bot.ID {
			return seat.ClaudeSessionID, nil
		}
	}
	return "", nil
}

// compactResult records how /compact ended and returns the turn's status
// and error. A stored session that no longer exists is dropped.
func (r *Runner) compactResult(ctx context.Context, bot core.Bot, t core.Turn, who string, out outcome, err error, note func(string), fail func(error)) (string, string) {
	if err != nil {
		fail(err)
		return "failed", err.Error()
	}
	if out.failed() && out.sessionMissing() {
		if err := r.saveSession(ctx, turnKey(bot.ID, t), ""); err != nil {
			r.log.Error("drop missing session", "turn", t.ID, "err", err)
		}
		note(who + "nothing to compact; the stored session no longer exists, so the next turn starts fresh.")
		return "done", ""
	}
	if out.failed() {
		fail(errors.New(out.errorText()))
		return "failed", out.errorText()
	}
	if out.compactIsText {
		note(who + compactAsText(core.EngineName(bot.Engine), out.resultText))
		return "done", ""
	}
	text := who + compactedText(out.compacted)
	note(strings.ToUpper(text[:1]) + text[1:])
	return "done", ""
}

// compactedText tells the user that the context was compacted, with the
// token counts when Claude Code reported them.
func compactedText(c *compactMetadata) string {
	if c == nil {
		return "context compacted. Earlier messages stay visible here."
	}
	return fmt.Sprintf("context compacted from %s to %s tokens. Earlier messages stay visible here.", kTokens(c.PreTokens), kTokens(c.PostTokens))
}

// compactAsText tells the user that the engine read /compact as a message, and what it answered.
func compactAsText(engine, answer string) string {
	text := engine + " does not list /compact as a command, so it read it as a message and the context was not compacted."
	if answer = strings.TrimSpace(answer); answer != "" {
		text += " It answered: " + truncate(answer, 300)
	}
	return text
}

// runCompact sends /compact to the session's process, which starts with the
// model and effort of the session's turns when none runs. An ACP engine runs it
// as a command only when it is the whole message.
func (r *Runner) runCompact(ctx context.Context, bot core.Bot, t core.Turn, sessionID string) (outcome, error) {
	flags, err := r.runSettings(ctx, bot, t)
	if err != nil {
		return outcome{}, err
	}
	if e, ok := acpEngines[bot.Engine]; ok {
		out, err := r.runACPTurn(ctx, e, bot, t, &claudeRun{Prompt: "/compact", SessionID: sessionID, Resume: true, Flags: flags})
		if out.modelNotFound {
			out.resultText = modelFailureText(e.name, flags, out)
		}
		return out, err
	}
	return r.sendCommand(ctx, turnKey(bot.ID, t), bot, t, "/compact", "", flags, func(string) (processStart, error) {
		args, err := compactArgs(sessionID, flags.model, flags.effort, r.svc.DataDir())
		return processStart{args: args, claudeID: sessionID}, err
	})
}

// turnFailed records a turn that Claude Code failed and returns its status
// and error. A model that Claude Code can't run gets its own entry, which
// says what to change, and the turn isn't retried; any other failure goes
// to fail.
func (r *Runner) turnFailed(ctx context.Context, bot core.Bot, t core.Turn, flags runFlags, out outcome, fail func(error)) (string, string) {
	if out.modelRejected() {
		r.noteModelFailure(ctx, turnKey(bot.ID, t), bot, t.ID, flags, out)
	} else {
		fail(errors.New(out.errorText()))
	}
	return "failed", out.errorText()
}

func kTokens(n int64) string {
	if n < 1000 {
		return fmt.Sprint(n)
	}
	return fmt.Sprintf("%.1fk", float64(n)/1000)
}

// saveSession stores sessionID as the Claude session of key.
func (r *Runner) saveSession(ctx context.Context, key sessionKey, sessionID string) error {
	if key.step != (core.Step{}) {
		return r.svc.SetStepSession(ctx, key.botID, key.step, sessionID)
	}
	if key.roomID != "" {
		return r.svc.SetRoomSession(ctx, key.roomID, key.botID, sessionID)
	}
	return r.svc.SetSession(ctx, key.botID, sessionID)
}

// runTurn sends the turn's prompt to the claude process of its Claude
// session, which starts with run's arguments and a new MCP config file when
// none runs.
func (r *Runner) runTurn(ctx context.Context, bot core.Bot, t core.Turn, run claudeRun) (outcome, error) {
	key := turnKey(bot.ID, t)
	// An event run's session ends with the run, so no idle compaction resumes it.
	var origin *idleOrigin
	if !t.Event {
		origin = &idleOrigin{turn: t, run: run}
	}
	return r.sendCommand(ctx, key, bot, t, r.withInstructionsUpdate(key, run.Prompt), run.Command, run.Flags, r.turnStart(ctx, bot, t, run, origin))
}

// turnStart returns how a process for turn t starts: with run's arguments, a new MCP config file
// for its token and a file with run's system prompt. origin, when not nil, is what an idle
// compaction of the process's session resumes it with.
func (r *Runner) turnStart(ctx context.Context, bot core.Bot, t core.Turn, run claudeRun, origin *idleOrigin) func(token string) (processStart, error) {
	return func(token string) (processStart, error) {
		path, signIn, err := r.writeMCPConfig(ctx, bot.ID, token)
		if err != nil {
			return processStart{}, err
		}
		promptFile, err := r.writeRunFile("prompt-*.md", []byte(run.SystemPrompt))
		if err != nil {
			r.removeRunFile(path)
			return processStart{}, fmt.Errorf("system prompt file: %w", err)
		}
		files := []string{path, promptFile}
		if len(signIn) > 0 {
			r.noteSignIn(ctx, t, signIn)
		}
		run.MCPConfig, run.SystemPromptFile = path, promptFile
		args, err := run.args()
		if err != nil {
			r.removeRunFiles(files)
			return processStart{}, err
		}
		return processStart{args: args, files: files, claudeID: run.SessionID, prompt: run.SystemPrompt, origin: origin}, nil
	}
}

// noteSignIn tells the user in the turn's chat that the connectors in names
// need sign-in, so this turn runs without them.
func (r *Runner) noteSignIn(ctx context.Context, t core.Turn, names []string) {
	transcript := t.BotID
	if t.RoomID != "" {
		transcript = t.RoomID
	}
	verb := "needs"
	if len(names) > 1 {
		verb = "need"
	}
	text := fmt.Sprintf("%s %s sign-in: open Connectors in the sidebar", strings.Join(names, ", "), verb)
	if _, err := r.svc.AppendEntry(context.WithoutCancel(ctx), transcript, core.KindEvent, t.ID, map[string]string{"type": "connector-sign-in", "text": text}); err != nil {
		r.log.Error("record connector sign-in", "turn", t.ID, "err", err)
	}
}

// activityRecorder mirrors tool calls from the stream as activity entries.
type activityRecorder struct {
	svc     *core.Service
	botID   string // the transcript the entries go to: the bot's chat or a room
	botName string // set in a room, to show which member made the call
	turnID  string
	log     *slog.Logger
	entries map[string]activityBody // tool_use id -> body
	ids     map[string]string       // tool_use id -> entry id
	parents map[string]string       // tool_use id of a subagent's call -> tool_use id of the call that started the subagent
}

type activityBody struct {
	Bot      string `json:"bot,omitempty"`
	Tool     string `json:"tool"`
	Summary  string `json:"summary"`
	Status   string `json:"status"` // running, done, error
	Subagent bool   `json:"subagent"`
	Output   string `json:"output,omitempty"`
	// Diff is what an Edit or Write call changed; absent for other tools, for older entries and
	// when the result could not be matched to one call.
	Diff *activityDiff `json:"diff,omitempty"`
}

func newActivityRecorder(svc *core.Service, botID, turnID string, log *slog.Logger) *activityRecorder {
	return &activityRecorder{svc: svc, botID: botID, turnID: turnID, log: log, entries: map[string]activityBody{}, ids: map[string]string{}, parents: map[string]string{}}
}

func (a *activityRecorder) toolUses(ctx context.Context, ev streamEvent) {
	if ev.Message == nil {
		return
	}
	for _, b := range ev.Message.Content {
		// Handful's own tools create their own entries (messages, approval cards).
		if b.Type != "tool_use" || strings.HasPrefix(b.Name, "mcp__"+mcpServerName+"__") {
			continue
		}
		body := activityBody{Bot: a.botName, Tool: b.Name, Summary: summarizeToolUse(b.Name, b.Input), Status: "running", Subagent: ev.ParentToolUseID != nil}
		if a.start(ctx, b.ID, body) && ev.ParentToolUseID != nil {
			a.parents[b.ID] = *ev.ParentToolUseID
		}
	}
}

// start records the tool call toolUseID as a new entry and reports whether it did.
func (a *activityRecorder) start(ctx context.Context, toolUseID string, body activityBody) bool {
	e, err := a.svc.AppendEntry(ctx, a.botID, core.KindActivity, a.turnID, body)
	if err != nil {
		a.log.Error("record tool use", "turn", a.turnID, "err", err)
		return false
	}
	a.entries[toolUseID], a.ids[toolUseID] = body, e.ID
	return true
}

// owns reports whether the recorder recorded the tool call toolUseID.
func (a *activityRecorder) owns(toolUseID string) bool {
	_, ok := a.ids[toolUseID]
	return ok
}

// root returns the main-thread call that started the subagent that made the
// call toolUseID, or "" for a call of the main thread.
func (a *activityRecorder) root(toolUseID string) string {
	root := ""
	for range len(a.parents) {
		parent, ok := a.parents[toolUseID]
		if !ok {
			break
		}
		root, toolUseID = parent, parent
	}
	return root
}

func (a *activityRecorder) toolResults(ctx context.Context, ev streamEvent) {
	if ev.Message == nil {
		return
	}
	only := onlyResult(ev)
	for _, b := range ev.Message.Content {
		body, ok := a.entries[b.ToolUseID]
		if b.Type != "tool_result" || !ok {
			continue
		}
		body.Status, body.Output = "done", truncate(toolResultText(b.Content), maxActivityText)
		if b.IsError {
			body.Status = "error"
		}
		if b.ToolUseID == only && editsFile(body.Tool) {
			body.Diff = changeDiff(ev.ToolUseResult)
		}
		a.update(ctx, b.ToolUseID, body)
	}
}

// closeOpen marks tool calls that never got a result as errors. It skips a
// call when keep returns true for the call's root (see root); a nil keep
// skips none.
func (a *activityRecorder) closeOpen(ctx context.Context, keep func(root string) bool) {
	for id, body := range a.entries {
		if body.Status == "running" && (keep == nil || !keep(a.root(id))) {
			body.Status = "error"
			body.Output = "No result: the turn ended first."
			a.update(ctx, id, body)
		}
	}
}

func (a *activityRecorder) update(ctx context.Context, toolUseID string, body activityBody) {
	a.entries[toolUseID] = body
	if _, err := a.svc.UpdateEntry(ctx, a.ids[toolUseID], body); err != nil {
		a.log.Error("record tool result", "turn", a.turnID, "err", err)
	}
}

// limitedBuffer keeps the last maxStderr bytes written to it.
type limitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf.Write(p)
	if over := l.buf.Len() - maxStderr; over > 0 {
		l.buf.Next(over)
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
