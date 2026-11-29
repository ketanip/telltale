package ingest

import (
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/ketanip/telltale/internal/platform/registry"
)

// ErrKeyNotFound is returned by KeyResolver.ResolveKey for an unknown public key.
var ErrKeyNotFound = errors.New("ingest: key not found")

// QuotaConfig configures a Quotas adapter. The in-memory adapter ("memory") is in ingest/memquota.
type QuotaConfig struct {
	// CheckInsPerMinute per monitor slug and key (spec 8.3: fixed default 60).
	CheckInsPerMinute int64
	// SessionsPerMinute per project (spec 8.3: fixed default 1,000).
	SessionsPerMinute int64
	// SpikeMinPerMinute is the error rate per project and minute below which spike sampling never starts.
	SpikeMinPerMinute int64
	// SpikeMultiplier: a minute is a spike when its rate exceeds this many times the trailing average.
	SpikeMultiplier float64
}

// DefaultQuotaConfig returns the spec defaults.
func DefaultQuotaConfig() QuotaConfig {
	return QuotaConfig{CheckInsPerMinute: 60, SessionsPerMinute: 1000, SpikeMinPerMinute: 100, SpikeMultiplier: 10}
}

// QuotaDrivers holds the Quotas adapters by name (D10). wire.go opens one, e.g.
//
//	import _ "github.com/ketanip/telltale/internal/modules/ingest/memquota"
//	q, err := ingest.QuotaDrivers.Open("memory", ingest.DefaultQuotaConfig())
var QuotaDrivers = registry.New[Quotas, QuotaConfig]("ingest quotas")

// Deps are the ports the handler needs. KeyResolver, Queue, Quotas, Outcomes and Clock are required;
// Filter and Scrubber default to no-ops; Logger defaults to slog.Default().
type Deps struct {
	Keys     KeyResolver
	Queue    Queue
	Quotas   Quotas
	Outcomes OutcomeRecorder
	Clock    Clock
	Filter   InboundFilter
	Scrubber Scrubber
	Logger   *slog.Logger
}

// Options are the `ingest:` settings of telltale.yml (spec section 11) plus server facts ingest relies on.
// Zero fields take the defaults of DefaultOptions.
type Options struct {
	// PathPrefix is the path of telltale.yml `url` (e.g. "/telltale"), "" when the url has none.
	PathPrefix string
	// TrustedProxies are server.trusted_proxies, for client IP inference (spec 3).
	TrustedProxies []netip.Prefix

	MaxBodySize         int64 // compressed request body (20 MiB)
	MaxEnvelopeSize     int64 // decompressed envelope (100 MiB)
	MaxItems            int   // items per envelope (1,000)
	MaxEventSize        int64 // event payload (1 MiB)
	MaxCheckInSize      int64 // check_in payload (100 KiB)
	MaxSessionSize      int64 // session / sessions payload (100 KiB)
	MaxClientReportSize int64 // client_report payload (100 KiB)
	MaxInFlight         int   // concurrent ingest requests (256)

	BackpressureRetryAfter time.Duration // Retry-After on back-pressure (5 s)
	BodyReadTimeout        time.Duration // whole request body read deadline (60 s, spec 2)
	DefaultDailyCap        int64         // project daily error cap when the project sets none; 0 = none
}

// DefaultOptions returns the spec defaults (section 6.2 and 11).
func DefaultOptions() Options {
	return Options{
		MaxBodySize:            20 << 20,
		MaxEnvelopeSize:        100 << 20,
		MaxItems:               1000,
		MaxEventSize:           1 << 20,
		MaxCheckInSize:         100 << 10,
		MaxSessionSize:         100 << 10,
		MaxClientReportSize:    100 << 10,
		MaxInFlight:            256,
		BackpressureRetryAfter: 5 * time.Second,
		BodyReadTimeout:        60 * time.Second,
	}
}

func (o Options) withDefaults() Options {
	d := DefaultOptions()
	if o.MaxBodySize <= 0 {
		o.MaxBodySize = d.MaxBodySize
	}
	if o.MaxEnvelopeSize <= 0 {
		o.MaxEnvelopeSize = d.MaxEnvelopeSize
	}
	if o.MaxItems <= 0 {
		o.MaxItems = d.MaxItems
	}
	if o.MaxEventSize <= 0 {
		o.MaxEventSize = d.MaxEventSize
	}
	if o.MaxCheckInSize <= 0 {
		o.MaxCheckInSize = d.MaxCheckInSize
	}
	if o.MaxSessionSize <= 0 {
		o.MaxSessionSize = d.MaxSessionSize
	}
	if o.MaxClientReportSize <= 0 {
		o.MaxClientReportSize = d.MaxClientReportSize
	}
	if o.MaxInFlight <= 0 {
		o.MaxInFlight = d.MaxInFlight
	}
	if o.BodyReadTimeout <= 0 {
		o.BodyReadTimeout = d.BodyReadTimeout
	}
	if o.BackpressureRetryAfter < time.Second {
		o.BackpressureRetryAfter = d.BackpressureRetryAfter
	}
	return o
}

// NewHandler returns the envelope endpoint. Mount it with Mount, or route
// `{prefix}/api/{project_id}/envelope` and `{prefix}/api/{project_id}/envelope/` (all methods) to it.
func NewHandler(deps Deps, opts Options) http.Handler {
	return newHandler(deps, opts)
}

// Mount registers the envelope routes (both slash forms, all methods) on mux under opts.PathPrefix.
func Mount(mux *http.ServeMux, h http.Handler, pathPrefix string) {
	p := normalizePrefix(pathPrefix)
	mux.Handle(p+"/api/{project_id}/envelope", h)
	mux.Handle(p+"/api/{project_id}/envelope/{$}", h)
}
