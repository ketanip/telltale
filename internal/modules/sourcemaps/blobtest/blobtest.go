// Package blobtest is the shared contract suite of sourcemaps.BlobStore (CLAUDE.md rule 4): an adapter is
// done when Run passes against it.
package blobtest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/modules/sourcemaps"
)

// Run checks the BlobStore contract. open returns a fresh, empty store for each subtest.
func Run(t *testing.T, open func(t *testing.T) sourcemaps.BlobStore) {
	ctx := context.Background()
	const k1 = "0123456789abcdef0123456789abcdef01234567"
	const k2 = "fedcba9876543210fedcba9876543210fedcba98"

	t.Run("put open stat", func(t *testing.T) {
		s := open(t)
		n, err := s.Put(ctx, sourcemaps.NSFiles, k1, strings.NewReader("hello"))
		if err != nil || n != 5 {
			t.Fatalf("Put = %d, %v", n, err)
		}
		r, err := s.Open(ctx, sourcemaps.NSFiles, k1)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		_ = r.Close()
		if string(b) != "hello" {
			t.Fatalf("content %q", b)
		}
		if size, err := s.Stat(ctx, sourcemaps.NSFiles, k1); err != nil || size != 5 {
			t.Fatalf("Stat = %d, %v", size, err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		s := open(t)
		if _, err := s.Open(ctx, sourcemaps.NSFiles, k1); !errors.Is(err, sourcemaps.ErrBlobNotFound) {
			t.Fatalf("Open missing: %v", err)
		}
		if _, err := s.Stat(ctx, sourcemaps.NSFiles, k1); !errors.Is(err, sourcemaps.ErrBlobNotFound) {
			t.Fatalf("Stat missing: %v", err)
		}
		if err := s.Delete(ctx, sourcemaps.NSFiles, k1); err != nil {
			t.Fatalf("Delete missing: %v", err)
		}
	})
	t.Run("namespaces are separate", func(t *testing.T) {
		s := open(t)
		if _, err := s.Put(ctx, sourcemaps.NSChunks, k1, strings.NewReader("chunk")); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Stat(ctx, sourcemaps.NSFiles, k1); !errors.Is(err, sourcemaps.ErrBlobNotFound) {
			t.Fatalf("files sees a chunk: %v", err)
		}
	})
	t.Run("replace and delete", func(t *testing.T) {
		s := open(t)
		for _, c := range []string{"one", "three"} {
			if _, err := s.Put(ctx, sourcemaps.NSFiles, k1, strings.NewReader(c)); err != nil {
				t.Fatal(err)
			}
		}
		if size, _ := s.Stat(ctx, sourcemaps.NSFiles, k1); size != 5 {
			t.Fatalf("size after replace %d", size)
		}
		if err := s.Delete(ctx, sourcemaps.NSFiles, k1); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Stat(ctx, sourcemaps.NSFiles, k1); !errors.Is(err, sourcemaps.ErrBlobNotFound) {
			t.Fatalf("after delete: %v", err)
		}
	})
	t.Run("walk", func(t *testing.T) {
		s := open(t)
		before := time.Now().Add(-time.Minute)
		for _, k := range []string{k1, k2} {
			if _, err := s.Put(ctx, sourcemaps.NSChunks, k, bytes.NewReader(make([]byte, 3))); err != nil {
				t.Fatal(err)
			}
		}
		seen := map[string]int64{}
		err := s.Walk(ctx, sourcemaps.NSChunks, func(k string, size int64, mod time.Time) error {
			if mod.Before(before) {
				t.Errorf("modified time %v too old", mod)
			}
			seen[k] = size
			return nil
		})
		if err != nil || len(seen) != 2 || seen[k1] != 3 || seen[k2] != 3 {
			t.Fatalf("Walk = %v, %v", seen, err)
		}
		stop := errors.New("stop")
		if err := s.Walk(ctx, sourcemaps.NSChunks, func(string, int64, time.Time) error { return stop }); !errors.Is(err, stop) {
			t.Fatalf("Walk error = %v", err)
		}
		if err := s.Walk(ctx, sourcemaps.NSFiles, func(string, int64, time.Time) error { return stop }); err != nil {
			t.Fatalf("empty namespace walk: %v", err)
		}
	})
	t.Run("bad keys are rejected", func(t *testing.T) {
		s := open(t)
		for _, k := range []string{"", "../../etc/passwd", "ABCDEF0123456789", "short", strings.Repeat("a", 65)} {
			if _, err := s.Put(ctx, sourcemaps.NSFiles, k, strings.NewReader("x")); err == nil {
				t.Errorf("Put(%q) accepted", k)
			}
		}
	})
	t.Run("concurrent puts of one key", func(t *testing.T) {
		s := open(t)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := s.Put(ctx, sourcemaps.NSFiles, k2, strings.NewReader("same content")); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		r, err := s.Open(ctx, sourcemaps.NSFiles, k2)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if b, _ := io.ReadAll(r); string(b) != "same content" {
			t.Fatalf("content %q", b)
		}
	})
}
