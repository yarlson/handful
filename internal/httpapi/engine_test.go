package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"handful/internal/agent"
	"handful/internal/core"
	"handful/internal/db/dbtest"
)

type engineBot struct {
	ID     string  `json:"id"`
	Engine *string `json:"engine"`
	Error  string  `json:"error"`
}

func decodeEngineBot(t *testing.T, body []byte) engineBot {
	t.Helper()
	var b engineBot
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return b
}

func TestBotEndpointsCarryTheEngineAndRefuseAnUnknownOne(t *testing.T) {
	h, _ := newModelHandler(t, core.Defaults{})
	engineOf := func(method, target, body string, wantCode int) engineBot {
		t.Helper()
		rec := do(h, method, target, body, jsonHeader)
		if rec.Code != wantCode {
			t.Fatalf("%s %s %s = %d %s; want %d", method, target, body, rec.Code, rec.Body, wantCode)
		}
		return decodeEngineBot(t, rec.Body.Bytes())
	}
	ana := engineOf("POST", "/api/bots", `{"name":"Ana"}`, http.StatusCreated)
	if ana.Engine == nil || *ana.Engine != "claude" {
		t.Fatalf("a bot made without an engine has engine %v; want claude", ana.Engine)
	}
	cy := engineOf("POST", "/api/bots", `{"name":"Cy","engine":"codex"}`, http.StatusCreated)
	if got := engineOf("GET", "/api/bots/"+cy.ID, "", http.StatusOK); got.Engine == nil || *got.Engine != "codex" {
		t.Fatalf("GET Cy engine = %v; want codex", got.Engine)
	}
	if got := engineOf("PATCH", "/api/bots/"+ana.ID, `{"engine":"antigravity"}`, http.StatusOK); got.Engine == nil || *got.Engine != "antigravity" {
		t.Fatalf("PATCH Ana engine = %v; want antigravity", got.Engine)
	}
	const unknown = `invalid input: Unknown engine "gemini"; use claude, codex or antigravity.`
	if got := engineOf("POST", "/api/bots", `{"name":"Gem","engine":"gemini"}`, http.StatusBadRequest); got.Error != unknown {
		t.Errorf("create with gemini: %q; want %q", got.Error, unknown)
	}
	if got := engineOf("PATCH", "/api/bots/"+ana.ID, `{"engine":"gemini"}`, http.StatusBadRequest); got.Error != unknown {
		t.Errorf("update to gemini: %q; want %q", got.Error, unknown)
	}
	room := engineOf("POST", "/api/rooms", `{"name":"Standup","memberIds":["`+ana.ID+`"]}`, http.StatusCreated)
	if room.Engine != nil {
		t.Errorf("a room has engine %q; want no engine field", *room.Engine)
	}
	const roomErr = "invalid input: Rooms and teams have no engine; set it on a bot."
	if got := engineOf("PATCH", "/api/bots/"+room.ID, `{"engine":"codex"}`, http.StatusBadRequest); got.Error != roomErr {
		t.Errorf("set a room's engine: %q; want %q", got.Error, roomErr)
	}
	var list []engineBot
	rec := do(h, "GET", "/api/bots", "", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("GET /api/bots = %s: %v", rec.Body, err)
	}
	engines := map[string]string{}
	for _, b := range list {
		if b.Engine != nil {
			engines[b.ID] = *b.Engine
		}
	}
	if engines[ana.ID] != "antigravity" || engines[cy.ID] != "codex" || len(engines) != 2 {
		t.Fatalf("GET /api/bots engines = %v; want Ana antigravity, Cy codex and no room engine", engines)
	}
}

// A bot on another engine takes neither the global nor the team's defaults, in its own chat and as
// a member, and the API says when the chat menu leaves /compact out.
func TestABotOnAnotherEngineShowsNoClaudeDefaults(t *testing.T) {
	h, _ := newModelHandler(t, core.NewDefaults("opus", core.DefaultFromConfig, "high", core.DefaultFromConfig, func(string) string { return "" }))
	type view struct {
		ID        string          `json:"id"`
		Engine    string          `json:"engine"`
		Effective *core.Effective `json:"effective"`
		NoCompact bool            `json:"noCompact"`
		Members   []view          `json:"members"`
	}
	send := func(method, target, body string, wantCode int) view {
		t.Helper()
		rec := do(h, method, target, body, jsonHeader)
		var v view
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != wantCode {
			t.Fatalf("%s %s = %d %s, %v; want %d", method, target, rec.Code, rec.Body, err, wantCode)
		}
		return v
	}
	own := core.Effective{ModelSource: core.SourceClaudeCode, EffortSource: core.SourceClaudeCode}
	global := core.Effective{Model: "opus", ModelSource: core.SourceGlobal, Effort: "high", EffortSource: core.SourceGlobal}
	var ids []string
	for _, c := range []struct {
		engine    string
		want      core.Effective
		noCompact bool
	}{{core.EngineClaude, global, false}, {core.EngineCodex, own, false}, {core.EngineAntigravity, own, true}} {
		v := send("POST", "/api/bots", `{"name":"`+c.engine+`","engine":"`+c.engine+`"}`, http.StatusCreated)
		if v.Effective == nil || *v.Effective != c.want || v.NoCompact != c.noCompact {
			t.Errorf("%s: effective %+v, noCompact %v; want %+v, %v", c.engine, v.Effective, v.NoCompact, c.want, c.noCompact)
		}
		ids = append(ids, v.ID)
	}
	room := send("POST", "/api/rooms", `{"name":"Standup","memberIds":["`+ids[0]+`","`+ids[1]+`","`+ids[2]+`"]}`, http.StatusCreated)
	if room.NoCompact || len(room.Members) != 3 {
		t.Fatalf("room = %+v; want 3 members and /compact in its menu", room)
	}
	for _, m := range room.Members {
		want := own
		if m.Engine == core.EngineClaude {
			want = global
		}
		if m.Effective == nil || *m.Effective != want {
			t.Errorf("member on %q: effective %+v; want %+v", m.Engine, m.Effective, want)
		}
	}
	if engines := []string{room.Members[0].Engine, room.Members[1].Engine, room.Members[2].Engine}; !slices.Equal(engines, []string{core.EngineClaude, core.EngineCodex, core.EngineAntigravity}) {
		t.Errorf("member engines = %q", engines)
	}
}

