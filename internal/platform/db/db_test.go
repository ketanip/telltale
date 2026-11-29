package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/config"
)

func openTest(t *testing.T) *DB {
	t.Helper()
	d, err := Open(context.Background(), filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func pragma(t *testing.T, db bun.IDB, name string) string {
	t.Helper()
	var v string
	if err := db.QueryRowContext(context.Background(), "PRAGMA "+name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

func TestOpenCreatesPrivateFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	d, err := Open(context.Background(), dir, config.DefaultDatabase())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, d.Path(): 0o600} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", path, got, want)
		}
	}
	if err := d.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Reopen an existing file.
	d, err = Open(context.Background(), dir, config.DefaultDatabase())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	_ = d.Close()
}

func TestPragmasOnEveryConnection(t *testing.T) {
	c := config.Database{ReadConnections: 3, BusyTimeout: 1234 * time.Millisecond, CacheSizeMiB: 8, MmapSizeMiB: 32, WALAutocheckpoint: 500}
	d, err := Open(context.Background(), t.TempDir(), c)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	common := map[string]string{
		"journal_mode": "wal",
		"synchronous":  "1", // NORMAL
		"foreign_keys": "1",
		"busy_timeout": "1234",
		"temp_store":   "2", // MEMORY
		"cache_size":   "-8192",
		"mmap_size":    fmt.Sprint(32 << 20),
	}
	check := func(who string, db bun.IDB, want map[string]string) {
		for name, w := range want {
			if got := pragma(t, db, name); got != w {
				t.Errorf("%s: PRAGMA %s = %q, want %q", who, name, got, w)
			}
		}
	}
	check("writer", d.writer, common)
	check("writer", d.writer, map[string]string{"wal_autocheckpoint": "500", "auto_vacuum": "2", "query_only": "0"})

	// Hold every read connection at once so each one is checked, not one reused.
	ctx := context.Background()
	var conns []bun.Conn
	for range c.ReadConnections {
		conn, err := d.reader.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, conn)
	}
	for i, conn := range conns {
		check(fmt.Sprintf("reader %d", i), conn, common)
		check(fmt.Sprintf("reader %d", i), conn, map[string]string{"query_only": "1"})
		_ = conn.Close()
	}
	if got := d.reader.DB.Stats().MaxOpenConnections; got != c.ReadConnections {
		t.Errorf("read pool max = %d, want %d", got, c.ReadConnections)
	}
	if got := d.writer.DB.Stats().MaxOpenConnections; got != 1 {
		t.Errorf("writer pool max = %d, want 1", got)
	}
}

func TestReadPoolCannotWrite(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"CREATE TABLE nope (x INTEGER) STRICT",
		"INSERT INTO meta (key, value) VALUES ('k', 'v')",
		"DELETE FROM meta",
	} {
		if _, err := d.Read().ExecContext(ctx, q); err == nil {
			t.Errorf("read pool ran %q", q)
		}
	}
	var n int
	if err := d.Read().QueryRowContext(ctx, "SELECT count(*) FROM meta").Scan(&n); err != nil || n != 2 {
		t.Fatalf("meta rows = %d, err %v", n, err)
	}
}

