package errortracker

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/platform/registry"
)

// IssueReader is the read side of issues and events the management API needs (task 5.4): one issue by id or
// by short id (following merge redirects), the events of an issue (paged, newest first), one event with its
// payload, the latest event and per-project issue stats. It only reads (the read pool). It is a per-engine
// adapter (CLAUDE.md rule 5); the SQLite one is errortracker/sqlitestore.
type IssueReader interface {
	// Issue returns one issue, or ErrNotFound.
	Issue(ctx context.Context, id int64) (IssueDetail, error)
	// IssueByShortID resolves a short id (project slug + number, as in WEB-SHOP-142). When the short id
	// belonged to an issue that was merged into another one, the target is returned and redirected is true.
	IssueByShortID(ctx context.Context, projectSlug string, shortID int64) (iss IssueDetail, redirected bool, err error)
	// Events returns one page of an issue's events, newest first (occurred_at, then id). cursor is
	// EventPage.Next of the previous page ("" = first page); limit <= 0 is DefaultEventLimit, at most
	// MaxEventLimit.
	Events(ctx context.Context, issueID int64, limit int, cursor string) (EventPage, error)
	// Event returns one event of an issue by its SDK event id (32 hex digits) with the payload, or
	// ErrNotFound.
	Event(ctx context.Context, issueID int64, eventID string) (EventDetail, error)
	// LatestEvent returns the issue's newest event with the payload, or ErrNotFound.
	LatestEvent(ctx context.Context, issueID int64) (EventDetail, error)
	// ProjectStats returns unresolved issue counts and the last time an issue was seen, by project id.
	// Projects without issues are absent.
	ProjectStats(ctx context.Context) (map[int64]ProjectStats, error)
}

// Read errors.
var (
	ErrNotFound      = errors.New("errortracker: not found")
	ErrInvalidCursor = errors.New("errortracker: invalid cursor")
)

// Event page limits.
const (
	DefaultEventLimit = 50
	MaxEventLimit     = 100
)

// IssueDetail is one issue with everything the issue page shows.
type IssueDetail struct {
	ID                   int64
	ProjectID            int64
	ProjectSlug          string
	ShortID              int64
	Type                 string // error | default
	Title                string
	Culprit              string
	Level                string
	Platform             string
	Metadata             json.RawMessage // JSON object
	Status               string          // unresolved | resolved | ignored
	Resolution           string          // now | in_release | in_next_release; "" unless resolved
	ResolvedInRelease    string          // release version, "" = none
	ResolvedAt           *time.Time
	RegressedAt          *time.Time
	FirstSeen            time.Time
	LastSeen             time.Time
	TimesSeen            int64
	UserCount            int64
	FirstRelease         string // version, "" = none
	AssigneeUserID       int64  // 0 = unassigned
	IgnoreUntil          *time.Time
	IgnoreUntilTimesSeen int64 // 0 = none
	IgnoreUntilUserCount int64 // 0 = none
	UpdatedAt            time.Time
}

// ShortName is the display id, e.g. WEB-SHOP-142.
func (i IssueDetail) ShortName() string { return shortName(i.ProjectSlug, i.ShortID) }

func shortName(slug string, n int64) string {
	return strings.ToUpper(slug) + "-" + strconv.FormatInt(n, 10)
}

// EventSummary is one row of an issue's event list.
type EventSummary struct {
	EventID     string // 32 hex
	IssueID     int64
	ProjectID   int64
	ReceivedAt  time.Time
	OccurredAt  time.Time
	Level       string
	Platform    string
	Release     string // "" = none
	Environment string // "" = none
	Handled     bool
	Title       string
	Culprit     string
	PayloadSize int64
}

// EventDetail is one event with its stored payload (scrubbed, decompressed JSON).
type EventDetail struct {
	EventSummary
	Payload json.RawMessage
}

// EventPage is one page of events. Next is the cursor of the following page ("" at the end).
type EventPage struct {
	Events []EventSummary
	Next   string
}

// ProjectStats are the issue counters of one project.
type ProjectStats struct {
	Unresolved int64
	LastSeen   *time.Time // newest last_seen of any issue; nil = no issues
}

// ReaderConfig is what an IssueReader factory gets. DB is the engine handle (for SQLite *db.DB).
type ReaderConfig struct {
	DB any
}

// ReaderDrivers holds the IssueReader adapters by engine name. wire.go:
//
//	import _ "github.com/ketanip/telltale/internal/modules/errortracker/sqlitestore"
//	r, err := errortracker.ReaderDrivers.Open(db.Engine, errortracker.ReaderConfig{DB: d})
var ReaderDrivers = registry.New[IssueReader, ReaderConfig]("issue reader")
