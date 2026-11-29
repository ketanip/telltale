package ingest

// Ports of the ingest module (spec docs/specs/2026-11-29-ingest-protocol-design.md, section 12) and the
// work-unit / outcome types handed across them.
//
// # How the conformance runner observes ingest
//
// The runner (test/conformance, EXPECT_FORMAT.md) installs recording fakes behind two ports:
//
//   - Queue: TryEnqueue receives the work units of one envelope (all or nothing), at most once per request,
//     before the response is written. Every WorkUnit has Records(), which returns the extracted records as
//     flat maps keyed by the **record field names of spec section 7 / EXPECT_FORMAT.md section 3.5**
//     ("event_id", "exception.type", "frame.lineno", "contexts.trace.trace_id", "monitor_config.schedule.type",
//     ...). So subset matching is `rec[name]` per expected key. One record per unit, except
//     SessionAggregateItem, which yields one record per aggregate bucket (the "session_aggregates" list).
//   - OutcomeRecorder: RecordOutcomes is called exactly once per request whose envelope reached item
//     processing (status 200, or 429 from quotas / queue-full), before the response is written. It is not
//     called for requests rejected earlier (400/401/403/404/405/413/415 and the in-flight 429). The batch has
//     one Outcome per envelope item, in envelope order (Outcome.ItemIndex = 0, 1, ...), with Kind using the
//     expect.yml names: kept, dropped, filtered, rate_limited, sampled, invalid, too_large.
//
// # Record value types (Records() maps)
//
//	strings                         string
//	integers (lineno, seq, errors,  int64
//	  exceptions_count, ...)
//	floats (duration)               float64
//	booleans                        bool
//	time fields (timestamp,         time.Time (UTC)
//	  received, started)
//	tags                            map[string]string (derived tags included)
//	fingerprint                     []string
//	debug_ids                       []map[string]any, each {"code_file": string, "debug_id": string}
//	discarded (client reports)      []map[string]any, each {"reason": string, "category": string, "quantity": int64}
//	monitor_config.schedule.value   string for crontab, int64 for interval
//
// A field that is absent (or JSON null in the payload) is **not present** in the map, which is what
// `$absent` checks. Typed structs (EventRecord, CheckInRecord, ...) carry the same data for downstream
// processors; Records() is derived from them.

import (
	"context"
	"encoding/json"
	"time"
)

// ---------------------------------------------------------------------------------------------------------
// Ports
// ---------------------------------------------------------------------------------------------------------

// Clock is the time source (receive time, drift correction, quota windows). internal/platform/clock
// implements it; ingest never calls time.Now in its logic.
type Clock interface {
	Now() time.Time
}

// KeyResolver maps a DSN public key to its project and settings. Implemented by the projects module with
// an in-memory cache (positive entries refreshed on change events; unknown keys cached negative ~60 s).
type KeyResolver interface {
	// ResolveKey returns the key's settings. publicKey is already validated as 32 lowercase hex.
	// It returns ErrKeyNotFound when no such key exists. Any other error makes ingest answer 500.
	ResolveKey(ctx context.Context, publicKey string) (KeyInfo, error)
	// ProjectOrigins returns the allowed CORS origins of a project, for preflights and for responses sent
	// before a key was resolved. found=false for an unknown project id (ingest then behaves as for ["*"]).
	ProjectOrigins(ctx context.Context, projectID int64) (origins []string, found bool, err error)
}

// KeyInfo is what ingest needs to know about one public key and its project.
type KeyInfo struct {
	KeyID          int64
	ProjectID      int64
	KeyEnabled     bool
	ProjectEnabled bool // false when the project is disabled or archived
	// AllowedOrigins of the project (spec section 3). Empty is treated as ["*"].
	AllowedOrigins []string
	// KeyRateLimit is the per-key event limit set in the UI; nil means none.
	KeyRateLimit *RateLimitPolicy
	// DailyCap is the project's daily error cap (spike protection). nil means "use the telltale.yml
	// default" (Options.DefaultDailyCap); a pointer to 0 means no cap.
	DailyCap *int64
	// SpikeSampling turns automatic spike sampling on for the project (D15).
	SpikeSampling bool
	// FilterConfig is owned by the inbound filters (task 3.6); the pipeline passes it through untouched.
	FilterConfig any
}

