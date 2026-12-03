package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"handful/internal/core"
	"handful/internal/github"
)

// gitHubWithOneRepo answers as GitHub does for a login that reads only Owner/Repo, which has
// no events.
func gitHubWithOneRepo(t *testing.T) *github.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
		switch {
		case strings.EqualFold(r.URL.Path, "/repos/owner/repo"):
			_, _ = w.Write([]byte(`{"full_name":"Owner/Repo"}`))
		case r.URL.Path == "/repos/Owner/Repo/events":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return github.New(srv.URL, func(context.Context) (string, error) { return "tok", nil }, time.Now)
}

func TestUpdateRoutineAddsListsAndRemovesGitHubTriggersOfOwnRoutines(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, "reply", "", "", core.WithGitHub(gitHubWithOneRepo(t)))
	ctx := context.Background()
	bot, other := h.newNamedBot(t, "Ana"), h.newNamedBot(t, "Bo")
	r, err := h.svc.CreateRoutine(ctx, bot.ID, "Review", "Review the pull request.", "")
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := h.svc.CreateRoutine(ctx, other.ID, "News", "Read the news.", "")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.runner.MCPHandler())
	t.Cleanup(srv.Close)
	mcpToken, err := h.runner.tokens.issue(runContext{BotID: bot.ID, BotName: bot.Name, TurnID: "turn-1"})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcpSession(t, srv.URL, mcpToken)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	call := func(args map[string]any, wantErr bool, want string) string {
		t.Helper()
		text, isErr := callText(t, cs, "update_routine", args)
		if isErr != wantErr || !strings.Contains(text, want) {
			t.Fatalf("update_routine %v = %q (error %v); want %q (error %v)", args, text, isErr, want, wantErr)
		}
		return text
	}
	add := map[string]any{
		"action": "add_github_trigger", "id": r.ID, "repo": "owner/repo", "event": "pull_request", "event_action": "opened",
		"filters": []map[string]string{{"field": "labels", "op": "is_one_of", "value": "bug"}}, "skip_my_account": false,
	}
	text := call(add, false, `: Owner/Repo, pull request opened; filters: labels is one of "bug"; "Skip events by my GitHub account" off. It runs the routine on the matching events that GitHub lists from now on; they reach Handful within minutes, sometimes hours.`)
	id := regexp.MustCompile(`^Added GitHub trigger (\S+):`).FindStringSubmatch(text)
	if id == nil {
		t.Fatalf("add = %q; want the trigger's id", text)
	}
	token, err := h.svc.NewRoutineToken(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	list := call(map[string]any{"action": "list"}, false, `"Review" (id `+r.ID+`, schedule "", enabled, trigger URL on)
  GitHub trigger `+id[1]+`: Owner/Repo, pull request opened; filters: labels is one of "bug"; "Skip events by my GitHub account" off. Not checked yet, 0 events filtered out today.`)
	if strings.Contains(list, token) {
		t.Errorf("list = %q; it shows the trigger URL's token", list)
	}
	if _, err := h.conn.ExecContext(ctx, `UPDATE github_triggers SET missed_at = 1 WHERE id = ?`, id[1]); err != nil {
		t.Fatal(err)
	}
	call(map[string]any{"action": "list"}, false, "0 events filtered out today. Some events may be missed: more than GitHub keeps came while Handful was off.")

	call(map[string]any{"action": "add_github_trigger", "id": r.ID, "repo": "owner/secret", "event": "issue"}, true, "Your GitHub login can't read owner/secret")
	call(map[string]any{"action": "add_github_trigger", "id": r.ID, "repo": "owner/repo", "event": "release", "event_action": "opened"}, true, "a release trigger takes one of the actions published, or any")
	theirTrigger, err := h.svc.AddGitHubTrigger(ctx, theirs.ID, core.GitHubTriggerSpec{Repo: "owner/repo", Category: "issue"}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"add_github_trigger", "remove_github_trigger"} {
		call(map[string]any{"action": action, "id": theirs.ID, "trigger_id": theirTrigger.ID, "repo": "owner/repo", "event": "issue"}, true, "belongs to another bot")
	}
	call(map[string]any{"action": "remove_github_trigger", "id": r.ID, "trigger_id": theirTrigger.ID}, true, "")
	if got, err := h.svc.GetRoutine(ctx, theirs.ID); err != nil || len(got.GitHubTriggers) != 1 {
		t.Fatalf("triggers of the other bot's routine = %+v, %v; want theirs kept", got.GitHubTriggers, err)
	}

	call(map[string]any{"action": "remove_github_trigger", "id": r.ID, "trigger_id": id[1]}, false, "Removed GitHub trigger "+id[1]+".")
	if err := h.svc.DeleteRoutineToken(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	call(map[string]any{"action": "list"}, false, `"Review" (id `+r.ID+`, schedule "", runs only on Run now)`)

	want := []string{
		`Added a GitHub trigger to "Review": Owner/Repo, pull request opened; filters: labels is one of "bug"; "Skip events by my GitHub account" off`,
		`Removed a GitHub trigger from "Review": Owner/Repo, pull request opened; filters: labels is one of "bug"; "Skip events by my GitHub account" off`,
	}
	if got := triggerLines(t, h, bot.ID); !slices.Equal(got, want) {
		t.Errorf("chat lines = %q, want %q", got, want)
	}
	if got := triggerLines(t, h, other.ID); len(got) != 0 {
		t.Errorf("the other bot's chat lines = %q, want none", got)
	}
}

// triggerLines returns the texts of the trigger-change lines in bot botID's chat, oldest first.
func triggerLines(t *testing.T, h *harness, botID string) []string {
	t.Helper()
	entries, err := h.svc.Entries(context.Background(), botID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		var body struct{ Type, Text string }
		if json.Unmarshal(e.Body, &body) == nil && body.Type == "routine-trigger" {
			out = append(out, body.Text)
		}
	}
	return out
}

func TestOneFilteredEventIsWordedInTheSingular(t *testing.T) {
	t.Parallel()
	for n, want := range map[int64]string{0: "0 events filtered out today", 1: "1 event filtered out today", 14: "14 events filtered out today"} {
		if got := filteredToday(n); got != want {
			t.Errorf("filteredToday(%d) = %q, want %q", n, got, want)
		}
	}
}
