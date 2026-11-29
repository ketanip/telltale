package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// projectKey is one load-test project and its DSN key.
type projectKey struct {
	Slug      string `json:"slug"`
	ProjectID int64  `json:"project_id"`
	PublicKey string `json:"public_key"`
}

// state is what `setup` writes and `run` reads.
type state struct {
	URL      string                `json:"url"`
	Token    string                `json:"token"`
	Org      string                `json:"org"`
	Projects map[string]projectKey `json:"projects"` // by SDK
}

// api is a small JSON client for the management API (session cookie or bearer token).
type api struct {
	base   string
	token  string
	client *http.Client
}

func (a *api) do(method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.base+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", a.base)
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, rb)
	}
	if out != nil {
		if err := json.Unmarshal(rb, out); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

// setup signs in with the one-time admin password, sets a new one, creates an admin API token and one
// project per SDK, and uploads the browser fixture bundle's source map for the minified events.
func setup(base, oneTime, newPassword, repo, out string) error {
	jar, _ := cookiejar.New(nil)
	a := &api{base: strings.TrimRight(base, "/"), client: &http.Client{Jar: jar, Timeout: 30 * time.Second}}
	if _, err := a.do("POST", "/api/v1/auth/sign-in", map[string]string{"username": "admin", "password": oneTime}, nil); err != nil {
		return err
	}
	if _, err := a.do("POST", "/api/v1/auth/password", map[string]string{"current_password": oneTime, "new_password": newPassword}, nil); err != nil {
		return err
	}
	var tok struct {
		Secret string `json:"secret"`
	}
	if _, err := a.do("POST", "/api/v1/tokens", map[string]any{"kind": "api", "name": "loadtest", "scopes": []string{"admin"},
		"rate_limit_per_minute": 100000}, &tok); err != nil {
		return err
	}
	a.token = tok.Secret
	a.client.Jar = nil
	var org struct {
		Slug string `json:"slug"`
	}
	if _, err := a.do("GET", "/api/v1/org", nil, &org); err != nil {
		return err
	}
	st := state{URL: a.base, Token: tok.Secret, Org: org.Slug, Projects: map[string]projectKey{}}
	for sdk, slug := range sdkProject {
		platform := map[string]string{"python": "python", "node": "node", "browser": "javascript"}[sdk]
		var p struct {
			Project struct {
				ID int64 `json:"id"`
			} `json:"project"`
			ID int64 `json:"id"`
		}
		// The project may exist already (created offline with `telltale project create`, e.g. to switch spike
		// sampling off for capacity runs); create it otherwise.
		if code, _ := a.do("GET", "/api/v1/projects/"+slug, nil, nil); code != http.StatusOK {
			if _, err := a.do("POST", "/api/v1/projects", map[string]string{"slug": slug, "name": slug, "platform": platform}, &p); err != nil {
				return err
			}
		}
		var keys struct {
			Keys []struct {
				ProjectID int64  `json:"project_id"`
				PublicKey string `json:"public_key"`
			} `json:"keys"`
		}
		if _, err := a.do("GET", "/api/v1/projects/"+slug+"/keys", nil, &keys); err != nil {
			return err
		}
		if len(keys.Keys) == 0 {
			return fmt.Errorf("project %s has no key", slug)
		}
		if _, err := a.do("PATCH", "/api/v1/projects/"+slug, map[string]any{"allowed_origins": []string{"*"}}, nil); err != nil {
			return err
		}
		st.Projects[sdk] = projectKey{Slug: slug, ProjectID: keys.Keys[0].ProjectID, PublicKey: keys.Keys[0].PublicKey}
	}
	if err := uploadSourceMaps(a, st.Org, st.Projects["browser"].Slug, repo); err != nil {
		return fmt.Errorf("source maps: %w", err)
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	return os.WriteFile(out, b, 0o600)
}

// uploadSourceMaps sends the debug-ID bundle of fixtures/browser/_sourcemaps the way sentry-cli does:
// chunk-upload then artifactbundle/assemble (polled until ok).
func uploadSourceMaps(a *api, org, project, repo string) error {
	root := fixturesRoot(repo)
	raw, err := os.ReadFile(filepath.Join(root, "browser", "exception_minified", "body.bin"))
	if err != nil {
		return err
	}
	debugID := ""
	if i := bytes.Index(raw, []byte(`"debug_id":"`)); i >= 0 {
		rest := raw[i+len(`"debug_id":"`):]
		if j := bytes.IndexByte(rest, '"'); j > 0 {
			debugID = string(rest[:j])
		}
	}
	if debugID == "" {
		return fmt.Errorf("no debug_id in the minified fixture")
	}
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	files := map[string]any{}
	for _, f := range []struct{ name, typ string }{{"app.min.js", "minified_source"}, {"app.min.js.map", "source_map"}} {
		b, err := os.ReadFile(filepath.Join(root, "browser", "_sourcemaps", f.name))
		if err != nil {
			return err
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
	checksum := hex.EncodeToString(sum[:])

	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file_gzip", checksum)
	gz := gzip.NewWriter(fw)
	_, _ = gz.Write(bundle)
	_ = gz.Close()
	_ = mw.Close()
	req, _ := http.NewRequest("POST", a.base+"/api/0/organizations/"+org+"/chunk-upload/", &mp)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	rb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("chunk-upload: %d %s", resp.StatusCode, rb)
	}
	in := map[string]any{"checksum": checksum, "chunks": []string{checksum}, "projects": []string{project}}
	for i := 0; i < 200; i++ {
		var res struct {
			State  string `json:"state"`
			Detail string `json:"detail"`
		}
		if _, err := a.do("POST", "/api/0/organizations/"+org+"/artifactbundle/assemble/", in, &res); err != nil {
			return err
		}
		switch res.State {
		case "ok":
			return nil
		case "error":
			return fmt.Errorf("assemble: %s", res.Detail)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("assemble did not finish")
}

func readState(path string) (*state, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st state
	return &st, json.Unmarshal(b, &st)
}