// RateLimitPolicy is "Limit items per Window".
type RateLimitPolicy struct {
	Limit  int64
	Window time.Duration
}

// Queue is the single bounded in-memory ingest queue in front of the downstream processors (spec 10).
type Queue interface {
	// TryEnqueue enqueues all units or none of them. It must not block; false means the queue cannot take
	// them all (ingest then answers 429 back-pressure and refunds quota).
	TryEnqueue(units []WorkUnit) bool
}

// Quotas checks, consumes and refunds rate-limit quota (spec 8.3). The in-memory adapter lives in
// ingest/memquota and is opened through QuotaDrivers (internal/platform/registry). Implementations must be
// safe for concurrent use and pass ingest/quotatest.Run.
type Quotas interface {
	// Active returns the limits currently in force for the subject (key and project), for answering early
	// (all-category limits) and for dropping items of limited categories before they are parsed.
	Active(s QuotaSubject, now time.Time) []RateLimit
	// Consume tries to take one unit of quota for each item, in order. The result has one decision per
	// item. Items with category CategoryInternal are always allowed and consume nothing.
	Consume(s QuotaSubject, items []QuotaItem, now time.Time) []QuotaDecision
	// Refund gives back quota taken by an earlier Consume for these items (queue full). It is passed only
	// the items whose decision was Allowed (and not Sampled).
	Refund(s QuotaSubject, items []QuotaItem, now time.Time)
}

// QuotaSubject identifies whose quota is used and the limits configured for it.
type QuotaSubject struct {
	ProjectID     int64
	KeyID         int64
	KeyRateLimit  *RateLimitPolicy // per key, category error; nil = none
	DailyCap      int64            // project daily error cap, 0 = none (already resolved against the default)
	SpikeSampling bool
}

// QuotaItem is one item that wants quota.
type QuotaItem struct {
	Category    Category
	MonitorSlug string // check-ins only: the check-in limit is per monitor slug
}

// QuotaDecision is the result for one QuotaItem.
type QuotaDecision struct {
	Allowed bool       // quota consumed (or not needed)
	Sampled bool       // dropped by spike sampling: outcome "sampled", 200, no header
	Limit   *RateLimit // when neither allowed nor sampled: the limit that was hit
}

// RateLimit is an active limit as advertised in X-Sentry-Rate-Limits (spec 8.1).
type RateLimit struct {
	Categories []Category // empty = all categories
	Scope      Scope
	Reason     string // key_quota, project_quota, spike_protection, backpressure
	Until      time.Time
}

// Covers reports whether the limit applies to category c.
func (l RateLimit) Covers(c Category) bool {
	if len(l.Categories) == 0 {
		return true
	}
	for _, x := range l.Categories {
		if x == c {
			return true
		}
	}
	return false
}

// Scope of a rate limit.
type Scope string

// Scopes.
const (
	ScopeOrganization Scope = "organization"
	ScopeProject      Scope = "project"
	ScopeKey          Scope = "key"
)

// Rate-limit reason codes.
const (
	ReasonKeyQuota        = "key_quota"
	ReasonProjectQuota    = "project_quota"
	ReasonSpikeProtection = "spike_protection"
	ReasonBackpressure    = "backpressure"
)

// OutcomeRecorder receives the per-item outcomes of one envelope (usage view; ops implements it).
type OutcomeRecorder interface {
	RecordOutcomes(ctx context.Context, b OutcomeBatch)
}

// OutcomeBatch is everything that happened to one envelope's items.
type OutcomeBatch struct {
	ProjectID int64
	KeyID     int64
	Received  time.Time
	Status    int       // HTTP status answered
	Outcomes  []Outcome // one per item, envelope order
}

