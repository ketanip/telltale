package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/sqlitedialect"
	_ "modernc.org/sqlite" // pure-Go SQLite driver "sqlite": the binary builds with CGO_ENABLED=0

	"github.com/ketanip/telltale/internal/platform/config"
)

// FileName is the database file inside data_dir.
const FileName = "telltale.db"

// Engine names the database engine; it selects the migrations directory.
const Engine = "sqlite"

// DB is Telltale's database: one writer connection and a read-only pool on the same file.
type DB struct {
	path       string
	writer     *bun.DB
	reader     *bun.DB
	migrations []Migration
}

// Open creates dataDir (0700) if needed, opens dataDir/telltale.db (creating it 0600) and
// applies the pragmas from c to every connection. It does not migrate; see Migrate and Pending.
func Open(ctx context.Context, dataDir string, c config.Database) (*DB, error) {
	migs, err := loadMigrations(embedded, "migrations/"+Engine)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	path := filepath.Join(dataDir, FileName)
	// Create the file ourselves so it gets 0600; SQLite would create it 0644.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create database file: %w", err)
	}
	_ = f.Close()

	d := &DB{path: path, migrations: migs}

	// The writer opens first: it switches a new file to WAL, which the read-only
	// connections cannot do.
	w, err := sql.Open("sqlite", dsn(path, c, true))
	if err != nil {
		return nil, fmt.Errorf("open writer: %w", err)
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	w.SetConnMaxLifetime(0)
	w.SetConnMaxIdleTime(0)
	d.writer = bun.NewDB(w, sqlitedialect.New())
	if err := w.PingContext(ctx); err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}

	r, err := sql.Open("sqlite", dsn(path, c, false))
	if err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("open read pool: %w", err)
	}
	r.SetMaxOpenConns(c.ReadConnections)
	r.SetMaxIdleConns(c.ReadConnections)
	r.SetConnMaxLifetime(0)
	r.SetConnMaxIdleTime(0)
	d.reader = bun.NewDB(r, sqlitedialect.New())
	if err := r.PingContext(ctx); err != nil {
		_ = r.Close()
		_ = w.Close()
		return nil, fmt.Errorf("open %s read-only: %w", path, err)
	}
	return d, nil
}

// dsn builds the modernc.org/sqlite URI. The "file:" form passes mode= to SQLite itself; the
// underscore keys are applied by the driver to every new connection, busy_timeout first.
func dsn(path string, c config.Database, writer bool) string {
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", c.BusyTimeout.Milliseconds()))
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", fmt.Sprintf("cache_size(%d)", -int64(c.CacheSizeMiB)*1024)) // negative = KiB
	q.Add("_pragma", fmt.Sprintf("mmap_size(%d)", int64(c.MmapSizeMiB)<<20))
	if writer {
		q.Set("mode", "rwc")
		q.Set("_txlock", "immediate")
		q.Set("_auto_vacuum", "INCREMENTAL") // only takes effect on a new, empty file
		q.Add("_pragma", fmt.Sprintf("wal_autocheckpoint(%d)", c.WALAutocheckpoint))
	} else {
		q.Set("mode", "ro")
		q.Set("_query_only", "1")
	}
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()
}

// Path is the database file.
func (d *DB) Path() string { return d.path }

// Write runs fn in one IMMEDIATE transaction on the single writer connection. The
// transaction commits when fn returns nil and rolls back otherwise (also on panic). Calls
// queue for the writer in arrival order of the pool and give up when ctx is done. Never call
// Write from inside fn.
func (d *DB) Write(ctx context.Context, fn func(ctx context.Context, tx bun.Tx) error) error {
	return d.writer.RunInTx(ctx, nil, fn)
}

// Read returns the read-only pool for queries. Writing through it fails with
// SQLITE_READONLY.
func (d *DB) Read() bun.IDB { return d.reader }

// Ping checks that the writer and a reader both answer a query.
func (d *DB) Ping(ctx context.Context) error {
	var one int
	if err := d.reader.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("database read: %w", err)
	}
	if err := d.writer.PingContext(ctx); err != nil {
		return fmt.Errorf("database writer: %w", err)
	}
	return nil
}

// Close runs PRAGMA optimize on the writer (SQLite's advice before closing a long-lived
// connection), then closes the read pool and the writer.
func (d *DB) Close() error {
	_, optErr := d.writer.Exec("PRAGMA optimize")
	if optErr != nil {
		optErr = fmt.Errorf("optimize: %w", optErr)
	}
	return errors.Join(optErr, d.reader.Close(), d.writer.Close())
}
