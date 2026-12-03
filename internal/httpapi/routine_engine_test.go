package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"handful/internal/core"
)

// switchEngine moves the fixture's bot to engine through the API, as its Settings do.
func (f *triggerFixture) switchEngine(t *testing.T, engine string) {
	t.Helper()
	if rec := do(f.h, "PATCH", "/api/bots/"+f.bot.ID, `{"engine":"`+engine+`"}`, jsonHeader); rec.Code != http.StatusOK {
		t.Fatalf("switch to %s: %d %s", engine, rec.Code, rec.Body)
	}
}

func errorOf(t *testing.T, body []byte) string {
	t.Helper()
	var out struct{ Error string }
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out.Error
}

// AC31 (c).
func TestATriggerURLOfACodexBotAnswers409WithTheTokenAnd401WithoutIt(t *testing.T) {
	f := newTriggerFixture(t)
	f.switchEngine(t, core.EngineCodex)
	before := len(f.queued(t))
	const refused = `Routine "Digest" did not run: its bot "Standup" runs on Codex. Runs with text and trigger URLs need a bot on Claude Code.`
	for _, body := range []string{`{"text":"Deploy 41 failed."}`, ""} {
		rec := f.fire(f.firePath(), body, bearer(f.token))
		if got := errorOf(t, rec.Body.Bytes()); rec.Code != http.StatusConflict || got != refused {
			t.Errorf("fire with body %q: %d %q; want 409 %q", body, rec.Code, got, refused)
		}
	}
	for name, header := range map[string]map[string]string{"no token": nil, "wrong token": bearer(f.token + "x")} {
		rec := f.fire(f.firePath(), `{"text":"X"}`, header)
		if got := errorOf(t, rec.Body.Bytes()); rec.Code != http.StatusUnauthorized || got != core.ErrBadToken.Error() {
			t.Errorf("%s: %d %q; want 401 %q", name, rec.Code, got, core.ErrBadToken.Error())
		}
	}
	if n := len(f.queued(t)); n != before {
		t.Fatalf("queued %d turns after the refusals, %d before; want none queued", n, before)
	}

	f.switchEngine(t, core.EngineClaude)
	if rec := f.fire(f.firePath(), `{"text":"Deploy 42 failed."}`, bearer(f.token)); rec.Code != http.StatusAccepted {
		t.Fatalf("fire after the switch back: %d %s; want 202", rec.Code, rec.Body)
	}
}

// AC31 (b) and (f).
func TestAnAntigravityBotsRoutineGets409ForANewTriggerURLOrGitHubTrigger(t *testing.T) {
	f := newTriggerFixture(t)
	f.switchEngine(t, core.EngineAntigravity)
	base := "/api/routines/" + f.routine.ID
	rec := do(f.h, "POST", base+"/token", "{}", jsonHeader)
	if got, want := errorOf(t, rec.Body.Bytes()), `Routine "Digest" can't get a trigger URL: its bot "Standup" runs on Antigravity. Trigger URLs need a bot on Claude Code.`; rec.Code != http.StatusConflict || got != want {
		t.Errorf("new token: %d %q; want 409 %q", rec.Code, got, want)
	}
	rec = do(f.h, "POST", base+"/github-triggers", `{"repo":"owner/repo","category":"pull_request","action":"opened"}`, jsonHeader)
	if got, want := errorOf(t, rec.Body.Bytes()), `Routine "Digest" can't get a GitHub trigger: its bot "Standup" runs on Antigravity. GitHub triggers need a bot on Claude Code.`; rec.Code != http.StatusConflict || got != want {
		t.Errorf("new GitHub trigger: %d %q; want 409 %q", rec.Code, got, want)
	}
	if rec := do(f.h, "GET", base+"/github-triggers", "", jsonHeader); rec.Code != http.StatusOK || rec.Body.String() != "[]\n" {
		t.Errorf("GET GitHub triggers: %d %s; want 200 []", rec.Code, rec.Body)
	}
	if rec := f.fire(f.firePath(), "", bearer(f.token)); rec.Code != http.StatusConflict {
		t.Errorf("the token made before the switch: %d %s; want 409", rec.Code, rec.Body)
	}
	if rec := do(f.h, "DELETE", base+"/token", "", jsonHeader); rec.Code != http.StatusNoContent {
		t.Fatalf("delete the token: %d %s; want 204", rec.Code, rec.Body)
	}
	if rec := f.fire(f.firePath(), "", bearer(f.token)); rec.Code != http.StatusUnauthorized {
		t.Errorf("fire after delete: %d %s; want 401", rec.Code, rec.Body)
	}
}
