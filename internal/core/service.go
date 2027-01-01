// Package core holds the domain state of Handful: bots, transcripts, turns,
// memory, routines, skills and approvals. It owns the database and publishes
// every transcript change to the Hub.
package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"handful/internal/db"
	"handful/internal/github"
)

var (
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("invalid input")
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

func notFound(what, id string) error {
	return fmt.Errorf("%w: %s %q", ErrNotFound, what, id)
}

const (
	maxNameLen    = 80
	maxPurposeLen = 8000 // a room's purpose; the prompt of each member holds it
	// maxInstructionsSize bounds one save of a bot's instructions, in bytes.
	// Claude Code sets no limit on the file.
	maxInstructionsSize = 256 << 10
	maxMessageLen       = 32000
	maxNonceLen         = 100
)

// Bot is an agent or a room. A room ("group chat") has no Claude session of
// its own; its members take turns in it.
type Bot struct {
	ID              string   `json:"id"`
	Kind            string   `json:"kind"`
	Name            string   `json:"name"`
	Instructions    string   `json:"instructions"`
	Role            string   `json:"role,omitempty"` // RoleBuilder for Builder
	Model           string   `json:"model"`          // the bot's own model; "" inherits
	Effort          string   `json:"effort"`         // the bot's own effort; "" inherits
	Hue             string   `json:"hue,omitempty"`  // a bot's colour, a name from the hues table; rooms and teams have none
	ClaudeSessionID string   `json:"-"`
	Engine          string   `json:"engine,omitempty"`
	Members         []Member `json:"members,omitempty"`
	Team            *Team    `json:"team,omitempty"`          // set for a room that is a team
	Attention       string   `json:"attention,omitempty"`     // set by ListBots: AttentionApproval or AttentionQuestion
	OpenQuestions   int64    `json:"openQuestions,omitempty"` // set by ListBots: the open questions in the chat
	// IncomingHandoffs is set by ListBots on a team: the handoffs that wait for it.
	IncomingHandoffs int64 `json:"incomingHandoffs,omitempty"`
	CreatedAt        int64 `json:"createdAt"`
	UpdatedAt        int64 `json:"updatedAt"`
}

func (b Bot) IsRoom() bool { return b.Kind == KindRoom }

// What a bot or room needs from the user. An approval outranks a question,
// and a question outranks a model problem and a paused goal.
const (
	AttentionApproval = "approval" // a tool approval card is pending
	AttentionQuestion = "question" // a question in the chat is open
	AttentionGoal     = "goal"     // the team's goal is paused
	AttentionModel    = "model"    // Claude Code could not run the bot's model, or ran another one
)

type Entry struct {
	ID        string          `json:"id"`
	BotID     string          `json:"botId"`
	Seq       int64           `json:"seq"`
	Rev       int64           `json:"rev"`
	Kind      string          `json:"kind"`
	TurnID    string          `json:"turnId"`
	Body      json.RawMessage `json:"body"`
	CreatedAt int64           `json:"createdAt"`
}

type Turn struct {
	ID     string
	BotID  string
	Source string
	Prompt string
	RoomID string // set when the bot takes a turn in a room
	Hops   int64  // agent messages that led to this turn
	// GoalID is the goal that a board turn works for; its budget counts the turn.
	GoalID    string
	ItemID    string // the item of a work or review turn
	BoardRole string // RoleLead, RoleWork, RoleReview or RoleRetro for a board turn
	// Decision marks a lead turn that decides on GoalID, a task in the team's
	// inbox: it runs whatever the task's state, and no goal pays for it.
	Decision bool
	// Event marks an event run of a routine (eventruns.go): it runs in a Claude session of its
	// own, with fewer tools, after the bot's other queued turns.
	Event bool
}

// Transcript is where the turn shows its activity, approvals and failures: its room, or the
// bot's own chat.
func (t Turn) Transcript() string {
	if t.RoomID != "" {
		return t.RoomID
	}
	return t.BotID
}

// FromUserPost reports whether a post of the user woke the turn in its room:
// only such a turn has no hops and no board role there.
func (t Turn) FromUserPost() bool {
	return t.Source == SourceRoom && t.Hops == 0 && t.BoardRole == ""
}

// Entry kinds and turn sources, as stored in the database.
const (
	KindUser     = "user"
	KindBot      = "bot"
	KindEvent    = "event"
	KindActivity = "activity"
	KindApproval = "approval"
	KindAgent    = "agent" // a direct message between bots

	KindRoom     = "room"
	kindAgentBot = "agent"

	SourceUser    = "user"
	SourceRoutine = "routine"
	SourceSystem  = "system"
	SourceAgent   = "agent"
	SourceRoom    = "room"
	SourceCompact = "compact" // compacts a session; runs through the queue like a turn
	SourceTask    = "task"    // the model's turn after a background task reported; never queued
)

// BackgroundTask is a background shell, monitor or subagent that a bot's
// claude process runs between turns.
type BackgroundTask struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Bot         string `json:"bot,omitempty"` // set in a room: the member that runs it
}

type Service struct {
	sqlDB   *sql.DB
	q       *db.Queries
	hub     *Hub
	dataDir string
	// now is the clock. The location of the time it returns is the user's time zone, so a
	// clock that follows the computer's zone moves days and routines with it.
	now        func() time.Time
	turnsReady chan struct{}
	approvals  *approvalWaiters
	// tempDirs are the temp folders a bot may attach files from, besides its
	// workspace and the media folder.
	tempDirs []string
	// home is the user's home folder, which a "~" in a bot's file path names; "" when unknown.
	home     string
	defaults Defaults
	// modelAttention holds the bots whose model failed or was replaced in
	// their latest run, as the runner reports it.
	modelAttention *modelFlags
	drain          drain
	pairing        *pairing
	// routineZone is the time zone that the routines' upcoming runs were set in; nil until
	// FireDueRoutines first runs.
	routineZone atomic.Pointer[time.Location]
	// runLines serializes the writes of the event runs' chat lines.
	runLines sync.Mutex
	// github reads GitHub for the GitHub triggers; nil turns them off.
	github *github.Client
}

