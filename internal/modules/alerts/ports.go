package alerts

import (
	"context"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// Issue is what the engine needs to know about an issue.
type Issue struct {
	ID, ProjectID, ShortID int64
	ProjectSlug            string
	ProjectName            string
	Title, Culprit, Level  string
	Status                 string // unresolved | resolved | ignored
	AssigneeUserID         int64  // 0 = none
	TimesSeen, UserCount   int64
	FirstSeen, LastSeen    time.Time
}

// ShortIDText is the displayed short id, e.g. WEB-SHOP-142.
func (i Issue) ShortIDText() string { return upper(i.ProjectSlug) + "-" + itoa(i.ShortID) }

// IssueCount is an issue with a count (events in a window, or affected users).
type IssueCount struct {
	IssueID int64
	Count   int64
}

// IssueFacts is the read port onto issues (owned by errortracker). The SQLite adapter is issuesql.New.
type IssueFacts interface {
	// Issue returns the issue; ErrNotFound when it is gone.
	Issue(ctx context.Context, id int64) (Issue, error)
	// HasTag reports whether the issue has seen key with any of values.
	HasTag(ctx context.Context, issueID int64, key string, values []string) (bool, error)
	Watchers(ctx context.Context, issueID int64) ([]int64, error)
	// Owners are the users the project's ownership rules assign to.
	Owners(ctx context.Context, projectID int64) ([]int64, error)
	// FrequentIssues: unresolved issues of the project with at least threshold events in hourly buckets
	// starting at or after since.
	FrequentIssues(ctx context.Context, projectID int64, since time.Time, threshold int64) ([]IssueCount, error)
	// IssuesWithUsers: unresolved issues of the project seen since activeSince with at least threshold users.
	IssuesWithUsers(ctx context.Context, projectID int64, activeSince time.Time, threshold int64) ([]IssueCount, error)
}

// Notifier is the notifications service port (*notifications.Service).
type Notifier interface {
	// NotifyTx queues deliveries inside the engine's transaction; Wake after commit.
	NotifyTx(ctx context.Context, tx bun.Tx, n notifications.Notification) ([]int64, error)
	Wake()
	SendTest(ctx context.Context, a activity.Actor, channelID int64) (notifications.Delivery, error)
	ListDeliveries(ctx context.Context, f notifications.DeliveryFilter) ([]notifications.Delivery, error)
	ChannelsExist(ctx context.Context, ids []int64) (missing []int64, err error)
}

// OrgSettings gives the organisation's default alert throttle (identity.Org.AlertThrottleSeconds).
type OrgSettings interface {
	AlertThrottle(ctx context.Context) (time.Duration, error)
}

// ThrottleFunc adapts a function to OrgSettings.
type ThrottleFunc func(ctx context.Context) (time.Duration, error)

// AlertThrottle implements OrgSettings.
func (f ThrottleFunc) AlertThrottle(ctx context.Context) (time.Duration, error) { return f(ctx) }
