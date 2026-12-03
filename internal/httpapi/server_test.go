package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"

	"handful/internal/agent"
	"handful/internal/core"
	"handful/internal/db"
	"handful/internal/db/dbtest"
	"handful/internal/oauthtest"
)

func newTestHandler(t *testing.T, opts ...core.Option) (http.Handler, *core.Service) {
	t.Helper()
	dir := t.TempDir()
	conn, err := dbtest.Open(context.Background(), filepath.Join(dir, "yargpt.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	svc, err := core.New(conn, dir, time.UTC, opts...)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	runner := agent.NewRunner(svc, agent.Config{ClaudePath: "/nonexistent"}, log)
	ui := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>app")}}
	return New(svc, runner, ui, log, WithKey(testKey, "/data/ui-key")), svc
}

// testKey is the key of the test servers; jsonHeader carries it.
const testKey = "test-key"

// do sends a request to h as the computer's UI does, with Handful's key; a header in header
// replaces it, and KeyHeader set to "" sends a request without a valid key.
func do(h http.Handler, method, target, body string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, "http://127.0.0.1:7777"+target, strings.NewReader(body))
	req.Header.Set(KeyHeader, testKey)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

var jsonHeader = map[string]string{"Content-Type": "application/json"}

func TestGuardRefusesForeignHostOriginAndNonJSONWrites(t *testing.T) {
	h, _ := newTestHandler(t)
	cases := []struct {
		name   string
		method string
		host   string
		header map[string]string
		want   int
	}{
		{"loopback GET", "GET", "127.0.0.1:7777", nil, http.StatusOK},
		{"localhost GET", "GET", "localhost:7777", nil, http.StatusOK},
		{"rebinding host", "GET", "evil.example:7777", nil, http.StatusForbidden},
		{"foreign origin", "GET", "127.0.0.1:7777", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"same origin write", "POST", "127.0.0.1:7777", map[string]string{"Origin": "http://127.0.0.1:7777", "Content-Type": "application/json", KeyHeader: testKey}, http.StatusCreated},
		{"form-encoded write", "POST", "127.0.0.1:7777", map[string]string{"Content-Type": "application/x-www-form-urlencoded", KeyHeader: testKey}, http.StatusUnsupportedMediaType},
		{"write without the key", "POST", "127.0.0.1:7777", map[string]string{"Content-Type": "application/json"}, http.StatusUnauthorized},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), c.method, "http://"+c.host+"/api/bots", strings.NewReader(`{"name":"A"}`))
			for k, v := range c.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("%s %s Host=%s headers=%v: status %d; want %d (body %q)", c.method, "/api/bots", c.host, c.header, rec.Code, c.want, rec.Body.String())
			}
		})
	}
}

// The UI sends DELETE requests without a body and so without a Content-Type.
func TestBodilessDeletesAreAccepted(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Scout", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.WriteFact(ctx, bot.ID, "", core.ScopeAgent, core.TierLog, "A fact to forget."); err != nil {
		t.Fatal(err)
	}
	facts, err := svc.Memories(ctx, bot.ID, "")
	if err != nil || len(facts) != 1 {
		t.Fatalf("memories = %+v, %v", facts, err)
	}
	if rec := do(h, "DELETE", "/api/memory/"+facts[0].ID, "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE memory without Content-Type: %d %s; want 204", rec.Code, rec.Body)
	}
	if rec := do(h, "DELETE", "/api/bots/"+bot.ID, "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE bot without Content-Type: %d %s; want 204", rec.Code, rec.Body)
	}
	if _, err := svc.GetBot(ctx, bot.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("bot after delete: err = %v; want ErrNotFound", err)
	}
}