// Option changes a new Service.
type Option func(*Service)

// WithDefaults sets the global model and effort of every bot.
func WithDefaults(d Defaults) Option {
	return func(s *Service) { s.defaults = d }
}

// WithClock reads the time from now. The location of now's time is the user's time zone.
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// New creates the service. dataDir holds bot workspaces, shared skills and
// the media files of messages. loc is the user's time zone, unless WithClock sets a clock.
func New(sqlDB *sql.DB, dataDir string, loc *time.Location, opts ...Option) (*Service, error) {
	if err := os.MkdirAll(filepath.Join(dataDir, "skills"), 0o755); err != nil {
		return nil, fmt.Errorf("create skills dir: %w", err)
	}
	// Before videos were accepted, the folder was "images".
	if err := os.Rename(filepath.Join(dataDir, "images"), filepath.Join(dataDir, "media")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("move the images dir to media: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "media"), 0o700); err != nil {
		return nil, fmt.Errorf("create media dir: %w", err)
	}
	// Without a home folder, a Write or Edit to a "~" path always shows a card (changesBotConfig).
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	s := &Service{
		home:           home,
		sqlDB:          sqlDB,
		q:              db.New(sqlDB),
		hub:            NewHub(),
		dataDir:        dataDir,
		now:            func() time.Time { return time.Now().In(loc) },
		turnsReady:     make(chan struct{}, 1),
		approvals:      newApprovalWaiters(),
		tempDirs:       []string{"/tmp", os.TempDir()},
		defaults:       NewDefaults("", "", "", "", func(string) string { return "" }),
		modelAttention: newModelFlags(),
		pairing:        &pairing{},
	}
	for _, o := range opts {
		o(s)
	}
	return s, nil
}

// Defaults returns the global model and effort of every bot.
func (s *Service) Defaults() Defaults { return s.defaults }

func (s *Service) Hub() *Hub                   { return s.hub }
func (s *Service) Location() *time.Location    { return s.now().Location() }
func (s *Service) TurnsReady() <-chan struct{} { return s.turnsReady }
func (s *Service) DataDir() string             { return s.dataDir }
func (s *Service) SkillsDir() string           { return filepath.Join(s.dataDir, "skills") }
func (s *Service) Workspace(botID string) string {
	return filepath.Join(s.dataDir, "bots", botID, "workspace")
}

func (s *Service) signalTurns() {
	select {
	case s.turnsReady <- struct{}{}:
	default:
	}
}

func (s *Service) nowMs() int64 { return s.now().UnixMilli() }

// toBot returns the bot of a row. A room's purpose is in the row; a bot's
// instructions are in its instructions file, so Instructions is "" for a bot.
func toBot(b db.Bot) Bot {
	bot := Bot{ID: b.ID, Kind: b.Kind, Name: b.Name, Role: b.Role, Model: b.Model, Effort: b.Effort, ClaudeSessionID: b.ClaudeSessionID, CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt}
	if bot.IsRoom() {
		bot.Instructions = b.Instructions
	}
	return bot
}

func toEntry(e db.Entry) Entry {
	return Entry{ID: e.ID, BotID: e.BotID, Seq: e.Seq, Rev: e.Rev, Kind: e.Kind, TurnID: e.TurnID, Body: json.RawMessage(e.Body), CreatedAt: e.CreatedAt}
}

// validateProfile checks and trims the name and the instructions of a bot or
// a room of kind kind; a room's instructions are its purpose.
func validateProfile(name, instructions, kind string) (string, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", "", invalid("name is required")
	}
	if utf8.RuneCountInString(name) > maxNameLen {
		return "", "", invalid("name is longer than %d characters", maxNameLen)
	}
	if kind == KindRoom && utf8.RuneCountInString(instructions) > maxPurposeLen {
		return "", "", invalid("instructions are longer than %d characters", maxPurposeLen)
	}
	if kind != KindRoom && len(instructions) > maxInstructionsSize {
		return "", "", invalid("instructions are larger than %d KiB", maxInstructionsSize>>10)
	}
	return name, strings.TrimSpace(instructions), nil
}

// CreateBot stores a new bot, prepares its workspace and queues its first-run turn.
func (s *Service) CreateBot(ctx context.Context, name, instructions string) (Bot, error) {
	return s.CreateBotWithSettings(ctx, name, instructions, "", "", "")
}

// CreateBotWithSettings creates a bot as CreateBot does, with its own model
// and effort, where "" inherits, and its engine, where "" is Claude Code.
func (s *Service) CreateBotWithSettings(ctx context.Context, name, instructions, model, effort, engine string) (Bot, error) {
	name, instructions, err := validateProfile(name, instructions, kindAgentBot)
	if err != nil {
		return Bot{}, err
	}
	if model, effort, err = validModelEffort(model, effort); err != nil {
		return Bot{}, err
	}
	if engine, err = validEngine(engine); err != nil {
		return Bot{}, err
	}
	id := uuid.NewString()
	if err := s.prepareWorkspace(s.Workspace(id)); err != nil {
		return Bot{}, err
	}
	if err := s.writeInstructions(id, instructions); err != nil {
		return Bot{}, err
	}
	now := s.nowMs()
	var bot Bot
	err = s.inTx(ctx, func(q *db.Queries) error {
		if bot, err = insertAgentBot(ctx, q, db.CreateBotParams{ID: id, Name: name, Instructions: instructions, Model: model, Effort: effort, CreatedAt: now, UpdatedAt: now}); err != nil {
			return err
		}
		bot.Engine = engine
		_, err = s.storeEngine(ctx, q, id, EngineClaude, engine)
		return err
	})
	if err != nil {
		return Bot{}, err
	}
	s.hub.Publish(Event{Type: "bots"})
	if _, err := s.EnqueueTurn(ctx, id, SourceSystem, firstRunPrompt); err != nil {
		return Bot{}, err
	}
	return bot, nil
}

