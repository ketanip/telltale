// Package retention holds the background and compliance jobs that delete stored data (fp tasks 4.6, 4.7):
//
//   - Job: event retention. Per project, events older than the project's retention_days (or the
//     organisation default) are deleted per issue in chunks, one db.Write per chunk so ingest batches
//     interleave; issue counters, affected users and tag aggregates stay. Old hourly counts and (when the
//     organisation sets activity_retention_days) old activity rows are pruned too, then
//     PRAGMA incremental_vacuum hands pages back. One activity entry per run (actor system "retention").
//   - Erasure: export and erase by end-user id across projects (D26). Identifiers are hashed with
//     errortracker.UserHash in every form (id, email, username, ip); the export streams decompressed event
//     JSON; the erasure deletes events and issue_users rows in chunks and lowers issues.user_count. One
//     activity entry per request, with counts and never the identifier.
package retention
