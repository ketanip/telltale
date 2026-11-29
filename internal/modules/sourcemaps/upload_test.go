package sourcemaps_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/modules/sourcemaps"
	"github.com/ketanip/telltale/internal/platform/activity"
)

type fakeAuth struct{}

func (fakeAuth) AuthenticateUpload(_ context.Context, bearer, action string) (sourcemaps.Caller, error) {
	switch bearer {
	case "tt_api_writer":
		return sourcemaps.Caller{Actor: activity.UserActor(3, "ci", activity.ViaCLI), Details: map[string]any{}}, nil
	case "tt_api_reader":
		if action == sourcemaps.ActionRead {
			return sourcemaps.Caller{Actor: activity.UserActor(4, "viewer", activity.ViaCLI)}, nil
		}
		return sourcemaps.Caller{}, sourcemaps.ErrForbidden
	case "tt_api_limited":
		return sourcemaps.Caller{}, sourcemaps.ErrRateLimited
	}
	return sourcemaps.Caller{}, sourcemaps.ErrUnauthorized
}

type fakeOrgs struct{}

func (fakeOrgs) ResolveOrgSlug(_ context.Context, slug string) (bool, error) {
	return slug == "acme", nil
}

func newServer(t *testing.T, opt sourcemaps.Options) (*env, *httptest.Server) {
	en := newEnv(t, opt)
	mux := http.NewServeMux()
	// The releases module's sentry-cli patterns, mounted on the same mux in wire.go: must not conflict.
	for _, p := range []string{"/api/0/organizations/{org}/releases/", "/api/0/organizations/{org}/repos/",
		"/api/0/projects/{org}/{project}/releases/"} {
		mux.Handle("/tt"+p, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(299) }))
	}
	sourcemaps.Mount(mux, sourcemaps.NewHandler(en.svc, fakeAuth{}, fakeOrgs{}), "/tt")
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return en, srv
}