// insertAgentBot stores a bot, not a room, and gives it the hue that the
// fewest bots have. The caller writes p.Instructions to the bot's
// instructions file; the database gets none.
func insertAgentBot(ctx context.Context, q *db.Queries, p db.CreateBotParams) (Bot, error) {
	instructions := p.Instructions
	p.Kind, p.Instructions = kindAgentBot, ""
	row, err := q.CreateBot(ctx, p)
	if err != nil {
		return Bot{}, fmt.Errorf("create bot %q: %w", p.Name, err)
	}
	bot := toBot(row)
	bot.Instructions, bot.Engine = instructions, EngineClaude
	if bot.Hue, err = q.AssignLeastUsedHue(ctx, p.ID); err != nil {
		return Bot{}, fmt.Errorf("give bot %q a colour: %w", p.Name, err)
	}
	return bot, nil
}

// prepareWorkspace creates a working directory of a bot or a team. Its
// .claude/skills links to the shared skills directory, so every bot sees the
// same skills. The link is relative, so it survives a move of the data
// directory.
func (s *Service) prepareWorkspace(dir string) error {
	claudeDir := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		return fmt.Errorf("create workspace %s: %w", dir, err)
	}
	link := filepath.Join(claudeDir, "skills")
	if _, err := os.Lstat(link); err == nil {
		return nil
	}
	target, err := filepath.Rel(claudeDir, s.SkillsDir())
	if err != nil {
		return fmt.Errorf("locate skills from workspace %s: %w", dir, err)
	}
	if err := os.Symlink(target, link); err != nil {
		return fmt.Errorf("link skills into workspace %s: %w", dir, err)
	}
	return nil
}

func (s *Service) ListBots(ctx context.Context) ([]Bot, error) {
	rows, err := s.q.ListBots(ctx)
	if err != nil {
		return nil, fmt.Errorf("list bots: %w", err)
	}
	members, err := s.q.ListAllRoomMembers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list room members: %w", err)
	}
	teamRows, reviewerOf, err := allTeams(ctx, s.q)
	if err != nil {
		return nil, err
	}
	byRoom := map[string][]Member{}
	for _, m := range members {
		byRoom[m.RoomID] = append(byRoom[m.RoomID], Member{ID: m.BotID, Name: m.Name, Model: m.Model, Effort: m.Effort, Engine: m.Engine})
	}
	attention, open, err := s.attention(ctx)
	if err != nil {
		return nil, err
	}
	incoming, err := s.incomingCounts(ctx)
	if err != nil {
		return nil, err
	}
	hues, err := s.q.ListBotHues(ctx)
	if err != nil {
		return nil, fmt.Errorf("list bot colours: %w", err)
	}
	hueOf := map[string]string{}
	for _, h := range hues {
		hueOf[h.BotID] = h.Hue
	}
	engineOf, err := s.engines(ctx)
	if err != nil {
		return nil, err
	}
	bots := make([]Bot, 0, len(rows))
	for _, r := range rows {
		b := toBot(r)
		b.Members = byRoom[b.ID]
		if row, ok := teamRows[b.ID]; ok {
			b.Team = toTeam(row, reviewerOf[b.ID], b.Members)
		}
		b.Attention, b.OpenQuestions, b.IncomingHandoffs = attention[b.ID], open[b.ID], incoming[b.ID]
		b.Hue, b.Engine = hueOf[b.ID], engineOf[b.ID]
		if b.Instructions, err = s.instructionsOf(b); err != nil {
			return nil, err
		}
		bots = append(bots, b)
	}
	return bots, nil
}

// attention maps each bot or room that waits on the user to the reason, and
// each to its number of open questions.
func (s *Service) attention(ctx context.Context) (map[string]string, map[string]int64, error) {
	out := map[string]string{}
	paused, err := s.q.ListTeamsWithPausedGoals(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list teams with paused goals: %w", err)
	}
	for _, id := range paused {
		out[id] = AttentionGoal
	}
	for _, id := range s.modelAttention.list() {
		out[id] = AttentionModel
	}
	counts, err := s.q.CountOpenQuestions(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("count open questions: %w", err)
	}
	open := map[string]int64{}
	for _, c := range counts {
		out[c.BotID], open[c.BotID] = AttentionQuestion, c.N
	}
	pending, err := s.q.ListBotsWithPendingApprovals(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list pending approvals: %w", err)
	}
	for _, id := range pending {
		out[id] = AttentionApproval
	}
	return out, open, nil
}

func (s *Service) GetBot(ctx context.Context, id string) (Bot, error) {
	row, err := s.q.GetBot(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Bot{}, notFound("bot", id)
	}
	if err != nil {
		return Bot{}, fmt.Errorf("get bot %s: %w", id, err)
	}
	b := toBot(row)
	if !b.IsRoom() {
		if b.Instructions, err = s.instructionsOf(b); err != nil {
			return Bot{}, err
		}
		if b.Hue, err = s.hueOf(ctx, id); err != nil {
			return Bot{}, err
		}
		b.Engine, err = engineOf(ctx, s.q, id)
		return b, err
	}
	if b.Members, err = s.memberList(ctx, id); err != nil {
		return Bot{}, err
	}
	if b.Team, err = s.teamOf(ctx, id, b.Members); err != nil {
		return Bot{}, err
	}
	return b, nil
}

