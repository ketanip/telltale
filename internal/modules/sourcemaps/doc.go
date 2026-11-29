// Package sourcemaps serves the sentry-cli upload API (chunk-upload, artifact-bundle assemble, legacy
// release files), stores artifact bundles by debug ID and release, and symbolicates minified JavaScript
// stack frames before grouping (Phase 12, tasks 12.1 and 12.2).
//
// # Parts
//
//   - upload.go: the HTTP handler (Handler, Mount, Patterns). Bearer API tokens through the Authenticator
//     port (sourcemaps:write for uploads). Its patterns are more specific than the releases module's
//     sentry-cli patterns, so both mount on one mux.
//   - bundle.go: the assemble state machine (not_found → created → assembling → ok | error) and the zip
//     reader (manifest.json, debug-id and sourcemap headers).
//   - releasefiles.go: legacy release files, and Cleanup / Run (retention of bundles and files, stale
//     chunks, unreferenced blobs).
//   - BlobStore (ports.go): file bytes outside the database; v1 adapter diskblob (data_dir/blobs,
//     content-addressed by SHA-1, files zstd-compressed), contract suite blobtest.
//   - sourcemap.go: a Source Map v3 decoder (VLQ, index maps); cache.go: the byte-bounded LRU of parsed maps.
//   - symbolicate.go: Service.Symbolicate implements errortracker.Symbolicator.
//
// Tables (migration 0017, schema spec section 17): artifact_bundles, artifact_bundle_projects,
// sourcemap_files. Every upload and delete writes an activity entry with the token's actor (D18).
//
// # wire.go
//
//	import _ "github.com/ketanip/telltale/internal/modules/sourcemaps/diskblob"
//	blobs, err := sourcemaps.BlobStores.Open("disk", sourcemaps.BlobStoreConfig{DataDir: cfg.DataDir})
//	a.Sourcemaps = sourcemaps.New(sourcemaps.Deps{DB: d, Blobs: blobs, Projects: sourcemapProjects{a.Projects},
//		Clock: clk, Logger: logger}, sourcemaps.Options{BaseURL: cfg.BaseURL()})
//	errortracker.WriterDeps{..., Symbolicator: a.Sourcemaps}
//	routes: sourcemaps.Mount(mux, sourcemaps.NewHandler(a.Sourcemaps, sourcemapAuth{a.Tokens}, a.Identity), prefix)
//	worker: a.goWorker(func() { a.Sourcemaps.Run(wctx, 6*time.Hour) }); shutdown: a.Sourcemaps.Close()
package sourcemaps