func do(t *testing.T, method, url, token, ctype string, body io.Reader) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, url, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestSentryCLIUploadFlow(t *testing.T) {
	en, srv := newServer(t, sourcemaps.Options{ChunkSize: 64 << 10, MaxRequestSize: 256 << 10,
		BaseURL: "https://telltale.example.test/tt"})
	base := srv.URL + "/tt/api/0/organizations/acme"

	// 1. Options.
	code, b := do(t, "GET", base+"/chunk-upload/", "tt_api_writer", "", nil)
	var opts map[string]any
	_ = json.Unmarshal(b, &opts)
	if code != 200 || opts["url"] != "https://telltale.example.test/tt/api/0/organizations/acme/chunk-upload/" ||
		opts["chunkSize"] != float64(64<<10) || opts["hashAlgorithm"] != "sha1" || opts["chunksPerRequest"] != float64(4) {
		t.Fatalf("options %d %s", code, b)
	}
	if !strings.Contains(string(b), `"artifact_bundles"`) || !strings.Contains(string(b), `"gzip"`) {
		t.Fatalf("capabilities %s", b)
	}

	bundle := fixtureBundle(t)
	parts := chunks(bundle, 64<<10)
	var names []string
	for _, p := range parts {
		names = append(names, sha1hex(p))
	}
	assemble := func() sourcemaps.AssembleResponse {
		body, _ := json.Marshal(map[string]any{"checksum": sha1hex(bundle), "chunks": names, "projects": []string{"web-app"}})
		code, b := do(t, "POST", base+"/artifactbundle/assemble/", "tt_api_writer", "application/json", bytes.NewReader(body))
		var r sourcemaps.AssembleResponse
		if err := json.Unmarshal(b, &r); code != 200 || err != nil {
			t.Fatalf("assemble %d %s", code, b)
		}
		return r
	}
	// 2. artifact_bundles_v2: ask first.
	r := assemble()
	if r.State != sourcemaps.StateNotFound || len(r.MissingChunks) != len(parts) {
		t.Fatalf("first assemble %+v", r)
	}
	// 3. Upload chunks, 4 per request, gzip and raw mixed.
	for i := 0; i < len(parts); i += 4 {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for j := i; j < min(i+4, len(parts)); j++ {
			if j%2 == 0 {
				w, _ := mw.CreateFormFile("file_gzip", names[j])
				zw := gzip.NewWriter(w)
				_, _ = zw.Write(parts[j])
				_ = zw.Close()
			} else {
				w, _ := mw.CreateFormFile("file", names[j])
				_, _ = w.Write(parts[j])
			}
		}
		_ = mw.Close()
		if code, b := do(t, "POST", base+"/chunk-upload/", "tt_api_writer", mw.FormDataContentType(), &buf); code != 200 {
			t.Fatalf("chunk upload %d %s", code, b)
		}
	}
	// 4. Assemble and poll.
	r = assemble()
	for i := 0; r.State != sourcemaps.StateOK && i < 100; i++ {
		if r.State == sourcemaps.StateError || r.State == sourcemaps.StateNotFound {
			t.Fatalf("assemble %+v", r)
		}
		time.Sleep(20 * time.Millisecond)
		r = assemble()
	}
	if r.State != sourcemaps.StateOK {
		t.Fatalf("never ok: %+v", r)
	}
	if n := count(t, en.db, `SELECT count(*) FROM sourcemap_files WHERE debug_id IS NOT NULL`); n != 2 {
		t.Errorf("files with debug id %d", n)
	}
	if n := count(t, en.db, `SELECT count(*) FROM activity_log WHERE action = 'sourcemap.upload' AND actor_name = 'ci'
		AND via = 'cli' AND project_id = 1 AND target_type = 'artifact_bundle'`); n != 1 {
		t.Errorf("activity entries %d", n)
	}
	chunksLeft := 0
	_ = en.blobs.Walk(bg(), sourcemaps.NSChunks, func(string, int64, time.Time) error { chunksLeft++; return nil })
	if chunksLeft != 0 {
		t.Errorf("%d chunks left after assembly", chunksLeft)
	}
	// 5. A CI re-run: ok at once, no chunk needed, no new activity.
	if r = assemble(); r.State != sourcemaps.StateOK {
		t.Fatalf("re-run %+v", r)
	}
	if n := count(t, en.db, `SELECT count(*) FROM activity_log WHERE action = 'sourcemap.upload'`); n != 1 {
		t.Errorf("activity after re-run %d", n)
	}

	// A bad chunk name is refused.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	w, _ := mw.CreateFormFile("file", strings.Repeat("ab", 20))
	_, _ = w.Write([]byte("not matching"))
	_ = mw.Close()
	if code, _ := do(t, "POST", base+"/chunk-upload/", "tt_api_writer", mw.FormDataContentType(), &buf); code != 400 {
		t.Errorf("checksum mismatch accepted: %d", code)
	}
	// Unknown project.
	body := `{"checksum":"` + sha1hex(bundle) + `","chunks":[],"projects":["nope"]}`
	if code, b := do(t, "POST", base+"/artifactbundle/assemble/", "tt_api_writer", "application/json", strings.NewReader(body)); code != 400 {
		t.Errorf("unknown project %d %s", code, b)
	}
	// The releases routes still reach their handler.
	if code, _ := do(t, "GET", base+"/releases/", "tt_api_writer", "", nil); code != 299 {
		t.Errorf("releases list routed to %d", code)
	}
	if code, _ := do(t, "GET", base+"/releases/web-app@1.0.0/", "tt_api_writer", "", nil); code != 299 {
		t.Errorf("release info routed to %d", code)
	}
}

