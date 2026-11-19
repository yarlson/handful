package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"handful/internal/db"
)

// Approval decisions a user can make on an approval card.
const (
	DecisionOnce   = "once"
	DecisionAlways = "always"
	DecisionDeny   = "deny"
)

// Expiry causes: why an approval card expired without a decision.
const (
	ExpiryLimit     = "limit"      // no answer within the approval timeout
	ExpiryTurnEnded = "turn-ended" // the turn stopped or its request ended
	ExpiryRestart   = "restart"    // the server stopped or restarted while the card waited
)

var ErrApprovalClosed = errors.New("approval is no longer pending")

type approvalBody struct {
	Bot      string          `json:"bot,omitempty"` // the asking bot's name, shown in rooms
	Tool     string          `json:"tool"`
	Input    json.RawMessage `json:"input"`
	Status   string          `json:"status"` // pending, allowed, denied, expired
	Decision string          `json:"decision,omitempty"`
	// DecidedOn names the paired phone the decision came from; "" for the computer.
	DecidedOn string `json:"decidedOn,omitempty"`
	// Expiry is the cause of an expired card; cards from before it was stored have none.
	Expiry string `json:"expiry,omitempty"`
	// Run names the routine and the trigger of the event run that asks; "" for other turns.
	Run string `json:"run,omitempty"`
}

// approvalWaiters connects a pending approval card to the worker that waits on it.
// Pending approvals live only in memory: when the server stops, the waiting turn stops too.
type approvalWaiters struct {
	// timeout ends an approval before Claude Code gives up on the tool call:
	// it aborts an MCP call that sends nothing for 300 s, even with
	// MCP_TOOL_TIMEOUT set, and a card left after that would take a decision
	// that reaches no one.
	timeout time.Duration
	mu      sync.Mutex
	m       map[string]waiter // approval entry id -> waiter
	// stopping is set when the server stops: every card that ends after it ends as a restart.
	stopping bool
}

type waiter struct {
	turnID string
	botID  string      // the asking bot; an "always" decision grants the tool to it
	ch     chan string // receives the decision, or "" when the approval expires
}

func newApprovalWaiters() *approvalWaiters {
	return &approvalWaiters{timeout: 270 * time.Second, m: make(map[string]waiter)}
}

func (a *approvalWaiters) add(entryID, turnID, botID string) chan string {
	w := waiter{turnID: turnID, botID: botID, ch: make(chan string, 1)}
	a.mu.Lock()
	a.m[entryID] = w
	a.mu.Unlock()
	return w.ch
}

func (a *approvalWaiters) take(entryID string) (waiter, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w, ok := a.m[entryID]
	delete(a.m, entryID)
	return w, ok
}

// expireTurn ends every pending approval of the turn.
func (a *approvalWaiters) expireTurn(turnID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, w := range a.m {
		if w.turnID == turnID {
			delete(a.m, id)
			w.ch <- ""
		}
	}
}

// stop ends every pending approval as the server stops.
func (a *approvalWaiters) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopping = true
	for id, w := range a.m {
		delete(a.m, id)
		w.ch <- ""
	}
}

// endCause is the expiry cause of a card that its turn or its request ended.
func (a *approvalWaiters) endCause() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopping {
		return ExpiryRestart
	}
	return ExpiryTurnEnded
}

// ApprovalRequest is a bot's request to use a tool. The card goes to
// TranscriptID: the bot's own chat, or the room the bot is working in.
type ApprovalRequest struct {
	BotID        string
	BotName      string
	TranscriptID string
	TurnID       string
	Tool         string
	Input        json.RawMessage
	// Event is the event run that asks; nil for other turns.
	Event *EventRun
}

// RequestApproval asks the user whether the bot may use a tool. A standing
// grant answers at once; otherwise an approval card is added to the
// transcript and the call waits for a decision, ctx cancellation or the timeout.
func (s *Service) RequestApproval(ctx context.Context, req ApprovalRequest) (bool, string, error) {
	botID, turnID, tool, input := req.BotID, req.TurnID, req.Tool, req.Input
	granted, err := s.granted(ctx, req)
	if err != nil {
		return false, "", err
	}
	if granted {
		return true, "", nil
	}
	// A call outside any turn, such as a background subagent's after its
	// turn ended, has no turn to wait in and no one to see the card.
	if turnID == "" {
		return false, "No turn is running, so the user cannot be asked; ask again in a turn.", nil
	}
	body := approvalBody{Tool: tool, Input: input, Status: "pending"}
	if req.Event != nil {
		body.Run = fmt.Sprintf("Routine %q, started by %s", req.Event.RoutineName, req.Event.StartedBy)
	}
	transcript := req.TranscriptID
	if transcript != botID {
		body.Bot = req.BotName
	}
	// The waiter exists before the card is visible, so that a decision or an
	// expiry that follows the card at once finds it.
	entryID := uuid.NewString()
	ch := s.approvals.add(entryID, turnID, botID)
	entry, err := s.appendEntryWithID(ctx, entryID, transcript, KindApproval, turnID, body)
	if err != nil {
		s.approvals.take(entryID)
		return false, "", err
	}
	decision, expiry := s.awaitDecision(ctx, entry.ID, ch)
	if decision == "" {
		body.Status = "expired"
		body.Expiry = expiry
		// The request context may be done; record the outcome regardless.
		if _, err := s.UpdateEntry(context.WithoutCancel(ctx), entry.ID, body); err != nil {
			return false, "", err
		}
		return false, "The user did not answer the approval request in time.", nil
	}
	return decision != DecisionDeny, "The user denied this action.", nil
}

