package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"handful/internal/core"
	"handful/internal/github"
)

// newGitHubHandler is a test handler whose GitHub knows only repository Owner/Repo, which has
// no events.
func newGitHubHandler(t *testing.T) (http.Handler, core.Routine) {
	t.Helper()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body any = map[string]string{"full_name": "Owner/Repo"}
		if r.URL.Path == "/repos/Owner/Repo/events" {
			body = []any{}
		} else if !strings.EqualFold(r.URL.Path, "/repos/owner/repo") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}))
	t.Cleanup(gh.Close)
	token := func(context.Context) (string, error) { return "tok", nil }
	h, svc := newTestHandler(t, core.WithGitHub(github.New(gh.URL, token, time.Now)))
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Scout", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := svc.CreateRoutine(ctx, bot.ID, "Review", "Review the new pull requests.", "0 9 * * *")
	if err != nil {
		t.Fatal(err)
	}
	return h, r
}

func TestGitHubTriggersCanBeAddedListedAndDeleted(t *testing.T) {
	h, r := newGitHubHandler(t)
	path := "/api/routines/" + r.ID + "/github-triggers"
	rec := do(h, "POST", path, `{"repo":"owner/repo","category":"pull_request","action":"opened","filters":[{"field":"base_branch","op":"equals","value":"main"}],"skipBots":false}`, jsonHeader)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add = %d %s, want 201", rec.Code, rec.Body)
	}
	var added core.GitHubTrigger
	if err := json.Unmarshal(rec.Body.Bytes(), &added); err != nil {
		t.Fatal(err)
	}
	if added.Repo != "Owner/Repo" || added.RoutineID != r.ID || !added.SkipMine || added.SkipBots || added.State != "Not checked yet" || len(added.Filters) != 1 {
		t.Errorf("added trigger = %+v", added)
	}

	rec = do(h, "GET", path, "", nil)
	var listed []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); rec.Code != http.StatusOK || err != nil || len(listed) != 1 {
		t.Fatalf("list = %d %s, %v; want one trigger", rec.Code, rec.Body, err)
	}
	for _, key := range []string{"id", "routineId", "repo", "category", "action", "filters", "skipMine", "skipBots", "createdAt", "state", "filteredToday", "note"} {
		if _, ok := listed[0][key]; !ok {
			t.Errorf("listed trigger has no %q: %v", key, listed[0])
		}
	}

	if rec := do(h, "DELETE", "/api/github-triggers/"+added.ID, "", jsonHeader); rec.Code != http.StatusNoContent {
		t.Errorf("delete = %d %s, want 204", rec.Code, rec.Body)
	}
	if rec := do(h, "DELETE", "/api/github-triggers/"+added.ID, "", jsonHeader); rec.Code != http.StatusNotFound {
		t.Errorf("delete again = %d %s, want 404", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", path, "", nil); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("list after delete = %d %s, want []", rec.Code, rec.Body)
	}
}

func TestAddingAGitHubTriggerAnswersWhyItCannot(t *testing.T) {
	h, r := newGitHubHandler(t)
	path := "/api/routines/" + r.ID + "/github-triggers"
	cases := []struct {
		target, body string
		code         int
		error        string
	}{
		{path, `{"repo":"owner/secret","category":"issue"}`, http.StatusBadRequest, "invalid input: Your GitHub login can't read owner/secret"},
		{path, `{"repo":"owner","category":"issue"}`, http.StatusBadRequest, `invalid input: repository "owner" must be owner/name`},
		{path, `{"repo":`, http.StatusBadRequest, ""},
		{"/api/routines/missing/github-triggers", `{"repo":"owner/repo","category":"issue"}`, http.StatusNotFound, ""},
	}
	for _, c := range cases {
		rec := do(h, "POST", c.target, c.body, jsonHeader)
		var out struct{ Error string }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != c.code || err != nil || (c.error != "" && out.Error != c.error) {
			t.Errorf("POST %s %s = %d %s, want %d %q", c.target, c.body, rec.Code, rec.Body, c.code, c.error)
		}
	}
	if rec := do(h, "GET", "/api/routines/missing/github-triggers", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("list of a missing routine = %d, want 404", rec.Code)
	}
}

func TestAddingAGitHubTriggerWithoutAGitHubClientIsAConflict(t *testing.T) {
	h, svc := newTestHandler(t)
	bot, err := svc.CreateBot(context.Background(), "Scout", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := svc.CreateRoutine(context.Background(), bot.ID, "Review", "Review.", "0 9 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(h, "POST", "/api/routines/"+r.ID+"/github-triggers", `{"repo":"owner/repo","category":"issue"}`, jsonHeader); rec.Code != http.StatusConflict {
		t.Errorf("add = %d %s, want 409", rec.Code, rec.Body)
	}
}
