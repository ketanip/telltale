package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/platform/config"
)

// liveDB creates a WAL database with two of the VerifyTables, as the application would, and keeps a writer open.
func liveDB(t *testing.T, dataDir string) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(dataDir, "telltale.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	for _, q := range []string{
		`CREATE TABLE projects (id INTEGER PRIMARY KEY, slug TEXT NOT NULL)`,
		`CREATE TABLE events (id INTEGER PRIMARY KEY, project_id INTEGER NOT NULL, message TEXT NOT NULL)`,
		`INSERT INTO projects (slug) VALUES ('demo-app')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return db, path
}

func insertEvents(t *testing.T, db *sql.DB, n int, tag string) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := db.Exec(`INSERT INTO events (project_id, message) VALUES (1, ?)`, fmt.Sprintf("%s made-up error %d", tag, i)); err != nil {
			t.Fatal(err)
		}
	}
}

func rows(t *testing.T, path, table string) int64 {
	t.Helper()
	db, err := openRO(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	n, err := count(context.Background(), db, table)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func testOptions(t *testing.T, key []byte) (Options, string) {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return Options{
		Replica:          config.ReplicaFile,
		FilePath:         filepath.Join(root, "replica"),
		SyncInterval:     100 * time.Millisecond,
		SnapshotInterval: time.Hour,
		Retention:        24 * time.Hour,
		Key:              key,
		DataDir:          dataDir,
		BusyTimeout:      5 * time.Second,
	}, dataDir
}

func TestServiceReplicatesRestoresAndVerifies(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  []byte
	}{{"plain", nil}, {"encrypted", testKey}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			o, dataDir := testOptions(t, tc.key)
			db, live := liveDB(t, dataDir)

			svc, err := New(o, live, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.Start(ctx); err != nil {
				t.Fatal(err)
			}
			// A second replicator for the same database is refused.
			if _, err := acquireLock(dataDir); !errors.Is(err, ErrLocked) {
				t.Fatalf("second lock: err = %v, want ErrLocked", err)
			}
			insertEvents(t, db, 50, "first")
			if _, err := svc.SnapshotNow(ctx); err != nil {
				t.Fatal(err)
			}
			insertEvents(t, db, 25, "second")
			if err := svc.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			st, err := svc.Status(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if st.Snapshots < 1 || st.LastReplicated.IsZero() || st.ReplicaTXID == 0 {
				t.Fatalf("status = %+v", st)
			}

			// Restoring over the live database is refused (exists, and the server holds the lock).
			if _, err := Restore(ctx, o, RestoreOptions{To: live, LivePath: live}); err == nil || !strings.Contains(err.Error(), "live database") {
				t.Fatalf("restore over live without --force: err = %v", err)
			}
			if _, err := Restore(ctx, o, RestoreOptions{To: live, LivePath: live, Force: true}); !errors.Is(err, ErrLocked) {
				t.Fatalf("restore over live with --force while serving: err = %v, want ErrLocked", err)
			}

			res, err := Verify(ctx, o, live, false)
			if err != nil {
				t.Fatal(err)
			}
			if !res.OK || res.Integrity != "ok" {
				t.Fatalf("verify while running: %+v", res)
			}
			if err := svc.Close(ctx); err != nil {
				t.Fatal(err)
			}

			// After the final sync the backup equals the live database exactly.
			res, err = Verify(ctx, o, live, true)
			if err != nil || !res.OK {
				t.Fatalf("verify stopped: %+v, %v", res, err)
			}
			if len(res.Tables) != 2 || res.Tables[1].Table != "events" || res.Tables[1].Backup != 75 {
				t.Fatalf("verify tables = %+v", res.Tables)
			}
			matches, _ := filepath.Glob(filepath.Join(dataDir, ".verify-*"))
			if len(matches) != 0 {
				t.Fatalf("verify left files behind: %v", matches)
			}

			to := filepath.Join(t.TempDir(), "restored.db")
			rr, err := Restore(ctx, o, RestoreOptions{To: to, LivePath: live})
			if err != nil {
				t.Fatal(err)
			}
			if rr.Integrity != "ok" || rows(t, to, "events") != 75 || rows(t, to, "projects") != 1 {
				t.Fatalf("restore: %+v, events %d", rr, rows(t, to, "events"))
			}
			if fi, _ := os.Stat(to); fi.Mode().Perm() != 0o600 {
				t.Fatalf("restored file mode %v, want 0600", fi.Mode().Perm())
			}
			if _, err := Restore(ctx, o, RestoreOptions{To: to}); err == nil || !strings.Contains(err.Error(), "already exists") {
				t.Fatalf("restore over existing file: err = %v", err)
			}

			// With the server stopped, --force replaces the live database.
			if _, err := db.Exec(`DELETE FROM events`); err != nil {
				t.Fatal(err)
			}
			_ = db.Close()
			if _, err := Restore(ctx, o, RestoreOptions{To: live, LivePath: live, Force: true}); err != nil {
				t.Fatal(err)
			}
			if n := rows(t, live, "events"); n != 75 {
				t.Fatalf("live database after forced restore has %d events, want 75", n)
			}

			// Replication continues into the same replica after the restore (Litestream sees the database behind
			// the replica and snapshots it), and a later restore has the new rows.
			db2, err := sql.Open("sqlite", "file:"+live+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db2.Close() }()
			svc2, err := New(o, live, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			if err := svc2.Start(ctx); err != nil {
				t.Fatal(err)
			}
			insertEvents(t, db2, 5, "after-restore")
			if err := svc2.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if err := svc2.Close(ctx); err != nil {
				t.Fatal(err)
			}
			again := filepath.Join(t.TempDir(), "again.db")
			if _, err := Restore(ctx, o, RestoreOptions{To: again}); err != nil {
				t.Fatal(err)
			}
			if n := rows(t, again, "events"); n != 80 {
				t.Fatalf("restore after continued replication has %d events, want 80", n)
			}
		})
	}
}

func TestRestoreNeedsTheKey(t *testing.T) {
	ctx := context.Background()
	o, dataDir := testOptions(t, testKey)
	db, live := liveDB(t, dataDir)
	insertEvents(t, db, 5, "only")
	if _, err := BackupNow(ctx, o, live, slog.Default()); err != nil {
		t.Fatal(err)
	}
	noKey := o
	noKey.Key = nil
	if _, err := Restore(ctx, noKey, RestoreOptions{To: filepath.Join(t.TempDir(), "x.db")}); !errors.Is(err, ErrEncrypted) {
		t.Fatalf("restore without key: err = %v, want ErrEncrypted", err)
	}
	wrong := o
	wrong.Key = make([]byte, 32)
	if _, err := Restore(ctx, wrong, RestoreOptions{To: filepath.Join(t.TempDir(), "x.db")}); err == nil || !strings.Contains(err.Error(), "cannot be decrypted") {
		t.Fatalf("restore with wrong key: err = %v", err)
	}
	if _, err := Restore(ctx, o, RestoreOptions{To: filepath.Join(t.TempDir(), "x.db")}); err != nil {
		t.Fatal(err)
	}
	st, err := ReplicaStatus(ctx, o, live)
	if err != nil {
		t.Fatal(err)
	}
	if st.Snapshots != 1 || !strings.Contains(st.Replica, "(encrypted)") {
		t.Fatalf("status = %+v", st)
	}
}

func TestPointInTimeRestore(t *testing.T) {
	ctx := context.Background()
	o, dataDir := testOptions(t, testKey)
	db, live := liveDB(t, dataDir)
	svc, err := New(o, live, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, db, 10, "before")
	if _, err := svc.SnapshotNow(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	mark := time.Now()
	time.Sleep(50 * time.Millisecond)
	insertEvents(t, db, 10, "after")
	if err := svc.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.Close(ctx); err != nil {
		t.Fatal(err)
	}

	to := filepath.Join(t.TempDir(), "pit.db")
	if _, err := Restore(ctx, o, RestoreOptions{To: to, Timestamp: mark}); err != nil {
		t.Fatal(err)
	}
	if n := rows(t, to, "events"); n != 10 {
		t.Fatalf("restore at %s has %d events, want 10", mark.Format(time.RFC3339Nano), n)
	}
	if _, err := Restore(ctx, o, RestoreOptions{To: filepath.Join(t.TempDir(), "old.db"), Timestamp: mark.Add(-time.Hour)}); err == nil || !strings.Contains(err.Error(), "outside the backup window") {
		t.Fatalf("restore before the window: err = %v", err)
	}
}

func TestFromConfig(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "backup.key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(dir, "s3.secret")
	_ = os.WriteFile(secretFile, []byte("made-up-secret\n"), 0o600)
	yml := filepath.Join(dir, "telltale.yml")
	_ = os.WriteFile(yml, []byte(`url: https://telltale.example.com
backup:
  replica: s3
  s3:
    bucket: made-up-bucket
    path: /telltale/prod/
    endpoint: https://s3.example.test
    access_key_id: MADEUPKEYID
    secret_access_key_file: s3.secret
  encryption:
    key_file: backup.key
`), 0o600)
	cfg, err := config.Load(yml)
	if err != nil {
		t.Fatal(err)
	}
	o, err := FromConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if o.S3.SecretAccessKey != "made-up-secret" || o.S3.Path != "telltale/prod" || o.S3.Region != config.DefaultS3Region || len(o.Key) != 32 {
		t.Fatalf("options = %+v", o)
	}
	if d := o.Describe(); strings.Contains(d, "made-up-secret") || !strings.Contains(d, "(encrypted)") {
		t.Fatalf("describe = %q", d)
	}

	cfg.Backup = config.DefaultBackup()
	cfg.Backup.Replica = config.ReplicaFile
	cfg.Backup.File.Path = filepath.Join(cfg.DataDir, "backups")
	if _, err := FromConfig(cfg); err == nil || !strings.Contains(err.Error(), "inside data_dir") {
		t.Fatalf("file replica in data_dir: err = %v", err)
	}
	cfg.Backup.Replica = ""
	if _, err := FromConfig(cfg); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("off: err = %v", err)
	}
}

func TestPeriodicVerify(t *testing.T) {
	ctx := context.Background()
	o, dataDir := testOptions(t, testKey)
	o.VerifyInterval = 150 * time.Millisecond
	db, live := liveDB(t, dataDir)
	insertEvents(t, db, 3, "x")
	svc, err := New(o, live, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan VerifyResult, 4)
	svc.OnVerify = func(r VerifyResult) { got <- r }
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close(ctx) }()
	if _, err := svc.SnapshotNow(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		if !r.OK || r.Integrity != "ok" {
			t.Fatalf("periodic verify: %+v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no periodic verification ran")
	}
	if r, ok := svc.LastVerify(); !ok || !r.OK {
		t.Fatalf("LastVerify = %+v %v", r, ok)
	}
}
