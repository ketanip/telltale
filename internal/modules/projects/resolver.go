package projects

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/modules/ingest/filters"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/db"
)

// Cache settings of the KeyResolver.
const (
	DefaultTTL         = 30 * time.Second // positive entries (keys and project origins)
	DefaultNegativeTTL = 5 * time.Second  // unknown keys / projects
	maxEntries         = 10000            // each map; cleared when exceeded, so hostile random keys cannot grow it
)

// ResolverOptions tune the cache; zero values use the defaults.
type ResolverOptions struct {
	TTL         time.Duration
	NegativeTTL time.Duration
	Clock       clock.Clock
}

// KeyResolver implements ingest.KeyResolver over the database, with a TTL cache and explicit
// invalidation. Reads use db.Read().
type KeyResolver struct {
	db   *db.DB
	opts ResolverOptions

	mu      sync.Mutex
	keys    map[string]keyEntry
	origins map[int64]originEntry
	filters map[int64]filterEntry
}

type filterEntry struct {
	compiled *filters.Compiled
	expires  time.Time
}

type keyEntry struct {
	info    ingest.KeyInfo
	missing bool
	expires time.Time
}

type originEntry struct {
	origins []string
	missing bool
	expires time.Time
}

var _ ingest.KeyResolver = (*KeyResolver)(nil)

// NewKeyResolver returns a resolver reading from d.
func NewKeyResolver(d *db.DB, o ResolverOptions) *KeyResolver {
	if o.TTL <= 0 {
		o.TTL = DefaultTTL
	}
	if o.NegativeTTL <= 0 {
		o.NegativeTTL = DefaultNegativeTTL
	}
	if o.Clock == nil {
		o.Clock = clock.System{}
	}
	return &KeyResolver{db: d, opts: o, keys: map[string]keyEntry{}, origins: map[int64]originEntry{},
		filters: map[int64]filterEntry{}}
}

// ResolveKey implements ingest.KeyResolver.
func (r *KeyResolver) ResolveKey(ctx context.Context, publicKey string) (ingest.KeyInfo, error) {
	now := r.opts.Clock.Now()
	r.mu.Lock()
	e, ok := r.keys[publicKey]
	r.mu.Unlock()
	if ok && now.Before(e.expires) {
		if e.missing {
			return ingest.KeyInfo{}, ingest.ErrKeyNotFound
		}
		return e.info, nil
	}

	info, err := r.loadKey(ctx, publicKey)
	if errors.Is(err, ingest.ErrKeyNotFound) {
		r.putKey(publicKey, keyEntry{missing: true, expires: now.Add(r.opts.NegativeTTL)})
		return ingest.KeyInfo{}, err
	}
	if err != nil {
		return ingest.KeyInfo{}, err
	}
	r.putKey(publicKey, keyEntry{info: info, expires: now.Add(r.opts.TTL)})
	return info, nil
}