// granted reports whether a standing grant answers the request. A grant of
// Write or Edit does not answer for a file that sets bots up: the user sees
// each such change. Grants answer for an event run only when its routine lets them.
func (s *Service) granted(ctx context.Context, req ApprovalRequest) (bool, error) {
	if req.Event != nil && !req.Event.Limits.AllowGrants {
		return false, nil
	}
	grants, err := s.ToolGrants(ctx, req.BotID)
	if err != nil || !slices.Contains(grants, req.Tool) {
		return false, err
	}
	config, err := s.changesBotConfig(ctx, req)
	return err == nil && !config, err
}

// awaitDecision waits for the decision on an approval card. It returns "" and
// the expiry cause when the card expires.
func (s *Service) awaitDecision(ctx context.Context, entryID string, ch chan string) (string, string) {
	timer := time.NewTimer(s.approvals.timeout)
	defer timer.Stop()
	var expiry string
	select {
	case decision := <-ch:
		return decision, s.approvals.endCause()
	case <-ctx.Done():
		expiry = s.approvals.endCause()
	case <-timer.C:
		expiry = ExpiryLimit
	}
	// If a decision or a turn's expiry took the waiter first, it sends on ch,
	// and that outcome stands, so the worker gets what the card shows.
	if _, ok := s.approvals.take(entryID); ok {
		return "", expiry
	}
	return <-ch, s.approvals.endCause()
}

// ServerContext returns the context of the server's turns and requests. It ends when ctx
// ends, but first every pending approval expires as a restart, so that a card a stop
// ends does not record its turn's end. Call the returned function when the server is done.
func (s *Service) ServerContext(ctx context.Context) (context.Context, context.CancelFunc) {
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopAfter := context.AfterFunc(ctx, func() {
		s.approvals.stop()
		cancel()
	})
	return work, func() {
		stopAfter()
		cancel()
	}
}

// ExpireTurnApprovals ends the pending approvals of a turn that has stopped.
func (s *Service) ExpireTurnApprovals(turnID string) { s.approvals.expireTurn(turnID) }

// ResolveApproval records the user's decision on a pending approval card.
func (s *Service) ResolveApproval(ctx context.Context, entryID, decision string) error {
	return s.resolveApproval(ctx, entryID, decision, "")
}

// ResolveApprovalOnPhone records a decision from paired phone device. A phone allows one call
// or denies it; it never widens what a bot may do, and it never allows a setup, which creates
// bots and teams.
func (s *Service) ResolveApprovalOnPhone(ctx context.Context, entryID, decision, device string) error {
	if decision == DecisionAlways {
		return notAllowed("Always allow can only be chosen on the computer.")
	}
	return s.resolveApproval(ctx, entryID, decision, device)
}

func (s *Service) resolveApproval(ctx context.Context, entryID, decision, device string) error {
	body, err := s.decidableApproval(ctx, entryID, decision)
	if err != nil {
		return err
	}
	if device != "" && decision == DecisionOnce && body.Tool == ToolCreateSetup {
		return notAllowed("A setup can only be allowed on the computer.")
	}
	ch, ok := s.approvals.take(entryID)
	if !ok {
		return ErrApprovalClosed
	}
	// The waiting worker gets the decision even if recording it below fails.
	defer func() { ch.ch <- decision }()
	body.Decision = decision
	body.DecidedOn = device
	body.Status = "allowed"
	if decision == DecisionDeny {
		body.Status = "denied"
	}
	if decision == DecisionAlways {
		if err := s.q.AddToolGrant(ctx, db.AddToolGrantParams{BotID: ch.botID, ToolName: body.Tool, CreatedAt: s.nowMs()}); err != nil {
			return fmt.Errorf("grant %s to bot %s: %w", body.Tool, ch.botID, err)
		}
	}
	if _, err := s.UpdateEntry(ctx, entryID, body); err != nil {
		return err
	}
	return nil
}

// decidableApproval returns the approval card that the decision answers, or
// why the decision cannot answer it.
func (s *Service) decidableApproval(ctx context.Context, entryID, decision string) (approvalBody, error) {
	var body approvalBody
	if decision != DecisionOnce && decision != DecisionAlways && decision != DecisionDeny {
		return body, invalid("decision must be once, always or deny")
	}
	entry, err := s.GetEntry(ctx, entryID)
	if err != nil {
		return body, err
	}
	if entry.Kind != KindApproval {
		return body, invalid("entry %s is not an approval", entryID)
	}
	if err := json.Unmarshal(entry.Body, &body); err != nil {
		return body, fmt.Errorf("decode approval %s: %w", entryID, err)
	}
	if decision == DecisionAlways && body.Tool == ToolCreateSetup {
		return body, invalid("the user confirms every setup; choose once or deny")
	}
	return body, nil
}

// ToolGrants lists tools the user always allows for this bot.
func (s *Service) ToolGrants(ctx context.Context, botID string) ([]string, error) {
	grants, err := s.q.ListToolGrants(ctx, botID)
	if err != nil {
		return nil, fmt.Errorf("list tool grants of bot %s: %w", botID, err)
	}
	return grants, nil
}

func (s *Service) RevokeToolGrant(ctx context.Context, botID, tool string) error {
	n, err := s.q.DeleteToolGrant(ctx, db.DeleteToolGrantParams{BotID: botID, ToolName: tool})
	if err != nil {
		return fmt.Errorf("revoke %s from bot %s: %w", tool, botID, err)
	}
	if n == 0 {
		return notFound("tool grant", tool)
	}
	return nil
}
