package sourcemaps

import (
	"archive/zip"
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Artifact bundle assembly (sentry-cli `sourcemaps upload`, task 12.1).
//
// sentry-cli zips the files with a manifest.json, splits the zip into chunks (SHA-1 named), and calls
// assemble with the zip's SHA-1 and the chunk list. Missing chunks are answered with state not_found and
// missingChunks (sentry-cli then uploads those and calls again; with the artifact_bundles_v2 capability it
// asks before uploading anything). Once every chunk is stored the bundle is assembled in the background:
// created → assembling → ok | error. The request waits up to Options.AssembleWait; sentry-cli polls the
// same endpoint until ok or error. A bundle already stored answers ok at once (re-runs of CI are free).

// Assemble states (Sentry's ChunkFileState).
const (
	StateNotFound   = "not_found"
	StateCreated    = "created"
	StateAssembling = "assembling"
	StateOK         = "ok"
	StateError      = "error"
)

// AssembleRequest is the body of POST .../artifactbundle/assemble/.
type AssembleRequest struct {
	Checksum   string   `json:"checksum"`
	Chunks     []string `json:"chunks"`
	Projects   []string `json:"projects"`
	Version    string   `json:"version"`
	Dist       string   `json:"dist"`
	projectIDs []int64
}

// AssembleResponse is Sentry's answer.
type AssembleResponse struct {
	State         string   `json:"state"`
	MissingChunks []string `json:"missingChunks"`
	Detail        *string  `json:"detail"`
}

type assembly struct {
	state  string
	detail string
	done   chan struct{}
	ended  time.Time
}

func isHex40(s string) bool {
	if len(s) != 40 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

// Assemble runs one assemble call for caller.
func (s *Service) Assemble(ctx context.Context, c Caller, req AssembleRequest) (AssembleResponse, error) {
	req.Checksum = strings.ToLower(strings.TrimSpace(req.Checksum))
	if !isHex40(req.Checksum) {
		return AssembleResponse{}, fmt.Errorf("%w: checksum must be a SHA-1 hex digest", ErrInvalid)
	}
	if len(req.Chunks) > 100_000 {
		return AssembleResponse{}, fmt.Errorf("%w: too many chunks", ErrInvalid)
	}
	for i, ch := range req.Chunks {
		req.Chunks[i] = strings.ToLower(ch)
		if !isHex40(req.Chunks[i]) {
			return AssembleResponse{}, fmt.Errorf("%w: chunks must be SHA-1 hex digests", ErrInvalid)
		}
	}
	if len(req.Version) > 200 || len(req.Dist) > 64 {
		return AssembleResponse{}, fmt.Errorf("%w: version or dist too long", ErrInvalid)
	}
	if len(req.Projects) == 0 {
		return AssembleResponse{}, fmt.Errorf("%w: projects: This field is required.", ErrInvalid)
	}
	seen := map[int64]bool{}
	for _, slug := range req.Projects {
		id, err := s.projects.ProjectIDBySlug(ctx, slug)
		if err != nil {
			return AssembleResponse{}, fmt.Errorf("%w: One or more projects are invalid", ErrInvalid)
		}
		if !seen[id] {
			seen[id] = true
			req.projectIDs = append(req.projectIDs, id)
		}
	}
	sort.Slice(req.projectIDs, func(i, j int) bool { return req.projectIDs[i] < req.projectIDs[j] })
	sum, _ := hex.DecodeString(req.Checksum)

	// Already stored: link any new projects, answer ok.
	if ok, err := s.linkExisting(ctx, c, sum, req); err != nil {
		return AssembleResponse{}, err
	} else if ok {
		return AssembleResponse{State: StateOK, MissingChunks: []string{}}, nil
	}

	key := req.Checksum + "\x00" + req.Version + "\x00" + req.Dist
	s.mu.Lock()
	s.pruneAssemblies()
	a := s.assemblies[key]
	s.mu.Unlock()
	if a != nil {
		return s.wait(ctx, a, 0), nil
	}

	var missing []string
	for _, ch := range req.Chunks {
		if _, err := s.blobs.Stat(ctx, NSChunks, ch); errors.Is(err, ErrBlobNotFound) {
			missing = append(missing, ch)
		} else if err != nil {
			return AssembleResponse{}, err
		}
	}
	if len(req.Chunks) == 0 || len(missing) > 0 {
		if missing == nil {
			missing = []string{}
		}
		return AssembleResponse{State: StateNotFound, MissingChunks: missing}, nil
	}

	s.mu.Lock()
	if a = s.assemblies[key]; a == nil {
		a = &assembly{state: StateCreated, done: make(chan struct{})}
		s.assemblies[key] = a
		s.wg.Add(1)
		go s.runAssembly(a, c, sum, req)
	}
	s.mu.Unlock()
	return s.wait(ctx, a, s.opt.AssembleWait), nil
}

func (s *Service) wait(ctx context.Context, a *assembly, d time.Duration) AssembleResponse {
	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-a.done:
		case <-t.C:
		case <-ctx.Done():
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := AssembleResponse{State: a.state, MissingChunks: []string{}}
	if a.detail != "" {
		d := a.detail
		r.Detail = &d
	}
	return r
}

// pruneAssemblies forgets finished assemblies after 10 minutes (the bundle row answers ok from then on;
// an error can be retried). Caller holds s.mu.
func (s *Service) pruneAssemblies() {
	now := time.Now()
	for k, a := range s.assemblies {
		if !a.ended.IsZero() && now.Sub(a.ended) > 10*time.Minute {
			delete(s.assemblies, k)
		}
	}
}

func (s *Service) runAssembly(a *assembly, c Caller, sum []byte, req AssembleRequest) {
	defer s.wg.Done()
	select {
	case s.sem <- struct{}{}:
	case <-s.ctx.Done():
		s.finish(a, StateError, "server shutting down")
		return
	}
	defer func() { <-s.sem }()
	s.mu.Lock()
	a.state = StateAssembling
	s.mu.Unlock()
	err := s.assemble(s.ctx, c, sum, req)
	if err != nil {
		s.log.Warn("artifact bundle assembly failed", "checksum", req.Checksum, "err", err)
		msg := strings.TrimPrefix(err.Error(), "sourcemaps: invalid request: ")
		s.finish(a, StateError, msg)
		return
	}
	// Chunks are not needed once the bundle is stored. Remove them before reporting ok, so a client (or test)
	// that sees ok never sees leftover chunks.
	for _, ch := range req.Chunks {
		_ = s.blobs.Delete(s.ctx, NSChunks, ch)
	}
	s.finish(a, StateOK, "")
}

func (s *Service) finish(a *assembly, state, detail string) {
	s.mu.Lock()
	a.state, a.detail, a.ended = state, detail, time.Now()
	s.mu.Unlock()
	close(a.done)
}

// linkExisting answers whether the bundle is already stored; it links projects it was not uploaded for yet.
func (s *Service) linkExisting(ctx context.Context, c Caller, sum []byte, req AssembleRequest) (bool, error) {
	var id int64
	err := s.db.Read().QueryRowContext(ctx, `SELECT id FROM artifact_bundles WHERE checksum = ? AND release = ? AND dist = ?`,
		sum, req.Version, req.Dist).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		for _, pid := range req.projectIDs {
			res, err := tx.ExecContext(ctx, `INSERT INTO artifact_bundle_projects (project_id, bundle_id, created_at)
				VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, pid, id, s.clock.Now().UnixMilli())
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 1 {
				if err := s.record(ctx, tx, c.Actor, activity.Entry{Action: "sourcemap.upload", TargetType: "artifact_bundle",
					TargetID: id, ProjectID: pid, Details: withDetails(c.Details, map[string]any{
						"checksum": req.Checksum, "release": req.Version, "dist": req.Dist, "reused": true})}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		s.invalidateHas()
	}
	return err == nil, err
}

// manifest is the artifact bundle's manifest.json.
type manifest struct {
	Files map[string]struct {
		URL     string            `json:"url"`
		Type    string            `json:"type"`
		Headers map[string]string `json:"headers"`
	} `json:"files"`
	Release string `json:"release"`
	Dist    string `json:"dist"`
}

type bundleFile struct {
	url     string
	kind    string
	debugID []byte
	sha1    []byte
	size    int64
	headers map[string]string
}

// Bundle limits.
const maxBundleFiles = 20_000

// assemble concatenates the chunks into a temp file, checks the checksum, stores every file and indexes
// the bundle in one transaction (with its activity entries).
func (s *Service) assemble(ctx context.Context, c Caller, sum []byte, req AssembleRequest) error {
	tmp, err := os.CreateTemp("", "telltale-bundle-*.zip")
	if err != nil {
		return err
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()
	h := sha1.New()
	var size int64
	for _, ch := range req.Chunks {
		r, err := s.blobs.Open(ctx, NSChunks, ch)
		if err != nil {
			return fmt.Errorf("%w: chunk %s is missing", ErrInvalid, ch)
		}
		n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, s.opt.MaxBundleSize-size+1))
		_ = r.Close()
		if err != nil {
			return err
		}
		size += n
		if size > s.opt.MaxBundleSize {
			return fmt.Errorf("%w: bundle larger than %d bytes", ErrInvalid, s.opt.MaxBundleSize)
		}
	}
	if got := h.Sum(nil); string(got) != string(sum) {
		return fmt.Errorf("%w: checksum mismatch (got %x)", ErrInvalid, got)
	}
	zr, err := zip.NewReader(tmp, size)
	if err != nil {
		return fmt.Errorf("%w: bundle is not a zip archive", ErrInvalid)
	}
	files, release, dist, err := s.readBundle(ctx, zr)
	if err != nil {
		return err
	}
	if req.Version != "" {
		release, dist = req.Version, req.Dist
	}
	if len(release) > 200 || len(dist) > 64 {
		return fmt.Errorf("%w: release or dist too long", ErrInvalid)
	}
	now := s.clock.Now().UnixMilli()
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, `INSERT INTO artifact_bundles (checksum, release, dist, file_count, size, created_at)
			VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (checksum, release, dist) DO UPDATE SET file_count = excluded.file_count
			RETURNING id`, sum, release, dist, len(files), size, now).Scan(&id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sourcemap_files WHERE bundle_id = ?`, id); err != nil {
			return err
		}
		for _, f := range files {
			hj, _ := json.Marshal(f.headers)
			var dbg any
			if f.debugID != nil {
				dbg = f.debugID
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO sourcemap_files (bundle_id, release, dist, url, kind, debug_id, sha1,
				size, headers, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, release, dist, f.url, f.kind, dbg, f.sha1, f.size, string(hj), now); err != nil {
				return err
			}
		}
		for _, pid := range req.projectIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO artifact_bundle_projects (project_id, bundle_id, created_at)
				VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, pid, id, now); err != nil {
				return err
			}
			if err := s.record(ctx, tx, c.Actor, activity.Entry{Action: "sourcemap.upload", TargetType: "artifact_bundle",
				TargetID: id, ProjectID: pid, Details: withDetails(c.Details, map[string]any{"checksum": req.Checksum,
					"release": release, "dist": dist, "files": len(files), "size": size})}); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.invalidateHas()
	}
	return err
}

// readBundle parses manifest.json and stores every listed file.
func (s *Service) readBundle(ctx context.Context, zr *zip.Reader) ([]bundleFile, string, string, error) {
	byName := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		byName[f.Name] = f
	}
	mf := byName["manifest.json"]
	if mf == nil {
		return nil, "", "", fmt.Errorf("%w: bundle has no manifest.json", ErrInvalid)
	}
	mb, err := readZip(mf, 16<<20)
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: manifest.json: %v", ErrInvalid, err)
	}
	var m manifest
	if err := json.Unmarshal(mb, &m); err != nil {
		return nil, "", "", fmt.Errorf("%w: manifest.json is not valid JSON", ErrInvalid)
	}
	if len(m.Files) > maxBundleFiles {
		return nil, "", "", fmt.Errorf("%w: more than %d files", ErrInvalid, maxBundleFiles)
	}
	names := make([]string, 0, len(m.Files))
	for n := range m.Files {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []bundleFile
	mapDebugIDs := map[string][]byte{} // map URL → debug ID taken from its minified file
	for _, name := range names {
		e := m.Files[name]
		zf := byName[name]
		if zf == nil || e.URL == "" || len(e.URL) > 2048 {
			continue // listed but absent, or no URL: nothing to index
		}
		content, err := readZip(zf, s.opt.MaxFileSize)
		if err != nil {
			return nil, "", "", fmt.Errorf("%w: %s: %v", ErrInvalid, name, err)
		}
		sum, err := s.putFile(ctx, content)
		if err != nil {
			return nil, "", "", err
		}
		f := bundleFile{url: e.URL, kind: fileKind(e.Type), sha1: sum, size: int64(len(content)), headers: e.Headers}
		if f.headers == nil {
			f.headers = map[string]string{}
		}
		for k, v := range f.headers {
			if strings.EqualFold(k, "debug-id") || strings.EqualFold(k, "debug_id") {
				f.debugID = parseDebugID(v)
			}
		}
		if f.kind == "minified_source" && f.debugID != nil {
			if ref := headerFold(f.headers, "sourcemap", "x-sourcemap"); ref != "" {
				mapDebugIDs[resolveRef(f.url, ref)] = f.debugID
			}
		}
		out = append(out, f)
	}
	for i := range out {
		if out[i].kind == "source_map" && out[i].debugID == nil {
			out[i].debugID = mapDebugIDs[out[i].url]
		}
	}
	return out, m.Release, m.Dist, nil
}

func headerFold(h map[string]string, names ...string) string {
	for _, n := range names {
		for k, v := range h {
			if strings.EqualFold(k, n) {
				return v
			}
		}
	}
	return ""
}

func readZip(f *zip.File, limit int64) ([]byte, error) {
	if int64(f.UncompressedSize64) > limit {
		return nil, fmt.Errorf("file larger than %d bytes", limit)
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("file larger than %d bytes", limit)
	}
	return b, nil
}

// fileKind maps sentry-cli's manifest types to sourcemap_files.kind.
func fileKind(t string) string {
	switch t {
	case "minified_source", "source_map", "source", "index_source_map":
		return t
	default:
		return "other"
	}
}

// parseDebugID parses a UUID (dashed or not, any case; an appendix after it is ignored) into 16 bytes.
func parseDebugID(s string) []byte {
	s = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "-", "")
	if len(s) < 32 {
		return nil
	}
	b, err := hex.DecodeString(s[:32])
	if err != nil {
		return nil
	}
	return b
}

