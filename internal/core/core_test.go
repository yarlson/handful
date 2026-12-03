package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"handful/internal/db/dbtest"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	conn, err := dbtest.Open(context.Background(), filepath.Join(dir, "yargpt.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	svc, err := New(conn, dir, time.UTC)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	return svc
}

func newTestBot(t *testing.T, svc *Service) Bot {
	t.Helper()
	bot, err := svc.CreateBot(context.Background(), "Scout", "Research things.")
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}
	return bot
}

func TestCreateBotPreparesWorkspaceAndQueuesFirstRun(t *testing.T) {
	svc := newTestService(t)
	bot := newTestBot(t, svc)

	linkPath := filepath.Join(svc.Workspace(bot.ID), ".claude", "skills")
	link, err := os.Readlink(linkPath)
	if err != nil || filepath.IsAbs(link) || filepath.Join(filepath.Dir(linkPath), link) != svc.SkillsDir() {
		t.Fatalf("skills link = %q, %v; want a relative link to %q", link, err, svc.SkillsDir())
	}
	turns, err := svc.QueuedTurns(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 || turns[0].Source != SourceSystem || turns[0].BotID != bot.ID {
		t.Fatalf("queued turns = %+v; want one system turn for bot %s", turns, bot.ID)
	}
}

func TestSubmitUserMessageIsIdempotentByNonce(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)

	first, dup, err := svc.SubmitUserMessage(ctx, bot.ID, "hello", "nonce-1")
	if err != nil || dup {
		t.Fatalf("first submit: turn=%q dup=%v err=%v", first, dup, err)
	}
	second, dup, err := svc.SubmitUserMessage(ctx, bot.ID, "hello", "nonce-1")
	if err != nil || !dup || second != first {
		t.Fatalf("second submit: turn=%q dup=%v err=%v; want turn %q dup=true", second, dup, err, first)
	}
	entries, err := svc.Entries(ctx, bot.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	users := 0
	for _, e := range entries {
		if e.Kind == KindUser {
			users++
		}
	}
	if users != 1 {
		t.Fatalf("user entries = %d; want 1", users)
	}
}

func TestEntryRevIncreasesOnUpdateSoClientsCatchUp(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)

	a, err := svc.AppendEntry(ctx, bot.ID, KindEvent, "", map[string]string{"n": "a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.AppendEntry(ctx, bot.ID, KindEvent, "", map[string]string{"n": "b"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Seq != a.Seq+1 || b.Rev != a.Rev+1 {
		t.Fatalf("a=(seq %d, rev %d) b=(seq %d, rev %d); want consecutive", a.Seq, a.Rev, b.Seq, b.Rev)
	}
	updated, err := svc.UpdateEntry(ctx, a.ID, map[string]string{"n": "a2"})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Seq != a.Seq || updated.Rev != b.Rev+1 {
		t.Fatalf("updated = (seq %d, rev %d); want seq %d rev %d", updated.Seq, updated.Rev, a.Seq, b.Rev+1)
	}
	changed, err := svc.Entries(ctx, bot.ID, b.Rev, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 || changed[0].ID != a.ID || string(changed[0].Body) != `{"n":"a2"}` {
		t.Fatalf("entries after rev %d = %+v; want only the updated entry", b.Rev, changed)
	}
}

func TestReplaceFactSwapsTheOldFactForTheNewOne(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	facts := func() []string {
		t.Helper()
		ms, err := svc.Memories(ctx, bot.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range ms {
			out = append(out, m.Tier+": "+m.Fact)
		}
		sort.Strings(out)
		return out
	}
	if _, err := svc.WriteFact(ctx, bot.ID, "", ScopeAgent, TierProfile, "Post GIFs as links."); err != nil {
		t.Fatal(err)
	}

	if err := svc.ReplaceFact(ctx, bot.ID, "", ScopeAgent, TierProfile, "Post GIFs  as links.", "Post GIFs as files, never as links."); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got, want := strings.Join(facts(), " | "), "profile: Post GIFs as files, never as links."; got != want {
		t.Fatalf("facts after replace = %q; want %q", got, want)
	}

	err := svc.ReplaceFact(ctx, bot.ID, "", ScopeAgent, TierProfile, "No such rule.", "A new rule.")
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("replace of a missing fact: err = %v; want ErrInvalid", err)
	}
	if got, want := strings.Join(facts(), " | "), "profile: Post GIFs as files, never as links."; got != want {
		t.Fatalf("facts after a failed replace = %q; want %q unchanged", got, want)
	}
}

func TestFactsRecordWhetherTheUserOrABotWroteThem(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	if _, err := svc.WriteFact(ctx, bot.ID, "", ScopeUser, TierProfile, "Post GIFs in Random."); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddUserFact(ctx, bot.ID, ScopeAgent, TierProfile, "Ask before you merge."); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddUserFact(ctx, bot.ID, ScopeUser, TierProfile, "Post GIFs  in Random."); err != nil {
		t.Fatalf("user confirms a bot's fact: %v", err)
	}
	ms, err := svc.Memories(ctx, bot.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range ms {
		got[m.Fact] = m.LearnedBy
	}
	want := map[string]string{"Ask before you merge.": LearnedByUser, "Post GIFs in Random.": LearnedByUser}
	if len(got) != len(want) || got["Ask before you merge."] != want["Ask before you merge."] || got["Post GIFs in Random."] != want["Post GIFs in Random."] {
		t.Fatalf("facts by author = %v; want %v (a fact the user adds is the user's, also when a bot wrote it first)", got, want)
	}
	if _, err := svc.WriteFact(ctx, bot.ID, "", ScopeAgent, TierLog, "Bot note."); err != nil {
		t.Fatal(err)
	}
	ms, _ = svc.Memories(ctx, bot.ID, "")
	for _, m := range ms {
		if m.Fact == "Bot note." && m.LearnedBy != bot.ID {
			t.Fatalf("bot fact learned by %q; want the bot id %s", m.LearnedBy, bot.ID)
		}
	}
	if err := svc.AddUserFact(ctx, "no-such-bot", ScopeAgent, TierProfile, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user fact for a missing bot: err = %v; want ErrNotFound", err)
	}
}

func TestMemoryWriteDedupesRecallRanksAndForget(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)

	for _, f := range []struct{ scope, tier, fact string }{
		{ScopeUser, TierProfile, "The user lives in Lisbon."},
		{ScopeAgent, TierLog, "The user asked for a flight to Lisbon in March."},
		{ScopeAgent, TierLog, "Ticket ABC-123 is blocked."},
	} {
		if created, err := svc.WriteFact(ctx, bot.ID, "", f.scope, f.tier, f.fact); err != nil || !created {
			t.Fatalf("write %q: created=%v err=%v", f.fact, created, err)
		}
	}
	if created, err := svc.WriteFact(ctx, bot.ID, "", ScopeUser, TierProfile, "The  user lives in Lisbon."); err != nil || created {
		t.Fatalf("duplicate write: created=%v err=%v; want created=false", created, err)
	}

	got, err := svc.Recall(ctx, bot.ID, "", "flight Lisbon", "all", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Fact != "The user asked for a flight to Lisbon in March." {
		t.Fatalf("recall flight Lisbon = %+v; want the flight fact first, then the home fact", got)
	}
	got, err = svc.Recall(ctx, bot.ID, "", "BC-12", "agent", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Fact != "Ticket ABC-123 is blocked." {
		t.Fatalf("substring recall = %+v; want the ticket fact", got)
	}
	got, err = svc.Recall(ctx, bot.ID, "", "Lisbon", "user", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Scope != ScopeUser {
		t.Fatalf("user-scope recall = %+v; want only the shared fact", got)
	}

	if ok, err := svc.ForgetFact(ctx, bot.ID, "", ScopeAgent, "Ticket ABC-123 is blocked."); err != nil || !ok {
		t.Fatalf("forget: ok=%v err=%v", ok, err)
	}
	if got, _ := svc.Recall(ctx, bot.ID, "", "ticket", "all", 10); len(got) != 0 {
		t.Fatalf("recall after forget = %+v; want none", got)
	}
}

func TestMemorySharedUserScopeIsVisibleToOtherBots(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	a := newTestBot(t, svc)
	b := newTestBot(t, svc)
	if _, err := svc.WriteFact(ctx, a.ID, "", ScopeUser, TierProfile, "The user's name is Ana."); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.WriteFact(ctx, a.ID, "", ScopeAgent, TierLog, "Only bot A knows this."); err != nil {
		t.Fatal(err)
	}
	profile, recent, err := svc.PromptMemory(ctx, b.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(profile) != 1 || profile[0].Fact != "The user's name is Ana." || len(recent) != 0 {
		t.Fatalf("bot B memory: profile=%+v recent=%+v; want only the shared profile fact", profile, recent)
	}
}

func TestNotesFadeAfterTheirLifetime(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	base := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return base }
	if _, err := svc.WriteFact(ctx, bot.ID, "", ScopeAgent, TierNote, "Short-lived context."); err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return base.Add(8 * 24 * time.Hour) }
	if got, err := svc.Memories(ctx, bot.ID, ""); err != nil || len(got) != 0 {
		t.Fatalf("memories after 8 days = %+v, %v; want none", got, err)
	}
}

func TestRoutineScheduleValidation(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	for _, bad := range []string{"* * * * *", "*/2 * * * *", "@every 1m", "not a cron"} {
		if _, err := svc.CreateRoutine(ctx, bot.ID, "x", "do it", bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("schedule %q: err = %v; want ErrInvalid", bad, err)
		}
	}
	for _, good := range []string{"*/5 * * * *", "17 8 * * 1-5", "@daily", "@every 2h"} {
		if _, err := svc.CreateRoutine(ctx, bot.ID, "x", "do it", good); err != nil {
			t.Errorf("schedule %q: %v; want valid", good, err)
		}
	}
}

func TestRunRoutineNowByABotCountsAsAHop(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	r, err := svc.CreateRoutine(ctx, bot.ID, "Loop", "Run this routine again.", "0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		by   string
		hops int64
		want int64
	}{
		{"Scout", 5, maxAgentHops},
		{"", maxAgentHops, 0},
	} {
		turnID, err := svc.RunRoutineNow(ctx, r.ID, tc.by, tc.hops)
		if err != nil {
			t.Fatalf("run by %q at hop %d: %v", tc.by, tc.hops, err)
		}
		turns, err := svc.QueuedTurns(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, tr := range turns {
			if tr.ID == turnID && tr.Hops != tc.want {
				t.Errorf("run by %q at hop %d: turn hops = %d; want %d", tc.by, tc.hops, tr.Hops, tc.want)
			}
		}
	}
	if _, err := svc.RunRoutineNow(ctx, r.ID, "Scout", maxAgentHops); err == nil {
		t.Fatal("run by a bot at the hop limit succeeded; want it refused")
	}
}

func TestRunRoutineNowNamesWhoRanItAndRecordsTheRun(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	at := time.Date(2026, 11, 6, 10, 15, 0, 0, time.UTC)
	svc.now = func() time.Time { return at }
	bot := newTestBot(t, svc)
	r, err := svc.CreateRoutine(ctx, bot.ID, "Joke", "Tell a joke.", "0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ by, want string }{
		{"Scout", "was run on demand by Scout"},
		{"", "was run on demand by the user"},
	} {
		turnID, err := svc.RunRoutineNow(ctx, r.ID, tc.by, 0)
		if err != nil {
			t.Fatal(err)
		}
		turns, err := svc.QueuedTurns(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		prompt := ""
		for _, tr := range turns {
			if tr.ID == turnID {
				prompt = tr.Prompt
			}
		}
		if !strings.Contains(prompt, tc.want) {
			t.Errorf("run by %q: cue = %q; want %q", tc.by, prompt, tc.want)
		}
	}
	got, err := svc.GetRoutine(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastRunAt == nil || *got.LastRunAt != at.UnixMilli() {
		t.Errorf("last run after run-now = %v; want %d", got.LastRunAt, at.UnixMilli())
	}
	if got.NextRunAt == nil || *r.NextRunAt != *got.NextRunAt {
		t.Errorf("next run after run-now = %v; want it unchanged at %v", got.NextRunAt, r.NextRunAt)
	}
}

func TestUserEditsOfARoutineNoticeItsBotButTheBotsOwnEditsDoNot(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	r, err := svc.CreateRoutine(ctx, bot.ID, "Joke", "Tell a joke.", "0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	notices := func() []string {
		t.Helper()
		entries, err := svc.Entries(ctx, bot.ID, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			var body struct{ Type, Text string }
			_ = json.Unmarshal(e.Body, &body)
			if body.Type == "routine-updated" || body.Type == "routine-deleted" {
				out = append(out, body.Text)
			}
		}
		return out
	}

	prompt, schedule := "Tell a joke and post a GIF.", "0 9 * * *"
	if _, err := svc.UpdateRoutine(ctx, r.ID, RoutinePatch{Prompt: &prompt, Schedule: &schedule}, bot.Name); err != nil {
		t.Fatal(err)
	}
	if got := notices(); len(got) != 0 {
		t.Fatalf("notices after the bot's own edit = %q; want none", got)
	}

	prompt = "Tell a short joke."
	if _, err := svc.UpdateRoutine(ctx, r.ID, RoutinePatch{Prompt: &prompt, Schedule: &schedule}, ""); err != nil {
		t.Fatal(err)
	}
	// A save that changes nothing tells the bot nothing.
	if _, err := svc.UpdateRoutine(ctx, r.ID, RoutinePatch{Prompt: &prompt, Schedule: &schedule}, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteRoutine(ctx, r.ID, ""); err != nil {
		t.Fatal(err)
	}
	want := []string{`The user changed routine "Joke": prompt.`, `The user deleted routine "Joke".`}
	if got := notices(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("chat notices = %q; want %q (only changed fields are named)", got, want)
	}
	inbox, err := svc.Inbox(ctx, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox) != 2 || inbox[0].FromID != LearnedByUser || inbox[0].Text != want[0] || inbox[1].Text != want[1] {
		t.Fatalf("inbox = %+v; want both notices from the user, for the bot's next turn", inbox)
	}
}

func TestRoutineRecordsWhoRanItLast(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	start := time.Date(2026, 11, 6, 7, 59, 0, 0, time.UTC)
	svc.now = func() time.Time { return start }
	bot := newTestBot(t, svc)
	r, err := svc.CreateRoutine(ctx, bot.ID, "Brief", "Brief me.", "0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		run  func() error
		want string
	}{
		// The schedule first: a run that waits in the queue holds back the next scheduled one.
		{func() error {
			svc.now = func() time.Time { return start.Add(2 * time.Minute) }
			_, err := svc.FireDueRoutines(ctx)
			return err
		}, "the schedule"},
		{func() error { _, err := svc.RunRoutineNow(ctx, r.ID, "Scout", 0); return err }, `bot "Scout"`},
		{func() error { _, err := svc.RunRoutineNow(ctx, r.ID, "", 0); return err }, "the user"},
	} {
		if err := step.run(); err != nil {
			t.Fatal(err)
		}
		got, err := svc.GetRoutine(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.LastRunBy != step.want {
			t.Fatalf("last run by %q; want %q", got.LastRunBy, step.want)
		}
	}
}

func TestRoutineKeepsItsNextRunAcrossASpringForwardChange(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// Accepted in January: 01:58 and 03:00 are an hour apart on most days.
	svc.now = func() time.Time { return time.Date(2027, 1, 10, 12, 0, 0, 0, ny) }
	bot := newTestBot(t, svc)
	r, err := svc.CreateRoutine(ctx, bot.ID, "Night", "Check the backups.", "0,58 1,3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	// On March 14, 2027 clocks go from 02:00 EST to 03:00 EDT, so the run
	// after 01:58 comes 2 real minutes later. The 01:00 run fires first.
	at := time.Date(2027, 3, 14, 1, 0, 30, 0, ny)
	svc.now = func() time.Time { return at }
	if _, err := svc.sqlDB.ExecContext(ctx, `UPDATE routines SET next_run_at = ? WHERE id = ?`, at.Add(-30*time.Second).UnixMilli(), r.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.FireDueRoutines(ctx); err != nil || n != 1 {
		t.Fatalf("fire: n=%d err=%v; want 1", n, err)
	}
	got, err := svc.GetRoutine(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2027, 3, 14, 1, 58, 0, 0, ny).UnixMilli(); got.NextRunAt == nil || *got.NextRunAt != want {
		t.Fatalf("next run after the 01:00 run = %v; want 01:58 EST (%d)", got.NextRunAt, want)
	}
}

func TestEditingARoutineNearASpringForwardChangeLeavesItsScheduleUnchecked(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// Accepted in January: 01:58 and 03:00 are an hour apart on most days.
	svc.now = func() time.Time { return time.Date(2027, 1, 10, 12, 0, 0, 0, ny) }
	bot := newTestBot(t, svc)
	night, err := svc.CreateRoutine(ctx, bot.ID, "Night", "Check the backups.", "0,58 1,3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	morning, err := svc.CreateRoutine(ctx, bot.ID, "Morning", "Read the news.", "0 9 * * *")
	if err != nil {
		t.Fatal(err)
	}
	// On March 14, 2027, 03:00 EDT comes 2 real minutes after 01:58 EST, so the spacing
	// check refuses the schedule on the day before.
	svc.now = func() time.Time { return time.Date(2027, 3, 13, 12, 0, 0, 0, ny) }
	const tooClose = "runs more often than every 5m0s"
	if _, err := svc.CreateRoutine(ctx, bot.ID, "Night 2", "Check the backups.", night.Schedule); err == nil || !strings.Contains(err.Error(), tooClose) {
		t.Fatalf("a new routine with %q = %v; want the spacing check's error", night.Schedule, err)
	}
	name, prompt, off, on := "Night check", "Check the backups twice.", false, true
	for what, p := range map[string]RoutinePatch{
		"rename": {Name: &name},
		"prompt": {Prompt: &prompt},
		"pause":  {Enabled: &off},
		"resume": {Enabled: &on},
		"same":   {Schedule: &night.Schedule},
	} {
		if _, err := svc.UpdateRoutine(ctx, night.ID, p, ""); err != nil {
			t.Errorf("%s: %v; want the edit saved without the spacing check", what, err)
		}
	}
	if _, err := svc.UpdateRoutine(ctx, morning.ID, RoutinePatch{Schedule: &night.Schedule}, ""); err == nil || !strings.Contains(err.Error(), tooClose) {
		t.Fatalf("a schedule changed to %q = %v; want the spacing check's error", night.Schedule, err)
	}
}

func TestTheDayAndTheRoutinesFollowTheClocksZone(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	riga, err := time.LoadLocation("Europe/Riga")
	if err != nil {
		t.Fatal(err)
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// 23:30 UTC on January 14 is 01:30 on the 15th in Riga and 18:30 on the 14th in New York.
	instant, zone := time.Date(2027, 1, 14, 23, 30, 0, 0, time.UTC), riga
	svc.now = func() time.Time { return instant.In(zone) }
	bot := newTestBot(t, svc)
	daily, err := svc.CreateRoutine(ctx, bot.ID, "Morning", "Read the news.", "0 9 * * *")
	if err != nil {
		t.Fatal(err)
	}
	every, err := svc.CreateRoutine(ctx, bot.ID, "Often", "Check the build.", "@every 2h")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FireDueRoutines(ctx); err != nil {
		t.Fatal(err)
	}
	nextRun := func(id string) time.Time {
		t.Helper()
		r, err := svc.GetRoutine(ctx, id)
		if err != nil || r.NextRunAt == nil {
			t.Fatalf("routine %s = %+v, %v", id, r, err)
		}
		return time.UnixMilli(*r.NextRunAt)
	}
	if got, want := nextRun(daily.ID), time.Date(2027, 1, 15, 9, 0, 0, 0, riga); !got.Equal(want) || svc.dayKey(svc.now()) != "2027-01-15" {
		t.Fatalf("in Riga: next run %v, day %s; want %v and 2027-01-15", got, svc.dayKey(svc.now()), want)
	}

	// The same zone on the next tick moves nothing: a run set by hand stays where it is.
	moved := time.Date(2027, 1, 15, 10, 0, 0, 0, riga).UnixMilli()
	if _, err := svc.sqlDB.ExecContext(ctx, `UPDATE routines SET next_run_at = ? WHERE id = ?`, moved, daily.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FireDueRoutines(ctx); err != nil {
		t.Fatal(err)
	}
	if got := nextRun(daily.ID); got.UnixMilli() != moved {
		t.Fatalf("next run after a tick in the same zone = %v; want it left at 10:00 in Riga", got)
	}

	// Half an hour later, the zone changes: an @every run is due 2h after the last, in no zone.
	instant, zone = instant.Add(30*time.Minute), ny
	if n, err := svc.FireDueRoutines(ctx); err != nil || n != 0 {
		t.Fatalf("fire after the change = %d, %v; want nothing due", n, err)
	}
	if got, want := nextRun(daily.ID), time.Date(2027, 1, 15, 9, 0, 0, 0, ny); !got.Equal(want) {
		t.Fatalf("next run after the zone changed = %v; want %v, 09:00 in New York", got, want)
	}
	if got, want := nextRun(every.ID), instant.Add(90*time.Minute); !got.Equal(want) {
		t.Fatalf("@every 2h next run after the zone changed = %v; want %v, unmoved", got, want)
	}
	if got := svc.dayKey(svc.now()); got != "2027-01-14" || svc.Location() != ny || !svc.dayStart(svc.now()).Equal(time.Date(2027, 1, 14, 0, 0, 0, 0, ny)) {
		t.Fatalf("day after the zone changed = %s, zone %v; want 2027-01-14 in New York", got, svc.Location())
	}
	added, err := svc.CreateRoutine(ctx, bot.ID, "Morning 2", "Read the news.", "0 9 * * *")
	if err != nil || added.NextRunAt == nil || *added.NextRunAt != time.Date(2027, 1, 15, 9, 0, 0, 0, ny).UnixMilli() {
		t.Fatalf("a routine made after the change = %+v, %v; want its next run at 09:00 in New York", added, err)
	}
}

func TestFireDueRoutinesQueuesTurnAndAdvancesNextRun(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	start := time.Date(2026, 11, 6, 7, 59, 0, 0, time.UTC)
	svc.now = func() time.Time { return start }
	bot := newTestBot(t, svc)
	r, err := svc.CreateRoutine(ctx, bot.ID, "Morning brief", "Summarize the news.", "0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 11, 6, 8, 0, 0, 0, time.UTC).UnixMilli(); r.NextRunAt == nil || *r.NextRunAt != want {
		t.Fatalf("next run = %v; want %d", r.NextRunAt, want)
	}

	svc.now = func() time.Time { return start.Add(2 * time.Minute) }
	n, err := svc.FireDueRoutines(ctx)
	if err != nil || n != 1 {
		t.Fatalf("fire: n=%d err=%v; want 1", n, err)
	}
	again, err := svc.FireDueRoutines(ctx)
	if err != nil || again != 0 {
		t.Fatalf("second fire: n=%d err=%v; want 0", again, err)
	}
	got, err := svc.GetRoutine(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 11, 7, 8, 0, 0, 0, time.UTC).UnixMilli(); got.NextRunAt == nil || *got.NextRunAt != want {
		t.Fatalf("next run after fire = %v; want %d", got.NextRunAt, want)
	}
	turns, err := svc.QueuedTurns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	routineTurns := 0
	for _, tr := range turns {
		if tr.Source == SourceRoutine {
			routineTurns++
		}
	}
	if routineTurns != 1 {
		t.Fatalf("routine turns = %d; want 1", routineTurns)
	}
}

func TestSkillsWriteListGetDelete(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	sk, err := svc.WriteSkill(ctx, SharedSkills, "Daily Standup!", `Use when the user asks for a "standup".`, "# Steps\n1. Collect updates.")
	if err != nil {
		t.Fatal(err)
	}
	if sk.ID != "daily-standup" {
		t.Fatalf("id = %q; want daily-standup", sk.ID)
	}
	got, err := svc.GetSkill(ctx, SharedSkills, "daily-standup")
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != `Use when the user asks for a "standup".` || got.Body != "# Steps\n1. Collect updates.\n" || got.Layer != LayerShared {
		t.Fatalf("skill = %+v", got)
	}
	list, err := svc.ListSkills(ctx, SharedSkills)
	if err != nil || len(list) != 1 || list[0].Body != "" {
		t.Fatalf("list = %+v, %v; want one skill without body", list, err)
	}
	if _, err := svc.GetSkill(ctx, SharedSkills, "../escape"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("path traversal id: err = %v; want ErrInvalid", err)
	}
	if err := svc.DeleteSkill(ctx, SharedSkills, "daily-standup"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetSkill(ctx, SharedSkills, "daily-standup"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: err = %v; want ErrNotFound", err)
	}
}

// AC4.1, AC4.3, AC9.2: a bot's own skill is in its Claude Code folder, lists for that bot only,
// and hides the shared skill with the same id from it; deleting it leaves the shared one.
func TestABotsOwnSkillListsForItOnlyAndReplacesTheSharedOne(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	ana, bo := newTestBot(t, svc), newTestBot(t, svc)
	room, err := svc.CreateRoom(ctx, "Plan", "", []string{ana.ID, bo.ID})
	if err != nil {
		t.Fatal(err)
	}
	writes := []struct{ owner, name, description string }{
		{SharedSkills, "review", "Shared review."},
		{SharedSkills, "deploy", "Shared deploy."},
		{ana.ID, "review", "Ana's review."},
		{ana.ID, "notes", "Ana's notes."},
	}
	for _, w := range writes {
		if _, err := svc.WriteSkill(ctx, w.owner, w.name, w.description, "Do it."); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(svc.BotConfigDir(ana.ID), "skills", "notes", skillFile)); err != nil {
		t.Fatalf("Ana's own skill is not in Ana's Claude Code folder: %v", err)
	}
	shared := []Skill{
		{ID: "deploy", Name: "deploy", Description: "Shared deploy.", Layer: LayerShared},
		{ID: "review", Name: "review", Description: "Shared review.", Layer: LayerShared},
	}
	lists := []struct {
		chat string
		want []Skill
	}{
		{ana.ID, []Skill{
			{ID: "notes", Name: "notes", Description: "Ana's notes.", Layer: LayerBot},
			{ID: "review", Name: "review", Description: "Ana's review.", Layer: LayerBot},
			{ID: "deploy", Name: "deploy", Description: "Shared deploy.", Layer: LayerShared},
			{ID: "review", Name: "review", Description: "Shared review.", Layer: LayerShared, Replaced: true},
		}},
		{bo.ID, shared},
		{room.ID, shared},
		{SharedSkills, shared},
	}
	for _, l := range lists {
		if got, err := svc.ListSkills(ctx, l.chat); err != nil || !slices.Equal(got, l.want) {
			t.Errorf("ListSkills(%s) = %+v, %v; want %+v", l.chat, got, err, l.want)
		}
	}
	if _, err := svc.GetSkill(ctx, bo.ID, "notes"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Bo gets Ana's skill: err = %v; want ErrNotFound", err)
	}
	if err := svc.DeleteSkill(ctx, ana.ID, "review"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetSkill(ctx, ana.ID, "review"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after deleting Ana's review: err = %v; want ErrNotFound", err)
	}
	if got, err := svc.GetSkill(ctx, SharedSkills, "review"); err != nil || got.Description != "Shared review." {
		t.Fatalf("shared review after deleting Ana's = %+v, %v; want it kept", got, err)
	}
}

func TestOnlyABotHasSkillsOfItsOwn(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	room, err := svc.CreateRoom(ctx, "Plan", "", []string{bot.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.WriteSkill(ctx, room.ID, "notes", "Notes.", "Do it."); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a room's own skill: err = %v; want ErrInvalid", err)
	}
	if _, err := svc.WriteSkill(ctx, "missing", "notes", "Notes.", "Do it."); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown bot's skill: err = %v; want ErrNotFound", err)
	}
	if _, err := svc.ListSkills(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown bot's skills: err = %v; want ErrNotFound", err)
	}
	if got, err := svc.ListSkills(ctx, bot.ID); err != nil || len(got) != 0 {
		t.Fatalf("a new bot's skills = %+v, %v; want none", got, err)
	}
}

// Claude Code keeps the skills it syncs from the user's account in skills/synced of the bot's
// folder, so no own skill may take that name; a shared skill may.
func TestABotsOwnSkillCannotBeNamedSynced(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	synced := filepath.Join(svc.BotConfigDir(bot.ID), "skills", "synced", "bucket", "pdf", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(synced), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(synced, []byte("---\nname: pdf\ndescription: PDF.\n---\nRead it.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.WriteSkill(ctx, bot.ID, "synced", "Notes.", "Do it."); !errors.Is(err, ErrInvalid) {
		t.Fatalf("own skill synced: err = %v; want ErrInvalid", err)
	}
	if err := svc.DeleteSkill(ctx, bot.ID, "synced"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("delete own skill synced: err = %v; want ErrInvalid", err)
	}
	if _, err := os.Stat(synced); err != nil {
		t.Fatalf("Claude Code's synced skill after the calls: %v; want it kept", err)
	}
	if _, err := svc.WriteSkill(ctx, SharedSkills, "synced", "Notes.", "Do it."); err != nil {
		t.Fatalf("shared skill synced: %v; want it saved", err)
	}
}

func TestApprovalAlwaysCreatesGrantThatSkipsTheNextCard(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	events, stop := svc.Hub().Subscribe()
	defer stop()

	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, _, err := svc.RequestApproval(ctx, ApprovalRequest{BotID: bot.ID, TranscriptID: bot.ID, TurnID: "turn-1", Tool: "Bash", Input: json.RawMessage(`{"command":"ls"}`)})
		done <- result{ok, err}
	}()
	var cardID string
	for cardID == "" {
		e := <-events
		if e.Type == "entry" && e.Entry.Kind == KindApproval {
			cardID = e.Entry.ID
		}
	}
	if err := svc.ResolveApproval(ctx, cardID, DecisionAlways); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || !r.ok {
		t.Fatalf("approval result = %+v; want allowed", r)
	}
	if err := svc.ResolveApproval(ctx, cardID, DecisionDeny); !errors.Is(err, ErrApprovalClosed) {
		t.Fatalf("second resolve: err = %v; want ErrApprovalClosed", err)
	}
	ok, _, err := svc.RequestApproval(ctx, ApprovalRequest{BotID: bot.ID, TranscriptID: bot.ID, TurnID: "turn-2", Tool: "Bash", Input: json.RawMessage(`{}`)})
	if err != nil || !ok {
		t.Fatalf("granted tool: ok=%v err=%v; want allowed without a card", ok, err)
	}
}

func TestApprovalCardExpiresBeforeClaudeCodeAbortsTheToolCall(t *testing.T) {
	// Claude Code aborts an MCP tool call that sends nothing for 300 s, even
	// with MCP_TOOL_TIMEOUT set; the card must not stay clickable after that.
	if timeout := newApprovalWaiters().timeout; timeout <= 0 || timeout >= 300*time.Second {
		t.Fatalf("approval timeout = %v; want more than 0 and less than Claude Code's 300 s idle abort", timeout)
	}
}

func TestAnApprovalWithNoAnswerInTimeExpiresWithTheLimitCause(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	svc.approvals.timeout = time.Millisecond
	ok, reason, err := svc.RequestApproval(ctx, ApprovalRequest{BotID: bot.ID, TranscriptID: bot.ID, TurnID: "t", Tool: "Write", Input: json.RawMessage(`{}`)})
	if err != nil || ok {
		t.Fatalf("RequestApproval = %v, %q, %v; want not allowed, no error", ok, reason, err)
	}
	if body := lastApproval(t, svc, bot.ID); body.Status != "expired" || body.Expiry != ExpiryLimit {
		t.Fatalf("approval card = %+v; want status expired, expiry %q", body, ExpiryLimit)
	}
}

func lastApproval(t *testing.T, svc *Service, transcript string) approvalBody {
	t.Helper()
	entries, err := svc.Entries(context.Background(), transcript, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var body approvalBody
	if err := json.Unmarshal(entries[len(entries)-1].Body, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestADecisionThatWinsTheRaceWithExpiryReachesTheWorker(t *testing.T) {
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	ctx, cancel := context.WithCancel(context.Background())
	events, stop := svc.Hub().Subscribe()
	defer stop()
	type result struct {
		ok     bool
		reason string
	}
	done := make(chan result, 1)
	go func() {
		ok, reason, _ := svc.RequestApproval(ctx, ApprovalRequest{BotID: bot.ID, TranscriptID: bot.ID, TurnID: "t", Tool: "Write", Input: json.RawMessage(`{}`)})
		done <- result{ok, reason}
	}()
	var cardID string
	for cardID == "" {
		if e := <-events; e.Type == "entry" && e.Entry.Kind == KindApproval {
			cardID = e.Entry.ID
		}
	}
	// The user's Allow takes the waiter, as ResolveApproval does, and the
	// request ends before the decision is sent.
	w, ok := svc.approvals.take(cardID)
	if !ok {
		t.Fatal("no waiter for the card")
	}
	cancel()
	select {
	case r := <-done:
		t.Fatalf("the request ended with %+v before the decision that won was sent", r)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := svc.UpdateEntry(context.Background(), cardID, approvalBody{Tool: "Write", Input: json.RawMessage(`{}`), Status: "allowed", Decision: DecisionOnce}); err != nil {
		t.Fatal(err)
	}
	w.ch <- DecisionOnce
	if r := <-done; !r.ok {
		t.Fatalf("worker got %+v; want allowed, as the card says", r)
	}
	card, err := svc.GetEntry(context.Background(), cardID)
	if err != nil {
		t.Fatal(err)
	}
	var body approvalBody
	if err := json.Unmarshal(card.Body, &body); err != nil || body.Status != "allowed" {
		t.Fatalf("card = %s; want allowed, as the worker got", card.Body)
	}
}

func TestApprovalDenyAndCancel(t *testing.T) {
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	ctx, cancel := context.WithCancel(context.Background())
	events, stop := svc.Hub().Subscribe()
	defer stop()

	done := make(chan bool, 1)
	go func() {
		ok, _, _ := svc.RequestApproval(ctx, ApprovalRequest{BotID: bot.ID, TranscriptID: bot.ID, TurnID: "t", Tool: "Write", Input: json.RawMessage(`{}`)})
		done <- ok
	}()
	for e := range events {
		if e.Type == "entry" && e.Entry.Kind == KindApproval {
			break
		}
	}
	cancel()
	if <-done {
		t.Fatal("cancelled approval returned allowed; want denied")
	}
	if body := lastApproval(t, svc, bot.ID); body.Status != "expired" || body.Expiry != ExpiryTurnEnded {
		t.Fatalf("approval card = %+v; want status expired, expiry %q", body, ExpiryTurnEnded)
	}
}

func TestAServerStopExpiresAWaitingApprovalAsARestart(t *testing.T) {
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	events, unsubscribe := svc.Hub().Subscribe()
	defer unsubscribe()
	server, stopServer := context.WithCancel(context.Background())
	work, endWork := svc.ServerContext(server)
	defer endWork()

	done := make(chan bool, 1)
	go func() {
		// The MCP library does not pass the server's cancel on to a tool call's context.
		ok, _, _ := svc.RequestApproval(context.Background(), ApprovalRequest{BotID: bot.ID, TranscriptID: bot.ID, TurnID: "t", Tool: "Write", Input: json.RawMessage(`{}`)})
		done <- ok
	}()
	for e := range events {
		if e.Type == "entry" && e.Entry.Kind == KindApproval {
			break
		}
	}
	stopServer()
	<-work.Done()
	if <-done {
		t.Fatal("approval at a server stop returned allowed; want denied")
	}
	if body := lastApproval(t, svc, bot.ID); body.Status != "expired" || body.Expiry != ExpiryRestart {
		t.Fatalf("approval card after a server stop = %+v; want status expired, expiry %q", body, ExpiryRestart)
	}
}

func TestExpireTurnApprovalsEndsPendingCardsOfThatTurnOnly(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	events, stop := svc.Hub().Subscribe()
	defer stop()

	results := make(chan string, 2)
	for _, turn := range []string{"stopped-turn", "live-turn"} {
		go func(turn string) {
			ok, _, err := svc.RequestApproval(ctx, ApprovalRequest{BotID: bot.ID, TranscriptID: bot.ID, TurnID: turn, Tool: "Bash", Input: json.RawMessage(`{}`)})
			if err != nil {
				results <- "error"
				return
			}
			if ok {
				results <- turn + ":allowed"
			} else {
				results <- turn + ":denied"
			}
		}(turn)
	}
	cards := map[string]string{} // turn id -> card id
	for len(cards) < 2 {
		select {
		case e := <-events:
			if e.Type == "entry" && e.Entry.Kind == KindApproval {
				cards[e.Entry.TurnID] = e.Entry.ID
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("got approval cards %v after 5s; want 2", cards)
		}
	}
	svc.ExpireTurnApprovals("stopped-turn")
	if got := receive(t, results); got != "stopped-turn:denied" {
		t.Fatalf("first result = %q; want the stopped turn denied", got)
	}
	if err := svc.ResolveApproval(ctx, cards["live-turn"], DecisionOnce); err != nil {
		t.Fatalf("live turn's card should still be pending: %v", err)
	}
	if got := receive(t, results); got != "live-turn:allowed" {
		t.Fatalf("second result = %q; want the live turn allowed", got)
	}
	card, err := svc.GetEntry(ctx, cards["stopped-turn"])
	if err != nil {
		t.Fatal(err)
	}
	var body approvalBody
	if err := json.Unmarshal(card.Body, &body); err != nil || body.Status != "expired" || body.Expiry != ExpiryTurnEnded {
		t.Fatalf("stopped turn's card = %s; want status expired, expiry %q", card.Body, ExpiryTurnEnded)
	}
}

func receive(t *testing.T, results <-chan string) string {
	t.Helper()
	select {
	case got := <-results:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("no approval result after 5s")
		return ""
	}
}

func TestExpiringATurnWhileItsApprovalCardIsAddedEndsTheRequest(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	// The card's timestamp is read while the card is being added, before
	// anyone can see it: the turn stops at that moment.
	var expireOnce sync.Once
	svc.now = func() time.Time {
		expireOnce.Do(func() { svc.ExpireTurnApprovals("t1") })
		return time.Now()
	}

	done := make(chan bool, 1)
	go func() {
		ok, _, err := svc.RequestApproval(ctx, ApprovalRequest{BotID: bot.ID, TranscriptID: bot.ID, TurnID: "t1", Tool: "Bash", Input: json.RawMessage(`{}`)})
		done <- err == nil && !ok
	}()
	select {
	case denied := <-done:
		if !denied {
			t.Fatal("RequestApproval of the stopped turn did not return a denial")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RequestApproval still waits 5s after its turn was expired while the card was added")
	}
}

func TestRecoverAfterRestartClosesOpenCardsAndToolCalls(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	card, err := svc.AppendEntry(ctx, bot.ID, KindApproval, "t1", approvalBody{Tool: "Bash", Input: json.RawMessage(`{}`), Status: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	call, err := svc.AppendEntry(ctx, bot.ID, KindActivity, "t1", map[string]any{"tool": "Bash", "status": "running"})
	if err != nil {
		t.Fatal(err)
	}
	done, err := svc.AppendEntry(ctx, bot.ID, KindActivity, "t1", map[string]any{"tool": "Read", "status": "done"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RecoverAfterRestart(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{card.ID: "expired", call.ID: "error", done.ID: "done"} {
		e, err := svc.GetEntry(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(e.Body, &body)
		if body["status"] != want {
			t.Errorf("entry %s status = %v; want %s", e.Kind, body["status"], want)
		}
	}
	var body approvalBody
	if e, err := svc.GetEntry(ctx, card.ID); err != nil || json.Unmarshal(e.Body, &body) != nil || body.Expiry != ExpiryRestart {
		t.Fatalf("approval card after restart = %+v (err %v); want expiry %q", body, err, ExpiryRestart)
	}
}

func TestTheRestartNoticeOfATurnGoesToItsOwnChat(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	room, err := svc.CreateRoom(ctx, "Plan", "", []string{bot.ID})
	if err != nil {
		t.Fatal(err)
	}
	inRoom, err := svc.StartTaskTurn(ctx, bot.ID, room.ID, "in the room", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	alone, err := svc.StartTaskTurn(ctx, bot.ID, "", "in the bot's chat", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RecoverAfterRestart(ctx); err != nil {
		t.Fatal(err)
	}
	for chat, want := range map[string]string{room.ID: inRoom.ID, bot.ID: alone.ID} {
		var notices []string
		entries, err := svc.Entries(ctx, chat, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Kind == KindEvent && strings.Contains(string(e.Body), "The server restarted while this turn was running.") {
				notices = append(notices, e.TurnID)
			}
		}
		if !slices.Equal(notices, []string{want}) {
			t.Errorf("restart notices in chat %s = %v; want only turn %s's", chat, notices, want)
		}
	}
}

func TestWriteAndReplaceFactRejectBadTiersAndEmptyFacts(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	bot := newTestBot(t, svc)
	if _, err := svc.WriteFact(ctx, bot.ID, "", ScopeAgent, "", "A rule."); err != nil {
		t.Fatal(err)
	}
	if ms, _ := svc.Memories(ctx, bot.ID, ""); len(ms) != 1 || ms[0].Tier != TierLog {
		t.Fatalf("facts = %+v; want one fact in the default tier %q", ms, TierLog)
	}
	if _, err := svc.WriteFact(ctx, bot.ID, "", ScopeAgent, "forever", "Another rule."); !errors.Is(err, ErrInvalid) {
		t.Fatalf("WriteFact with tier forever: err = %v; want ErrInvalid", err)
	}
	for name, args := range map[string][3]string{
		"an unknown tier": {"forever", "A rule.", "A new rule."},
		"an empty old":    {"", " ", "A new rule."},
		"an empty fact":   {"", "A rule.", " "},
		"a missing old":   {"", "No such rule.", "A new rule."},
	} {
		if err := svc.ReplaceFact(ctx, bot.ID, "", ScopeAgent, args[0], args[1], args[2]); !errors.Is(err, ErrInvalid) {
			t.Errorf("ReplaceFact with %s: err = %v; want ErrInvalid", name, err)
		}
	}
	if err := svc.ReplaceFact(ctx, bot.ID, "", ScopeAgent, "", "A rule.", "A new rule."); err != nil {
		t.Fatal(err)
	}
	if ms, _ := svc.Memories(ctx, bot.ID, ""); len(ms) != 1 || ms[0].Fact != "A new rule." || ms[0].Tier != TierLog {
		t.Fatalf("facts after the replace = %+v; want only the new fact in tier %q", ms, TierLog)
	}
}

func TestApprovalOutsideATurnIsDeniedAtOnceUnlessGranted(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	ok, reason, err := svc.RequestApproval(ctx, ApprovalRequest{BotID: bot.ID, TranscriptID: bot.ID, Tool: "Bash", Input: json.RawMessage(`{}`)})
	if err != nil || ok || !strings.Contains(reason, "No turn is running") {
		t.Fatalf("approval with no turn = %v %q %v; want denied at once", ok, reason, err)
	}
	entries, err := svc.Entries(ctx, bot.ID, 0, 0)
	if err != nil || len(entries) != 0 {
		t.Fatalf("entries = %d, %v; want no approval card", len(entries), err)
	}
}

func TestARoutineCreatedBetweenTheLimitCheckAndTheInsertDoesNotPassTheLimit(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	for i := range maxRoutinesPerBot - 1 {
		if _, err := svc.CreateRoutine(ctx, bot.ID, fmt.Sprint("R", i), "Do it.", "0 8 * * *"); err != nil {
			t.Fatal(err)
		}
	}
	// Another create lands while this one runs: CreateRoutine reads the clock
	// once to check the schedule and again just before it stores the
	// routine, so the second read is where a concurrent insert can slip in
	// after a separate count would already have passed.
	clock, calls := svc.now, 0
	svc.now = func() time.Time {
		calls++
		if calls == 2 {
			if _, err := svc.sqlDB.ExecContext(ctx, `INSERT INTO routines (id, bot_id, name, prompt, schedule, enabled, created_at, updated_at) VALUES ('other', ?, 'Other', 'Do it.', '0 9 * * *', 1, 0, 0)`, bot.ID); err != nil {
				t.Fatal(err)
			}
		}
		return clock()
	}
	_, err := svc.CreateRoutine(ctx, bot.ID, "Last", "Do it.", "0 9 * * *")
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("create at the limit: err = %v; want the limit error", err)
	}
	got, err := svc.ListRoutines(ctx, bot.ID)
	if err != nil || len(got) != maxRoutinesPerBot {
		t.Fatalf("routines = %d, %v; want %d: the create passed the limit with the concurrent one", len(got), err, maxRoutinesPerBot)
	}
}

// A chat opens on its newest entries and loads older ones page by page, in
// chat order, until a short page reaches its first entry.
func TestEntryWindowPagesFromTheNewestToTheFirstEntry(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	other := newTestBot(t, svc)
	for i := range 5 {
		if _, err := svc.AppendEntry(ctx, bot.ID, KindEvent, "", map[string]string{"text": fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.AppendEntry(ctx, other.ID, KindEvent, "", map[string]string{"text": "other"}); err != nil {
		t.Fatal(err)
	}
	all, err := svc.Entries(ctx, bot.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	seqs := func(es []Entry) []int64 {
		out := []int64{}
		for _, e := range es {
			out = append(out, e.Seq)
		}
		return out
	}
	n := len(all)
	newest, err := svc.EntryWindow(ctx, bot.ID, 0, 2)
	if err != nil || !slices.Equal(seqs(newest), seqs(all[n-2:])) {
		t.Fatalf("newest 2 = %v, %v; want %v", seqs(newest), err, seqs(all[n-2:]))
	}
	older, err := svc.EntryWindow(ctx, bot.ID, newest[0].Seq, 2)
	if err != nil || !slices.Equal(seqs(older), seqs(all[n-4:n-2])) {
		t.Fatalf("the 2 before %d = %v, %v; want %v", newest[0].Seq, seqs(older), err, seqs(all[n-4:n-2]))
	}
	first, err := svc.EntryWindow(ctx, bot.ID, all[1].Seq, 2)
	if err != nil || !slices.Equal(seqs(first), seqs(all[:1])) {
		t.Fatalf("the page before the second entry = %v, %v; want only the first", seqs(first), err)
	}
	for _, limit := range []int{0, -1, MaxEntryWindow + 1} {
		if _, err := svc.EntryWindow(ctx, bot.ID, 0, limit); !errors.Is(err, ErrInvalid) {
			t.Errorf("limit %d: err = %v; want ErrInvalid", limit, err)
		}
	}
	if got, err := svc.EntryWindow(ctx, bot.ID, 0, 1); err != nil || len(got) != 1 || got[0].ID != all[n-1].ID {
		t.Fatalf("limit 1 = %v, %v; want the newest entry", seqs(got), err)
	}
	if got, err := svc.EntryWindow(ctx, bot.ID, 0, MaxEntryWindow); err != nil || len(got) != n {
		t.Fatalf("limit %d = %d entries, %v; want all %d", MaxEntryWindow, len(got), err, n)
	}
}

func TestARequeuedTurnIsQueuedAgainWithNoStartAndOnlyARunningOne(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	bot, err := svc.CreateBot(ctx, "Ana", "")
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := svc.SubmitUserMessage(ctx, bot.ID, "hi", "n1")
	if err != nil {
		t.Fatal(err)
	}
	status := func() (string, bool) {
		t.Helper()
		var s string
		var started sql.NullInt64
		if err := svc.sqlDB.QueryRowContext(ctx, `SELECT status, started_at FROM turns WHERE id = ?`, id).Scan(&s, &started); err != nil {
			t.Fatal(err)
		}
		return s, started.Valid
	}
	if ok, err := svc.StartTurn(ctx, id); !ok || err != nil {
		t.Fatalf("start = %v, %v", ok, err)
	}
	if err := svc.RequeueTurn(ctx, id); err != nil {
		t.Fatal(err)
	}
	if s, started := status(); s != "queued" || started {
		t.Fatalf("after requeue: status %q, started %v; want queued with no start", s, started)
	}
	if err := svc.FinishTurn(ctx, id, "done", ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.RequeueTurn(ctx, id); err != nil {
		t.Fatal(err)
	}
	if s, _ := status(); s != "done" {
		t.Fatalf("requeue of a finished turn: status %q; want done", s)
	}
	svc.sqlDB.Close()
	if err := svc.RequeueTurn(ctx, id); err == nil || !strings.Contains(err.Error(), id) {
		t.Fatalf("requeue on a closed database: err = %v; want an error naming %s", err, id)
	}
}

// userEntries counts the user's messages in chat id.
func userEntries(t *testing.T, svc *Service, id string) int {
	t.Helper()
	entries, err := svc.Entries(context.Background(), id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.Kind == KindUser {
			n++
		}
	}
	return n
}

// #21: a send that another request with the same nonce beats between its check and its
// insert is that request's duplicate, never an error. A trigger plays the other request: it
// stores a turn with the nonce just before this one's insert.
func TestASendThatLosesTheRaceForItsNonceIsADuplicate(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	if _, err := svc.sqlDB.ExecContext(ctx, `CREATE TRIGGER other_request BEFORE INSERT ON turns
		WHEN NEW.client_nonce = 'n1' AND NEW.id != 'other'
		BEGIN
			INSERT INTO turns (id, bot_id, source, client_nonce, prompt, status, room_id, created_at)
			VALUES ('other', NEW.bot_id, 'user', 'n1', NEW.prompt, 'queued', '', NEW.created_at);
		END`); err != nil {
		t.Fatal(err)
	}
	id, dup, err := svc.SubmitUserMessage(ctx, bot.ID, "hello", "n1")
	if err != nil || !dup || id != "other" {
		t.Fatalf("send = %q, %v, %v; want the other request's turn as a duplicate", id, dup, err)
	}
	if n := userEntries(t, svc, bot.ID); n != 0 {
		t.Fatalf("user entries = %d; want none from the losing send", n)
	}
}

// A nonce sent again with other text is refused: the server keeps the first message and says
// so, instead of answering "duplicate" for a message it never stored.
func TestANonceSentAgainWithOtherTextIsRefused(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	if _, _, err := svc.SubmitUserMessage(ctx, bot.ID, "hello", "n1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.SubmitUserMessage(ctx, bot.ID, "hello, edited", "n1"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "n1") {
		t.Fatalf("other text with the same nonce: err = %v; want ErrConflict naming the nonce", err)
	}
	if n := userEntries(t, svc, bot.ID); n != 1 {
		t.Fatalf("user entries = %d; want 1", n)
	}
}

// A duplicate send with files keeps no second copy of them.
func TestADuplicateSendLeavesNoFiles(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("x", 32))
	if _, _, err := svc.SubmitUserMessage(ctx, bot.ID, "look", "n1", Upload{Data: png}); err != nil {
		t.Fatal(err)
	}
	if _, dup, err := svc.SubmitUserMessage(ctx, bot.ID, "look", "n1", Upload{Data: png}); err != nil || !dup {
		t.Fatalf("again = %v, %v; want a duplicate", dup, err)
	}
	files, err := os.ReadDir(svc.MediaDir())
	if err != nil || len(files) != 1 {
		t.Fatalf("media files = %d (%v); want the first send's 1", len(files), err)
	}
}

// routineRuns lists the statuses of routine id's turns, oldest first, with their errors.
func routineRuns(t *testing.T, svc *Service, id string) []string {
	t.Helper()
	rows, err := svc.sqlDB.QueryContext(context.Background(), `SELECT t.status, t.error FROM turns t JOIN routine_turns rt ON rt.turn_id = t.id WHERE rt.routine_id = ? ORDER BY t.created_at, t.rowid`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var status, msg string
		if err := rows.Scan(&status, &msg); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSuffix(status+": "+msg, ": "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// #12: a routine whose run still waits in the queue, behind a busy bot or a usage limit,
// queues no second run when it fires again; its next run still moves forward.
func TestARoutineWhoseRunWaitsQueuesNoSecondRun(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	start := time.Date(2026, 11, 6, 7, 59, 0, 0, time.UTC)
	at := start
	svc.now = func() time.Time { return at }
	bot := newTestBot(t, svc)
	r, err := svc.CreateRoutine(ctx, bot.ID, "Check", "Check the build.", "0 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{1, 0, 0} {
		at = start.Add(time.Duration(i)*time.Hour + 2*time.Minute)
		select {
		case <-svc.TurnsReady():
		default:
		}
		if n, err := svc.FireDueRoutines(ctx); err != nil || n != want {
			t.Fatalf("fire %d: n=%d err=%v; want %d", i+1, n, err, want)
		}
		select {
		case <-svc.TurnsReady():
			if want == 0 {
				t.Fatalf("fire %d queued nothing but woke the runner", i+1)
			}
		default:
			if want == 1 {
				t.Fatalf("fire %d queued a run but didn't wake the runner", i+1)
			}
		}
		got, err := svc.GetRoutine(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if next := time.Date(2026, 11, 6, 9+i, 0, 0, 0, time.UTC).UnixMilli(); got.NextRunAt == nil || *got.NextRunAt != next {
			t.Fatalf("fire %d: next run %v; want %d", i+1, got.NextRunAt, next)
		}
		if got.LastRunAt == nil || *got.LastRunAt != start.Add(2*time.Minute).UnixMilli() {
			t.Fatalf("fire %d: last run %v; want the first fire's", i+1, got.LastRunAt)
		}
	}
	if runs := routineRuns(t, svc, r.ID); !slices.Equal(runs, []string{"queued"}) {
		t.Fatalf("runs = %v; want one queued", runs)
	}
	var run string
	if err := svc.sqlDB.QueryRowContext(ctx, `SELECT turn_id FROM routine_turns WHERE routine_id = ?`, r.ID).Scan(&run); err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.StartTurn(ctx, run); !ok || err != nil {
		t.Fatalf("start the run = %v, %v", ok, err)
	}
	at = start.Add(3*time.Hour + 2*time.Minute)
	if n, err := svc.FireDueRoutines(ctx); err != nil || n != 1 {
		t.Fatalf("fire while the run runs: n=%d err=%v; want 1", n, err)
	}
	if runs := routineRuns(t, svc, r.ID); !slices.Equal(runs, []string{"running", "queued"}) {
		t.Fatalf("runs = %v; want the running one and a new queued one", runs)
	}
}

// #12: changing or deleting a routine ends its queued runs, the on-demand ones too, and only
// its own.
func TestChangingOrDeletingARoutineEndsItsQueuedRuns(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	at := time.Date(2026, 11, 6, 8, 2, 0, 0, time.UTC)
	svc.now = func() time.Time { return at }
	bot := newTestBot(t, svc)
	r, err := svc.CreateRoutine(ctx, bot.ID, "Check", "Check the build.", "0 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.CreateRoutine(ctx, bot.ID, "Other", "Other work.", "0 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{r.ID, r.ID, other.ID} {
		if _, err := svc.RunRoutineNow(ctx, id, "", 0); err != nil {
			t.Fatal(err)
		}
	}
	if runs := routineRuns(t, svc, r.ID); !slices.Equal(runs, []string{"queued", "queued"}) {
		t.Fatalf("runs = %v; want two queued on-demand runs", runs)
	}
	paused := false
	if _, err := svc.UpdateRoutine(ctx, r.ID, RoutinePatch{Enabled: &paused}, ""); err != nil {
		t.Fatal(err)
	}
	if runs := routineRuns(t, svc, r.ID); !slices.Equal(runs, []string{"interrupted: the routine changed", "interrupted: the routine changed"}) {
		t.Fatalf("runs after a pause = %v; want both ended", runs)
	}
	if _, err := svc.RunRoutineNow(ctx, r.ID, "", 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteRoutine(ctx, r.ID, ""); err != nil {
		t.Fatal(err)
	}
	if runs := routineRuns(t, svc, r.ID); len(runs) != 3 || runs[2] != "interrupted: the routine was deleted" {
		t.Fatalf("runs after the delete = %v; want the last one ended", runs)
	}
	if runs := routineRuns(t, svc, other.ID); !slices.Equal(runs, []string{"queued"}) {
		t.Fatalf("the other routine's runs = %v; want its run still queued", runs)
	}
}

// #25: dispatch reads the queue a page at a time, the leads' board turns first, each kind in
// queue order.
func TestQueuedTurnsPageReadsLeadsTurnsApartInQueueOrder(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	bot := newTestBot(t, svc)
	drainQueue(t, svc)
	ids := map[string]string{}
	for _, tr := range []struct{ name, role string }{{"chat1", ""}, {"retro", RoleRetro}, {"work", RoleWork}, {"plan", RoleLead}, {"chat2", ""}, {"review", RoleReview}} {
		id, err := svc.queueTurn(ctx, svc.q, Turn{BotID: bot.ID, Source: SourceSystem, Prompt: tr.name, BoardRole: tr.role})
		if err != nil {
			t.Fatal(err)
		}
		ids[id] = tr.name
	}
	page := func(leads bool, skip, n int) []string {
		t.Helper()
		turns, err := svc.QueuedTurnsPage(ctx, leads, skip, n)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, tr := range turns {
			out = append(out, ids[tr.ID])
		}
		return out
	}
	if got := page(true, 0, 10); !slices.Equal(got, []string{"retro", "plan"}) {
		t.Fatalf("leads = %v; want retro, plan", got)
	}
	if got := page(false, 0, 10); !slices.Equal(got, []string{"chat1", "work", "chat2", "review"}) {
		t.Fatalf("others = %v", got)
	}
	if got := page(false, 1, 2); !slices.Equal(got, []string{"work", "chat2"}) {
		t.Fatalf("others, skip 1, page 2 = %v; want work, chat2", got)
	}
}