// hueOf returns the stored colour of a bot, or "" when it has none.
func (s *Service) hueOf(ctx context.Context, id string) (string, error) {
	hue, err := s.q.GetBotHue(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get the colour of bot %s: %w", id, err)
	}
	return hue, nil
}

// UpdateBot changes the name and/or instructions. A nil field keeps its value.
func (s *Service) UpdateBot(ctx context.Context, id string, name, instructions *string) (Bot, error) {
	return s.UpdateBotSettings(ctx, id, BotPatch{Name: name, Instructions: instructions})
}

// BotPatch changes what the user sets on a bot. A nil field keeps its value;
// an empty model or effort inherits.
type BotPatch struct {
	Name, Instructions, Model, Effort, Hue, Engine *string
}

// UpdateBotSettings changes a bot's profile, model and effort, all or none.
// A new model or effort clears the bot's model attention.
func (s *Service) UpdateBotSettings(ctx context.Context, id string, p BotPatch) (Bot, error) {
	bot, err := s.GetBot(ctx, id)
	if err != nil {
		return Bot{}, err
	}
	if bot.IsRoom() {
		if err := p.roomError(); err != nil {
			return Bot{}, err
		}
	}
	next, err := p.apply(bot)
	if err != nil {
		return Bot{}, err
	}
	var row db.Bot
	var cancelled []string
	err = s.inTx(ctx, func(q *db.Queries) error {
		var err error
		if row, err = q.UpdateBotProfile(ctx, db.UpdateBotProfileParams{Name: next.Name, Instructions: next.Instructions, Model: next.Model, Effort: next.Effort, UpdatedAt: s.nowMs(), ID: id}); err != nil {
			return fmt.Errorf("update bot %s: %w", id, err)
		}
		if cancelled, err = s.storeEngine(ctx, q, id, bot.Engine, next.Engine); err != nil {
			return err
		}
		return s.storeHueAndInstructions(ctx, q, bot, next)
	})
	if err != nil {
		return Bot{}, err
	}
	if err := s.noteEventRuns(ctx, cancelled); err != nil {
		return Bot{}, err
	}
	if next.Model != bot.Model || next.Effort != bot.Effort {
		s.modelAttention.set(id, false)
	}
	newName := next.Name
	if newName != bot.Name {
		if _, err := s.AppendEntry(ctx, id, KindEvent, "", map[string]string{"type": "renamed", "from": bot.Name, "to": newName}); err != nil {
			return Bot{}, err
		}
	}
	s.hub.Publish(Event{Type: "bots"})
	saved := toBot(row)
	saved.Instructions, saved.Hue, saved.Engine = next.Instructions, next.Hue, next.Engine
	return saved, nil
}

// storeHueAndInstructions saves the colour and the instructions of a bot when
// they changed. It writes the instructions file last, so that a failed write
// rolls the transaction of q back.
func (s *Service) storeHueAndInstructions(ctx context.Context, q *db.Queries, bot, next Bot) error {
	if err := storeHue(ctx, q, bot.ID, bot.Hue, next.Hue); err != nil {
		return err
	}
	if bot.IsRoom() || next.Instructions == bot.Instructions {
		return nil
	}
	return s.writeInstructions(bot.ID, next.Instructions)
}

// storeHue saves a bot's colour when it changed, after it checks the name against the palette.
func storeHue(ctx context.Context, q *db.Queries, id, old, hue string) error {
	if hue == old {
		return nil
	}
	known, err := q.HueExists(ctx, hue)
	if err != nil {
		return fmt.Errorf("check colour %q: %w", hue, err)
	}
	if !known {
		return invalid("Unknown colour %q; pick one of the swatches.", hue)
	}
	if err := q.SetBotHue(ctx, db.SetBotHueParams{BotID: id, Hue: hue}); err != nil {
		return fmt.Errorf("set the colour of bot %s: %w", id, err)
	}
	return nil
}

// roomError is why a room can't take the patch, or nil: a room has a name and a purpose only.
func (p BotPatch) roomError() error {
	if p.Model != nil || p.Effort != nil {
		return invalid("Rooms have no model; set it on the bot.")
	}
	if p.Hue != nil {
		return invalid("Rooms and teams have no colour to choose; set it on a bot.")
	}
	if p.Engine != nil {
		return invalid("Rooms and teams have no engine; set it on a bot.")
	}
	return nil
}

// apply returns bot with the patch's fields, checked and normalized. Only
// new instructions are checked: a bot's file may hold any text written by hand.
func (p BotPatch) apply(bot Bot) (Bot, error) {
	setIf(&bot.Name, p.Name)
	setIf(&bot.Model, p.Model)
	setIf(&bot.Effort, p.Effort)
	setIf(&bot.Hue, p.Hue)
	var instructions string
	setIf(&instructions, p.Instructions)
	var err error
	if bot.Name, instructions, err = validateProfile(bot.Name, instructions, bot.Kind); err != nil {
		return Bot{}, err
	}
	if p.Instructions != nil {
		bot.Instructions = instructions
	}
	if bot.Model, bot.Effort, err = validModelEffort(bot.Model, bot.Effort); err != nil {
		return Bot{}, err
	}
	if p.Engine != nil {
		bot.Engine, err = validEngine(*p.Engine)
	}
	return bot, err
}

