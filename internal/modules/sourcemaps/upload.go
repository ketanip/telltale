package sourcemaps

import (
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The sentry-cli upload API (task 12.1). sentry-cli sends `Authorization: Bearer <token>`; Telltale API
// tokens with sourcemaps:write work as its auth token. Covered (protocol as sentry-cli 2.x speaks it):
//
//	sentry-cli sourcemaps upload            GET  /api/0/organizations/{org}/chunk-upload/   (options)
//	                                        POST /api/0/organizations/{org}/chunk-upload/   (multipart chunks)
//	                                        POST /api/0/organizations/{org}/artifactbundle/assemble/ (and polls)
//	sentry-cli 1.x releases files ...       GET|POST /api/0/organizations/{org}/releases/{version}/files/
//	  (legacy release files, list/upload/   GET|POST /api/0/projects/{org}/{project}/releases/{version}/files/
//	   info/delete)                         GET|DELETE .../releases/{version}/files/{file_id}/
//
// The chunk-upload options advertise artifact_bundles (and artifact_bundles_v2: assemble may be called
// before any chunk is sent and answers missingChunks), so current sentry-cli never uses the old
// releases/{version}/assemble/ endpoint; it is not served. Debug files (native symbols), proguard and the
// other capabilities are not offered. Errors are Sentry-shaped: {"detail": "..."}.

// Handler serves the upload endpoints.
type Handler struct {
	s    *Service
	auth Authenticator
	orgs Orgs
	mux  *http.ServeMux
}

// NewHandler builds the handler. s must have a Projects port.
func NewHandler(s *Service, auth Authenticator, orgs Orgs) *Handler {
	if s.projects == nil || auth == nil || orgs == nil {
		panic("sourcemaps: NewHandler needs Projects, an Authenticator and Orgs")
	}
	h := &Handler{s: s, auth: auth, orgs: orgs, mux: http.NewServeMux()}
	org := "/api/0/organizations/{org}"
	prj := "/api/0/projects/{org}/{project}"
	h.mux.HandleFunc("GET "+org+"/chunk-upload/{$}", h.chunkOptions)
	h.mux.HandleFunc("POST "+org+"/chunk-upload/{$}", h.chunkUpload)
	h.mux.HandleFunc("POST "+org+"/artifactbundle/assemble/{$}", h.assemble)
	for _, base := range []string{org, prj} {
		h.mux.HandleFunc("GET "+base+"/releases/{version}/files/{$}", h.listFiles)
		h.mux.HandleFunc("POST "+base+"/releases/{version}/files/{$}", h.uploadFile)
		h.mux.HandleFunc("GET "+base+"/releases/{version}/files/{file_id}/{$}", h.getFile)
		h.mux.HandleFunc("DELETE "+base+"/releases/{version}/files/{file_id}/{$}", h.deleteFile)
	}
	return h
}

// Patterns are the mux patterns Mount registers (method-less). They are more specific than the releases
// module's sentry-cli patterns (".../releases/"), so both can be mounted on one mux.
var Patterns = []string{
	"/api/0/organizations/{org}/chunk-upload/",
	"/api/0/organizations/{org}/artifactbundle/",
	"/api/0/organizations/{org}/releases/{version}/files/",
	"/api/0/projects/{org}/{project}/releases/{version}/files/",
}

// Mount registers h on mux under prefix ("" for the root).
func Mount(mux *http.ServeMux, h http.Handler, prefix string) {
	p := strings.TrimRight(prefix, "/")
	for _, pat := range Patterns {
		if p == "" {
			mux.Handle(pat, h)
		} else {
			mux.Handle(p+pat, http.StripPrefix(p, h))
		}
	}
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	h.mux.ServeHTTP(w, r)
}

func detail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"detail": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type reqCtx struct {
	caller    Caller
	projectID int64 // project-scoped routes
}

// begin authenticates for action and resolves {org} (and {project}); false = the response is written.
func (h *Handler) begin(w http.ResponseWriter, r *http.Request, action string) (reqCtx, bool) {
	var rc reqCtx
	authz := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(authz, "Bearer ")
	if !ok {
		token, ok = strings.CutPrefix(authz, "bearer ")
	}
	if !ok || strings.TrimSpace(token) == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="telltale"`)
		detail(w, http.StatusUnauthorized, "Authentication credentials were not provided.")
		return rc, false
	}
	c, err := h.auth.AuthenticateUpload(r.Context(), strings.TrimSpace(token), action)
	switch {
	case err == nil:
	case errors.Is(err, ErrRateLimited):
		w.Header().Set("Retry-After", "60")
		detail(w, http.StatusTooManyRequests, "Rate limit exceeded.")
		return rc, false
	case errors.Is(err, ErrForbidden):
		detail(w, http.StatusForbidden, "You do not have permission to perform this action.")
		return rc, false
	default:
		w.Header().Set("WWW-Authenticate", `Bearer realm="telltale"`)
		detail(w, http.StatusUnauthorized, "Invalid token.")
		return rc, false
	}
	rc.caller = c
	if ok, err := h.orgs.ResolveOrgSlug(r.Context(), r.PathValue("org")); err != nil {
		h.s.log.Error("org lookup failed", "err", err)
		detail(w, http.StatusInternalServerError, "Internal error.")
		return rc, false
	} else if !ok {
		detail(w, http.StatusNotFound, "The requested resource does not exist")
		return rc, false
	}
	if slug := r.PathValue("project"); slug != "" {
		id, err := h.s.projects.ProjectIDBySlug(r.Context(), slug)
		if err != nil {
			detail(w, http.StatusNotFound, "The requested resource does not exist")
			return rc, false
		}
		rc.projectID = id
	}
	return rc, true
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		detail(w, http.StatusNotFound, "The requested resource does not exist")
	case errors.Is(err, ErrConflict):
		detail(w, http.StatusConflict, "A file matching this name already exists for the given release")
	case errors.Is(err, ErrInvalid):
		detail(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "sourcemaps: invalid request: "))
	default:
		h.s.log.Error("sentry-cli upload request failed", "err", err)
		detail(w, http.StatusInternalServerError, "Internal error.")
	}
}

// chunkOptions answers sentry-cli's capability probe.
func (h *Handler) chunkOptions(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.begin(w, r, ActionUpload); !ok {
		return
	}
	o := h.s.opt
	writeJSON(w, http.StatusOK, map[string]any{
		"url":              o.BaseURL + "/api/0/organizations/" + r.PathValue("org") + "/chunk-upload/",
		"chunkSize":        o.ChunkSize,
		"chunksPerRequest": max(o.MaxRequestSize/o.ChunkSize, 1),
		"maxFileSize":      o.MaxBundleSize,
		"maxRequestSize":   o.MaxRequestSize,
		"concurrency":      4,
		"hashAlgorithm":    "sha1",
		"compression":      []string{"gzip"},
		"accept":           []string{"artifact_bundles", "artifact_bundles_v2"},
	})
}

// chunkUpload stores the chunks of one multipart request: fields "file" (raw) or "file_gzip" (gzip), the
// part's filename being the SHA-1 of the raw chunk.
func (h *Handler) chunkUpload(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.begin(w, r, ActionUpload); !ok {
		return
	}
	o := h.s.opt
	r.Body = http.MaxBytesReader(w, r.Body, o.MaxRequestSize+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		detail(w, http.StatusBadRequest, "Expected a multipart/form-data body.")
		return
	}
	n := 0
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				detail(w, http.StatusRequestEntityTooLarge, "Request body too large.")
				return
			}
			detail(w, http.StatusBadRequest, "Invalid multipart body.")
			return
		}
		field := part.FormName()
		if field != "file" && field != "file_gzip" {
			_ = part.Close()
			continue
		}
		name := strings.ToLower(part.FileName())
		var src io.Reader = part
		if field == "file_gzip" {
			zr, err := gzip.NewReader(part)
			if err != nil {
				detail(w, http.StatusBadRequest, "Invalid gzip chunk.")
				return
			}
			src = zr
		}
		b, err := io.ReadAll(io.LimitReader(src, o.ChunkSize+1))
		_ = part.Close()
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				detail(w, http.StatusRequestEntityTooLarge, "Request body too large.")
				return
			}
			detail(w, http.StatusBadRequest, "Invalid chunk.")
			return
		}
		if int64(len(b)) > o.ChunkSize {
			detail(w, http.StatusBadRequest, "Chunk size too large.")
			return
		}
		sum := sha1.Sum(b)
		if got := hex.EncodeToString(sum[:]); got != name {
			detail(w, http.StatusBadRequest, "Checksum mismatch.")
			return
		}
		if _, err := h.s.blobs.Put(r.Context(), NSChunks, name, bytes.NewReader(b)); err != nil {
			h.fail(w, err)
			return
		}
		n++
		if int64(n) > max(o.MaxRequestSize/o.ChunkSize, 1)*4 {
			detail(w, http.StatusBadRequest, "Too many chunks.")
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) assemble(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.begin(w, r, ActionUpload)
	if !ok {
		return
	}
	var req AssembleRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20+1))
	if err != nil || len(body) > 8<<20 {
		detail(w, http.StatusRequestEntityTooLarge, "Request body too large.")
		return
	}
	if err := json.Unmarshal(body, &req); err != nil {
		detail(w, http.StatusBadRequest, "Invalid JSON body.")
		return
	}
	res, err := h.s.Assemble(r.Context(), rc.caller, req)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func fileJSON(f ReleaseFile) map[string]any {
	var dist any
	if f.Dist != "" {
		dist = f.Dist
	}
	headers := f.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	return map[string]any{"id": strconv.FormatInt(f.ID, 10), "name": f.Name, "dist": dist, "headers": headers,
		"size": f.Size, "sha1": f.SHA1, "dateCreated": f.CreatedAt.Format(time.RFC3339Nano)}
}

func (h *Handler) listFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.begin(w, r, ActionRead); !ok {
		return
	}
	fs, err := h.s.ListReleaseFiles(r.Context(), r.PathValue("version"))
	if err != nil {
		h.fail(w, err)
		return
	}
	out := make([]map[string]any, 0, len(fs))
	for _, f := range fs {
		out = append(out, fileJSON(f))
	}
	writeJSON(w, http.StatusOK, out)
}

// uploadFile: multipart fields file (the content), name (default: the file name), dist, header ("K:V",
// repeatable).
func (h *Handler) uploadFile(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.begin(w, r, ActionUpload)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.s.opt.MaxFileSize+1<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			detail(w, http.StatusRequestEntityTooLarge, "Request body too large.")
			return
		}
		detail(w, http.StatusBadRequest, "Expected a multipart/form-data body.")
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	file, fh, err := r.FormFile("file")
	if err != nil {
		detail(w, http.StatusBadRequest, "Missing uploaded file")
		return
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, h.s.opt.MaxFileSize+1))
	if err != nil {
		detail(w, http.StatusBadRequest, "Invalid uploaded file")
		return
	}
	name := r.FormValue("name")
	if name == "" {
		name = fh.Filename
	}
	headers := map[string]string{}
	for _, hv := range r.MultipartForm.Value["header"] {
		k, v, ok := strings.Cut(hv, ":")
		if !ok || strings.TrimSpace(k) == "" {
			detail(w, http.StatusBadRequest, "header value was not formatted correctly")
			return
		}
		headers[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	f, err := h.s.UploadReleaseFile(r.Context(), rc.caller, ReleaseFileInput{Release: r.PathValue("version"),
		Dist: r.FormValue("dist"), Name: name, Headers: headers, Content: content, ProjectID: rc.projectID})
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, fileJSON(f))
}

func (h *Handler) fileID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("file_id"), 10, 64)
	if err != nil || id <= 0 {
		detail(w, http.StatusNotFound, "The requested resource does not exist")
		return 0, false
	}
	return id, true
}

func (h *Handler) getFile(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.begin(w, r, ActionRead); !ok {
		return
	}
	id, ok := h.fileID(w, r)
	if !ok {
		return
	}
	f, err := h.s.GetReleaseFile(r.Context(), r.PathValue("version"), id)
	if err != nil {
		h.fail(w, err)
		return
	}
	if r.URL.Query().Get("download") == "" {
		writeJSON(w, http.StatusOK, fileJSON(f))
		return
	}
	b, err := h.s.ReleaseFileContent(r.Context(), f)
	if err != nil {
		h.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(lastSegment(f.Name), `"`, "")+`"`)
	_, _ = w.Write(b)
}

func lastSegment(s string) string {
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		return s[i+1:]
	}
	return s
}

func (h *Handler) deleteFile(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.begin(w, r, ActionDelete)
	if !ok {
		return
	}
	id, ok := h.fileID(w, r)
	if !ok {
		return
	}
	if err := h.s.DeleteReleaseFile(r.Context(), rc.caller, r.PathValue("version"), id, rc.projectID); err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