func TestEnginesSayWhichProgramsTheServerFinds(t *testing.T) {
	found := func(s *Settings) {
		s.Running["codexAcp"] = "/opt/codex-acp"
		s.Running["agy"] = "agy"
		s.LookPath = func(p string) (string, error) {
			if p == "/opt/codex-acp" {
				return p, nil
			}
			return "", errors.New("not found")
		}
	}
	for _, c := range []struct {
		name   string
		change func(*Settings)
		want   string
	}{
		{"only the Codex adapter is found", found, `{"antigravity":{"installed":false},"codex":{"installed":true}}`},
		{"no way to look", nil, `{"antigravity":{"installed":false},"codex":{"installed":false}}`},
	} {
		h, _, _ := settingsHandler(t, "", c.change)
		rec := do(h, "GET", "/api/engines", "", nil)
		if got := rec.Body.String(); rec.Code != http.StatusOK || got != c.want+"\n" {
			t.Errorf("%s: GET /api/engines = %d %s; want %s", c.name, rec.Code, got, c.want)
		}
	}
}

// workingBot starts a server whose bot Ana runs a turn in Ana's own chat.
func workingBot(t *testing.T) (h http.Handler, svc *core.Service, runner *agent.Runner, ana core.Bot) {
	t.Helper()
	dir := t.TempDir()
	conn, err := dbtest.Open(context.Background(), filepath.Join(dir, "handful.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	svc, err = core.New(conn, dir, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(dir, "claude")
	if err := os.WriteFile(claude, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	runner = agent.NewRunner(svc, agent.Config{ClaudePath: claude, MCPURL: "http://127.0.0.1:1/mcp"}, log)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { runner.Run(ctx); close(stopped) }()
	t.Cleanup(func() { cancel(); <-stopped })
	h = New(svc, runner, nil, log, WithKey(testKey, "/data/ui-key"))

	ana, err = svc.CreateBot(ctx, "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !runner.Active(ana.ID) {
		if time.Now().After(deadline) {
			t.Fatal("Ana's first turn never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return h, svc, runner, ana
}

// A change of engine waits for a bot that works: the server refuses it while
// a turn runs.
func TestAChangeOfEngineIsRefusedWhileTheBotWorks(t *testing.T) {
	ctx := context.Background()
	h, svc, runner, ana := workingBot(t)
	rec := do(h, "PATCH", "/api/bots/"+ana.ID, `{"engine":"codex"}`, jsonHeader)
	const want = "Ana is working or has background tasks running. Wait for them to end, or stop them, then change its engine."
	if got := decodeEngineBot(t, rec.Body.Bytes()); rec.Code != http.StatusConflict || got.Error != want {
		t.Fatalf("PATCH engine of a working bot = %d %s; want 409 %q", rec.Code, rec.Body, want)
	}
	if rec := do(h, "PATCH", "/api/bots/"+ana.ID, `{"engine":"claude","name":"Ana B"}`, jsonHeader); rec.Code != http.StatusOK {
		t.Fatalf("PATCH that keeps the engine of a working bot = %d %s; want 200", rec.Code, rec.Body)
	}
	if got, err := svc.GetBot(ctx, ana.ID); err != nil || got.Engine != core.EngineClaude {
		t.Fatalf("Ana's engine after the refusal = %q, %v; want claude", got.Engine, err)
	}
	if _, err := runner.Interrupt(ctx, ana.ID); err != nil {
		t.Fatal(err)
	}
}

// The bot list always tells whether Stop turn has a turn to stop: a page that finds no chatTurn
// takes running for it.
func TestTheBotListTellsWhetherStopTurnHasATurnToStop(t *testing.T) {
	h, _, runner, ana := workingBot(t)
	if rec := do(h, "GET", "/api/bots", "", nil); !strings.Contains(rec.Body.String(), `"running":true,"chatTurn":true`) {
		t.Fatalf("bots while Ana works = %s; want chatTurn true", rec.Body)
	}
	if _, err := runner.Interrupt(context.Background(), ana.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for runner.Active(ana.ID) {
		if time.Now().After(deadline) {
			t.Fatal("Ana's turn never ended")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if rec := do(h, "GET", "/api/bots", "", nil); !strings.Contains(rec.Body.String(), `"running":false,"chatTurn":false`) {
		t.Fatalf("bots after Ana's turn = %s; want chatTurn false", rec.Body)
	}
}