// Outcome is what happened to one item.
type Outcome struct {
	ItemIndex int         // 0-based position in the envelope
	ItemType  string      // item header type, as sent
	Category  Category    // data category (spec 5.4)
	Kind      OutcomeKind // expect.yml outcome name
	Reason    string      // filter name, rate-limit reason code or invalid reason; empty otherwise
}

// OutcomeKind names, exactly as in expect.yml.
type OutcomeKind string

// Outcome kinds.
const (
	OutcomeKept        OutcomeKind = "kept"
	OutcomeDropped     OutcomeKind = "dropped"
	OutcomeFiltered    OutcomeKind = "filtered"
	OutcomeRateLimited OutcomeKind = "rate_limited"
	OutcomeSampled     OutcomeKind = "sampled"
	OutcomeInvalid     OutcomeKind = "invalid"
	OutcomeTooLarge    OutcomeKind = "too_large"
)

// Invalid reasons (Outcome.Reason for OutcomeInvalid).
const (
	InvalidJSON           = "invalid_json"
	InvalidNotObject      = "not_object"
	InvalidTooDeep        = "too_deep"
	InvalidEmpty          = "empty_payload"
	InvalidDuplicateEvent = "duplicate_event"
	InvalidMissingField   = "missing_field"
	InvalidField          = "invalid_field"
	InvalidTimestamp      = "invalid_timestamp"
)

// ---------------------------------------------------------------------------------------------------------
// Pipeline hooks (filled by later tasks; no-op by default)
// ---------------------------------------------------------------------------------------------------------

// InboundFilter runs at step 10 on the normalised, unscrubbed event payload (task 3.6).
type InboundFilter interface {
	// FilterEvent returns the filter name and true when the event must be dropped as "filtered".
	FilterEvent(ctx context.Context, in FilterInput) (filter string, filtered bool)
}

// FilterInput is what a filter sees.
type FilterInput struct {
	Key       KeyInfo
	Event     map[string]any // normalised payload (spec 7.1), not yet scrubbed; must not be modified
	UserAgent string         // the HTTP request's User-Agent
}

// Scrubber runs at step 12, after IP inference, on every kept item's payload (task 3.8). It modifies the
// payload in place; records are extracted from the scrubbed payload afterwards.
type Scrubber interface {
	Scrub(ctx context.Context, in ScrubInput)
}

// ScrubInput is one payload to scrub.
type ScrubInput struct {
	Key     KeyInfo
	Type    ItemType       // event, check_in, session, sessions
	Payload map[string]any // normalised payload
}

// ---------------------------------------------------------------------------------------------------------
// Item types and data categories (spec 5.4)
// ---------------------------------------------------------------------------------------------------------

// ItemType is an envelope item header type.
type ItemType string

// Handled item types.
const (
	ItemEvent        ItemType = "event"
	ItemCheckIn      ItemType = "check_in"
	ItemSession      ItemType = "session"
	ItemSessions     ItemType = "sessions"
	ItemClientReport ItemType = "client_report"
)

// Category is a Sentry data category, as used in X-Sentry-Rate-Limits.
type Category string

// Data categories.
const (
	CategoryDefault      Category = "default"
	CategoryError        Category = "error"
	CategoryMonitor      Category = "monitor"
	CategorySession      Category = "session"
	CategoryInternal     Category = "internal"
	CategorySpan         Category = "span"
	CategoryTransaction  Category = "transaction"
	CategoryLogItem      Category = "log_item"
	CategoryTraceMetric  Category = "trace_metric"
	CategoryFeedback     Category = "feedback"
	CategoryUserReport   Category = "user_report_v2"
	CategoryAttachment   Category = "attachment"
	CategoryReplay       Category = "replay"
	CategoryProfile      Category = "profile"
	CategoryProfileChunk Category = "profile_chunk"
	CategoryMetricBucket Category = "metric_bucket"
)

// ---------------------------------------------------------------------------------------------------------
// Work units handed to Queue
// ---------------------------------------------------------------------------------------------------------

