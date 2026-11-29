// Package backup is Telltale's continuous backup of the SQLite database with Litestream (D4), embedded as a
// library: no second process, no litestream.yml. It is the SQLite backup adapter; Litestream only works with
// SQLite, so this package talks to the SQLite file directly.
//
// What it does:
//
//   - Service replicates while `telltale serve` runs: every committed change is copied from the write-ahead log
//     to the replica (S3, S3-compatible, or a directory) about once a second, compacted into larger files
//     over time, and a full snapshot is written every backup.snapshot_interval. Snapshots older than
//     backup.retention are deleted with the changes that depend on them.
//   - Restore rebuilds the database as of any moment in that window into a new file (never over the live
//     database unless forced with the server stopped), and checks it with PRAGMA integrity_check.
//   - Verify (task 7.2) is a test restore of the latest state into data_dir plus integrity check and row
//     counts; the server runs it every backup.verify_interval, and `telltale backup verify` on demand.
//   - Encryption (D26): Litestream v0.5 has no encryption, so each file is encrypted here with
//     XChaCha20-Poly1305 before it reaches the replica (crypt.go). Restores need the same key.
//
// One replicator per database: the server and the one-shot commands take an exclusive lock
// (data_dir/.telltale-backup.lock). Litestream keeps its own connection to the database, holds a read
// transaction so SQLite cannot checkpoint past what it has copied, and creates two small bookkeeping tables
// (_litestream_seq, _litestream_lock). These are the only writes outside the batch writer (rule 6).
package backup