func TestSendMessageIsIdempotentAndValidates(t *testing.T) {
	h, _ := newTestHandler(t)
	rec := do(h, "POST", "/api/bots", `{"name":"Scout"}`, jsonHeader)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create bot: %d %s", rec.Code, rec.Body)
	}
	var bot struct{ ID string }
	if err := json.Unmarshal(rec.Body.Bytes(), &bot); err != nil {
		t.Fatal(err)
	}

	first := do(h, "POST", "/api/bots/"+bot.ID+"/messages", `{"text":"hi","clientNonce":"n1"}`, jsonHeader)
	second := do(h, "POST", "/api/bots/"+bot.ID+"/messages", `{"text":"hi","clientNonce":"n1"}`, jsonHeader)
	if first.Code != http.StatusAccepted || second.Code != http.StatusOK {
		t.Fatalf("statuses = %d, %d; want 202 then 200", first.Code, second.Code)
	}
	var a, b struct {
		TurnID    string
		Duplicate bool
	}
	_ = json.Unmarshal(first.Body.Bytes(), &a)
	_ = json.Unmarshal(second.Body.Bytes(), &b)
	if a.TurnID == "" || a.TurnID != b.TurnID || !b.Duplicate {
		t.Fatalf("responses = %+v, %+v; want the same turn and duplicate=true", a, b)
	}

	if rec := do(h, "POST", "/api/bots/"+bot.ID+"/messages", `{"text":"  ","clientNonce":"n2"}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty text: %d; want 400", rec.Code)
	}
	if rec := do(h, "POST", "/api/bots/missing/messages", `{"text":"hi","clientNonce":"n3"}`, jsonHeader); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown bot: %d; want 404", rec.Code)
	}
}

func TestEntriesCatchUpByRevAndSPAFallback(t *testing.T) {
	h, svc := newTestHandler(t)
	bot, err := svc.CreateBot(context.Background(), "Scout", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.SubmitUserMessage(context.Background(), bot.ID, "one", "n1"); err != nil {
		t.Fatal(err)
	}
	rec := do(h, "GET", "/api/bots/"+bot.ID+"/entries?after=0", "", nil)
	var page struct{ Entries []core.Entry }
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Entries) != 1 {
		t.Fatalf("entries = %s; want one", rec.Body)
	}
	rec = do(h, "GET", "/api/bots/"+bot.ID+"/entries?after="+itoa(page.Entries[0].Rev), "", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Entries) != 0 {
		t.Fatalf("entries after last rev = %s; want none", rec.Body)
	}
	if rec := do(h, "GET", "/bots/some/deep/link", "", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "app") {
		t.Fatalf("SPA fallback: %d %q; want index.html", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/nope", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown API path: %d; want 404", rec.Code)
	}
}

// A chat opens on a window of its newest entries and pages back with before;
// a bad window is refused, and after keeps returning the changes since a rev.
func TestEntriesWindowPagesBackAndRejectsABadOne(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Scout", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := svc.AppendEntry(ctx, bot.ID, core.KindEvent, "", map[string]string{"text": itoa(int64(i))}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := svc.Entries(ctx, bot.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	get := func(query string) []core.Entry {
		t.Helper()
		rec := do(h, "GET", "/api/bots/"+bot.ID+"/entries?"+query, "", nil)
		var page struct{ Entries []core.Entry }
		if err := json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("%s: %d %s", query, rec.Code, rec.Body)
		}
		return page.Entries
	}
	n := len(all)
	newest := get("limit=2")
	if len(newest) != 2 || newest[0].ID != all[n-2].ID || newest[1].ID != all[n-1].ID {
		t.Fatalf("limit=2 = %+v; want the newest 2 in chat order", newest)
	}
	older := get("limit=2&before=" + itoa(newest[0].Seq))
	if len(older) != n-2 || older[len(older)-1].ID != all[n-3].ID {
		t.Fatalf("the 2 before seq %d = %+v; want the rest, up to the first entry", newest[0].Seq, older)
	}
	if first := get("limit=1&before=1"); len(first) != 0 {
		t.Fatalf("before the first seq = %+v; want none", first)
	}
	if changed := get("after=" + itoa(all[n-2].Rev)); len(changed) != 1 || changed[0].ID != all[n-1].ID {
		t.Fatalf("after the second newest rev = %+v; want the newest only", changed)
	}
	for _, query := range []string{"limit=0", "limit=201", "limit=x", "limit=2&before=0", "limit=2&before=x", "before=3", "limit=2&after=0"} {
		if rec := do(h, "GET", "/api/bots/"+bot.ID+"/entries?"+query, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s; want 400", query, rec.Code, rec.Body)
		}
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestRoomEndpointsCreateListAndValidate(t *testing.T) {
	h, svc := newTestHandler(t)
	ana, err := svc.CreateBot(context.Background(), "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	bo, err := svc.CreateBot(context.Background(), "Bo", "")
	if err != nil {
		t.Fatal(err)
	}
	rec := do(h, "POST", "/api/rooms", `{"name":"Plan","memberIds":["`+ana.ID+`"]}`, jsonHeader)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create room: %d %s", rec.Code, rec.Body)
	}
	var room struct {
		ID      string
		Kind    string
		Members []core.Member
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &room); err != nil || room.Kind != "room" || len(room.Members) != 1 {
		t.Fatalf("created room = %s; want kind room with one member", rec.Body)
	}
	rec = do(h, "PUT", "/api/rooms/"+room.ID+"/members", `{"memberIds":["`+ana.ID+`","`+bo.ID+`"]}`, jsonHeader)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"Bo"`) {
		t.Fatalf("set members: %d %s; want Bo added", rec.Code, rec.Body)
	}
	rec = do(h, "GET", "/api/bots", "", nil)
	var all []struct {
		Name    string
		Kind    string
		Members []core.Member
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &all); err != nil || len(all) != 3 || all[2].Kind != "room" || len(all[2].Members) != 2 {
		t.Fatalf("bot list = %s; want two agents and the room with two members", rec.Body)
	}
	if rec := do(h, "POST", "/api/rooms", `{"name":"Empty","memberIds":[]}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("room without members: %d; want 400", rec.Code)
	}
}

func TestClearAndCompactEndpoints(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Scout", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetSession(ctx, bot.ID, "old-session"); err != nil {
		t.Fatal(err)
	}
	if rec := do(h, "POST", "/api/bots/"+bot.ID+"/clear", `{}`, jsonHeader); rec.Code != http.StatusNoContent {
		t.Fatalf("clear: %d %s; want 204", rec.Code, rec.Body)
	}
	if got, _ := svc.GetBot(ctx, bot.ID); got.ClaudeSessionID != "" {
		t.Fatalf("session after clear = %q; want empty", got.ClaudeSessionID)
	}
	rec := do(h, "POST", "/api/bots/"+bot.ID+"/compact", `{}`, jsonHeader)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"queued":1`) {
		t.Fatalf("compact: %d %s; want 202 with one compaction queued", rec.Code, rec.Body)
	}
	if rec := do(h, "POST", "/api/bots/missing/clear", `{}`, jsonHeader); rec.Code != http.StatusNotFound {
		t.Fatalf("clear of unknown bot: %d; want 404", rec.Code)
	}
}

// #37: the stop-turn route answers whether a turn stopped; the runner's tests cover the stop.
func TestStopTurnEndpointSaysWhenNoTurnRuns(t *testing.T) {
	h, svc := newTestHandler(t)
	bot, err := svc.CreateBot(context.Background(), "Scout", "")
	if err != nil {
		t.Fatal(err)
	}
	rec := do(h, "POST", "/api/bots/"+bot.ID+"/stop-turn", `{}`, jsonHeader)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"stopped":false}` {
		t.Fatalf("stop-turn of an idle bot: %d %s; want 200 {\"stopped\":false}", rec.Code, rec.Body)
	}
}

func TestCreateRoutineEndpoint(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Standup", "")
	if err != nil {
		t.Fatal(err)
	}
	rec := do(h, "POST", "/api/bots/"+bot.ID+"/routines", `{"name":"Daily","prompt":"Summarize yesterday.","schedule":"17 9 * * 1-5"}`, jsonHeader)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create routine: %d %s; want 201", rec.Code, rec.Body)
	}
	var r core.Routine
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil || r.Schedule != "17 9 * * 1-5" || !r.Enabled || r.NextRunAt == nil {
		t.Fatalf("routine = %s; want an enabled routine with a next run", rec.Body)
	}
	if rec := do(h, "POST", "/api/bots/"+bot.ID+"/routines", `{"name":"Spam","prompt":"x","schedule":"* * * * *"}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("too-frequent schedule: %d; want 400", rec.Code)
	}
	if rec := do(h, "POST", "/api/bots/missing/routines", `{"name":"x","prompt":"x","schedule":"@daily"}`, jsonHeader); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown bot: %d %s; want 404", rec.Code, rec.Body)
	}
	room, err := svc.CreateRoom(ctx, "Release", "", []string{bot.ID})
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(h, "POST", "/api/bots/"+room.ID+"/routines", `{"name":"x","prompt":"x","schedule":"@daily"}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("routine on a room: %d %s; want 400", rec.Code, rec.Body)
	}
}

// AC4.3, AC9.2, AC9.3: a bot's skills route lists its own skills and the shared ones, and its
// skill routes read and delete only the bot's own layer.
func TestBotSkillRoutesWorkOnTheBotsOwnLayer(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	room, err := svc.CreateRoom(ctx, "Plan", "", []string{bot.ID})
	if err != nil {
		t.Fatal(err)
	}
	for owner, description := range map[string]string{core.SharedSkills: "Shared review.", bot.ID: "Ana's review."} {
		if _, err := svc.WriteSkill(ctx, owner, "review", description, "Do it."); err != nil {
			t.Fatal(err)
		}
	}
	rec := do(h, "GET", "/api/bots/"+bot.ID+"/skills", "", nil)
	want := `[{"id":"review","name":"review","description":"Ana's review.","layer":"bot"},{"id":"review","name":"review","description":"Shared review.","layer":"shared","replaced":true}]`
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("list: %d %s; want 200 %s", rec.Code, rec.Body, want)
	}
	if rec := do(h, "GET", "/api/bots/"+bot.ID+"/skills/review", "", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"description":"Ana's review."`) {
		t.Fatalf("get: %d %s; want the bot's own skill", rec.Code, rec.Body)
	}
	if rec := do(h, "DELETE", "/api/bots/"+bot.ID+"/skills/review", "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s; want 204", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/bots/"+bot.ID+"/skills/review", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get after delete: %d %s; want 404", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/skills/review", "", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"description":"Shared review."`) {
		t.Fatalf("shared skill after the bot's delete: %d %s; want it kept", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/bots/missing/skills", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown bot: %d %s; want 404", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/bots/"+room.ID+"/skills/review", "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("a room's own skill: %d %s; want 400", rec.Code, rec.Body)
	}
}

