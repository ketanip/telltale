package sourcemaps

import (
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
)

// Deps are the Service's ports. DB and Blobs are required; Projects is required for the upload handler.
type Deps struct {
	DB       DB
	Blobs    BlobStore
	Projects Projects
	Clock    clock.Clock
	Logger   *slog.Logger
}

// Options tune the module. Zero fields take the defaults.
type Options struct {
	// BaseURL is config.BaseURL() (scheme, host and path prefix): the chunk-upload URL sentry-cli is told.
	BaseURL string
	// ChunkSize is the chunk size offered to sentry-cli (default 8 MiB, Sentry's).
	ChunkSize int64
	// MaxRequestSize is the largest chunk-upload request body (default 32 MiB).
	MaxRequestSize int64
	// MaxBundleSize is the largest assembled bundle (default 512 MiB).
	MaxBundleSize int64
	// MaxFileSize is the largest single file in a bundle or release file upload (default 64 MiB).
	MaxFileSize int64
	// Retention removes bundles and release files older than this (default 90 days; < 0 keeps them).
	Retention time.Duration
	// ChunkTTL removes chunks never assembled after this (default 24 h).
	ChunkTTL time.Duration
	// CacheBytes bounds the parsed source map cache (default 128 MiB).
	CacheBytes int64
	// SymbolicateTimeout is the most time one event may spend in symbolication (default 2 s).
	SymbolicateTimeout time.Duration
	// AssembleWait is how long an assemble request waits for the bundle before answering "assembling"
	// (default 5 s; sentry-cli polls).
	AssembleWait time.Duration
}

func (o Options) withDefaults() Options {
	def := func(v *int64, d int64) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&o.ChunkSize, 8<<20)
	def(&o.MaxRequestSize, 32<<20)
	def(&o.MaxBundleSize, 512<<20)
	def(&o.MaxFileSize, 64<<20)
	def(&o.CacheBytes, 128<<20)
	if o.Retention == 0 {
		o.Retention = 90 * 24 * time.Hour
	}
	if o.ChunkTTL <= 0 {
		o.ChunkTTL = 24 * time.Hour
	}
	if o.SymbolicateTimeout <= 0 {
		o.SymbolicateTimeout = 2 * time.Second
	}
	if o.AssembleWait <= 0 {
		o.AssembleWait = 5 * time.Second
	}
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	return o
}

// Service stores uploads and resolves source maps.
type Service struct {
	db       DB
	blobs    BlobStore
	projects Projects
	clock    clock.Clock
	log      *slog.Logger
	opt      Options
	cache    *mapCache

	ctx    context.Context // background assemblies; cancelled by Close
	cancel context.CancelFunc
	wg     sync.WaitGroup
	sem    chan struct{} // concurrent assemblies

	mu         sync.Mutex
	assemblies map[string]*assembly

	hasMu  sync.Mutex
	hasMap map[int64]hasEntry
}

type hasEntry struct {
	has bool
	at  time.Time
}

