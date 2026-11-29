package sourcemaps

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Legacy release files (sentry-cli 1.x `releases files VERSION upload` / `upload-sourcemaps`, old bundler
// plugins): one multipart upload per file, kept organisation-wide in the release like Sentry's. The
// release does not have to exist yet (lookups use the version string).

// ReleaseFile is one legacy release file.
type ReleaseFile struct {
	ID        int64
	Release   string
	Dist      string
	Name      string // the URL ("~/app.min.js")
	Kind      string
	SHA1      string
	Size      int64
	Headers   map[string]string
	CreatedAt time.Time
}

// ReleaseFileInput is one upload.
type ReleaseFileInput struct {
	Release, Dist, Name string
	Headers             map[string]string
	Content             []byte
	ProjectID           int64 // the project endpoint's project, for the activity entry; 0 = org endpoint
}

// UploadReleaseFile stores one legacy release file. ErrConflict when the name exists in (release, dist).
func (s *Service) UploadReleaseFile(ctx context.Context, c Caller, in ReleaseFileInput) (ReleaseFile, error) {
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.Release == "" || len(in.Release) > 200:
		return ReleaseFile{}, fmt.Errorf("%w: invalid release version", ErrInvalid)
	case in.Name == "" || len(in.Name) > 2048:
		return ReleaseFile{}, fmt.Errorf("%w: name: This field is required.", ErrInvalid)
	case len(in.Dist) > 64:
		return ReleaseFile{}, fmt.Errorf("%w: dist too long", ErrInvalid)
	case int64(len(in.Content)) > s.opt.MaxFileSize:
		return ReleaseFile{}, fmt.Errorf("%w: file larger than %d bytes", ErrInvalid, s.opt.MaxFileSize)
	}
	if in.Headers == nil {
		in.Headers = map[string]string{}
	}
	kind := "source"
	switch {
	case strings.HasSuffix(strings.SplitN(in.Name, "?", 2)[0], ".map"):
		kind = "source_map"
	case headerFold(in.Headers, "sourcemap", "x-sourcemap") != "" || strings.Contains(in.Name, ".min."):
		kind = "minified_source"
	}
	sum, err := s.putFile(ctx, in.Content)
	if err != nil {
		return ReleaseFile{}, err
	}
	now := s.clock.Now()
	f := ReleaseFile{Release: in.Release, Dist: in.Dist, Name: in.Name, Kind: kind, SHA1: hex.EncodeToString(sum),
		Size: int64(len(in.Content)), Headers: in.Headers, CreatedAt: now.UTC()}
	hj, _ := json.Marshal(in.Headers)
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		err := tx.QueryRowContext(ctx, `INSERT INTO sourcemap_files (bundle_id, release, dist, url, kind, sha1, size, headers,
			created_at) VALUES (NULL, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			in.Release, in.Dist, in.Name, kind, sum, f.Size, string(hj), now.UnixMilli()).Scan(&f.ID)
		if err != nil {
			if isUnique(err) {
				return ErrConflict
			}
			return err
		}
		return s.record(ctx, tx, c.Actor, activity.Entry{Action: "release_file.upload", TargetType: "release_file",
			TargetID: f.ID, ProjectID: in.ProjectID, Details: withDetails(c.Details, map[string]any{
				"release": in.Release, "dist": in.Dist, "name": in.Name, "size": f.Size})})
	})
	if err != nil {
		return ReleaseFile{}, err
	}
	s.invalidateHas()
	return f, nil
}

const releaseFileCols = `id, release, dist, url, kind, sha1, size, headers, created_at`

func scanReleaseFile(row interface{ Scan(...any) error }) (ReleaseFile, error) {
	var f ReleaseFile
	var sum []byte
	var headers string
	var created int64
	if err := row.Scan(&f.ID, &f.Release, &f.Dist, &f.Name, &f.Kind, &sum, &f.Size, &headers, &created); err != nil {
		return f, err
	}
	f.SHA1 = hex.EncodeToString(sum)
	f.CreatedAt = time.UnixMilli(created).UTC()
	_ = json.Unmarshal([]byte(headers), &f.Headers)
	return f, nil
}

// ListReleaseFiles lists a release's legacy files (all dists), oldest first, at most 1000.
func (s *Service) ListReleaseFiles(ctx context.Context, release string) ([]ReleaseFile, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+releaseFileCols+` FROM sourcemap_files
		WHERE release = ? AND release <> '' AND bundle_id IS NULL ORDER BY id LIMIT 1000`, release)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReleaseFile{}
	for rows.Next() {
		f, err := scanReleaseFile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// GetReleaseFile returns one legacy file of release.
func (s *Service) GetReleaseFile(ctx context.Context, release string, id int64) (ReleaseFile, error) {
	f, err := scanReleaseFile(s.db.Read().QueryRowContext(ctx, `SELECT `+releaseFileCols+` FROM sourcemap_files
		WHERE id = ? AND release = ? AND bundle_id IS NULL`, id, release))
	if errors.Is(err, sql.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

// ReleaseFileContent returns the stored bytes of a legacy file.
func (s *Service) ReleaseFileContent(ctx context.Context, f ReleaseFile) ([]byte, error) {
	sum, err := hex.DecodeString(f.SHA1)
	if err != nil {
		return nil, err
	}
	b, err := s.readFile(ctx, sum)
	if errors.Is(err, ErrBlobNotFound) {
		return nil, ErrNotFound
	}
	return b, err
}

// DeleteReleaseFile removes one legacy file (its blob goes with the next Cleanup if unreferenced).
func (s *Service) DeleteReleaseFile(ctx context.Context, c Caller, release string, id, projectID int64) error {
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var name string
		err := tx.QueryRowContext(ctx, `DELETE FROM sourcemap_files WHERE id = ? AND release = ? AND bundle_id IS NULL
			RETURNING url`, id, release).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return s.record(ctx, tx, c.Actor, activity.Entry{Action: "release_file.delete", TargetType: "release_file",
			TargetID: id, ProjectID: projectID, Details: withDetails(c.Details, map[string]any{"release": release, "name": name})})
	})
}

// --- clean-up -------------------------------------------------------------------------------------------

// CleanupResult is what one Cleanup did.
type CleanupResult struct {
	Bundles, ReleaseFiles, Chunks, Blobs int
}

// ActorRetention is the system actor of clean-up deletes.
const ActorRetention = "retention"

// Cleanup removes bundles and release files older than Options.Retention (one system activity entry when
// anything went), chunks older than ChunkTTL and file blobs no row references (older than an hour, so an
// assembly that stored its blobs but has not committed yet keeps them).
func (s *Service) Cleanup(ctx context.Context) (CleanupResult, error) {
	var res CleanupResult
	now := s.clock.Now()
	if s.opt.Retention > 0 {
		cutoff := now.Add(-s.opt.Retention).UnixMilli()
		for {
			n := 0
			err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
				r, err := tx.ExecContext(ctx, `DELETE FROM artifact_bundles WHERE id IN
					(SELECT id FROM artifact_bundles WHERE created_at < ? ORDER BY created_at LIMIT 200)`, cutoff)
				if err != nil {
					return err
				}
				b, _ := r.RowsAffected()
				r, err = tx.ExecContext(ctx, `DELETE FROM sourcemap_files WHERE id IN (SELECT id FROM sourcemap_files
					WHERE bundle_id IS NULL AND created_at < ? LIMIT 1000)`, cutoff)
				if err != nil {
					return err
				}
				f, _ := r.RowsAffected()
				n = int(b + f)
				res.Bundles += int(b)
				res.ReleaseFiles += int(f)
				if n > 0 {
					return activity.Record(ctx, tx, now, activity.SystemActor(ActorRetention), activity.Entry{
						Action: "sourcemap.retention", TargetType: "artifact_bundle", Details: map[string]any{
							"bundles": b, "release_files": f, "older_than_days": int(s.opt.Retention.Hours() / 24)}})
				}
				return nil
			})
			if err != nil {
				return res, err
			}
			if n < 200 {
				break
			}
		}
		if res.Bundles+res.ReleaseFiles > 0 {
			s.invalidateHas()
		}
	}
	var stale []string
	err := s.blobs.Walk(ctx, NSChunks, func(key string, _ int64, mod time.Time) error {
		if now.Sub(mod) > s.opt.ChunkTTL {
			stale = append(stale, key)
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	for _, k := range stale {
		if err := s.blobs.Delete(ctx, NSChunks, k); err == nil {
			res.Chunks++
		}
	}
	var candidates []string
	err = s.blobs.Walk(ctx, NSFiles, func(key string, _ int64, mod time.Time) error {
		if now.Sub(mod) > time.Hour {
			candidates = append(candidates, key)
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	for _, k := range candidates {
		sum, err := hex.DecodeString(k)
		if err != nil {
			continue
		}
		var one int
		err = s.db.Read().QueryRowContext(ctx, `SELECT 1 FROM sourcemap_files WHERE sha1 = ? LIMIT 1`, sum).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			if s.blobs.Delete(ctx, NSFiles, k) == nil {
				res.Blobs++
			}
		} else if err != nil {
			return res, err
		}
	}
	return res, nil
}

// Run calls Cleanup every interval until ctx ends.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if res, err := s.Cleanup(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("source map clean-up failed", "err", err)
		} else if res != (CleanupResult{}) {
			s.log.Info("source map clean-up", "bundles", res.Bundles, "release_files", res.ReleaseFiles,
				"chunks", res.Chunks, "blobs", res.Blobs)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