// resolveRef resolves a reference (sourceMappingURL, Sourcemap header) against the URL of the file that
// contains it. Works for full URLs and Sentry's "~/path" form.
func resolveRef(base, ref string) string {
	if ref == "" || hasScheme(ref) {
		return ref
	}
	if strings.HasPrefix(ref, "~/") {
		return ref
	}
	scheme, rest := "", base
	if i := strings.Index(base, "://"); i >= 0 {
		scheme, rest = base[:i+3], base[i+3:]
		host := rest
		p := "/"
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			host, p = rest[:j], rest[j:]
		}
		if k := strings.IndexAny(p, "?#"); k >= 0 {
			p = p[:k]
		}
		if strings.HasPrefix(ref, "/") {
			return scheme + host + path.Clean(ref)
		}
		return scheme + host + cleanKeepSlash(path.Join(path.Dir(p), ref))
	}
	if strings.HasPrefix(rest, "~/") {
		if strings.HasPrefix(ref, "/") {
			return "~" + path.Clean(ref)
		}
		return "~" + cleanKeepSlash(path.Join(path.Dir(rest[1:]), ref))
	}
	if strings.HasPrefix(ref, "/") {
		return path.Clean(ref)
	}
	return path.Join(path.Dir(rest), ref)
}

func cleanKeepSlash(p string) string {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}
