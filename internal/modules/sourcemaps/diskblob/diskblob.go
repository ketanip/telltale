// Package diskblob is the v1 sourcemaps.BlobStore: one file per blob under data_dir/blobs/<namespace>/<k[0:2]>/<key>.
//
// Why files and not SQLite BLOBs: source maps are usually 0.5-20 MB and chunks are up to 8 MB. In the
// database they would pass through the single writer (CLAUDE.md rule 6), holding it for the whole copy while
// ingest waits, and every upload would be replicated again by Litestream, growing the WAL and the S3
// backup with data CI can upload again. Files are written to a temp file and renamed (atomic), and
// content addressing makes a repeated upload of the same map cost nothing. The trade-off: blobs are not in
// the Litestream backup; after a restore, maps uploaded since the last file backup must be uploaded again
// (symbolication then records js_no_source, it never fails an event).
package diskblob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/ketanip/telltale/internal/modules/sourcemaps"
)

func init() { sourcemaps.BlobStores.Register("disk", open) }

func open(c sourcemaps.BlobStoreConfig) (sourcemaps.BlobStore, error) {
	if c.DataDir == "" {
		return nil, errors.New("diskblob: data_dir is empty")
	}
	return New(filepath.Join(c.DataDir, "blobs"))
}

// Store keeps blobs under a root directory.
type Store struct{ root string }

// New opens (creating it if needed) the store at root.
func New(root string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o700); err != nil {
		return nil, fmt.Errorf("diskblob: %w", err)
	}
	return &Store{root: root}, nil
}

func validKey(k string) bool {
	if len(k) < 8 || len(k) > 64 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validNS(ns sourcemaps.Namespace) bool {
	if ns == "" || ns == "tmp" || len(ns) > 32 {
		return false
	}
	for _, c := range ns {
		if !(c >= 'a' && c <= 'z' || c == '_') {
			return false
		}
	}
	return true
}

func (s *Store) path(ns sourcemaps.Namespace, key string) (string, error) {
	if !validNS(ns) || !validKey(key) {
		return "", fmt.Errorf("diskblob: invalid namespace or key %q/%q", ns, key)
	}
	return filepath.Join(s.root, string(ns), key[:2], key), nil
}

// Put implements sourcemaps.BlobStore.
func (s *Store) Put(ctx context.Context, ns sourcemaps.Namespace, key string, r io.Reader) (int64, error) {
	p, err := s.path(ns, key)
	if err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Join(s.root, "tmp"), "put-*")
	if err != nil {
		return 0, fmt.Errorf("diskblob: %w", err)
	}
	n, err := io.Copy(tmp, r)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.MkdirAll(filepath.Dir(p), 0o700)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return 0, fmt.Errorf("diskblob: put %s/%s: %w", ns, key, err)
	}
	return n, nil
}

// Open implements sourcemaps.BlobStore.
func (s *Store) Open(_ context.Context, ns sourcemaps.Namespace, key string) (io.ReadCloser, error) {
	p, err := s.path(ns, key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, sourcemaps.ErrBlobNotFound
	}
	return f, err
}

// Stat implements sourcemaps.BlobStore.
func (s *Store) Stat(_ context.Context, ns sourcemaps.Namespace, key string) (int64, error) {
	p, err := s.path(ns, key)
	if err != nil {
		return 0, err
	}
	fi, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, sourcemaps.ErrBlobNotFound
	}
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// Delete implements sourcemaps.BlobStore.
func (s *Store) Delete(_ context.Context, ns sourcemaps.Namespace, key string) error {
	p, err := s.path(ns, key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = os.Remove(filepath.Dir(p)) // only succeeds when the fan-out directory is empty
	return nil
}

// Walk implements sourcemaps.BlobStore.
func (s *Store) Walk(ctx context.Context, ns sourcemaps.Namespace, fn func(string, int64, time.Time) error) error {
	if !validNS(ns) {
		return fmt.Errorf("diskblob: invalid namespace %q", ns)
	}
	root := filepath.Join(s.root, string(ns))
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() || !validKey(d.Name()) {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		return fn(d.Name(), fi.Size(), fi.ModTime())
	})
	return err
}
