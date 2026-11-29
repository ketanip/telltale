package errortracker

import "time"

// Domain events published on the event bus after the batch that caused them has committed. Other
// modules (alerts, Phase 8) subscribe by topic name; they never import errortracker internals.

// Topic names.
const (
	TopicIssueCreated   = "errortracker.issue_created"
	TopicIssueRegressed = "errortracker.issue_regressed"
	TopicIssueUnsnoozed = "errortracker.issue_unsnoozed"
)

// IssueCreated: the first event of a new issue was stored.
type IssueCreated struct {
	IssueID   int64
	ProjectID int64
	ShortID   int64
	Type      string // error | default
	Title     string
	Culprit   string
	Level     string
	Platform  string
	Release   string // release of the first event; "" when none
	EventID   string // 32 hex, the first event
	FirstSeen time.Time
}

// IssueRegressed: a resolved issue received a new event and is unresolved again.
type IssueRegressed struct {
	IssueID            int64
	ProjectID          int64
	ShortID            int64
	Title              string
	PreviousResolution string // now | in_release | in_next_release
	Release            string // newest release among the events that caused it; "" when none
	EventID            string // 32 hex, one event that caused it
	RegressedAt        time.Time
}

// IssueUnsnoozed: an ignored issue met one of its snooze conditions and is unresolved again.
type IssueUnsnoozed struct {
	IssueID     int64
	ProjectID   int64
	ShortID     int64
	Title       string
	Reason      string // until | times_seen | user_count
	UnsnoozedAt time.Time
}

// EventName implements eventbus.Event.
func (IssueCreated) EventName() string { return TopicIssueCreated }

// EventName implements eventbus.Event.
func (IssueRegressed) EventName() string { return TopicIssueRegressed }

// EventName implements eventbus.Event.
func (IssueUnsnoozed) EventName() string { return TopicIssueUnsnoozed }
