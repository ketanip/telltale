package sourcemaps

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/registry"
)

// DB is the database the module needs; *db.DB satisfies it. Writes go through the single writer
// connection (db.Write); symbolication only reads.
type DB interface {
	Write(ctx context.Context, fn func(ctx context.Context, tx bun.Tx) error) error
	Read() bun.IDB
}

// Namespace separates the kinds of blobs.
type Namespace string

// Blob namespaces.
const (
	// NSChunks holds uploaded chunks (raw bytes, key = SHA-1 hex of the bytes). Transient: removed after
	// their bundle is assembled, or by Cleanup after ChunkTTL.
	NSChunks Namespace = "chunks"
	// NSFiles holds bundle and release files (zstd-compressed, key = SHA-1 hex of the uncompressed bytes).
	// Shared between bundles; removed by Cleanup once no sourcemap_files row references them.
	NSFiles Namespace = "files"
)

// ErrBlobNotFound is returned by BlobStore.Open and Stat for a missing key.
var ErrBlobNotFound = errors.New("sourcemaps: blob not found")

// BlobStore keeps uploaded bytes outside the database (CLAUDE.md rule 3: a port with a registry). Keys are
// lower-case hex strings (8-64 characters); implementations reject anything else. Writes are atomic
// (a reader never sees a partial blob) and idempotent (putting an existing key again replaces it with the
// same content). It must be safe for concurrent use. The shared contract suite is
// sourcemaps/blobtest; the v1 adapter is sourcemaps/diskblob ("disk").
type BlobStore interface {
	Put(ctx context.Context, ns Namespace, key string, r io.Reader) (int64, error)
	Open(ctx context.Context, ns Namespace, key string) (io.ReadCloser, error)
	// Stat returns the stored size.
	Stat(ctx context.Context, ns Namespace, key string) (int64, error)
	// Delete removes a blob; a missing key is not an error.
	Delete(ctx context.Context, ns Namespace, key string) error
	// Walk calls fn for every blob of ns (any order). fn's error stops the walk and is returned.
	Walk(ctx context.Context, ns Namespace, fn func(key string, size int64, modified time.Time) error) error
}

// BlobStoreConfig is what a BlobStore factory gets.
type BlobStoreConfig struct {
	// DataDir is telltale.yml data_dir; the disk adapter keeps its files in DataDir/blobs.
	DataDir string
}

// BlobStores holds the BlobStore adapters by name. wire.go:
//
//	import _ "github.com/ketanip/telltale/internal/modules/sourcemaps/diskblob"
//	blobs, err := sourcemaps.BlobStores.Open("disk", sourcemaps.BlobStoreConfig{DataDir: cfg.DataDir})
var BlobStores = registry.New[BlobStore, BlobStoreConfig]("sourcemaps blob store")

// Caller is an authenticated sentry-cli request: the activity actor and the details every entry gets
// (tokens.Principal.TokenDetails).
type Caller struct {
	Actor   activity.Actor
	Details map[string]any
}

// Actions the Authenticator is asked about.
const (
	// ActionRead lists or downloads release files: projects:read or sourcemaps:write.
	ActionRead = "sourcemap.read"
	// ActionUpload is every upload (chunk options, chunks, assemble, release file upload): sourcemaps:write
	// and, for agent tokens, Decide(ActionUpload) == Allow.
	ActionUpload = "sourcemap.upload"
	// ActionDelete deletes a release file: sourcemaps:write; agents are always refused (D16, a delete).
	ActionDelete = "release_file.delete"
)

// Authentication errors the Authenticator returns.
var (
	ErrUnauthorized = errors.New("sourcemaps: authentication required")
	ErrForbidden    = errors.New("sourcemaps: not allowed")
	ErrRateLimited  = errors.New("sourcemaps: rate limited")
)

// Authenticator checks a Bearer token for action (identity/tokens through wire.go) and applies the token's
// rate limit (an error wrapping ErrRateLimited answers 429).
type Authenticator interface {
	AuthenticateUpload(ctx context.Context, bearer, action string) (Caller, error)
}

// Orgs resolves the {org} path segment (identity.Service.ResolveOrgSlug satisfies it).
type Orgs interface {
	ResolveOrgSlug(ctx context.Context, slug string) (bool, error)
}

// Projects resolves the project slugs sentry-cli sends. ErrNotFound when unknown.
type Projects interface {
	ProjectIDBySlug(ctx context.Context, slug string) (int64, error)
}

// Errors. Callers map them to HTTP codes.
var (
	ErrNotFound = errors.New("sourcemaps: not found")
	ErrInvalid  = errors.New("sourcemaps: invalid request")
	ErrConflict = errors.New("sourcemaps: already exists")
)
