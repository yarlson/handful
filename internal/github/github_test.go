package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var clock = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

// session returns a session with token "tok" of a fake API that answers with handler.
func session(t *testing.T, handler http.HandlerFunc) *Session {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	token := func(context.Context) (string, error) { return "tok", nil }
	s, err := New(srv.URL+"/", token, func() time.Time { return clock }).Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// write writes body as the response of a test server.
func write(t *testing.T, w http.ResponseWriter, body string) {
	if _, err := io.WriteString(w, body); err != nil {
		t.Errorf("write the response: %v", err)
	}
}

const eventsPage = `[
  {"id": "305", "type": "PullRequestEvent", "actor": {"login": "ann"}, "created_at": "2026-12-03T08:59:00Z",
   "payload": {"action": "opened", "number": 12, "pull_request": {"number": 12}}},
  {"id": "304", "type": "IssuesEvent", "actor": {"login": "bob"}, "created_at": "2026-12-03T08:58:00Z",
   "payload": {"action": "labeled", "issue": {"number": 7, "title": "Crash", "body": "Steps", "html_url": "https://github.com/o/r/issues/7",
     "user": {"login": "cy"}, "labels": [{"name": "bug"}, {"name": "p1"}]}}},
  {"id": "303", "type": "ReleaseEvent", "actor": {"login": "dee"}, "created_at": "2026-12-03T08:57:00Z",
   "payload": {"action": "published", "release": {"tag_name": "v1.2.0", "name": "One two", "body": "Notes", "html_url": "https://github.com/o/r/releases/v1.2.0", "author": {"login": "dee"}}}},
  {"id": "302", "type": "PushEvent", "actor": {"login": "eve"}, "created_at": "2026-12-03T08:56:00Z", "payload": {}},
  {"id": "301", "type": "IssuesEvent", "actor": {"login": "eve"}, "created_at": "2026-12-03T08:55:00Z", "payload": {"action": "opened"}},
  {"id": "x", "type": "IssuesEvent", "actor": {"login": "eve"}, "created_at": "2026-12-03T08:54:00Z", "payload": {"action": "opened"}}
]`

func TestEventsReadsAPageWithTheTokenAndParsesTheEventsThatHandfulHandles(t *testing.T) {
	var got *http.Request
	s := session(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("ETag", `W/"abc"`)
		w.Header().Set("X-Poll-Interval", "90")
		w.Header().Set("Date", "Thu, 03 Dec 2026 09:00:05 GMT")
		write(t, w, eventsPage)
	})
	page, err := s.Events(t.Context(), "o/r", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/repos/o/r/events" || got.URL.RawQuery != "per_page=100&page=2" {
		t.Errorf("request = %s?%s, want /repos/o/r/events?per_page=100&page=2", got.URL.Path, got.URL.RawQuery)
	}
	for header, want := range map[string]string{"Authorization": "Bearer tok", "Accept": "application/vnd.github+json", "X-Github-Api-Version": "2022-11-28", "If-None-Match": ""} {
		if v := got.Header.Get(header); v != want {
			t.Errorf("header %s = %q, want %q", header, v, want)
		}
	}
	if page.NotModified || page.ETag != `W/"abc"` || page.PollInterval != 90*time.Second || !page.Date.Equal(clock.Add(5*time.Second)) {
		t.Errorf("page = notModified %v, etag %q, interval %v, date %v; want false, W/\"abc\", 1m30s, 09:00:05", page.NotModified, page.ETag, page.PollInterval, page.Date)
	}
	at := func(min int) time.Time { return time.Date(2026, 12, 3, 8, min, 0, 0, time.UTC) }
	want := []Event{
		{ID: 305, Kind: KindPullRequest, Action: "opened", Actor: "ann", CreatedAt: at(59), Number: 12},
		{
			ID: 304, Kind: KindIssue, Action: "labeled", Actor: "bob", CreatedAt: at(58), Number: 7,
			Item: &Item{Number: 7, Title: "Crash", Body: "Steps", URL: "https://github.com/o/r/issues/7", Author: "cy", Labels: []string{"bug", "p1"}},
		},
		{
			ID: 303, Kind: KindRelease, Action: "published", Actor: "dee", CreatedAt: at(57),
			Release: &Release{Tag: "v1.2.0", Name: "One two", Body: "Notes", URL: "https://github.com/o/r/releases/v1.2.0", Author: "dee"},
		},
		{ID: 302, Actor: "eve", CreatedAt: at(56)},
		{ID: 301, Action: "opened", Actor: "eve", CreatedAt: at(55)},
	}
	if !reflect.DeepEqual(page.List, want) {
		t.Errorf("events =\n%+v\nwant\n%+v", page.List, want)
	}
}