func TestReorderEndpoint(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	a, err := svc.CreateBot(ctx, "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.CreateBot(ctx, "Bo", "")
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(h, "PUT", "/api/bots/order", `{"ids":["`+b.ID+`","`+a.ID+`"]}`, jsonHeader); rec.Code != http.StatusNoContent {
		t.Fatalf("reorder: %d %s; want 204", rec.Code, rec.Body)
	}
	rec := do(h, "GET", "/api/bots", "", nil)
	if i, j := strings.Index(rec.Body.String(), `"name":"Bo"`), strings.Index(rec.Body.String(), `"name":"Ana"`); i < 0 || j < 0 || i > j {
		t.Fatalf("bot list = %s; want Bo before Ana", rec.Body)
	}
	if rec := do(h, "PUT", "/api/bots/order", `{"ids":["`+a.ID+`"]}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("partial order: %d; want 400", rec.Code)
	}
}

func TestMessageMediaAreStoredAndServed(t *testing.T) {
	h, svc := newTestHandler(t)
	rec := do(h, "POST", "/api/bots", `{"name":"Scout"}`, jsonHeader)
	var bot struct{ ID string }
	if err := json.Unmarshal(rec.Body.Bytes(), &bot); err != nil {
		t.Fatal(err)
	}
	// Random pixels do not compress, so this PNG is larger than the 1 MiB body limit of other requests.
	noise := image.NewRGBA(image.Rect(0, 0, 700, 700))
	_, _ = rand.NewChaCha8([32]byte{1}).Read(noise.Pix)
	var pic bytes.Buffer
	if err := png.Encode(&pic, noise); err != nil {
		t.Fatal(err)
	}
	if pic.Len() <= 1<<20 {
		t.Fatalf("test image is %d bytes; want more than 1 MiB", pic.Len())
	}
	body, _ := json.Marshal(map[string]any{"text": "look", "clientNonce": "n1", "media": []string{base64.StdEncoding.EncodeToString(pic.Bytes())}})

	if rec := do(h, "POST", "/api/bots/"+bot.ID+"/messages", string(body), jsonHeader); rec.Code != http.StatusAccepted {
		t.Fatalf("send message with image: %d %s; want 202", rec.Code, rec.Body)
	}

	entries, err := svc.Entries(context.Background(), bot.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var user struct{ Media []string }
	for _, e := range entries {
		if e.Kind == core.KindUser {
			_ = json.Unmarshal(e.Body, &user)
		}
	}
	if len(user.Media) != 1 {
		t.Fatalf("user entry media = %v; want one", user.Media)
	}
	got := do(h, "GET", "/api/media/"+user.Media[0], "", nil)
	if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "image/png" || got.Header().Get("X-Content-Type-Options") != "nosniff" || !bytes.Equal(got.Body.Bytes(), pic.Bytes()) {
		t.Fatalf("GET image: %d, type %q, nosniff %q, %d bytes; want 200, image/png, nosniff, the %d bytes sent",
			got.Code, got.Header().Get("Content-Type"), got.Header().Get("X-Content-Type-Options"), got.Body.Len(), pic.Len())
	}
	if d, csp := got.Header().Get("Content-Disposition"), got.Header().Get("Content-Security-Policy"); d != "" || csp != "" {
		t.Fatalf("GET image: Content-Disposition %q, Content-Security-Policy %q; want neither, so the chat shows it", d, csp)
	}
	if rec := do(h, "GET", "/api/media/"+uuid.NewString()+".png", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("GET unknown image: %d; want 404", rec.Code)
	}
	if rec := do(h, "GET", "/api/media/..%2Fyargpt.db", "", nil); rec.Code == http.StatusOK {
		t.Fatalf("GET ../yargpt.db: 200 with %d bytes; want it refused", rec.Body.Len())
	}
	if rec := do(h, "POST", "/api/bots/"+bot.ID+"/messages", `{"text":"x","clientNonce":"n2","media":["not base64!"]}`, jsonHeader); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "file 1 is not valid base64") {
		t.Fatalf("bad base64: %d %s; want 400 naming file 1", rec.Code, rec.Body)
	}
}

// Browsers fetch a video in ranges, to seek and to read its length first.
func TestVideoIsServedWithItsTypeAndInRanges(t *testing.T) {
	h, svc := newTestHandler(t)
	rec := do(h, "POST", "/api/bots", `{"name":"Scout"}`, jsonHeader)
	var bot struct{ ID string }
	if err := json.Unmarshal(rec.Body.Bytes(), &bot); err != nil {
		t.Fatal(err)
	}
	clip := append([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), bytes.Repeat([]byte{7}, 1000)...)
	body, _ := json.Marshal(map[string]any{"text": "", "clientNonce": "n1", "media": []string{base64.StdEncoding.EncodeToString(clip)}})
	if rec := do(h, "POST", "/api/bots/"+bot.ID+"/messages", string(body), jsonHeader); rec.Code != http.StatusAccepted {
		t.Fatalf("send video: %d %s; want 202", rec.Code, rec.Body)
	}
	entries, err := svc.Entries(context.Background(), bot.ID, 0, 0)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v, %v; want the user message", entries, err)
	}
	var user struct{ Media []string }
	if err := json.Unmarshal(entries[0].Body, &user); err != nil || len(user.Media) != 1 {
		t.Fatalf("user entry %s; want one media file", entries[0].Body)
	}

	got := do(h, "GET", "/api/media/"+user.Media[0], "", map[string]string{"Range": "bytes=8-11"})
	if got.Code != http.StatusPartialContent || got.Header().Get("Content-Type") != "video/mp4" || got.Body.String() != "mp42" {
		t.Fatalf("GET bytes 8-11: %d, type %q, body %q; want 206, video/mp4, \"mp42\"", got.Code, got.Header().Get("Content-Type"), got.Body)
	}
	if d, csp := got.Header().Get("Content-Disposition"), got.Header().Get("Content-Security-Policy"); d != "" || csp != "" {
		t.Fatalf("GET video: Content-Disposition %q, Content-Security-Policy %q; want neither, so the chat plays it", d, csp)
	}
}

// A PDF or text file is kept with its name, and is served only as a download
// that the browser never shows or runs in the app's origin.
func TestFilesAreKeptWithTheirNamesAndServedAsDownloads(t *testing.T) {
	var docx bytes.Buffer
	zw := zip.NewWriter(&docx)
	for _, name := range []string{"[Content_Types].xml", "word/document.xml"} {
		if _, err := zw.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	h, svc := newTestHandler(t)
	rec := do(h, "POST", "/api/bots", `{"name":"Scout"}`, jsonHeader)
	var bot struct{ ID string }
	if err := json.Unmarshal(rec.Body.Bytes(), &bot); err != nil {
		t.Fatal(err)
	}
	files := []struct {
		name, content, wantType string
	}{
		{"invoice.pdf", "%PDF-1.7\n%%EOF\n", "application/pdf"},
		{"notes.txt", "<script>alert(1)</script>", "text/plain; charset=utf-8"},
		{"app.js", "document.cookie", "text/plain; charset=utf-8"},
		{"plan.docx", docx.String(), "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
	}
	var media, names []string
	for _, f := range files {
		media = append(media, base64.StdEncoding.EncodeToString([]byte(f.content)))
		names = append(names, f.name)
	}
	body, _ := json.Marshal(map[string]any{"text": "files", "clientNonce": "n1", "media": media, "names": names})

	if rec := do(h, "POST", "/api/bots/"+bot.ID+"/messages", string(body), jsonHeader); rec.Code != http.StatusAccepted {
		t.Fatalf("send files: %d %s; want 202", rec.Code, rec.Body)
	}

	entries, err := svc.Entries(context.Background(), bot.ID, 0, 0)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v, %v; want the user message", entries, err)
	}
	var user struct {
		Media []string
		Names []string
	}
	if err := json.Unmarshal(entries[0].Body, &user); err != nil || len(user.Media) != 4 || strings.Join(user.Names, ",") != "invoice.pdf,notes.txt,app.js,plan.docx" {
		t.Fatalf("user entry %s; want four files named invoice.pdf, notes.txt, app.js and plan.docx", entries[0].Body)
	}
	for i, f := range files {
		got := do(h, "GET", "/api/media/"+user.Media[i], "", nil)
		headers := []string{got.Header().Get("Content-Type"), got.Header().Get("Content-Disposition"), got.Header().Get("X-Content-Type-Options"), got.Header().Get("Content-Security-Policy")}
		want := []string{f.wantType, "attachment", "nosniff", "sandbox; default-src 'none'"}
		if got.Code != http.StatusOK || strings.Join(headers, " | ") != strings.Join(want, " | ") || got.Body.String() != f.content {
			t.Errorf("GET %s: %d, headers %q, body %q; want 200, %q, the content sent", f.name, got.Code, headers, got.Body, want)
		}
	}
}

func TestASendWithANameMissingIsRefused(t *testing.T) {
	h, svc := newTestHandler(t)
	rec := do(h, "POST", "/api/bots", `{"name":"Scout"}`, jsonHeader)
	var bot struct{ ID string }
	if err := json.Unmarshal(rec.Body.Bytes(), &bot); err != nil {
		t.Fatal(err)
	}
	text := base64.StdEncoding.EncodeToString([]byte("hello"))
	body, _ := json.Marshal(map[string]any{"text": "files", "clientNonce": "n1", "media": []string{text, text}, "names": []string{"a.txt"}})

	rec = do(h, "POST", "/api/bots/"+bot.ID+"/messages", string(body), jsonHeader)

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "names has 1 entries for 2 files; give one name for each file") {
		t.Fatalf("send 2 files with 1 name: %d %s; want 400 asking for one name per file", rec.Code, rec.Body)
	}
	if entries, _ := svc.Entries(context.Background(), bot.ID, 0, 0); len(entries) != 0 {
		t.Fatalf("entries = %d; want none stored", len(entries))
	}
}

func TestConnectorSignInThroughTheBrowserNeverShowsTokens(t *testing.T) {
	as := oauthtest.New(t)
	dir := t.TempDir()
	conn, err := db.Open(context.Background(), filepath.Join(dir, "yargpt.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	svc, err := core.New(conn, dir, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	connectors := `{"servers": {
		"tracker": {"url": "` + as.MCPURL() + `", "bots": ["b1"]},
		"wiki": {"url": "https://wiki.example/mcp", "headers": {"Authorization": "Bearer static-secret"}}
	}}`
	if err := os.WriteFile(filepath.Join(dir, "connectors.json"), []byte(connectors), 0o600); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	runner := agent.NewRunner(svc, agent.Config{ClaudePath: "/nonexistent", OAuthCallbackURL: "http://127.0.0.1:7777/oauth/callback"}, log)
	h := New(svc, runner, nil, log, WithKey(testKey, "/data/ui-key"))

	rec := do(h, "POST", "/api/connectors/tracker/connect", `{}`, jsonHeader)
	if rec.Code != http.StatusOK {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body)
	}
	var started struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	back := as.Authorize(t, started.URL)

	// The browser comes back with a top-level GET: no Origin, no JSON.
	rec = do(h, "GET", "/oauth/callback?state=forged&code=code-1", "", nil)
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "access-") {
		t.Fatalf("callback with a forged state: %d %s; want 400 without token data", rec.Code, rec.Body)
	}
	rec = do(h, "GET", back.RequestURI(), "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Connected") {
		t.Fatalf("callback: %d %s; want the Connected page", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "access-1") {
		t.Fatalf("callback page shows the token: %s", rec.Body)
	}
	if rec := do(h, "GET", back.RequestURI(), "", map[string]string{"Origin": "https://evil.example"}); rec.Code != http.StatusForbidden {
		t.Errorf("callback with a foreign Origin: %d; want 403", rec.Code)
	}

	rec = do(h, "GET", "/api/connectors", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list connectors: %d %s", rec.Code, rec.Body)
	}
	for _, secret := range []string{"access-1", "refresh-1", "static-secret", "Authorization"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("GET /api/connectors shows %q: %s", secret, rec.Body)
		}
	}
	var list []struct {
		Name   string   `json:"name"`
		URL    string   `json:"url"`
		Bots   []string `json:"bots"`
		Status string   `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"tracker": "connected", "wiki": "static"}
	for _, c := range list {
		if want[c.Name] != c.Status {
			t.Errorf("connector %s status = %q; want %q", c.Name, c.Status, want[c.Name])
		}
		delete(want, c.Name)
	}
	if len(want) != 0 {
		t.Errorf("connectors missing from the list: %v (list %s)", want, rec.Body)
	}

	if rec := do(h, "DELETE", "/api/connectors/tracker/token", "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("disconnect: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/connectors", "", nil); !strings.Contains(rec.Body.String(), `"needs-sign-in"`) {
		t.Errorf("after disconnect: %s; want tracker to need sign-in", rec.Body)
	}
}

func TestUserAddsAFactThatIsMarkedAsTheUsers(t *testing.T) {
	h, svc := newTestHandler(t)
	bot, err := svc.CreateBot(context.Background(), "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	rec := do(h, "POST", "/api/bots/"+bot.ID+"/memory", `{"scope":"user","tier":"profile","fact":"Ask before you merge."}`, jsonHeader)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("add fact: %d %q; want 204 with no body (the web client parses JSON from any other 2xx)", rec.Code, rec.Body)
	}
	rec = do(h, "GET", "/api/bots/"+bot.ID+"/memory", "", nil)
	if !strings.Contains(rec.Body.String(), `"fact":"Ask before you merge.","learnedBy":"user"`) {
		t.Fatalf("memory = %s; want the fact learned by the user", rec.Body)
	}
	if rec := do(h, "POST", "/api/bots/"+bot.ID+"/memory", `{"scope":"user","tier":"profile","fact":""}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty fact: %d; want 400", rec.Code)
	}
}

func TestPatchRoutineTellsTheBotWhatTheUserChanged(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Standup", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := svc.CreateRoutine(ctx, bot.ID, "Daily", "Summarize yesterday.", "17 9 * * 1-5")
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(h, "PATCH", "/api/routines/"+r.ID, `{"schedule":"17 10 * * 1-5","enabled":false}`, jsonHeader); rec.Code != http.StatusOK {
		t.Fatalf("patch routine: %d %s; want 200", rec.Code, rec.Body)
	}
	entries, err := svc.Entries(ctx, bot.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	last := string(entries[len(entries)-1].Body)
	if !strings.Contains(last, `"type":"routine-updated"`) || !strings.Contains(last, `The user changed routine \"Daily\": schedule, paused.`) {
		t.Fatalf("last chat entry = %s; want a routine-updated notice naming schedule and paused", last)
	}
}

func TestRoutineEndpointsSetLimitsAndRunNowWithText(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Standup", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := svc.CreateRoutine(ctx, bot.ID, "Daily", "Summarize yesterday.", "17 9 * * 1-5")
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/routines/" + r.ID
	rec := do(h, "PATCH", path, `{"limits":{"maxTurns":20,"maxBudgetUsd":1.5,"allowGrants":true}}`, jsonHeader)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"limits":{"maxTurns":20,"maxBudgetUsd":1.5,"allowGrants":true}`) {
		t.Fatalf("set limits: %d %s; want 200 with the new limits", rec.Code, rec.Body)
	}
	entries, err := svc.Entries(ctx, bot.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if last := string(entries[len(entries)-1].Body); !strings.Contains(last, `The user changed routine \"Daily\": limits of event runs.`) {
		t.Fatalf("last chat entry = %s; want a routine-updated notice naming the limits", last)
	}
	if rec := do(h, "PATCH", path, `{"limits":{"maxTurns":501}}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("turn limit 501: %d %s; want 400", rec.Code, rec.Body)
	}

	rec = do(h, "POST", path+"/run", `{"text":"Issue #12 was opened."}`, jsonHeader)
	var out struct{ TurnID string }
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("run with text: %d %s; want 202 with the turn", rec.Code, rec.Body)
	}
	if run, err := svc.EventRunOf(ctx, out.TurnID); err != nil || run.StartedBy != "the user, with Run now" || run.Limits.MaxTurns != 20 {
		t.Fatalf("event run of turn %s = %+v, %v; want one started by the user with the routine's limits", out.TurnID, run, err)
	}
	if rec := do(h, "POST", path+"/run", `{"text":"`+strings.Repeat("x", 65537)+`"}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("run with 65,537 characters: %d; want 400", rec.Code)
	}
	if rec := do(h, "POST", path+"/run", `{}`, jsonHeader); rec.Code != http.StatusAccepted {
		t.Fatalf("run without text: %d %s; want 202", rec.Code, rec.Body)
	}
}

