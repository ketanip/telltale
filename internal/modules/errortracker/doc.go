// Package errortracker owns events, grouping (fingerprint → stack → message), issues and their states
// (unresolved, resolved, ignored, regressed), snooze, discard, merge, assignment, comments,
// activity and search.
//
// # Event persistence (fp 3.7, 4.1, 4.2)
//
// Work units flow ingest → Queue → processors (Symbolicator, then Prepare: Group + zstd) → one Writer goroutine → Store
// (one WriteEvents per batch) → eventbus (after commit). The parts:
//
//   - Queue (queue.go) implements ingest.Queue: bounded by work units, all-or-nothing, never blocks.
//   - Symbolicator (ports.go, optional; sourcemaps) maps minified JS frames before grouping, outside the
//     writer transaction. Events it changed hash under GroupingVersion (tt-grouping-2), all others under
//     GroupingVersionV1, so existing issues keep their hashes.
//   - Group (grouping.go) computes the grouping hash and the issue's title, culprit and metadata.
//   - Writer (writer.go) is the single batch writer (CLAUDE.md rule 6): batches of at most BatchSize
//     units or FlushInterval (≤ 250 ms, D28); Close drains everything before returning. A failing batch
//     is retried, then split in halves to isolate a bad event; the rest is still written.
//   - Store (ports.go) is the per-engine hot path (rule 5); SQLite: errortracker/sqlitestore, registered
//     in StoreDrivers under db.Engine. It writes issues, events, users, counters, tags, hourly counts and
//     activity (actor system, D18) in one transaction, following schema spec section 6.
//   - Check-ins, sessions and client reports pass through the writer to UnitHandler hooks (Phases 9,
//     10, 7.6); until those exist they are counted and logged at debug level.
//   - IssueCreated, IssueRegressed and IssueUnsnoozed (events.go) are published after commit.
package errortracker
