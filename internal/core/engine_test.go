package core

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A bot without a stored engine, as every bot made before engines existed,
// runs on Claude Code; a room has no engine.
func TestABotWithoutAStoredEngineRunsOnClaudeCode(t *testing.T) {
	t.Parallel()
	svc := newTestService(t)
	ctx := context.Background()
	scout := newTestBot(t, svc)
	room, err := svc.CreateRoom(ctx, "Standup", "", []string{scout.ID})
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetBot(ctx, scout.ID)
	if err != nil || got.Engine != EngineClaude {
		t.Fatalf("GetBot(Scout).Engine = %q, %v; want claude", got.Engine, err)
	}
	bots, err := svc.ListBots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b := botNamed(t, bots, "Scout"); b.Engine != EngineClaude {
		t.Errorf("ListBots Scout.Engine = %q; want claude", b.Engine)
	}
	if r := botNamed(t, bots, "Standup"); r.Engine != "" {
		t.Errorf("ListBots Standup.Engine = %q; want none for a room", r.Engine)
	}
	if r, err := svc.GetBot(ctx, room.ID); err != nil || r.Engine != "" {
		t.Errorf("GetBot(Standup).Engine = %q, %v; want none for a room", r.Engine, err)
	}
}

func TestANewBotKeepsTheEngineItWasMadeWith(t *testing.T) {
	t.Parallel()
	svc := newTestService(t)
	ctx := context.Background()
	for _, engine := range []string{EngineCodex, EngineAntigravity, EngineClaude} {
		made, err := svc.CreateBotWithSettings(ctx, "Bot "+engine, "", "", "", engine)
		if err != nil || made.Engine != engine {
			t.Fatalf("create with %s: engine %q, %v", engine, made.Engine, err)
		}
		got, err := svc.GetBot(ctx, made.ID)
		if err != nil || got.Engine != engine {
			t.Errorf("GetBot after create with %s: engine %q, %v", engine, got.Engine, err)
		}
		bots, err := svc.ListBots(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if b := botNamed(t, bots, "Bot "+engine); b.Engine != engine {
			t.Errorf("ListBots after create with %s: engine %q", engine, b.Engine)
		}
	}
}

func TestAnUnknownEngineIsRefusedByName(t *testing.T) {
	t.Parallel()
	svc := newTestService(t)
	ctx := context.Background()
	scout := newTestBot(t, svc)
	const want = `Unknown engine "gemini"; use claude, codex or antigravity.`
	if _, err := svc.CreateBotWithSettings(ctx, "Gem", "", "", "", "gemini"); !errors.Is(err, ErrInvalid) || !strings.HasSuffix(err.Error(), ": "+want) {
		t.Errorf("create with gemini: %v; want ErrInvalid %q", err, want)
	}
	gemini := "gemini"
	if _, err := svc.UpdateBotSettings(ctx, scout.ID, BotPatch{Engine: &gemini}); !errors.Is(err, ErrInvalid) || !strings.HasSuffix(err.Error(), ": "+want) {
		t.Errorf("update to gemini: %v; want ErrInvalid %q", err, want)
	}
	bots, err := svc.ListBots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(bots) != 1 {
		t.Errorf("bots = %d; want only Scout", len(bots))
	}
}

func TestARoomTakesNoEngine(t *testing.T) {
	t.Parallel()
	svc := newTestService(t)
	ctx := context.Background()
	scout := newTestBot(t, svc)
	room, err := svc.CreateRoom(ctx, "Standup", "", []string{scout.ID})
	if err != nil {
		t.Fatal(err)
	}
	codex := EngineCodex
	const want = "Rooms and teams have no engine; set it on a bot."
	if _, err := svc.UpdateBotSettings(ctx, room.ID, BotPatch{Engine: &codex}); !errors.Is(err, ErrInvalid) || !strings.HasSuffix(err.Error(), ": "+want) {
		t.Errorf("set the engine of a room: %v; want ErrInvalid %q", err, want)
	}
}

// A change of engine ends the bot's sessions in its chat, its rooms and its
// steps; the other members' sessions stay, and saving the same engine ends
// nothing.
func TestAChangeOfEngineEndsEveryOpenSessionOfTheBot(t *testing.T) {
	t.Parallel()
	f := newBoardFixture(t, 30)
	ctx := context.Background()
	parse := f.create(t, f.lead, item("Parse", f.ana.ID, f.cy.ID))
	work := Step{ItemID: parse.ID, Role: RoleWork}
	review := Step{ItemID: parse.ID, Role: RoleReview}
	open := func() {
		t.Helper()
		for _, err := range []error{
			f.svc.SetSession(ctx, f.ana.ID, "chat-ana"),
			f.svc.SetRoomSession(ctx, f.team.ID, f.ana.ID, "room-ana"),
			f.svc.SetStepSession(ctx, f.ana.ID, work, "step-ana"),
			f.svc.SetRoomSession(ctx, f.team.ID, f.cy.ID, "room-cy"),
			f.svc.SetStepSession(ctx, f.cy.ID, review, "step-cy"),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	type sessions struct{ chat, room, step, cyRoom, cyStep string }
	read := func() sessions {
		t.Helper()
		ana, err := f.svc.GetBot(ctx, f.ana.ID)
		if err != nil {
			t.Fatal(err)
		}
		var got sessions
		got.chat = ana.ClaudeSessionID
		for _, s := range []struct {
			bot  string
			step Step
			to   *string
		}{
			{f.ana.ID, Step{}, &got.room},
			{f.ana.ID, work, &got.step},
			{f.cy.ID, Step{}, &got.cyRoom},
			{f.cy.ID, review, &got.cyStep},
		} {
			u, err := f.svc.PendingRoomUpdate(ctx, f.team.ID, s.bot, s.step)
			if err != nil {
				t.Fatal(err)
			}
			*s.to = u.Seat.ClaudeSessionID
		}
		return got
	}
	open()
	claude := EngineClaude
	if _, err := f.svc.UpdateBotSettings(ctx, f.ana.ID, BotPatch{Engine: &claude}); err != nil {
		t.Fatal(err)
	}
	kept := sessions{"chat-ana", "room-ana", "step-ana", "room-cy", "step-cy"}
	if got := read(); got != kept {
		t.Fatalf("after saving the same engine: %+v; want %+v", got, kept)
	}

	codex := EngineCodex
	saved, err := f.svc.UpdateBotSettings(ctx, f.ana.ID, BotPatch{Engine: &codex})
	if err != nil || saved.Engine != EngineCodex {
		t.Fatalf("switch to codex: engine %q, %v", saved.Engine, err)
	}
	if got, want := read(), (sessions{cyRoom: "room-cy", cyStep: "step-cy"}); got != want {
		t.Fatalf("after the switch: %+v; want %+v", got, want)
	}
	if got, err := f.svc.GetBot(ctx, f.ana.ID); err != nil || got.Engine != EngineCodex {
		t.Fatalf("GetBot after the switch: engine %q, %v; want codex", got.Engine, err)
	}
}

// Builder writes a setup with no engine field, so every bot it makes runs on
// Claude Code.
func TestBuilderMadeBotsRunOnClaudeCode(t *testing.T) {
	t.Parallel()
	svc := newTestService(t)
	ctx := context.Background()
	newTestBot(t, svc)
	created, err := svc.CreateSetup(ctx, softwareTeamSetup())
	if err != nil {
		t.Fatal(err)
	}
	bots, err := svc.ListBots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range created {
		b := botNamed(t, bots, c.Name)
		if !b.IsRoom() && b.Engine != EngineClaude {
			t.Errorf("%s engine = %q; want claude", b.Name, b.Engine)
		}
	}
}
