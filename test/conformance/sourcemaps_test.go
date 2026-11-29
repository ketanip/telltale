package conformance

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/uptrace/bun"

	et "github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/modules/sourcemaps"
	_ "github.com/ketanip/telltale/internal/modules/sourcemaps/diskblob"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
	"github.com/ketanip/telltale/test/conformance/runner"
)

type slugProjects struct{}

func (slugProjects) ProjectIDBySlug(context.Context, string) (int64, error) { return 1, nil }

// TestMinifiedEventSymbolicates replays the captured browser/exception_minified event through ingest,
// uploads the bundle it was captured from (fixtures/browser/_sourcemaps, debug ID matching the event)
// and checks that symbolication maps the minified frame to the original app-min.js source before
// grouping (grouping version 2, original file and function in the components and culprit).
func TestMinifiedEventSymbolicates(t *testing.T) {
	fixtures, errs := runner.LoadFixtures(fixturesDir(t))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	var fx *runner.Fixture
	for _, f := range fixtures {
		if f.Scenario() == "browser/exception_minified" {
			fx = f
		}
	}
	if fx == nil {
		t.Fatal("fixture browser/exception_minified not found")
	}
	h := newHarness(fx)
	srv := httptest.NewServer(h.mux)
	defer srv.Close()
	client := runner.NewFixtureClient()
	defer client.CloseIdleConnections()
	if _, err := runner.Replay(client, srv.URL, fx.Requests[0], nil); err != nil {
		t.Fatal(err)
	}
	var ev *ingest.EventItem
	for _, u := range h.units {
		if e, ok := u.(*ingest.EventItem); ok {
			ev = e
		}
	}
	if ev == nil {
		t.Fatal("ingest kept no event")
	}
	ev.ProjectID = 1
	minified, err := et.Prepare(ev)
	if err != nil {
		t.Fatal(err)
	}

	// A database with project 1 and the bundle uploaded for it.
	dir := t.TempDir()
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(dir, "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES ('web-app', 'Web app', 0, 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	blobs, err := sourcemaps.BlobStores.Open("disk", sourcemaps.BlobStoreConfig{DataDir: filepath.Join(dir, "data")})
	if err != nil {
		t.Fatal(err)
	}
	svc := sourcemaps.New(sourcemaps.Deps{DB: d, Blobs: blobs, Projects: slugProjects{}, Logger: slog.New(slog.DiscardHandler)},
		sourcemaps.Options{})
	defer svc.Close()

	debugID := ev.Record.DebugIDs[0].DebugID
	smDir := filepath.Join(fixturesDir(t), "browser", "_sourcemaps")
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	files := map[string]any{}
	for _, f := range []struct{ name, typ string }{{"app.min.js", "minified_source"}, {"app.min.js.map", "source_map"}} {
		b, err := os.ReadFile(filepath.Join(smDir, f.name))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := zw.Create("files/_/_/" + f.name)
		_, _ = w.Write(b)
		files["files/_/_/"+f.name] = map[string]any{"url": "~/" + f.name, "type": f.typ,
			"headers": map[string]string{"debug-id": debugID}}
	}
	mb, _ := json.Marshal(map[string]any{"files": files})
	w, _ := zw.Create("manifest.json")
	_, _ = w.Write(mb)
	_ = zw.Close()
	bundle := zbuf.Bytes()
	sum := sha1.Sum(bundle)
	if _, err := blobs.Put(ctx, sourcemaps.NSChunks, hex.EncodeToString(sum[:]), bytes.NewReader(bundle)); err != nil {
		t.Fatal(err)
	}
	caller := sourcemaps.Caller{Actor: activity.UserActor(1, "ci", activity.ViaCLI)}
	req := sourcemaps.AssembleRequest{Checksum: hex.EncodeToString(sum[:]), Chunks: []string{hex.EncodeToString(sum[:])},
		Projects: []string{"web-app"}}
	res, err := svc.Assemble(ctx, caller, req)
	for i := 0; err == nil && res.State != sourcemaps.StateOK && res.State != sourcemaps.StateError && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
		res, err = svc.Assemble(ctx, caller, req)
	}
	if err != nil || res.State != sourcemaps.StateOK {
		t.Fatalf("assemble %+v %v", res, err)
	}

	if !svc.Symbolicate(ctx, ev) {
		t.Fatalf("not symbolicated: %s", ev.Payload)
	}
	if f := ev.Record.Frame; f.Function != "chargeCard" || f.Filename != "/browser/app-min.js" || *f.Lineno != 15 {
		t.Errorf("top frame %+v", f)
	}
	p, err := et.PrepareSymbolicated(ev)
	if err != nil {
		t.Fatal(err)
	}
	if p.Group.Version != et.GroupingVersion || p.Group.Hash == minified.Group.Hash {
		t.Errorf("grouping %+v", p.Group)
	}
	if want := "frame:f:/browser/app-min.js|fn:chargeCard"; p.Group.Components[len(p.Group.Components)-1] != want {
		t.Errorf("components %v", p.Group.Components)
	}
	if p.Group.Culprit != "/browser/app-min.js in chargeCard" {
		t.Errorf("culprit %q (minified: %q)", p.Group.Culprit, minified.Group.Culprit)
	}
}
