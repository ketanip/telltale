// Package ingest receives Sentry envelopes on POST /api/{project_id}/envelope/: DSN auth, decompression,
// CORS, inbound filters, rate limits (429 + X-Sentry-Rate-Limits) and routing of item types.
// Unsupported item types are accepted and dropped so no SDK ever breaks.
//
// The contract is docs/specs/2026-11-29-ingest-protocol-design.md. Files:
//
//	ports.go       ports (KeyResolver, Queue, Quotas, OutcomeRecorder, Clock), hooks, work units, records
//	records.go     record → flat field map (spec 7 names, used by the conformance runner)
//	handler.go     NewHandler, Mount, Deps, Options, QuotaDrivers
//	serve.go       the request pipeline in the order of spec section 10; responses, CORS, rate-limit headers
//	envelope.go    streaming envelope parser (spec 5)
//	decode.go      Content-Encoding chain, sniffing, size limits, bomb protection (spec 6)
//	codecs_ext.go  br and zstd decoders (build tag telltale_extcodecs until the modules are in go.mod)
//	auth.go        auth sources and precedence (spec 4), client IP (spec 3)
//	cors.go        origin matching and CORS headers (spec 3)
//	event.go       event normalisation and record extraction (spec 7.1, 7.4)
//	items.go       check_in, session, sessions, client_report (spec 7.2, 7.3, 7.6)
//	memquota/      in-memory Quotas adapter ("memory" in QuotaDrivers)
//	quotatest/     shared contract suite every Quotas adapter must pass
//
// Ingest never touches the database: kept items leave through Queue.TryEnqueue (all or nothing).
// Inbound filters (task 3.6) and scrubbing (task 3.8) plug in through Deps.Filter and Deps.Scrubber
// at steps 10 and 12; both are no-ops by default.
package ingest