func TestRunEndpointsShowAnEventRunStopItAndListItInTheHistory(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Standup", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := svc.CreateRoutine(ctx, bot.ID, "Daily", "Summarize yesterday.", "17 9 * * 1-5")
	if err != nil {
		t.Fatal(err)
	}
	id, err := svc.RunRoutineForUser(ctx, r.ID, "Issue #12 was opened.")
	if err != nil {
		t.Fatal(err)
	}
	rec := do(h, "GET", "/api/runs/"+id, "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"routine":"Daily","trigger":"started by the user, with Run now","status":"queued"`) || !strings.Contains(rec.Body.String(), `Issue #12 was opened.`) {
		t.Fatalf("open run: %d %s; want 200 with the queued run and its message", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/runs/"+id+"?after=x", "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("open run after x: %d; want 400", rec.Code)
	}
	if rec := do(h, "GET", "/api/runs/"+id+"?after=-1", "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("open run after -1: %d; want 400", rec.Code)
	}
	if rec := do(h, "GET", "/api/runs/"+id+"?after=0", "", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `Issue #12 was opened.`) {
		t.Fatalf("open run after 0: %d %s; want 200 with the run's message", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/runs/missing", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("open a missing run: %d; want 404", rec.Code)
	}

	if rec := do(h, "POST", "/api/runs/"+id+"/stop", "", jsonHeader); rec.Code != http.StatusOK || rec.Body.String() != `{"stopped":true}`+"\n" {
		t.Fatalf("stop run: %d %s; want stopped", rec.Code, rec.Body)
	}
	if rec := do(h, "POST", "/api/runs/"+id+"/stop", "", jsonHeader); rec.Code != http.StatusOK || rec.Body.String() != `{"stopped":false}`+"\n" {
		t.Fatalf("stop a cancelled run: %d %s; want not stopped", rec.Code, rec.Body)
	}
	if rec := do(h, "POST", "/api/runs/missing/stop", "", jsonHeader); rec.Code != http.StatusNotFound {
		t.Fatalf("stop a missing run: %d; want 404", rec.Code)
	}

	rec = do(h, "GET", "/api/routines/"+r.ID+"/runs", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"`+id+`"`) || !strings.Contains(rec.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("run history: %d %s; want the cancelled run", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/routines/missing/runs", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("history of a missing routine: %d; want 404", rec.Code)
	}
}

func TestReactionEndpointAddsAndRemovesAReaction(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Scout", "")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := svc.AppendEntry(ctx, bot.ID, core.KindBot, "", map[string]string{"text": "done"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/entries/" + msg.ID + "/reactions"
	reactionsIn := func(rec *httptest.ResponseRecorder) []string {
		t.Helper()
		var e struct {
			ID   string
			Body struct{ Reactions []string }
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.ID != msg.ID {
			t.Fatalf("response %s: id %q, %v; want entry %s", rec.Body, e.ID, err, msg.ID)
		}
		return e.Body.Reactions
	}

	rec := do(h, "POST", path, `{"emoji":"👍","on":true}`, jsonHeader)
	if rec.Code != http.StatusOK {
		t.Fatalf("add: %d %s; want 200", rec.Code, rec.Body)
	}
	if got := reactionsIn(rec); len(got) != 1 || got[0] != "👍" {
		t.Fatalf("after add, reactions = %q; want [👍]", got)
	}
	rec = do(h, "POST", path, `{"emoji":"👍","on":false}`, jsonHeader)
	if rec.Code != http.StatusOK {
		t.Fatalf("remove: %d %s; want 200", rec.Code, rec.Body)
	}
	if got := reactionsIn(rec); len(got) != 0 {
		t.Fatalf("after remove, reactions = %q; want none", got)
	}

	for _, c := range []struct {
		name, path, body string
		header           map[string]string
		want             int
	}{
		{"unknown emoji", path, `{"emoji":"🎉","on":true}`, jsonHeader, http.StatusBadRequest},
		{"bad body", path, `{"emoji":`, jsonHeader, http.StatusBadRequest},
		{"unknown entry", "/api/entries/missing/reactions", `{"emoji":"👍","on":true}`, jsonHeader, http.StatusNotFound},
		{"form body", path, `emoji=x`, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, http.StatusUnsupportedMediaType},
	} {
		if rec := do(h, "POST", c.path, c.body, c.header); rec.Code != c.want {
			t.Fatalf("%s: %d %s; want %d", c.name, rec.Code, rec.Body, c.want)
		}
	}
	if e, _ := svc.GetEntry(ctx, msg.ID); string(e.Body) != `{"text":"done"}` {
		t.Fatalf("body after rejected requests = %s; want no reactions", e.Body)
	}
}

func TestArtifactEndpoints(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	decodeArtifact := func(rec *httptest.ResponseRecorder) core.Artifact {
		t.Helper()
		var a core.Artifact
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
		return a
	}
	listIDs := func(query string) []string {
		t.Helper()
		rec := do(h, "GET", "/api/artifacts"+query, "", nil)
		var list []map[string]any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil {
			t.Fatalf("GET /api/artifacts%s: %d %s", query, rec.Code, rec.Body)
		}
		ids := []string{}
		for _, a := range list {
			if _, ok := a["content"]; ok {
				t.Fatalf("GET /api/artifacts%s returned content: %s", query, rec.Body)
			}
			ids = append(ids, a["id"].(string))
		}
		return ids
	}

	if rec := do(h, "GET", "/api/artifacts", "", nil); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty list: %d %q; want []", rec.Code, rec.Body)
	}
	rec := do(h, "POST", "/api/artifacts", `{"kind":"plan","title":"DEV-3 plan","content":"# Plan","tags":["DEV-3"],"links":["https://example.com/pr/1"]}`, jsonHeader)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST: %d %s; want 201", rec.Code, rec.Body)
	}
	byUser := decodeArtifact(rec)
	if byUser.AuthorID != core.ArtifactAuthorUser || byUser.Content != "# Plan" || len(byUser.Tags) != 1 || byUser.Tags[0] != "dev-3" || len(byUser.Links) != 1 {
		t.Fatalf("created = %+v; want the user's artifact with its fields", byUser)
	}

	bot, err := svc.CreateBot(ctx, "Scout", "")
	if err != nil {
		t.Fatal(err)
	}
	kind, title, content := "review", "Plan review", "Looks fine."
	byBot, err := svc.CreateArtifact(ctx, bot.ID, core.ArtifactInput{Kind: &kind, Title: &title, Content: &content})
	if err != nil {
		t.Fatal(err)
	}

	for query, want := range map[string][]string{
		"":                       {byBot.ID, byUser.ID},
		"?kind=plan":             {byUser.ID},
		"?author=user":           {byUser.ID},
		"?author=" + bot.ID:      {byBot.ID},
		"?tag=dev-3":             {byUser.ID},
		"?q=FINE":                {byBot.ID},
		"?limit=1":               {byBot.ID},
		"?kind=review&q=nothing": {},
	} {
		if got := listIDs(query); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("GET /api/artifacts%s = %v; want %v", query, got, want)
		}
	}
	for _, query := range []string{"?kind=poem", "?limit=x"} {
		if rec := do(h, "GET", "/api/artifacts"+query, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("GET /api/artifacts%s: %d; want 400", query, rec.Code)
		}
	}

	rec = do(h, "GET", "/api/artifacts/"+byBot.ID, "", nil)
	if got := decodeArtifact(rec); rec.Code != http.StatusOK || got.Content != "Looks fine." || got.AuthorID != bot.ID {
		t.Fatalf("GET by id: %d %s", rec.Code, rec.Body)
	}
	rec = do(h, "PATCH", "/api/artifacts/"+byBot.ID, `{"title":"Edited by the user","tags":["x"]}`, jsonHeader)
	if got := decodeArtifact(rec); rec.Code != http.StatusOK || got.Title != "Edited by the user" || got.Content != "Looks fine." || got.AuthorID != bot.ID || len(got.Tags) != 1 {
		t.Fatalf("user's PATCH of a bot's artifact: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "PATCH", "/api/artifacts/"+byBot.ID, `{}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty PATCH: %d; want 400", rec.Code)
	}
	if rec := do(h, "PATCH", "/api/artifacts/"+byBot.ID, `{"title":`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed PATCH: %d; want 400", rec.Code)
	}
	if rec := do(h, "PATCH", "/api/artifacts/missing", `{"title":"x"}`, jsonHeader); rec.Code != http.StatusNotFound {
		t.Fatalf("PATCH missing: %d; want 404", rec.Code)
	}
	if rec := do(h, "DELETE", "/api/artifacts/"+byBot.ID, "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("user's DELETE of a bot's artifact: %d %s; want 204", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/api/artifacts/"+byBot.ID, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("GET after delete: %d; want 404", rec.Code)
	}
	if rec := do(h, "DELETE", "/api/artifacts/"+byBot.ID, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("second DELETE: %d; want 404", rec.Code)
	}

	for name, body := range map[string]string{
		"unknown kind": `{"kind":"poem","title":"t","content":"c"}`,
		"no content":   `{"kind":"plan","title":"t"}`,
		"malformed":    `{"kind":`,
	} {
		if rec := do(h, "POST", "/api/artifacts", body, jsonHeader); rec.Code != http.StatusBadRequest {
			t.Errorf("POST %s: %d; want 400", name, rec.Code)
		}
	}
	if rec := do(h, "POST", "/api/artifacts", `{"kind":"plan","title":"t","content":"c"}`, map[string]string{"Content-Type": "text/plain"}); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("POST with a non-JSON content type: %d; want 415", rec.Code)
	}
	if got := listIDs(""); len(got) != 1 || got[0] != byUser.ID {
		t.Fatalf("list after the rejected writes = %v; want only %s", got, byUser.ID)
	}
}

func TestTeamEndpointsCreateAndUpdateATeamAndShowItsMemory(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	ana, err := svc.CreateBot(ctx, "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	bo, err := svc.CreateBot(ctx, "Bo", "")
	if err != nil {
		t.Fatal(err)
	}
	rec := do(h, "POST", "/api/teams", `{"name":"Ship","instructions":"Ship changes.","memberIds":["`+ana.ID+`","`+bo.ID+`"],"leadId":"`+bo.ID+`","agreement":"Tests pass.","goalBudget":20}`, jsonHeader)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create team: %d %s", rec.Code, rec.Body)
	}
	var team struct {
		ID   string
		Kind string
		Team core.Team
	}
	want := core.Team{LeadID: bo.ID, Agreement: "Tests pass.", GoalBudget: 20, InboxMax: core.DefaultInboxMax, InboxPerSender: core.DefaultInboxPerSender, DecisionMinutes: core.DefaultDecisionMinutes}
	if err := json.Unmarshal(rec.Body.Bytes(), &team); err != nil || team.Kind != "room" || team.Team != want {
		t.Fatalf("created team = %s; want a room with %+v", rec.Body, want)
	}
	rec = do(h, "PATCH", "/api/teams/"+team.ID, `{"leadId":"`+ana.ID+`"}`, jsonHeader)
	want.LeadID = ana.ID
	if err := json.Unmarshal(rec.Body.Bytes(), &team); rec.Code != http.StatusOK || err != nil || team.Team != want {
		t.Fatalf("patch team: %d %s; want %+v", rec.Code, rec.Body, want)
	}
	rec = do(h, "PATCH", "/api/teams/"+team.ID, `{"reviewerId":"`+bo.ID+`"}`, jsonHeader)
	want.ReviewerID = bo.ID
	if err := json.Unmarshal(rec.Body.Bytes(), &team); rec.Code != http.StatusOK || err != nil || team.Team != want {
		t.Fatalf("patch the reviewer: %d %s; want %+v", rec.Code, rec.Body, want)
	}
	if rec := do(h, "PATCH", "/api/teams/"+team.ID, `{"reviewerId":"`+ana.ID+`"}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("patch the reviewer to the lead: %d; want 400", rec.Code)
	}
	if rec := do(h, "PATCH", "/api/teams/"+team.ID, `{"goalBudget":999}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("patch team with a budget over the limit: %d; want 400", rec.Code)
	}
	if rec := do(h, "PATCH", "/api/teams/"+team.ID, `{"goalBudget":`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("patch team with bad JSON: %d; want 400", rec.Code)
	}
	if rec := do(h, "POST", "/api/teams", `{"name":"Empty","memberIds":[]}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("team without members: %d; want 400", rec.Code)
	}
	if rec := do(h, "POST", "/api/teams", `{"name":`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Fatalf("create team with bad JSON: %d; want 400", rec.Code)
	}

	if rec := do(h, "POST", "/api/bots/"+team.ID+"/memory", `{"scope":"team","tier":"profile","fact":"Ship on Fridays."}`, jsonHeader); rec.Code != http.StatusNoContent {
		t.Fatalf("add a team fact: %d %s", rec.Code, rec.Body)
	}
	rec = do(h, "GET", "/api/bots/"+team.ID+"/memory", "", nil)
	var facts []core.Memory
	if err := json.Unmarshal(rec.Body.Bytes(), &facts); err != nil || len(facts) != 1 || facts[0].Scope != core.ScopeTeam || facts[0].LearnedBy != core.LearnedByUser {
		t.Fatalf("team memory = %s; want the user's team fact", rec.Body)
	}
	if rec := do(h, "GET", "/api/bots/"+ana.ID+"/memory", "", nil); rec.Body.String() != "[]\n" {
		t.Fatalf("Ana's memory = %s; want no team fact in a bot's own panel", rec.Body)
	}
}

func TestGrantsOfABotWithoutGrantsAreAnEmptyList(t *testing.T) {
	h, svc := newTestHandler(t)
	ana, err := svc.CreateBot(context.Background(), "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(h, "GET", "/api/bots/"+ana.ID+"/grants", "", nil); rec.Code != http.StatusOK || rec.Body.String() != "[]\n" {
		t.Fatalf("GET grants = %d %q; want 200 \"[]\\n\"", rec.Code, rec.Body)
	}
}

func TestGoalEndpointsStartExtendAndEndAGoal(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	ana, err := svc.CreateBot(ctx, "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	team, err := svc.CreateTeam(ctx, "Ship", "", []string{ana.ID}, core.TeamSettings{})
	if err != nil {
		t.Fatal(err)
	}
	budget, err := svc.TeamBudget(ctx, team.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(h, "GET", "/api/teams/"+team.ID+"/board", "", nil); rec.Code != http.StatusOK || rec.Body.String() != `{"goal":null,"items":[],"handedOver":[],"inbox":[],"plan":[],"done":[],"sent":[],"stopped":[],"offTask":{"count":0,"turns":[]},"budget":{"today":0,"limit":0,"suggested":0,"watchUntil":`+strconv.FormatInt(budget.WatchUntil, 10)+`,"paused":false,"warn":false},"teams":{}}`+"\n" {
		t.Fatalf("board without a goal: %d %s", rec.Code, rec.Body)
	}
	rec := do(h, "POST", "/api/teams/"+team.ID+"/goals", `{"text":"Ship CSV export."}`, jsonHeader)
	var goal core.Goal
	if err := json.Unmarshal(rec.Body.Bytes(), &goal); rec.Code != http.StatusCreated || err != nil || goal.State != core.GoalActive || goal.Budget != core.DefaultGoalBudget {
		t.Fatalf("start goal: %d %s", rec.Code, rec.Body)
	}
	rec = do(h, "GET", "/api/teams/"+team.ID+"/board", "", nil)
	var board core.Board
	if err := json.Unmarshal(rec.Body.Bytes(), &board); err != nil || board.Goal == nil || board.Goal.ID != goal.ID || board.Goal.Text != "Ship CSV export." {
		t.Fatalf("board: %d %s; want the new goal", rec.Code, rec.Body)
	}
	rec = do(h, "POST", "/api/goals/"+goal.ID+"/extend", `{"turns":5}`, jsonHeader)
	if err := json.Unmarshal(rec.Body.Bytes(), &goal); rec.Code != http.StatusOK || err != nil || goal.Budget != core.DefaultGoalBudget+5 {
		t.Fatalf("extend goal: %d %s; want %d turns", rec.Code, rec.Body, core.DefaultGoalBudget+5)
	}
	if rec := do(h, "POST", "/api/goals/"+goal.ID+"/end", `{}`, jsonHeader); rec.Code != http.StatusNoContent {
		t.Fatalf("end goal: %d %s", rec.Code, rec.Body)
	}
	if b, _ := svc.Board(ctx, team.ID); b.Goal.State != core.GoalEnded {
		t.Fatalf("goal after end = %+v; want it ended", b.Goal)
	}
	for name, c := range map[string]struct{ path, body string }{
		"a goal without text":    {"/api/teams/" + team.ID + "/goals", `{"text":""}`},
		"a goal with bad JSON":   {"/api/teams/" + team.ID + "/goals", `{"text":`},
		"extend an ended goal":   {"/api/goals/" + goal.ID + "/extend", `{"turns":1}`},
		"extend with bad JSON":   {"/api/goals/" + goal.ID + "/extend", `{"turns":`},
		"end an ended goal":      {"/api/goals/" + goal.ID + "/end", `{}`},
		"a goal for a plain bot": {"/api/teams/" + ana.ID + "/goals", `{"text":"Plan."}`},
	} {
		if rec := do(h, "POST", c.path, c.body, jsonHeader); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s; want 400", name, rec.Code, rec.Body)
		}
	}
	if rec := do(h, "POST", "/api/goals/missing/end", `{}`, jsonHeader); rec.Code != http.StatusNotFound {
		t.Errorf("end a missing goal: %d; want 404", rec.Code)
	}
	if rec := do(h, "POST", "/api/goals/"+goal.ID+"/accept", `{}`, jsonHeader); rec.Code != http.StatusBadRequest {
		t.Errorf("accept an ended goal: %d; want 400", rec.Code)
	}
}

func TestAcceptEndpointFinishesADeliveredGoal(t *testing.T) {
	h, svc := newTestHandler(t)
	ctx := context.Background()
	ana, err := svc.CreateBot(ctx, "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	team, err := svc.CreateTeam(ctx, "Ship", "", []string{ana.ID}, core.TeamSettings{})
	if err != nil {
		t.Fatal(err)
	}
	lead := core.Actor{BotID: ana.ID, TeamID: team.ID, Role: core.RoleLead, UserPost: true}
	goal, err := svc.StartGoalAsLead(ctx, lead, "Ship it.")
	if err != nil {
		t.Fatal(err)
	}
	it, err := svc.CreateItem(ctx, lead, core.NewItem{Title: "Do", Brief: "Do it.", Acceptance: "Done.", OwnerID: ana.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.StartItemWork(ctx, it.ID, ana.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitItem(ctx, core.Actor{BotID: ana.ID, TeamID: team.ID, Role: core.RoleWork}, it.ID, "Did it."); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeliverGoal(ctx, lead, "It is done."); err != nil {
		t.Fatal(err)
	}
	rec := do(h, "POST", "/api/goals/"+goal.ID+"/accept", `{}`, jsonHeader)
	if err := json.Unmarshal(rec.Body.Bytes(), &goal); rec.Code != http.StatusOK || err != nil || goal.State != core.GoalDone {
		t.Fatalf("accept: %d %s; want the goal done", rec.Code, rec.Body)
	}
}

// The computer's listener is never a paired phone, so the UI keeps every control.
func TestTheSessionOnTheComputerIsNoPhone(t *testing.T) {
	h, _ := newTestHandler(t)
	rec := do(h, "GET", "/api/session", "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"key\":true,\"phone\":false}\n" {
		t.Fatalf("session = %d %q; want 200 {\"key\":true,\"phone\":false}", rec.Code, rec.Body)
	}
}

// #21: two sends of the same draft at once get one 202 and one 200 duplicate, in either
// order, and never a 500; the same nonce with other text gets 409. A trigger makes the
// second send lose the race for its nonce after its own nonce check, every time.
func TestTwoSendsOfOneDraftGiveOneMessage(t *testing.T) {
	dir := t.TempDir()
	conn, err := dbtest.Open(context.Background(), filepath.Join(dir, "yargpt.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	svc, err := core.New(conn, dir, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := New(svc, agent.NewRunner(svc, agent.Config{ClaudePath: "/nonexistent"}, log), nil, log, WithKey(testKey, "/data/ui-key"))
	bot, err := svc.CreateBot(context.Background(), "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	send := func(text string) *httptest.ResponseRecorder {
		return do(h, "POST", "/api/bots/"+bot.ID+"/messages", `{"text":"`+text+`","clientNonce":"n1"}`, jsonHeader)
	}
	if _, err := conn.ExecContext(t.Context(), `CREATE TRIGGER first_send BEFORE INSERT ON turns
		WHEN NEW.client_nonce = 'n1' AND NEW.id != 'first'
		BEGIN
			INSERT INTO turns (id, bot_id, source, client_nonce, prompt, status, room_id, created_at)
			VALUES ('first', NEW.bot_id, 'user', 'n1', NEW.prompt, 'queued', '', NEW.created_at);
		END`); err != nil {
		t.Fatal(err)
	}
	if rec := send("hi"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"turnId":"first"`) || !strings.Contains(rec.Body.String(), `"duplicate":true`) {
		t.Fatalf("the send that lost the race = %d %s; want 200, the first send's turn, duplicate", rec.Code, rec.Body)
	}
	if _, err := conn.ExecContext(t.Context(), `DROP TRIGGER first_send`); err != nil {
		t.Fatal(err)
	}
	codes := make(chan int, 2)
	for range 2 {
		go func() {
			codes <- do(h, "POST", "/api/bots/"+bot.ID+"/messages", `{"text":"ho","clientNonce":"n2"}`, jsonHeader).Code
		}()
	}
	got := []int{<-codes, <-codes}
	slices.Sort(got)
	if !slices.Equal(got, []int{http.StatusOK, http.StatusAccepted}) {
		t.Fatalf("two sends at once = %v; want one 200 and one 202", got)
	}
	if rec := send("hi, edited"); rec.Code != http.StatusConflict {
		t.Fatalf("the nonce with other text = %d %s; want 409", rec.Code, rec.Body)
	}
}