func TestEventsSendsTheETagAndReportsNotModified(t *testing.T) {
	var ifNoneMatch string
	s := session(t, func(w http.ResponseWriter, r *http.Request) {
		ifNoneMatch = r.Header.Get("If-None-Match")
		w.Header().Set("ETag", `W/"abc"`)
		w.WriteHeader(http.StatusNotModified)
	})
	page, err := s.Events(t.Context(), "o/r", `W/"abc"`, 1)
	if err != nil {
		t.Fatal(err)
	}
	if ifNoneMatch != `W/"abc"` {
		t.Errorf("If-None-Match = %q, want W/\"abc\"", ifNoneMatch)
	}
	if !page.NotModified || len(page.List) != 0 || page.PollInterval != DefaultPollInterval {
		t.Errorf("page = notModified %v, %d events, interval %v; want true, 0, %v", page.NotModified, len(page.List), page.PollInterval, DefaultPollInterval)
	}
}

func TestEventsKeepsTheDefaultIntervalForABadPollInterval(t *testing.T) {
	for _, header := range []string{"0", "-5", "soon"} {
		s := session(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Poll-Interval", header)
			write(t, w, `[]`)
		})
		page, err := s.Events(t.Context(), "o/r", "", 1)
		if err != nil {
			t.Fatal(err)
		}
		if page.PollInterval != DefaultPollInterval {
			t.Errorf("X-Poll-Interval %q: interval = %v, want %v", header, page.PollInterval, DefaultPollInterval)
		}
	}
}

func TestRefusalsNameTheirReason(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		headers map[string]string
		want    error
		until   time.Time
	}{
		{"retry after", http.StatusForbidden, map[string]string{"Retry-After": "120"}, nil, clock.Add(2 * time.Minute)},
		{"retry now", http.StatusForbidden, map[string]string{"Retry-After": "0"}, nil, clock},
		{"limit reset", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1796288400"}, nil, time.Unix(1796288400, 0)},
		{"limit without reset", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "later"}, nil, clock.Add(DefaultPollInterval)},
		{"too many", http.StatusTooManyRequests, nil, nil, clock.Add(DefaultPollInterval)},
		{"bad token", http.StatusUnauthorized, nil, ErrSignedOut, time.Time{}},
		{"forbidden", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "4999"}, ErrNoAccess, time.Time{}},
		{"not found", http.StatusNotFound, nil, ErrNoAccess, time.Time{}},
	}
	for _, c := range cases {
		s := session(t, func(w http.ResponseWriter, r *http.Request) {
			for k, v := range c.headers {
				w.Header().Set(k, v)
			}
			w.WriteHeader(c.status)
		})
		_, err := s.Events(t.Context(), "o/r", "", 1)
		var limit *RateLimitError
		switch {
		case c.want != nil && !errors.Is(err, c.want):
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		case c.want == nil && (!errors.As(err, &limit) || !limit.Until.Equal(c.until)):
			t.Errorf("%s: err = %v, want a rate limit until %v", c.name, err, c.until)
		}
	}
}

