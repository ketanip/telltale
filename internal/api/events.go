package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
)

// EventSummary is one row of an issue's event list.
type EventSummary struct {
	EventID     string    `json:"event_id" doc:"The SDK's event id (32 hex digits)."`
	IssueID     int64     `json:"issue_id"`
	ProjectID   int64     `json:"project_id"`
	ReceivedAt  time.Time `json:"received_at"`
	OccurredAt  time.Time `json:"occurred_at"`
	Level       string    `json:"level"`
	Platform    string    `json:"platform"`
	Release     string    `json:"release,omitempty"`
	Environment string    `json:"environment,omitempty"`
	Handled     bool      `json:"handled"`
	Title       string    `json:"title"`
	Culprit     string    `json:"culprit"`
	PayloadSize int64     `json:"payload_size"`
}

func eventSummary(e errortracker.EventSummary) EventSummary {
	return EventSummary{EventID: e.EventID, IssueID: e.IssueID, ProjectID: e.ProjectID, ReceivedAt: e.ReceivedAt,
		OccurredAt: e.OccurredAt, Level: e.Level, Platform: e.Platform, Release: e.Release, Environment: e.Environment,
		Handled: e.Handled, Title: e.Title, Culprit: e.Culprit, PayloadSize: e.PayloadSize}
}

// Event is one event with its full stored payload.
type Event struct {
	EventSummary
	Payload json.RawMessage `json:"payload" doc:"The event as stored (after scrubbing), Sentry event JSON."`
}

type eventsIn struct {
	Issue  string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Cursor string `query:"cursor" doc:"next_cursor of the previous page."`
	Limit  int    `query:"limit" minimum:"0" maximum:"100" doc:"Page size, default 50."`
}

type eventsOut struct {
	Body struct {
		Events     []EventSummary `json:"events"`
		NextCursor string         `json:"next_cursor,omitempty"`
	}
}

type eventIn struct {
	Issue   string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	EventID string `path:"event_id" doc:"32 hex digits (dashes allowed)"`
}

type eventOut struct{ Body Event }

type timelineIn struct {
	Issue  string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Cursor string `query:"cursor"`
	Limit  int    `query:"limit" minimum:"0" maximum:"500"`
}

func (a *API) registerEvents() {
	t := tagEvents
	er := tokens.ScopeEventsRead
	reg(a, op{id: "list-issue-events", method: http.MethodGet, path: "/issues/{issue}/events", tag: t, acc: read(er),
		summary: "List an issue's events, newest first", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.listEvents)
	reg(a, op{id: "get-latest-event", method: http.MethodGet, path: "/issues/{issue}/events/latest", tag: t, acc: read(er),
		summary: "Get an issue's newest event with its payload", errs: []int{http.StatusNotFound}}, a.latestEvent)
	reg(a, op{id: "get-event", method: http.MethodGet, path: "/issues/{issue}/events/{event_id}", tag: t, acc: read(er),
		summary: "Get one event of an issue with its payload", errs: []int{http.StatusNotFound}}, a.getEvent)
	reg(a, op{id: "list-issue-activity", method: http.MethodGet, path: "/issues/{issue}/activity", tag: tagIssues,
		acc: read(tokens.ScopeIssuesRead), summary: "An issue's timeline: every change, newest first, with who made it",
		errs: []int{http.StatusNotFound}}, a.issueTimeline)
}

func (a *API) listEvents(ctx context.Context, in *eventsIn) (*eventsOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	page, err := a.d.Issues.Events(ctx, id, in.Limit, in.Cursor)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &eventsOut{}
	out.Body.Events = make([]EventSummary, 0, len(page.Events))
	for _, e := range page.Events {
		out.Body.Events = append(out.Body.Events, eventSummary(e))
	}
	out.Body.NextCursor = page.Next
	return out, nil
}

func (a *API) latestEvent(ctx context.Context, in *issueRefIn) (*eventOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	e, err := a.d.Issues.LatestEvent(ctx, id)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &eventOut{Body: Event{EventSummary: eventSummary(e.EventSummary), Payload: e.Payload}}, nil
}

func (a *API) getEvent(ctx context.Context, in *eventIn) (*eventOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	e, err := a.d.Issues.Event(ctx, id, in.EventID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &eventOut{Body: Event{EventSummary: eventSummary(e.EventSummary), Payload: e.Payload}}, nil
}

func (a *API) issueTimeline(ctx context.Context, in *timelineIn) (*activityOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	page, err := a.d.Activity.Timeline(ctx, "issue", id, in.Limit, in.Cursor)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return activityPage(page), nil
}