func TestAssembleChecksumMismatch(t *testing.T) {
	en := newEnv(t, sourcemaps.Options{})
	data := []byte("PK not really a zip")
	if _, err := en.blobs.Put(bg(), sourcemaps.NSChunks, sha1hex(data), bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	req := sourcemaps.AssembleRequest{Checksum: strings.Repeat("0", 40), Chunks: []string{sha1hex(data)}, Projects: []string{"web-app"}}
	r, err := en.svc.Assemble(bg(), agentCaller(), req)
	for i := 0; err == nil && r.State != sourcemaps.StateError && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
		r, err = en.svc.Assemble(bg(), agentCaller(), req)
	}
	if err != nil || r.State != sourcemaps.StateError || r.Detail == nil || !strings.Contains(*r.Detail, "checksum mismatch") {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestLegacyReleaseFiles(t *testing.T) {
	en, srv := newServer(t, sourcemaps.Options{})
	base := srv.URL + "/tt/api/0/projects/acme/web-app/releases/web-app@1.0.0/files/"
	upload := func(name string, content []byte, headers ...string) (int, map[string]any) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		w, _ := mw.CreateFormFile("file", "app.min.js")
		_, _ = w.Write(content)
		_ = mw.WriteField("name", name)
		for _, h := range headers {
			_ = mw.WriteField("header", h)
		}
		_ = mw.Close()
		code, b := do(t, "POST", base, "tt_api_writer", mw.FormDataContentType(), &buf)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return code, out
	}
	code, f := upload("~/app.min.js", readFixture(t, "app.min.js"), "Sourcemap: app.min.js.map")
	if code != 201 || f["name"] != "~/app.min.js" || f["dist"] != nil || f["sha1"] != sha1hex(readFixture(t, "app.min.js")) {
		t.Fatalf("upload %d %v", code, f)
	}
	if h, _ := f["headers"].(map[string]any); h["Sourcemap"] != "app.min.js.map" {
		t.Errorf("headers %v", f["headers"])
	}
	if code, _ := upload("~/app.min.js", []byte("again")); code != 409 {
		t.Errorf("duplicate name %d", code)
	}
	if code, _ := upload("~/app.min.js.map", readFixture(t, "app.min.js.map")); code != 201 {
		t.Errorf("map upload %d", code)
	}
	code, b := do(t, "GET", base, "tt_api_reader", "", nil)
	var list []map[string]any
	_ = json.Unmarshal(b, &list)
	if code != 200 || len(list) != 2 {
		t.Fatalf("list %d %s", code, b)
	}
	id := f["id"].(string)
	if code, b := do(t, "GET", base+id+"/?download=1", "tt_api_reader", "", nil); code != 200 || !bytes.Equal(b, readFixture(t, "app.min.js")) {
		t.Errorf("download %d (%d bytes)", code, len(b))
	}
	if code, _ := do(t, "DELETE", base+id+"/", "tt_api_reader", "", nil); code != 403 {
		t.Errorf("reader delete %d", code)
	}
	if code, _ := do(t, "DELETE", base+id+"/", "tt_api_writer", "", nil); code != 204 {
		t.Errorf("delete %d", code)
	}
	if code, _ := do(t, "GET", base+id+"/", "tt_api_reader", "", nil); code != 404 {
		t.Errorf("deleted file %d", code)
	}
	if n := count(t, en.db, `SELECT count(*) FROM activity_log WHERE action IN ('release_file.upload', 'release_file.delete')
		AND project_id = 1`); n != 3 {
		t.Errorf("activity %d", n)
	}
}

func TestUploadAuth(t *testing.T) {
	_, srv := newServer(t, sourcemaps.Options{})
	url := srv.URL + "/tt/api/0/organizations/acme/chunk-upload/"
	for token, want := range map[string]int{"": 401, "bogus": 401, "tt_api_reader": 403, "tt_api_limited": 429, "tt_api_writer": 200} {
		if code, _ := do(t, "GET", url, token, "", nil); code != want {
			t.Errorf("token %q: %d, want %d", token, code, want)
		}
	}
	if code, _ := do(t, "GET", srv.URL+"/tt/api/0/organizations/other/chunk-upload/", "tt_api_writer", "", nil); code != 404 {
		t.Errorf("unknown org %d", code)
	}
}

func TestCleanup(t *testing.T) {
	en := newEnv(t, sourcemaps.Options{Retention: 30 * 24 * time.Hour})
	en.storeBundle(t, fixtureBundle(t), "", "web-app")
	stale := []byte("a chunk nobody assembled")
	if _, err := en.blobs.Put(bg(), sourcemaps.NSChunks, sha1hex(stale), bytes.NewReader(stale)); err != nil {
		t.Fatal(err)
	}
	res, err := en.svc.Cleanup(bg())
	if err != nil || res != (sourcemaps.CleanupResult{}) {
		t.Fatalf("fresh clean-up %+v %v", res, err)
	}
	// The fake clock moves 31 days on; blob mtimes are real, so they look old from there.
	en.clk.Advance(31 * 24 * time.Hour)
	res, err = en.svc.Cleanup(bg())
	if err != nil || res.Bundles != 1 || res.Chunks != 1 || res.Blobs != 2 {
		t.Fatalf("clean-up %+v %v", res, err)
	}
	if n := count(t, en.db, `SELECT count(*) FROM sourcemap_files`); n != 0 {
		t.Errorf("files left %d", n)
	}
	if n := count(t, en.db, `SELECT count(*) FROM activity_log WHERE action = 'sourcemap.retention' AND actor_type = 'system'`); n != 1 {
		t.Errorf("retention activity %d", n)
	}
	if en.svc.Symbolicate(bg(), fixtureEvent(t, 1, true)) {
		t.Error("symbolicated after clean-up")
	}
}