func TestConcurrentWritesNeverBusy(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE counter (id INTEGER PRIMARY KEY, n INTEGER NOT NULL) STRICT")
		if err == nil {
			_, err = tx.ExecContext(ctx, "INSERT INTO counter (id, n) VALUES (1, 0)")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	const writers, each = 16, 25
	var wg sync.WaitGroup
	errs := make(chan error, writers*each)
	for range writers {
		wg.Go(func() {
			for range each {
				// Read-modify-write: lost updates would show if transactions overlapped.
				errs <- d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
					var n int
					if err := tx.QueryRowContext(ctx, "SELECT n FROM counter WHERE id = 1").Scan(&n); err != nil {
						return err
					}
					_, err := tx.ExecContext(ctx, "UPDATE counter SET n = ? WHERE id = 1", n+1)
					return err
				})
			}
		})
	}
	// Readers run alongside: WAL readers never block, and never block the writer.
	for range 4 {
		wg.Go(func() {
			for range 50 {
				var n int
				if err := d.Read().QueryRowContext(ctx, "SELECT n FROM counter WHERE id = 1").Scan(&n); err != nil {
					errs <- err
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("write failed: %v", err)
		}
	}
	var n int
	if err := d.Read().QueryRowContext(ctx, "SELECT n FROM counter WHERE id = 1").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != writers*each {
		t.Fatalf("counter = %d, want %d", n, writers*each)
	}
}

func TestWriteRollsBackOnError(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO meta (key, value) VALUES ('temp', 'x')"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	var n int
	_ = d.Read().QueryRowContext(ctx, "SELECT count(*) FROM meta WHERE key = 'temp'").Scan(&n)
	if n != 0 {
		t.Fatal("failed transaction was committed")
	}
}

func TestWriteHonoursContextWhileQueued(t *testing.T) {
	d := openTest(t)
	hold := make(chan struct{})
	started := make(chan struct{})
	go func() {
		_ = d.Write(context.Background(), func(context.Context, bun.Tx) error {
			close(started)
			<-hold
			return nil
		})
	}()
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := d.Write(ctx, func(context.Context, bun.Tx) error { return nil })
	close(hold)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued Write err = %v, want deadline exceeded", err)
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()

	todo, err := d.Pending(ctx)
	if err != nil || len(todo) != len(d.migrations) || len(todo) == 0 {
		t.Fatalf("Pending on new db = %v, %v", todo, err)
	}
	ran, err := d.Migrate(ctx)
	if err != nil || len(ran) != len(d.migrations) {
		t.Fatalf("first Migrate ran %v, err %v", ran, err)
	}
	ran, err = d.Migrate(ctx)
	if err != nil || len(ran) != 0 {
		t.Fatalf("second Migrate ran %v, err %v", ran, err)
	}
	if todo, err := d.Pending(ctx); err != nil || len(todo) != 0 {
		t.Fatalf("Pending after migrate = %v, %v", todo, err)
	}
	if v, err := d.Version(ctx); err != nil || v != len(d.migrations) {
		t.Fatalf("Version = %d, %v", v, err)
	}
	var id string
	if err := d.Read().QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'install_id'").Scan(&id); err != nil || len(id) != 32 {
		t.Fatalf("install_id = %q, %v", id, err)
	}
}

func TestConcurrentMigrateAppliesOnce(t *testing.T) {
	d := openTest(t)
	var wg sync.WaitGroup
	total := make(chan int, 4)
	for range 4 {
		wg.Go(func() {
			ran, err := d.Migrate(context.Background())
			if err != nil {
				t.Error(err)
			}
			total <- len(ran)
		})
	}
	wg.Wait()
	close(total)
	sum := 0
	for n := range total {
		sum += n
	}
	if sum != len(d.migrations) {
		t.Fatalf("migrations applied %d times in total, want %d", sum, len(d.migrations))
	}
}

func testMigrations(t *testing.T, files map[string]string) []Migration {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys["m/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	migs, err := loadMigrations(fsys, "m")
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	return migs
}

func TestMigrateRejectsNonStrictTableAndRollsBack(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	d.migrations = testMigrations(t, map[string]string{
		"0001_good.up.sql": "CREATE TABLE good (id INTEGER PRIMARY KEY) STRICT;",
		"0002_bad.up.sql":  "CREATE TABLE loose (id INTEGER PRIMARY KEY, x TEXT);",
	})
	ran, err := d.Migrate(ctx)
	if err == nil || !strings.Contains(err.Error(), "STRICT") || !strings.Contains(err.Error(), "loose") {
		t.Fatalf("err = %v, want STRICT error naming the table", err)
	}
	if len(ran) != 1 || ran[0].Name != "good" {
		t.Fatalf("ran = %v, want only 0001_good", ran)
	}
	bad, err := NonStrictTables(ctx, d.Read())
	if err != nil || len(bad) != 0 {
		t.Fatalf("non-strict table survived the rollback: %v, %v", bad, err)
	}
	if v, _ := d.Version(ctx); v != 1 {
		t.Fatalf("Version = %d, want 1", v)
	}
}

func TestEmbeddedMigrationsAreAllStrict(t *testing.T) {
	// The lint for every migration in the binary: apply them all, then no table may be
	// non-STRICT. Migrate also checks per migration; this keeps the rule visible as a test.
	d := openTest(t)
	ctx := context.Background()
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	bad, err := NonStrictTables(ctx, d.Read())
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Fatalf("non-STRICT tables: %v", bad)
	}
}

func TestNonStrictTablesSeesLooseTable(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE loose (x)")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	bad, err := NonStrictTables(ctx, d.Read())
	if err != nil || len(bad) != 1 || bad[0] != "loose" {
		t.Fatalf("NonStrictTables = %v, %v", bad, err)
	}
}

func TestMigrateDetectsEditedMigration(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	d.migrations = testMigrations(t, map[string]string{"0001_a.up.sql": "CREATE TABLE a (id INTEGER PRIMARY KEY) STRICT;"})
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	d.migrations = testMigrations(t, map[string]string{"0001_a.up.sql": "CREATE TABLE a (id INTEGER PRIMARY KEY, b TEXT) STRICT;"})
	if _, err := d.Pending(ctx); err == nil || !strings.Contains(err.Error(), "changed after it was applied") {
		t.Fatalf("Pending err = %v", err)
	}
	if _, err := d.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "changed after it was applied") {
		t.Fatalf("Migrate err = %v", err)
	}
}

func TestMigrateRejectsDatabaseNewerThanBinary(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	d.migrations = testMigrations(t, map[string]string{
		"0001_a.up.sql": "CREATE TABLE a (id INTEGER PRIMARY KEY) STRICT;",
		"0002_b.up.sql": "CREATE TABLE b (id INTEGER PRIMARY KEY) STRICT;",
	})
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	d.migrations = d.migrations[:1]
	if _, err := d.Pending(ctx); err == nil || !strings.Contains(err.Error(), "newer telltale") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadMigrationsValidatesNames(t *testing.T) {
	cases := map[string]map[string]string{
		"gap":        {"0001_a.up.sql": "SELECT 1;", "0003_c.up.sql": "SELECT 1;"},
		"duplicate":  {"0001_a.up.sql": "SELECT 1;", "0001_b.up.sql": "SELECT 1;"},
		"zero start": {"0000_a.up.sql": "SELECT 1;"},
		"bad name":   {"0001_Add-Thing.up.sql": "SELECT 1;"},
		"down file":  {"0001_a.up.sql": "SELECT 1;", "0001_a.down.sql": "SELECT 1;"},
		"no suffix":  {"0001_a.sql": "SELECT 1;"},
		"empty":      {"0001_a.up.sql": "  \n"},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			fsys := fstest.MapFS{}
			for f, body := range files {
				fsys["m/"+f] = &fstest.MapFile{Data: []byte(body)}
			}
			if _, err := loadMigrations(fsys, "m"); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestEmbeddedMigrationsLoad(t *testing.T) {
	migs, err := loadMigrations(embedded, "migrations/"+Engine)
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) == 0 || migs[0].ID() != "0001_meta" {
		t.Fatalf("migrations = %v", migs)
	}
}
