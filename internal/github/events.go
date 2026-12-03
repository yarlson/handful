package github

import (
	"strconv"
	"time"
)

// The kinds of events that Handful reads; Event.Kind is "" for every other event.
const (
	KindPullRequest = "pull_request"
	KindIssue       = "issue"
	KindRelease     = "release"
)

var kindOfType = map[string]string{
	"PullRequestEvent": KindPullRequest,
	"IssuesEvent":      KindIssue,
	"ReleaseEvent":     KindRelease,
}

// Event is one event of a repository's events. Item is set when Kind is KindIssue, and
// Release when Kind is KindRelease.
type Event struct {
	ID        int64
	Kind      string
	Action    string
	Actor     string
	CreatedAt time.Time
	// Number is the pull request's or the issue's number.
	Number int64
	// Item is the issue of an issue event. It is nil for a pull request event, whose payload
	// holds little more than the number: read the pull request with PullRequest.
	Item    *Item
	Release *Release
}

// Item is a pull request or an issue.
type Item struct {
	Number int64
	Title  string
	Body   string
	URL    string
	Author string
	Labels []string
	// Draft, Merged, Base and Head are set for pull requests only.
	Draft  bool
	Merged bool
	Base   string
	Head   string
}

// Release is a published release.
type Release struct {
	Tag    string
	Name   string
	Body   string
	URL    string
	Author string
}

type rawUser struct {
	Login string `json:"login"`
}

type rawItem struct {
	Number  int64   `json:"number"`
	Title   string  `json:"title"`
	Body    string  `json:"body"`
	HTMLURL string  `json:"html_url"`
	User    rawUser `json:"user"`
	Labels  []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Draft  bool `json:"draft"`
	Merged bool `json:"merged"`
	Base   struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Head struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

func (r rawItem) item() Item {
	it := Item{Number: r.Number, Title: r.Title, Body: r.Body, URL: r.HTMLURL, Author: r.User.Login, Draft: r.Draft, Merged: r.Merged, Base: r.Base.Ref, Head: r.Head.Ref}
	for _, l := range r.Labels {
		it.Labels = append(it.Labels, l.Name)
	}
	return it
}

type rawEvent struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Actor     rawUser   `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
	Payload   struct {
		Action  string   `json:"action"`
		Number  int64    `json:"number"`
		Issue   *rawItem `json:"issue"`
		Release *struct {
			TagName string  `json:"tag_name"`
			Name    string  `json:"name"`
			Body    string  `json:"body"`
			HTMLURL string  `json:"html_url"`
			Author  rawUser `json:"author"`
		} `json:"release"`
	} `json:"payload"`
}

// event returns the event of r; false when r has no numeric id.
func (r rawEvent) event() (Event, bool) {
	id, err := strconv.ParseInt(r.ID, 10, 64)
	if err != nil {
		return Event{}, false
	}
	p := r.Payload
	e := Event{ID: id, Kind: kindOfType[r.Type], Action: p.Action, Actor: r.Actor.Login, CreatedAt: r.CreatedAt, Number: p.Number}
	if e.Kind == KindIssue && p.Issue != nil {
		it := p.Issue.item()
		e.Item, e.Number = &it, it.Number
		return e, true
	}
	if e.Kind == KindRelease && p.Release != nil {
		rel := p.Release
		e.Release = &Release{Tag: rel.TagName, Name: rel.Name, Body: rel.Body, URL: rel.HTMLURL, Author: rel.Author.Login}
		return e, true
	}
	if e.Kind != KindPullRequest {
		// An issue or release event without its issue or release is not handled.
		e.Kind = ""
	}
	return e, true
}