// WorkUnit is one kept item, ready for its downstream processor. Concrete types: *EventItem,
// *CheckInItem, *SessionItem, *SessionAggregateItem, *ClientReportItem.
type WorkUnit interface {
	Type() ItemType
	Meta() UnitMeta
	// Records returns the extracted record(s) keyed by spec section 7 record field names (see top of file).
	Records() []map[string]any
}

// UnitMeta is common to every work unit.
type UnitMeta struct {
	ProjectID    int64
	KeyID        int64
	Received     time.Time // server receive time
	ItemIndex    int       // 0-based position of the item in its envelope
	SentryClient string    // sentry_client from transport auth, for SDK self-monitoring; may be empty
}

// EventItem is a kept `event` item: the extracted record plus the scrubbed, normalised payload.
type EventItem struct {
	UnitMeta
	Record  EventRecord
	Payload json.RawMessage
}

// CheckInItem is a kept `check_in` item.
type CheckInItem struct {
	UnitMeta
	Record  CheckInRecord
	Payload json.RawMessage
}

// SessionItem is a kept `session` item.
type SessionItem struct {
	UnitMeta
	Record SessionRecord
}

// SessionAggregateItem is a kept `sessions` item: one record per kept aggregate bucket.
type SessionAggregateItem struct {
	UnitMeta
	Buckets []SessionAggregateRecord
}

// ClientReportItem is a kept `client_report` item.
type ClientReportItem struct {
	UnitMeta
	Record ClientReportRecord
}

func (u *EventItem) Type() ItemType            { return ItemEvent }
func (u *CheckInItem) Type() ItemType          { return ItemCheckIn }
func (u *SessionItem) Type() ItemType          { return ItemSession }
func (u *SessionAggregateItem) Type() ItemType { return ItemSessions }
func (u *ClientReportItem) Type() ItemType     { return ItemClientReport }

func (u *EventItem) Meta() UnitMeta            { return u.UnitMeta }
func (u *CheckInItem) Meta() UnitMeta          { return u.UnitMeta }
func (u *SessionItem) Meta() UnitMeta          { return u.UnitMeta }
func (u *SessionAggregateItem) Meta() UnitMeta { return u.UnitMeta }
func (u *ClientReportItem) Meta() UnitMeta     { return u.UnitMeta }

func (u *EventItem) Records() []map[string]any   { return []map[string]any{u.Record.Fields()} }
func (u *CheckInItem) Records() []map[string]any { return []map[string]any{u.Record.Fields()} }
func (u *SessionItem) Records() []map[string]any { return []map[string]any{u.Record.Fields()} }
func (u *ClientReportItem) Records() []map[string]any {
	return []map[string]any{u.Record.Fields()}
}
func (u *SessionAggregateItem) Records() []map[string]any {
	out := make([]map[string]any, len(u.Buckets))
	for i, b := range u.Buckets {
		out[i] = b.Fields()
	}
	return out
}

// ---------------------------------------------------------------------------------------------------------
// Records (spec section 7). Empty strings and nil pointers are "absent".
// ---------------------------------------------------------------------------------------------------------

// EventRecord is the extracted event record (spec 7.1).
type EventRecord struct {
	EventID     string    // event_id: lowercase 32 hex
	Timestamp   time.Time // timestamp (after drift correction)
	Received    time.Time // received
	Level       string    // level
	Platform    string    // platform
	Logger      string    // logger
	Transaction string    // transaction
	ServerName  string    // server_name
	Release     string    // release
	Dist        string    // dist
	Environment string    // environment
	Message     string    // message
	Handled     bool      // handled: false if any exception mechanism has handled:false

	Exception       *ExceptionInfo // exception.*: the last (outermost) exception value; nil if none
	ExceptionsCount int            // exceptions_count
	Frame           *FrameInfo     // frame.*: the top in-app frame; nil if no stack
	FramesCount     int            // frames_count: frames of the stacktrace the frame was taken from

	UserID        string // user.id
	UserEmail     string // user.email
	UserUsername  string // user.username
	UserIPAddress string // user.ip_address

	Tags        map[string]string // tags (including derived tags)
	Fingerprint []string          // fingerprint; nil = absent

	OSName, OSVersion           string // contexts.os.name / .version
	BrowserName, BrowserVersion string // contexts.browser.name / .version
	RuntimeName, RuntimeVersion string // contexts.runtime.name / .version
	DeviceFamily, DeviceModel   string // contexts.device.family / .model
	TraceID, SpanID             string // contexts.trace.trace_id / .span_id

	RequestURL    string // request.url
	RequestMethod string // request.method

	BreadcrumbsCount int // breadcrumbs_count

	SDKName, SDKVersion string // sdk.name / sdk.version

	DebugIDs []DebugID // debug_ids; nil = absent
}