// DeleteBot removes a bot, its agent memory and its workspace directory, or
// a team with its team memory and its shared folder. The caller must stop any
// running turn of the bot first.
func (s *Service) DeleteBot(ctx context.Context, id string) error {
	bot, err := s.GetBot(ctx, id)
	if err != nil {
		return err
	}
	teams, err := s.RoomsOf(ctx, id)
	if err != nil {
		return err
	}
	for _, key := range []string{id, teamScopeKey + id} {
		if err := s.q.DeleteMemoriesInScope(ctx, key); err != nil {
			return fmt.Errorf("delete memories of %s: %w", id, err)
		}
	}
	if err := s.q.DeleteBot(ctx, id); err != nil {
		return fmt.Errorf("delete bot %s: %w", id, err)
	}
	for _, dir := range []string{filepath.Join(s.dataDir, "bots", id), filepath.Join(s.dataDir, "teams", id)} {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove the folder of %s: %w", id, err)
		}
	}
	// The teams of a deleted bot no longer wait on it.
	for _, team := range slices.DeleteFunc(teams, func(r Bot) bool { return !r.IsTeam() }) {
		if err := s.releaseMember(ctx, team.ID, id, bot.Name); err != nil {
			return err
		}
	}
	s.hub.Publish(Event{Type: "bots"})
	return nil
}

func (s *Service) SetSession(ctx context.Context, botID, sessionID string) error {
	if err := s.q.SetBotSession(ctx, db.SetBotSessionParams{ClaudeSessionID: sessionID, UpdatedAt: s.nowMs(), ID: botID}); err != nil {
		return fmt.Errorf("set session of bot %s: %w", botID, err)
	}
	return nil
}

// AppendEntry adds an entry to the bot's transcript and publishes it.
func (s *Service) AppendEntry(ctx context.Context, botID, kind, turnID string, body any) (Entry, error) {
	return s.appendEntryWithID(ctx, uuid.NewString(), botID, kind, turnID, body)
}

func (s *Service) appendEntryWithID(ctx context.Context, id, botID, kind, turnID string, body any) (Entry, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return Entry{}, fmt.Errorf("encode %s entry body: %w", kind, err)
	}
	row, err := s.q.AppendEntry(ctx, db.AppendEntryParams{BotID: botID, ID: id, Kind: kind, TurnID: turnID, Body: string(raw), CreatedAt: s.nowMs()})
	if err != nil {
		return Entry{}, fmt.Errorf("append %s entry to bot %s: %w", kind, botID, err)
	}
	e := toEntry(row)
	return e, s.publishEntry(ctx, e)
}

// UpdateEntry replaces an entry's body. The entry gets a new rev.
func (s *Service) UpdateEntry(ctx context.Context, id string, body any) (Entry, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return Entry{}, fmt.Errorf("encode entry %s body: %w", id, err)
	}
	row, err := s.q.UpdateEntryBody(ctx, db.UpdateEntryBodyParams{Body: string(raw), ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, notFound("entry", id)
	}
	if err != nil {
		return Entry{}, fmt.Errorf("update entry %s: %w", id, err)
	}
	e := toEntry(row)
	return e, s.publishEntry(ctx, e)
}

func (s *Service) GetEntry(ctx context.Context, id string) (Entry, error) {
	row, err := s.q.GetEntry(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, notFound("entry", id)
	}
	if err != nil {
		return Entry{}, fmt.Errorf("get entry %s: %w", id, err)
	}
	return toEntry(row), nil
}