// New returns the service.
func New(d Deps, o Options) *Service {
	if d.DB == nil || d.Blobs == nil {
		panic("sourcemaps: New needs a DB and a BlobStore")
	}
	o = o.withDefaults()
	s := &Service{db: d.DB, blobs: d.Blobs, projects: d.Projects, clock: d.Clock, log: d.Logger, opt: o,
		cache: newMapCache(o.CacheBytes), sem: make(chan struct{}, 2), assemblies: map[string]*assembly{},
		hasMap: map[int64]hasEntry{}}
	if s.clock == nil {
		s.clock = clock.System{}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.log = s.log.With("component", "sourcemaps")
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

// Close stops background assemblies and waits for them.
func (s *Service) Close() {
	s.cancel()
	s.wg.Wait()
}

var (
	zenc, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	zdec, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(0))
)

func sha1Hex(b []byte) string {
	sum := sha1.Sum(b)
	return hex.EncodeToString(sum[:])
}

// putFile stores content in NSFiles (zstd) under its SHA-1 and returns the raw digest.
func (s *Service) putFile(ctx context.Context, content []byte) ([]byte, error) {
	sum := sha1.Sum(content)
	key := hex.EncodeToString(sum[:])
	if _, err := s.blobs.Stat(ctx, NSFiles, key); err == nil {
		return sum[:], nil
	}
	if _, err := s.blobs.Put(ctx, NSFiles, key, bytes.NewReader(zenc.EncodeAll(content, nil))); err != nil {
		return nil, err
	}
	return sum[:], nil
}

// readFile loads a stored file's uncompressed content.
func (s *Service) readFile(ctx context.Context, sum []byte) ([]byte, error) {
	r, err := s.blobs.Open(ctx, NSFiles, hex.EncodeToString(sum))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, s.opt.MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	return zdec.DecodeAll(b, nil)
}

// projectHasFiles reports whether symbolication can find anything for a project: it has bundles, or
// legacy release files exist. Cached for 30 s; uploads through this Service invalidate it.
func (s *Service) projectHasFiles(ctx context.Context, projectID int64) bool {
	now := s.clock.Now()
	s.hasMu.Lock()
	e, ok := s.hasMap[projectID]
	s.hasMu.Unlock()
	if ok && now.Sub(e.at) < 30*time.Second {
		return e.has
	}
	var has bool
	err := s.db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM artifact_bundle_projects WHERE project_id = ?)
		OR EXISTS (SELECT 1 FROM sourcemap_files WHERE bundle_id IS NULL)`, projectID).Scan(&has)
	if err != nil {
		s.log.Warn("source map presence check failed", "project_id", projectID, "err", err)
		return false
	}
	s.hasMu.Lock()
	s.hasMap[projectID] = hasEntry{has, now}
	s.hasMu.Unlock()
	return has
}

func (s *Service) invalidateHas() {
	s.hasMu.Lock()
	clear(s.hasMap)
	s.hasMu.Unlock()
}

// fileRow is one sourcemap_files row as lookups need it.
type fileRow struct {
	ID      int64
	URL     string
	Kind    string
	SHA1    []byte
	Headers map[string]string
}

func (f fileRow) header(name string) string {
	for k, v := range f.Headers {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func scanFile(row interface{ Scan(...any) error }) (fileRow, error) {
	var f fileRow
	var headers string
	if err := row.Scan(&f.ID, &f.URL, &f.Kind, &f.SHA1, &headers); err != nil {
		return f, err
	}
	_ = json.Unmarshal([]byte(headers), &f.Headers)
	return f, nil
}

// mapByDebugID finds the newest source map with debugID in a bundle of the project.
func (s *Service) mapByDebugID(ctx context.Context, projectID int64, debugID []byte) (fileRow, bool, error) {
	f, err := scanFile(s.db.Read().QueryRowContext(ctx, `SELECT f.id, f.url, f.kind, f.sha1, f.headers
		FROM sourcemap_files f
		WHERE f.debug_id = ? AND f.kind IN ('source_map', 'index_source_map')
		  AND EXISTS (SELECT 1 FROM artifact_bundle_projects bp WHERE bp.project_id = ? AND bp.bundle_id = f.bundle_id)
		ORDER BY f.id DESC LIMIT 1`, debugID, projectID))
	if errors.Is(err, sql.ErrNoRows) {
		return f, false, nil
	}
	return f, err == nil, err
}

// fileByURL finds the newest file at one of urls in (release, dist), from a bundle of the project or the
// legacy release files.
func (s *Service) fileByURL(ctx context.Context, projectID int64, release, dist string, urls []string) (fileRow, bool, error) {
	for _, u := range urls {
		f, err := scanFile(s.db.Read().QueryRowContext(ctx, `SELECT f.id, f.url, f.kind, f.sha1, f.headers
			FROM sourcemap_files f
			WHERE f.release = ? AND f.release <> '' AND f.dist = ? AND f.url = ?
			  AND (f.bundle_id IS NULL OR EXISTS (SELECT 1 FROM artifact_bundle_projects bp
			       WHERE bp.project_id = ? AND bp.bundle_id = f.bundle_id))
			ORDER BY f.id DESC LIMIT 1`, release, dist, u, projectID))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return f, false, err
		}
		return f, true, nil
	}
	return fileRow{}, false, nil
}

// loadMap returns the parsed map stored under sum (cached).
func (s *Service) loadMap(ctx context.Context, sum []byte) (*sourceMap, error) {
	return s.cache.get(hex.EncodeToString(sum), func() (*sourceMap, error) {
		b, err := s.readFile(ctx, sum)
		if err != nil {
			return nil, err
		}
		return parseSourceMap(b)
	})
}

// --- activity -------------------------------------------------------------------------------------------

func withDetails(base map[string]any, extra map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func (s *Service) record(ctx context.Context, tx bun.IDB, a activity.Actor, e activity.Entry) error {
	return activity.Record(ctx, tx, s.clock.Now(), a, e)
}
