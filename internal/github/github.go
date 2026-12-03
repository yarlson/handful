// Package github reads a repository's events, its pull requests and the signed-in user from
// GitHub's REST API, with the token of the GitHub CLI login on the computer.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// API is the base URL of GitHub's REST API.
const API = "https://api.github.com"

const (
	// PageSize is the most events one page of a repository's events holds; GitHub keeps up
	// to MaxPages pages of them.
	PageSize = 100
	MaxPages = 3

	// DefaultPollInterval is the wait between polls when GitHub names none.
	DefaultPollInterval = time.Minute

	maxBody = 32 << 20
)

var (
	// ErrNoCLI means that the GitHub CLI program is not on the computer.
	ErrNoCLI = errors.New("GitHub CLI not found")
	// ErrSignedOut means that the GitHub CLI has no login, or GitHub refused its token.
	ErrSignedOut = errors.New("not signed in to the GitHub CLI")
	// ErrNoAccess means that GitHub refused the login access to a repository, or does not
	// show the login that it exists.
	ErrNoAccess = errors.New("the GitHub login can't read the repository")
)

// RateLimitError means that GitHub refused a request until Until.
type RateLimitError struct {
	Until time.Time
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("GitHub rate limit until %s", e.Until.Format(time.RFC3339))
}

// CLIToken returns a function that reads the token of the GitHub CLI login by running program
// ("gh") as "program auth token".
func CLIToken(program string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		path, err := exec.LookPath(program)
		if err != nil {
			return "", ErrNoCLI
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, path, "auth", "token").Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) && ctx.Err() == nil {
			return "", ErrSignedOut
		}
		if err != nil {
			return "", fmt.Errorf("run %s auth token: %w", program, err)
		}
		token := strings.TrimSpace(string(out))
		if token == "" {
			return "", ErrSignedOut
		}
		return token, nil
	}
}

// Client calls GitHub's REST API at base with the token that token returns.
type Client struct {
	base  string
	token func(context.Context) (string, error)
	now   func() time.Time
}

// New returns a client of the API at base, which reads its token with token.
func New(base string, token func(context.Context) (string, error), now func() time.Time) *Client {
	return &Client{base: strings.TrimSuffix(base, "/"), token: token, now: now}
}

// Session is a client with a token, read once for a series of requests. It is not kept
// between polls, so the token lives only as long as one poll.
type Session struct {
	c     *Client
	token string
}

// Open reads the token and returns a session that uses it.
func (c *Client) Open(ctx context.Context) (*Session, error) {
	token, err := c.token(ctx)
	if err != nil {
		return nil, err
	}
	return &Session{c: c, token: token}, nil
}

// Repo returns the full name of repository repo ("owner/name") as GitHub spells it.
func (s *Session) Repo(ctx context.Context, repo string) (string, error) {
	var out struct {
		FullName string `json:"full_name"`
	}
	if _, _, err := s.getJSON(ctx, "/repos/"+repo, "", &out); err != nil {
		return "", err
	}
	return out.FullName, nil
}

// Login returns the login of the token's user.
func (s *Session) Login(ctx context.Context) (string, error) {
	var out struct {
		Login string `json:"login"`
	}
	if _, _, err := s.getJSON(ctx, "/user", "", &out); err != nil {
		return "", err
	}
	return out.Login, nil
}

// PullRequest returns pull request number of repository repo.
func (s *Session) PullRequest(ctx context.Context, repo string, number int64) (Item, error) {
	var out rawItem
	if _, _, err := s.getJSON(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), "", &out); err != nil {
		return Item{}, err
	}
	return out.item(), nil
}

// Events is one page of a repository's events, newest first.
type Events struct {
	// NotModified is true when the events did not change since the request's ETag; then
	// List is empty.
	NotModified bool
	List        []Event
	ETag        string
	// PollInterval is the least time GitHub asks for before the next poll.
	PollInterval time.Duration
	// Date is GitHub's time of the answer; zero when the answer has no valid Date header.
	Date time.Time
}

// Events returns page page (from 1) of the events of repository repo. A non-empty etag asks
// GitHub to answer NotModified when the events did not change.
func (s *Session) Events(ctx context.Context, repo, etag string, page int) (Events, error) {
	path := fmt.Sprintf("/repos/%s/events?per_page=%d&page=%d", repo, PageSize, page)
	var raw []rawEvent
	header, notModified, err := s.getJSON(ctx, path, etag, &raw)
	if err != nil {
		return Events{}, err
	}
	out := Events{NotModified: notModified, ETag: header.Get("ETag"), PollInterval: DefaultPollInterval}
	if secs, err := strconv.Atoi(header.Get("X-Poll-Interval")); err == nil && secs > 0 {
		out.PollInterval = time.Duration(secs) * time.Second
	}
	if date, err := http.ParseTime(header.Get("Date")); err == nil {
		out.Date = date
	}
	for _, r := range raw {
		if e, ok := r.event(); ok {
			out.List = append(out.List, e)
		}
	}
	return out, nil
}

// getJSON reads path into out, and returns the answer's header. With etag, an answer that
// the resource did not change leaves out as it is, and notModified is true.
func (s *Session) getJSON(ctx context.Context, path, etag string, out any) (header http.Header, notModified bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.c.base+path, nil)
	if err != nil {
		return nil, false, fmt.Errorf("make a GitHub request for %s: %w", path, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "Bearer "+s.token)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("GET %s from GitHub: %w", path, err)
	}
	defer resp.Body.Close()
	if err := s.c.refusal(resp); err != nil {
		return nil, false, err
	}
	if resp.StatusCode == http.StatusNotModified {
		return resp.Header, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("GET %s from GitHub: status %d", path, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out); err != nil {
		return nil, false, fmt.Errorf("read GET %s from GitHub: %w", path, err)
	}
	return resp.Header, false, nil
}

// refusal returns the error of a response that refuses the request: a rate limit, a token
// that GitHub does not take, or a repository that the login cannot read.
func (c *Client) refusal(resp *http.Response) error {
	code := resp.StatusCode
	if code != http.StatusUnauthorized && code != http.StatusForbidden && code != http.StatusNotFound && code != http.StatusTooManyRequests {
		return nil
	}
	if until, ok := c.limitedUntil(resp.Header); ok {
		return &RateLimitError{Until: until}
	}
	switch code {
	case http.StatusUnauthorized:
		return ErrSignedOut
	case http.StatusTooManyRequests:
		return &RateLimitError{Until: c.now().Add(DefaultPollInterval)}
	}
	return ErrNoAccess
}

// limitedUntil reads when a rate limit ends from a response's headers: Retry-After in
// seconds, or X-RateLimit-Reset in Unix seconds once X-RateLimit-Remaining is 0.
func (c *Client) limitedUntil(h http.Header) (time.Time, bool) {
	if secs, err := strconv.Atoi(h.Get("Retry-After")); err == nil && secs >= 0 {
		return c.now().Add(time.Duration(secs) * time.Second), true
	}
	if h.Get("X-RateLimit-Remaining") != "0" {
		return time.Time{}, false
	}
	reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return c.now().Add(DefaultPollInterval), true
	}
	return time.Unix(reset, 0), true
}