// ChatEntry returns entry id of chat botID. An entry of another chat is not found, so a link
// to a post opens only in its own chat.
func (s *Service) ChatEntry(ctx context.Context, botID, id string) (Entry, error) {
	e, err := s.GetEntry(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	if e.BotID != botID {
		return Entry{}, notFound("entry", id)
	}
	return e, nil
}

// Entries returns entries changed after rev, oldest change first.
func (s *Service) Entries(ctx context.Context, botID string, afterRev int64, limit int) ([]Entry, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	rows, err := s.q.ListEntriesAfterRev(ctx, db.ListEntriesAfterRevParams{BotID: botID, Rev: afterRev, Limit: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("list entries of bot %s: %w", botID, err)
	}
	entries := make([]Entry, 0, len(rows))
	for _, r := range rows {
		entries = append(entries, toEntry(r))
	}
	return entries, nil
}

// MaxEntryWindow is the most entries EntryWindow returns at once.
const MaxEntryWindow = 200

// EntryWindow returns a chat's newest limit entries below beforeSeq, in chat
// order (seq), so that a chat can open on its newest entries and load older
// ones as the user scrolls up. beforeSeq 0 means the newest entries. A result
// shorter than limit reaches the chat's first entry.
func (s *Service) EntryWindow(ctx context.Context, botID string, beforeSeq int64, limit int) ([]Entry, error) {
	if limit < 1 || limit > MaxEntryWindow {
		return nil, invalid("limit must be from 1 to %d", MaxEntryWindow)
	}
	if beforeSeq == 0 {
		beforeSeq = math.MaxInt64
	}
	rows, err := s.q.ListEntriesBeforeSeq(ctx, db.ListEntriesBeforeSeqParams{BotID: botID, Seq: beforeSeq, Limit: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("list entries of bot %s: %w", botID, err)
	}
	entries := make([]Entry, len(rows))
	for i, r := range rows {
		entries[len(rows)-1-i] = toEntry(r)
	}
	return entries, nil
}

// AppendBotMessage delivers a message from the bot to the user. needsReply
// marks a question the bot cannot continue without; it stays open until the
// user answers or dismisses it, or the bot withdraws it.
func (s *Service) AppendBotMessage(ctx context.Context, botID, turnID, text string, files []string, fallback, needsReply bool) (Entry, error) {
	return s.AppendBotMessageWith(ctx, botID, turnID, text, files, fallback, needsReply, PostMeta{})
}

// AppendBotMessageWith delivers a message as AppendBotMessage does, and
// records the model and effort of the turn that wrote it.
func (s *Service) AppendBotMessageWith(ctx context.Context, botID, turnID, text string, files []string, fallback, needsReply bool, meta PostMeta) (Entry, error) {
	text = strings.TrimSpace(text)
	if text == "" && len(files) == 0 {
		return Entry{}, invalid("message text is empty")
	}
	bot, err := s.GetBot(ctx, botID)
	if err != nil {
		return Entry{}, err
	}
	question, err := s.questionLine(ctx, botID, botID, needsReply, meta.Question)
	if err != nil {
		return Entry{}, err
	}
	saved, err := s.saveBotFiles(s.Workspace(botID), files)
	if err != nil {
		return Entry{}, err
	}
	body := map[string]any{"text": withoutSelfIntro(text, bot.Name), "fallback": fallback, "needsReply": needsReply}
	saved.addTo(body)
	meta.addTo(body)
	addQuestion(body, needsReply, question)
	e, err := s.AppendEntry(ctx, botID, KindBot, turnID, body)
	if err != nil {
		return Entry{}, errors.Join(err, s.removeMedia(saved.Media))
	}
	return e, nil
}

func (s *Service) TurnReplyCount(ctx context.Context, turnID string) (int64, error) {
	n, err := s.q.CountTurnReplies(ctx, turnID)
	if err != nil {
		return 0, fmt.Errorf("count replies of turn %s: %w", turnID, err)
	}
	return n, nil
}

// checkUserMessage checks a message that the user sends, with its number
// of attached files.
func checkUserMessage(text, clientNonce string, files int) error {
	if text == "" && files == 0 {
		return invalid("message text is empty")
	}
	if utf8.RuneCountInString(text) > maxMessageLen {
		return invalid("message is longer than %d characters", maxMessageLen)
	}
	if clientNonce == "" || len(clientNonce) > maxNonceLen {
		return invalid("clientNonce must be 1 to %d characters", maxNonceLen)
	}
	return nil
}

// SubmitUserMessage records a user message and queues a turn for it.
// A repeated clientNonce returns the original turn and duplicate=true.
func (s *Service) SubmitUserMessage(ctx context.Context, botID, text, clientNonce string, files ...Upload) (turnID string, duplicate bool, err error) {
	return s.SubmitAnswer(ctx, botID, text, clientNonce, nil, files...)
}

// SubmitAnswer records a user message that answers the open questions
// answers (entry ids), and queues a turn for it, as SubmitUserMessage does.
// In a direct chat with one open question, a message with no answers
// answers it. In a room, each answered question wakes the member who asked.
func (s *Service) SubmitAnswer(ctx context.Context, botID, text, clientNonce string, answers []string, files ...Upload) (turnID string, duplicate bool, err error) {
	text = strings.TrimSpace(text)
	if err := checkUserMessage(text, clientNonce, len(files)); err != nil {
		return "", false, err
	}
	bot, err := s.GetBot(ctx, botID)
	if err != nil {
		return "", false, err
	}
	var wake roomWake
	if bot.IsRoom() {
		if wake, err = s.roomWake(ctx, bot, text); err != nil {
			return "", false, err
		}
	}
	saved, err := s.saveMedia(uploadedMedia(files))
	if err != nil {
		return "", false, err
	}
	msg, err := s.insertUserMessage(ctx, bot, text, sql.NullString{String: clientNonce, Valid: true}, saved, answers, wake)
	if err != nil || msg.duplicate {
		// Until the entry that refers to the files is committed, a failure must remove them;
		// a duplicate's files are the first message's.
		return msg.turnID, msg.duplicate, errors.Join(err, s.removeMedia(saved.Media))
	}
	s.hub.Publish(Event{Type: "entry", BotID: botID, Entry: &msg.entry})
	s.publishQuestions(msg.closed)
	s.signalTurns()
	return msg.turnID, false, nil
}

// userMessage is a stored user message: its turn and entry, and the questions
// it closed. A duplicate is a message whose client nonce the bot already had:
// turnID is then the first message's turn, and nothing else is set.
type userMessage struct {
	turnID    string
	duplicate bool
	entry     Entry
	closed    []Entry
}

// insertUserMessage stores the user's message to bot and its turn in one
// transaction, closes the questions it answers and, in a room, queues the
// turns of the members it wakes. In a room the turn row only anchors the
// nonce; members get their own turns. A nonce the bot already has stores
// nothing and returns the first message's turn as a duplicate.
func (s *Service) insertUserMessage(ctx context.Context, bot Bot, text string, nonce sql.NullString, files savedFiles, answers []string, wake roomWake) (userMessage, error) {
	var msg userMessage
	err := s.inTx(ctx, func(q *db.Queries) error {
		a, err := answersOf(ctx, q, bot, answers)
		if err != nil {
			return err
		}
		now := s.nowMs()
		source, status, roomID := SourceUser, "queued", ""
		if bot.IsRoom() {
			source, status, roomID = SourceRoom, "done", bot.ID
		}
		turn, err := q.InsertUserTurn(ctx, db.InsertUserTurnParams{ID: uuid.NewString(), BotID: bot.ID, Source: source, ClientNonce: nonce, Prompt: text, Status: status, RoomID: roomID, CreatedAt: now})
		if errors.Is(err, sql.ErrNoRows) {
			msg, err = duplicateMessage(ctx, q, bot.ID, text, nonce)
			return err
		}
		if err != nil {
			return fmt.Errorf("insert turn for bot %s: %w", bot.ID, err)
		}
		body, err := json.Marshal(userBody{Text: text, savedFiles: files, Answers: a.ids})
		if err != nil {
			return fmt.Errorf("encode user entry: %w", err)
		}
		row, err := q.AppendEntry(ctx, db.AppendEntryParams{BotID: bot.ID, ID: uuid.NewString(), Kind: KindUser, TurnID: turn.ID, Body: string(body), CreatedAt: now})
		if err != nil {
			return fmt.Errorf("append user entry to bot %s: %w", bot.ID, err)
		}
		msg = userMessage{turnID: turn.ID, entry: toEntry(row)}
		if msg.closed, err = s.closeAnswered(ctx, q, a, row.ID); err != nil {
			return err
		}
		if bot.IsRoom() {
			return s.wakeRoomMembers(ctx, q, bot, wake, a.askers)
		}
		return nil
	})
	if err != nil {
		return userMessage{}, err
	}
	return msg, nil
}

// duplicateMessage is the message whose turn has nonce: the same send again. A
// nonce sent again with other text is refused, so an edited draft is never lost.
func duplicateMessage(ctx context.Context, q *db.Queries, botID, text string, nonce sql.NullString) (userMessage, error) {
	first, err := q.GetTurnByNonce(ctx, db.GetTurnByNonceParams{BotID: botID, ClientNonce: nonce})
	if err != nil {
		return userMessage{}, fmt.Errorf("look up turn by nonce for bot %s: %w", botID, err)
	}
	if first.Prompt != text {
		return userMessage{}, fmt.Errorf("%w: client nonce %q was already sent to bot %s with another text", ErrConflict, nonce.String, botID)
	}
	return userMessage{turnID: first.ID, duplicate: true}, nil
}

// EnqueueTurn queues a hidden turn (a routine run or a system cue) for the bot.
func (s *Service) EnqueueTurn(ctx context.Context, botID, source, prompt string) (string, error) {
	return s.enqueueTurn(ctx, Turn{BotID: botID, Source: source, Prompt: prompt})
}

func (s *Service) enqueueTurn(ctx context.Context, t Turn) (string, error) {
	id, err := s.queueTurn(ctx, s.q, t)
	if err != nil {
		return "", err
	}
	s.signalTurns()
	return id, nil
}

// queueTurn inserts a queued turn with q, which can be a transaction. The
// caller signals the runner after the turn is committed.
func (s *Service) queueTurn(ctx context.Context, q *db.Queries, t Turn) (string, error) {
	turn, err := q.InsertTurn(ctx, db.InsertTurnParams{
		ID: uuid.NewString(), BotID: t.BotID, Source: t.Source, Prompt: t.Prompt, Status: "queued", RoomID: t.RoomID, Hops: t.Hops,
		GoalID: t.GoalID, ItemID: t.ItemID, BoardRole: t.BoardRole, Decision: boolInt(t.Decision), CreatedAt: s.nowMs(),
	})
	if err != nil {
		return "", fmt.Errorf("queue %s turn for bot %s: %w", t.Source, t.BotID, err)
	}
	return turn.ID, nil
}

// StartTaskTurn records a running task turn: Claude Code woke the bot because
// one of its background tasks reported. hops is the depth of the turn that
// started the task, so a chain of bots cannot restart at zero through a task.
// The turn works on the task and step of fromTurnID, the turn that started
// the background task.
func (s *Service) StartTaskTurn(ctx context.Context, botID, roomID, prompt string, hops int64, fromTurnID string) (Turn, error) {
	w, err := inheritedWork(ctx, s.q, fromTurnID, botID)
	if err != nil {
		return Turn{}, err
	}
	now := s.nowMs()
	row, err := s.q.InsertRunningTurn(ctx, db.InsertRunningTurnParams{ID: uuid.NewString(), BotID: botID, Source: SourceTask, Prompt: prompt, RoomID: roomID, Hops: hops, GoalID: w.goalID, ItemID: w.itemID, CreatedAt: now, StartedAt: sql.NullInt64{Int64: now, Valid: true}})
	if err != nil {
		return Turn{}, fmt.Errorf("record task turn for bot %s: %w", botID, err)
	}
	return Turn{ID: row.ID, BotID: row.BotID, Source: row.Source, Prompt: row.Prompt, RoomID: row.RoomID, Hops: row.Hops, GoalID: row.GoalID, ItemID: row.ItemID}, nil
}

// QueuedTurns returns queued turns, oldest first.
func (s *Service) QueuedTurns(ctx context.Context, limit int) ([]Turn, error) {
	rows, err := s.q.ListQueuedTurns(ctx, int64(limit))
	if err != nil {
		return nil, fmt.Errorf("list queued turns: %w", err)
	}
	return toTurns(rows), nil
}

func toTurns(rows []db.Turn) []Turn {
	turns := make([]Turn, 0, len(rows))
	for _, r := range rows {
		turns = append(turns, toTurn(r))
	}
	return turns
}

func toTurn(r db.Turn) Turn {
	return Turn{
		ID: r.ID, BotID: r.BotID, Source: r.Source, Prompt: r.Prompt, RoomID: r.RoomID, Hops: r.Hops,
		GoalID: r.GoalID, ItemID: r.ItemID, BoardRole: r.BoardRole, Decision: r.Decision == 1,
	}
}

// QueuedTurnsPage returns up to page queued turns, oldest first, after the first skip: the
// leads' board turns (a decision or a retro) when leads is true, the other turns when it is false.
func (s *Service) QueuedTurnsPage(ctx context.Context, leads bool, skip, page int) ([]Turn, error) {
	rows, err := s.q.ListQueuedTurnsPage(ctx, db.ListQueuedTurnsPageParams{Leads: boolInt(leads), Skip: int64(skip), Page: int64(page)})
	if err != nil {
		return nil, fmt.Errorf("list queued turns: %w", err)
	}
	turns := make([]Turn, 0, len(rows))
	for _, r := range rows {
		t := toTurn(r.Turn)
		t.Event = r.Event
		turns = append(turns, t)
	}
	return turns, nil
}

// StartTurn marks a queued turn as running. It returns false when the turn
// is no longer queued, for example because a change on a board cancelled it,
// or while the server drains. The drain's lock is held across the update, so
// a turn either started before drain mode began or stays queued: a dispatch
// that read the queue before then starts nothing after it.
func (s *Service) StartTurn(ctx context.Context, id string) (bool, error) {
	s.drain.mu.Lock()
	defer s.drain.mu.Unlock()
	if len(s.drain.holders) > 0 {
		return false, nil
	}
	n, err := s.q.StartTurn(ctx, db.StartTurnParams{StartedAt: sql.NullInt64{Int64: s.nowMs(), Valid: true}, ID: id})
	if err != nil {
		return false, fmt.Errorf("start turn %s: %w", id, err)
	}
	if n != 1 {
		return false, nil
	}
	return true, s.noteEventRun(ctx, id)
}

// FinishTurn records the final status ("done", "failed" or "interrupted").
func (s *Service) FinishTurn(ctx context.Context, id, status, errText string) error {
	if err := s.q.FinishTurn(ctx, db.FinishTurnParams{Status: status, Error: errText, FinishedAt: sql.NullInt64{Int64: s.nowMs(), Valid: true}, ID: id}); err != nil {
		return fmt.Errorf("finish turn %s: %w", id, err)
	}
	return s.noteEventRun(ctx, id)
}

// RequeueTurn puts a running turn back in the queue, to run again from its start; its start
// time is cleared, so it counts once when it runs. It does nothing to a turn that isn't running.
func (s *Service) RequeueTurn(ctx context.Context, id string) error {
	if _, err := s.q.RequeueTurn(ctx, id); err != nil {
		return fmt.Errorf("requeue turn %s: %w", id, err)
	}
	return s.noteEventRun(ctx, id)
}

// RecoverAfterRestart cleans up after a server stop: turns that were running
// become interrupted, pending approval cards expire and tool calls without a
// result are closed. At startup no turn runs, so none of these can still change.
func (s *Service) RecoverAfterRestart(ctx context.Context) error {
	turns, err := s.q.AbandonRunningTurns(ctx, sql.NullInt64{Int64: s.nowMs(), Valid: true})
	if err != nil {
		return fmt.Errorf("abandon running turns: %w", err)
	}
	for _, t := range toTurns(turns) {
		if _, err := s.AppendEntry(ctx, t.Transcript(), KindEvent, t.ID, map[string]string{"type": "interrupted", "text": "The server restarted while this turn was running."}); err != nil {
			return err
		}
		if err := s.noteEventRun(ctx, t.ID); err != nil {
			return err
		}
	}
	open, err := s.q.ListOpenEntries(ctx)
	if err != nil {
		return fmt.Errorf("list open entries: %w", err)
	}
	for _, e := range open {
		var body map[string]any
		if err := json.Unmarshal([]byte(e.Body), &body); err != nil {
			return fmt.Errorf("decode entry %s: %w", e.ID, err)
		}
		if e.Kind == KindApproval {
			body["status"] = "expired"
			body["expiry"] = ExpiryRestart
		} else {
			body["status"] = "error"
			body["output"] = "No result: the turn ended first."
		}
		if _, err := s.UpdateEntry(ctx, e.ID, body); err != nil {
			return err
		}
	}
	return nil
}

// PublishState sends whether a turn of a bot or in a room runs, and whether Stop turn has a turn
// to stop in its chat.
func (s *Service) PublishState(botID string, running, chatTurn bool) {
	s.hub.Publish(Event{Type: "state", BotID: botID, Running: &running, ChatTurn: &chatTurn})
}

// PublishTasks sends the background tasks shown in a bot's chat or a room.
func (s *Service) PublishTasks(id string, tasks []BackgroundTask) {
	s.hub.Publish(Event{Type: "tasks", BotID: id, Tasks: &tasks})
}

// The states of an idle restart that a restart event reports.
const (
	RestartWaiting    = "waiting"    // it waits for the running work to end
	RestartCancelled  = "cancelled"  // drain mode ended, or the file went bad, before it restarted
	RestartExpired    = "expired"    // the time limit passed with work still running
	RestartRestarting = "restarting" // the server ends now so that launchd starts it again
)

// PublishRestart sends a change of the server's restart.
func (s *Service) PublishRestart(state string) {
	s.hub.Publish(Event{Type: "restart", State: state})
}

// PublishBots tells the UI that something it shows of the bots changed.
func (s *Service) PublishBots() { s.hub.Publish(Event{Type: "bots"}) }

// PublishPause sends when new turns start again after a usage limit; the
// zero time means that the pause ended.
func (s *Service) PublishPause(until time.Time) {
	e := Event{Type: "pause"}
	if !until.IsZero() {
		e.PausedUntil = &until
	}
	s.hub.Publish(e)
}

const firstRunPrompt = `[first run] The user just created you and has not written anything yet. This cue is your signal to open the conversation; do not mention it.
Greet them in one or two short sentences in your own voice, then ask one question that helps you learn what they want help with. If your instructions already give you a concrete assignment, start on it instead of asking.`
