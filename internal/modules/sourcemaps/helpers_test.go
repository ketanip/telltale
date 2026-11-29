package sourcemaps_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/sourcemaps"
	_ "github.com/ketanip/telltale/internal/modules/sourcemaps/diskblob"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

var t0 = time.Date(2026, 11, 29, 7, 25, 0, 0, time.UTC)

func bg() context.Context { return context.Background() }

// fixtureDir holds the real debug-ID bundle captured for the conformance suite (made-up app code).
const fixtureDir = "../../../test/conformance/fixtures/browser/_sourcemaps"

const fixtureDebugID = "f8895ef9-13c7-40d2-b8be-5a6a9153f4b3"

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(fixtureDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type fakeProjects map[string]int64

func (f fakeProjects) ProjectIDBySlug(_ context.Context, slug string) (int64, error) {
	if id, ok := f[slug]; ok {
		return id, nil
	}
	return 0, sourcemaps.ErrNotFound
}

type env struct {
	db    *db.DB
	blobs sourcemaps.BlobStore
	svc   *sourcemaps.Service
	clk   *clock.Fake
	dir   string
}

func newEnv(t *testing.T, opt sourcemaps.Options) *env {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(bg(), filepath.Join(dir, "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(bg()); err != nil {
		t.Fatal(err)
	}
	now := t0.UnixMilli()
	err = d.Write(bg(), func(ctx context.Context, tx bun.Tx) error {
		for _, slug := range []string{"web-app", "billing"} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES (?, ?, ?, ?)`,
				slug, slug, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := sourcemaps.BlobStores.Open("disk", sourcemaps.BlobStoreConfig{DataDir: filepath.Join(dir, "data")})
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(t0)
	if opt.BaseURL == "" {
		opt.BaseURL = "https://telltale.example.test"
	}
	svc := sourcemaps.New(sourcemaps.Deps{DB: d, Blobs: blobs, Projects: fakeProjects{"web-app": 1, "billing": 2},
		Clock: clk, Logger: slog.New(slog.DiscardHandler)}, opt)
	t.Cleanup(svc.Close)
	return &env{db: d, blobs: blobs, svc: svc, clk: clk, dir: dir}
}

func agentCaller() sourcemaps.Caller {
	return sourcemaps.Caller{Actor: activity.AgentActor(7, "ci-uploader", activity.ViaCLI, activity.TrustFull),
		Details: map[string]any{"token": map[string]any{"id": 7}}}
}

type bundleEntry struct {
	path, url, typ string
	headers        map[string]string
	content        []byte
}

// buildBundle makes an artifact bundle zip as sentry-cli does.
func buildBundle(t *testing.T, release string, entries ...bundleEntry) []byte {
	t.Helper()
	files := map[string]any{}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		files[e.path] = map[string]any{"url": e.url, "type": e.typ, "headers": e.headers}
		w, err := zw.Create(e.path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(e.content)
	}
	m := map[string]any{"files": files, "org": "acme"}
	if release != "" {
		m["release"] = release
	}
	mb, _ := json.Marshal(m)
	w, _ := zw.Create("manifest.json")
	_, _ = w.Write(mb)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func fixtureBundle(t *testing.T) []byte {
	return buildBundle(t, "",
		bundleEntry{"files/_/_/app.min.js", "~/app.min.js", "minified_source",
			map[string]string{"debug-id": fixtureDebugID, "sourcemap": "app.min.js.map"}, readFixture(t, "app.min.js")},
		bundleEntry{"files/_/_/app.min.js.map", "~/app.min.js.map", "source_map",
			map[string]string{"debug-id": fixtureDebugID}, readFixture(t, "app.min.js.map")},
	)
}

func sha1hex(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}

// chunks splits b like sentry-cli.
func chunks(b []byte, size int) [][]byte {
	var out [][]byte
	for len(b) > 0 {
		n := min(size, len(b))
		out = append(out, b[:n])
		b = b[n:]
	}
	return out
}

// storeBundle uploads a bundle for project slugs through the service (chunks put directly).
func (e *env) storeBundle(t *testing.T, bundle []byte, version string, projects ...string) {
	t.Helper()
	var names []string
	for _, c := range chunks(bundle, 1<<20) {
		names = append(names, sha1hex(c))
		if _, err := e.blobs.Put(bg(), sourcemaps.NSChunks, sha1hex(c), bytes.NewReader(c)); err != nil {
			t.Fatal(err)
		}
	}
	res, err := e.svc.Assemble(bg(), agentCaller(), sourcemaps.AssembleRequest{Checksum: sha1hex(bundle), Chunks: names,
		Projects: projects, Version: version})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; res.State != sourcemaps.StateOK && i < 100; i++ {
		if res.State == sourcemaps.StateError {
			t.Fatalf("assemble error: %v", *res.Detail)
		}
		time.Sleep(20 * time.Millisecond)
		res, err = e.svc.Assemble(bg(), agentCaller(), sourcemaps.AssembleRequest{Checksum: sha1hex(bundle), Chunks: names,
			Projects: projects, Version: version})
		if err != nil {
			t.Fatal(err)
		}
	}
	if res.State != sourcemaps.StateOK {
		t.Fatalf("assemble state %s", res.State)
	}
}

func count(t *testing.T, d *db.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.Read().QueryRowContext(bg(), q, args...).Scan(&n); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}