// ProjectOrigins implements ingest.KeyResolver.
func (r *KeyResolver) ProjectOrigins(ctx context.Context, projectID int64) ([]string, bool, error) {
	now := r.opts.Clock.Now()
	r.mu.Lock()
	e, ok := r.origins[projectID]
	r.mu.Unlock()
	if ok && now.Before(e.expires) {
		return e.origins, !e.missing, nil
	}
	var raw string
	err := r.db.Read().QueryRowContext(ctx, `SELECT allowed_origins FROM projects WHERE id = ?`, projectID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		r.putOrigins(projectID, originEntry{missing: true, expires: now.Add(r.opts.NegativeTTL)})
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var origins []string
	if err := json.Unmarshal([]byte(raw), &origins); err != nil {
		return nil, false, err
	}
	r.putOrigins(projectID, originEntry{origins: origins, expires: now.Add(r.opts.TTL)})
	return origins, true, nil
}

// InvalidateProject drops the cached entries of a project and every negative entry (a new key for a
// previously unknown public key must be seen at once). Repository.OnChange points here.
func (r *KeyResolver) InvalidateProject(projectID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, e := range r.keys {
		if e.missing || e.info.ProjectID == projectID {
			delete(r.keys, k)
		}
	}
	delete(r.origins, projectID)
	delete(r.filters, projectID)
}

// InvalidateAll empties the cache.
func (r *KeyResolver) InvalidateAll() {
	r.mu.Lock()
	r.keys, r.origins, r.filters = map[string]keyEntry{}, map[int64]originEntry{}, map[int64]filterEntry{}
	r.mu.Unlock()
}

func (r *KeyResolver) putKey(k string, e keyEntry) {
	r.mu.Lock()
	if len(r.keys) >= maxEntries {
		r.keys = map[string]keyEntry{}
	}
	r.keys[k] = e
	r.mu.Unlock()
}

func (r *KeyResolver) putOrigins(id int64, e originEntry) {
	r.mu.Lock()
	if len(r.origins) >= maxEntries {
		r.origins = map[int64]originEntry{}
	}
	r.origins[id] = e
	r.mu.Unlock()
}

func (r *KeyResolver) loadKey(ctx context.Context, publicKey string) (ingest.KeyInfo, error) {
	var (
		info                  ingest.KeyInfo
		keyEn, spike          int
		disabled              sql.NullInt64
		origins, filterJSON   string
		dailyCap, rlCnt, rlWs sql.NullInt64
	)
	err := bun.IDB(r.db.Read()).QueryRowContext(ctx, `SELECT k.id, k.project_id, k.is_enabled, k.rate_limit_count,
			k.rate_limit_window_seconds, p.disabled_at, p.allowed_origins, p.inbound_filters, p.daily_cap, p.spike_sampling
		FROM project_keys k JOIN projects p ON p.id = k.project_id WHERE k.public_key = ?`, publicKey).
		Scan(&info.KeyID, &info.ProjectID, &keyEn, &rlCnt, &rlWs, &disabled, &origins, &filterJSON, &dailyCap, &spike)
	if errors.Is(err, sql.ErrNoRows) {
		return ingest.KeyInfo{}, ingest.ErrKeyNotFound
	}
	if err != nil {
		return ingest.KeyInfo{}, err
	}
	info.KeyEnabled = keyEn == 1
	info.ProjectEnabled = !disabled.Valid
	info.SpikeSampling = spike == 1
	if err := json.Unmarshal([]byte(origins), &info.AllowedOrigins); err != nil {
		return ingest.KeyInfo{}, err
	}
	if rlCnt.Valid {
		info.KeyRateLimit = &ingest.RateLimitPolicy{Limit: rlCnt.Int64, Window: time.Duration(rlWs.Int64) * time.Second}
	}
	if dailyCap.Valid {
		v := dailyCap.Int64
		info.DailyCap = &v
	}
	info.FilterConfig = compileFilters(filterJSON)
	return info, nil
}

// compileFilters turns the projects.inbound_filters column into the *filters.Compiled that ingest and
// errortracker hand to the filters package. A column that cannot be parsed filters nothing (fail open)
// rather than rejecting the project's events.
func compileFilters(raw string) *filters.Compiled {
	cfg, err := filters.ParseConfig([]byte(raw))
	if err != nil {
		return filters.Compile(filters.FilterConfig{})
	}
	return filters.Compile(cfg)
}

// ProjectFilters returns the compiled inbound filters of a project, cached like the key entries (TTL and
// InvalidateProject). errortracker uses it for discard-by-hash (filters.DiscardsHash), which runs after
// grouping, where only the project id is known. An unknown project returns nil (nothing filtered).
func (r *KeyResolver) ProjectFilters(ctx context.Context, projectID int64) (*filters.Compiled, error) {
	now := r.opts.Clock.Now()
	r.mu.Lock()
	e, ok := r.filters[projectID]
	r.mu.Unlock()
	if ok && now.Before(e.expires) {
		return e.compiled, nil
	}
	var raw string
	err := r.db.Read().QueryRowContext(ctx, `SELECT inbound_filters FROM projects WHERE id = ?`, projectID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		r.putFilters(projectID, filterEntry{expires: now.Add(r.opts.NegativeTTL)})
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c := compileFilters(raw)
	r.putFilters(projectID, filterEntry{compiled: c, expires: now.Add(r.opts.TTL)})
	return c, nil
}

func (r *KeyResolver) putFilters(id int64, e filterEntry) {
	r.mu.Lock()
	if len(r.filters) >= maxEntries {
		r.filters = map[int64]filterEntry{}
	}
	r.filters[id] = e
	r.mu.Unlock()
}