func TestOtherStatusesAndBadBodiesFailWithThePath(t *testing.T) {
	for status, body := range map[int]string{http.StatusInternalServerError: "", http.StatusOK: "{"} {
		s := session(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			write(t, w, body)
		})
		_, err := s.Events(t.Context(), "o/r", "", 1)
		if err == nil || !strings.Contains(err.Error(), "/repos/o/r/events") || strings.Contains(err.Error(), "tok") {
			t.Errorf("status %d: err = %v, want one that names the path and not the token", status, err)
		}
	}
}

func TestRepoLoginAndPullRequestRead(t *testing.T) {
	s := session(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r":
			write(t, w, `{"full_name": "Owner/Repo"}`)
		case "/user":
			write(t, w, `{"login": "me"}`)
		case "/repos/Owner/Repo/pulls/12":
			write(t, w, `{"number": 12, "title": "Fix", "body": "Why", "html_url": "https://github.com/Owner/Repo/pull/12",
			  "user": {"login": "ann"}, "labels": [{"name": "bug"}], "draft": true, "merged": true,
			  "base": {"ref": "main"}, "head": {"ref": "fix-1"}}`)
		default:
			http.NotFound(w, r)
		}
	})
	if repo, err := s.Repo(t.Context(), "o/r"); err != nil || repo != "Owner/Repo" {
		t.Errorf("Repo = %q, %v; want Owner/Repo", repo, err)
	}
	if login, err := s.Login(t.Context()); err != nil || login != "me" {
		t.Errorf("Login = %q, %v; want me", login, err)
	}
	it, err := s.PullRequest(t.Context(), "Owner/Repo", 12)
	want := Item{Number: 12, Title: "Fix", Body: "Why", URL: "https://github.com/Owner/Repo/pull/12", Author: "ann", Labels: []string{"bug"}, Draft: true, Merged: true, Base: "main", Head: "fix-1"}
	if err != nil || !reflect.DeepEqual(it, want) {
		t.Errorf("PullRequest = %+v, %v; want %+v", it, err, want)
	}
	if _, err := s.Repo(t.Context(), "o/gone"); !errors.Is(err, ErrNoAccess) {
		t.Errorf("Repo of a missing repository: err = %v, want ErrNoAccess", err)
	}
}

func TestOpenFailsWithTheTokenError(t *testing.T) {
	_, err := New(API, func(context.Context) (string, error) { return "", ErrSignedOut }, time.Now).Open(t.Context())
	if !errors.Is(err, ErrSignedOut) {
		t.Errorf("err = %v, want ErrSignedOut", err)
	}
}

// fakeCLI puts a program "gh" with script on an empty PATH.
func fakeCLI(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestCLITokenReadsTheLoginsToken(t *testing.T) {
	fakeCLI(t, `[ "$1 $2" = "auth token" ] || exit 9; echo "  gho_abc  "`)
	token, err := CLIToken("gh")(t.Context())
	if err != nil || token != "gho_abc" {
		t.Errorf("token = %q, %v; want gho_abc", token, err)
	}
}

func TestCLITokenNamesWhyThereIsNoToken(t *testing.T) {
	cases := map[string]struct {
		script string
		want   error
	}{
		"signed out": {"echo 'no oauth token' >&2; exit 1", ErrSignedOut},
		"no output":  {"exit 0", ErrSignedOut},
	}
	for name, c := range cases {
		fakeCLI(t, c.script)
		if _, err := CLIToken("gh")(t.Context()); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := CLIToken("gh")(t.Context()); !errors.Is(err, ErrNoCLI) {
		t.Errorf("no program: err = %v, want ErrNoCLI", err)
	}
}

func TestCLITokenThatTimesOutIsNotASignOut(t *testing.T) {
	fakeCLI(t, "exit 1")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := CLIToken("gh")(ctx)
	if err == nil || errors.Is(err, ErrSignedOut) {
		t.Errorf("err = %v, want a failure to run the program", err)
	}
}
