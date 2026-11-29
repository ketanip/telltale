package errortracker

import (
	"context"
	"log/slog"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/registry"
)

// Store persists prepared events in one transaction per call: names → ids, hash → issue (creating
// issues and short ids), events (deduplicated), affected users, counters and state changes, tags,
// hourly counts and activity (schema spec section 6). It is the hot path, so it is a per-engine
// adapter (CLAUDE.md rule 5); the SQLite one is errortracker/sqlitestore.
//
// Only the batch writer calls it, from one goroutine (rule 6). Implementations may therefore keep
// caches without locks for writes, but must only update them after their transaction commits.
type Store interface {
	WriteEvents(ctx context.Context, events []*PreparedEvent) (WriteResult, error)
}

// WriteResult is what one WriteEvents call did. The domain events are published by the writer after
// the call returns (after commit).
type WriteResult struct {
	Inserted   int         // events stored
	Duplicates []Duplicate // events whose event_id the project already had (counted for nothing)
	Dropped    int         // events of projects that no longer exist
	Created    []IssueCreated
	Regressed  []IssueRegressed
	Unsnoozed  []IssueUnsnoozed
}

// Duplicate is an event not stored because its id already exists in its project.
type Duplicate struct {
	ProjectID int64
	KeyID     int64
	EventID   string
	Received  int64 // Unix ms
}

// StoreConfig is what a Store factory gets. DB is the engine handle (for SQLite *db.DB); the adapter
// asserts its type.
type StoreConfig struct {
	DB     any
	Clock  clock.Clock
	Logger *slog.Logger
	// TagValueCap is the maximum number of distinct values kept per (issue, tag key); later values fold
	// into "(other)". 0 = DefaultTagValueCap.
	TagValueCap int
}

// DefaultTagValueCap is the schema spec's cap (section 3.5).
const DefaultTagValueCap = 1000

// OtherTagValue is the value later tag values fold into once the cap is reached.
const OtherTagValue = "(other)"

// StoreDrivers holds the Store adapters by engine name (D10). wire.go:
//
//	import _ "github.com/ketanip/telltale/internal/modules/errortracker/sqlitestore"
//	store, err := errortracker.StoreDrivers.Open(db.Engine, errortracker.StoreConfig{DB: d, Clock: clk, Logger: log})
var StoreDrivers = registry.New[Store, StoreConfig]("errortracker store")

// UnitHandler persists work units that are not events (check-ins: monitors, Phase 9; sessions:
// releases, Phase 10; client reports: ops usage). The writer calls it from its single goroutine, once
// per batch and type, outside any transaction, so the handler may call db.Write itself. A returned
// error is logged; the units are not retried.
type UnitHandler interface {
	HandleUnits(ctx context.Context, units []ingest.WorkUnit) error
}

// UnitHandlerFunc adapts a function to UnitHandler.
type UnitHandlerFunc func(ctx context.Context, units []ingest.WorkUnit) error

// HandleUnits implements UnitHandler.
func (f UnitHandlerFunc) HandleUnits(ctx context.Context, units []ingest.WorkUnit) error {
	return f(ctx, units)
}

// DuplicateHandler is told about events dropped as duplicates (schema spec section 6, step 3: outcome
// invalid / duplicate_event). The ops usage counters (task 7.6) implement it; nil = debug log only.
type DuplicateHandler interface {
	HandleDuplicates(ctx context.Context, d []Duplicate)
}

// HashDiscarder decides, after grouping and before storing, whether an event is dropped because its
// grouping hash is on the project's discard list (D15 "discard and stop future events", ingest spec 9.1).
// wire.go implements it with filters.DiscardsHash over the project's inbound filter settings and records
// the filtered / discarded_hash outcome. It is called from the processor goroutines concurrently, so it
// must be safe for concurrent use and fast (a cached set lookup). nil = nothing is discarded.
type HashDiscarder interface {
	DiscardEvent(ctx context.Context, e *PreparedEvent) bool
}

// Symbolicator rewrites an event before it is grouped (Phase 12: JavaScript source maps). The processor
// goroutines call it concurrently, before Prepare and outside any transaction, so grouping, the title and
// the culprit see the original frames. It changes e.Payload (and e.Record.Frame) in place and reports
// whether any stack frame changed; that selects the grouping version (GroupingVersion for changed events,
// GroupingVersionV1 otherwise, so issues of events it leaves alone keep their hashes). It must never fail
// an event: on any problem it keeps the frames and may add a processing error to the payload. A panic is
// recovered by the writer and the event is grouped as sent. nil = no symbolication.
// sourcemaps.Service implements it.
type Symbolicator interface {
	Symbolicate(ctx context.Context, e *ingest.EventItem) bool
}
