// Package db opens Telltale's database through Bun and runs its versioned migrations.
//
// v1 ships SQLite only (D11). Postgres and MySQL stay possible: nothing outside this package and
// the per-engine adapters knows the engine, and migrations live in one directory per engine.
//
// # Connections
//
// Open returns a DB that holds two Bun handles on the same file, data_dir/telltale.db:
//
//   - one writer: a pool of exactly one connection (MaxOpenConns 1), opened read-write. Every
//     transaction on it starts with BEGIN IMMEDIATE, so it takes the write lock up front and
//     can never fail half-way with SQLITE_BUSY on a lock upgrade. Because the pool has one
//     connection, callers queue in database/sql (honouring their context) instead of racing
//     for the lock: concurrent Write calls never see SQLITE_BUSY from each other.
//   - a read pool of database.read_connections connections, opened with mode=ro and
//     PRAGMA query_only=1, so a query sent to Read() cannot write even by mistake. In WAL
//     mode readers never block the writer and the writer never blocks readers.
//
// Every connection runs these pragmas when it opens: busy_timeout (database.busy_timeout,
// for locks held by another process such as `telltale migrate` or a backup), journal_mode=WAL,
// synchronous=NORMAL (durable across application crashes; a power loss can lose only the last
// commits, never corrupt the file, which is the standard WAL trade-off), foreign_keys=ON,
// temp_store=MEMORY, cache_size and mmap_size. The writer also sets wal_autocheckpoint. A new
// database file is created with auto_vacuum=INCREMENTAL (it can only be chosen before the first
// table exists), so the retention job can hand freed pages back with PRAGMA incremental_vacuum.
// The data directory is created 0700 and the database file 0600; SQLite gives the -wal and -shm
// files the same mode as the database file.
//
// # Writing
//
// All writes go through DB.Write (rule 6: one writer). The event batch writer (task 3.7) is
// built on it: its single goroutine drains the bounded queue and calls Write once per batch,
// so a batch is one IMMEDIATE transaction. Other writers (management API, jobs, migrations)
// queue on the same connection and interleave between batches; none of them holds the writer
// for long, so they add latency to a batch, never errors. Do not call Write from inside a
// Write callback: the writer has one connection and the inner call would wait forever. Use
// the tx you were given.
//
// # Migrations
//
// Migrations are SQL files embedded in the binary at migrations/<engine>/NNNN_name.up.sql
// (four-digit version, starting at 0001, no gaps). They are forward-only: there are no down
// files; going back means restoring a backup. A migration is never edited once merged (rule 5):
// the runner stores a SHA-256 of each applied file in schema_migrations and refuses to run when
// an applied file has changed or when the database has a version this binary does not know.
// Each migration runs in its own IMMEDIATE transaction together with its bookkeeping row, so a
// failed migration leaves nothing behind. Statements that cannot run in a transaction (PRAGMA
// foreign_keys, VACUUM) cannot go in a migration.
//
// Every table must be STRICT (with WITHOUT ROWID where the natural key is the primary key). The
// runner checks this inside each migration's transaction and rolls the migration back if it
// created a non-STRICT table; a test runs every embedded migration through the same check.
//
// # Auto-migrate: no
//
// `telltale serve` never migrates; it checks for pending migrations at startup and refuses to
// start, naming them and telling the operator to run `telltale migrate`. Rule 5 says never to
// auto-migrate in production, and a schema change on a single-file database is exactly the
// moment an operator wants to take a backup first. The cost is one extra command after an
// upgrade, which the install and upgrade runbooks carry.
package db