// ExceptionInfo is the record view of one exception value.
type ExceptionInfo struct {
	Type, Value, Module string // exception.type / .value / .module
	MechanismType       string // exception.mechanism.type
	MechanismHandled    *bool  // exception.mechanism.handled (true when a mechanism has no handled flag)
	MechanismSynthetic  *bool  // exception.mechanism.synthetic
}

// FrameInfo is the record view of one stack frame.
type FrameInfo struct {
	Filename, AbsPath, Module, Function string // frame.filename / .abs_path / .module / .function
	Lineno, Colno                       *int64 // frame.lineno / .colno
	InApp                               *bool  // frame.in_app (nil = unknown)
	ContextLine                         string // frame.context_line
}

// DebugID is one source-map image from debug_meta.images.
type DebugID struct {
	CodeFile string // code_file
	DebugID  string // debug_id, lowercase dashed UUID
}

// CheckInRecord is the extracted check-in record (spec 7.2).
type CheckInRecord struct {
	CheckInID   string   // check_in_id: lowercase 32 hex
	MonitorSlug string   // monitor_slug
	Status      string   // status: in_progress, ok, error
	Duration    *float64 // duration (seconds)
	Release     string   // release
	Environment string   // environment
	TraceID     string   // trace_id
	Config      *MonitorConfig
}

// MonitorConfig is check_in.monitor_config (nil when absent or invalid).
type MonitorConfig struct {
	ScheduleType          string // monitor_config.schedule.type: crontab | interval
	ScheduleCrontab       string // monitor_config.schedule.value for crontab
	ScheduleInterval      int64  // monitor_config.schedule.value for interval
	ScheduleUnit          string // monitor_config.schedule.unit (interval only)
	CheckinMargin         *int64 // monitor_config.checkin_margin (minutes)
	MaxRuntime            *int64 // monitor_config.max_runtime (minutes)
	Timezone              string // monitor_config.timezone
	FailureIssueThreshold *int64 // monitor_config.failure_issue_threshold
	RecoveryThreshold     *int64 // monitor_config.recovery_threshold
}

// SessionRecord is one session update (spec 7.3).
type SessionRecord struct {
	SID         string    // sid: lowercase 32 hex
	DID         string    // did
	Seq         *int64    // seq
	Init        bool      // init
	Started     time.Time // started
	Timestamp   time.Time // timestamp
	Duration    *float64  // duration
	Status      string    // status
	Errors      int64     // errors
	Release     string    // release
	Environment string    // environment
	IPAddress   string    // ip_address
}

// SessionAggregateRecord is one bucket of a `sessions` item.
type SessionAggregateRecord struct {
	Started     time.Time // started
	DID         string    // did
	Exited      int64     // exited
	Errored     int64     // errored
	Abnormal    int64     // abnormal
	Crashed     int64     // crashed
	Unhandled   int64     // unhandled
	Release     string    // release
	Environment string    // environment
}

// ClientReportRecord is one client report (spec 7.6).
type ClientReportRecord struct {
	Timestamp time.Time // timestamp
	Discarded []DiscardedCount
}

// DiscardedCount is one {reason, category, quantity} entry of a client report.
type DiscardedCount struct {
	Reason   string
	Category string
	Quantity int64
}
