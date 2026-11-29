package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
	_ "modernc.org/sqlite" // the pure-Go "sqlite" driver; Litestream and this package are SQLite-only
)

// Status is what `telltale backup status` and doctor show.
type Status struct {
	Replica string // secret-free description
	// OldestRestorable and LastReplicated bound the point-in-time restore window; zero when the replica is empty.
	OldestRestorable time.Time
	LastReplicated   time.Time
	LatestSnapshot   time.Time
	Snapshots        int
	ReplicaTXID      uint64 // newest transaction on the replica
	LocalTXID        uint64 // newest transaction Litestream has seen locally (0 when unknown)
	LastSyncedAt     time.Time
}

// ReplicaStatus reads the replica (it does not need the server or the database).
func ReplicaStatus(ctx context.Context, o Options, dbPath string) (Status, error) {
	client, err := newClient(o)
	if err != nil {
		return Status{}, err
	}
	if err := client.Init(ctx); err != nil {
		return Status{}, err
	}
	st, err := replicaStatus(ctx, o, litestream.NewReplicaWithClient(nil, client))
	if err != nil {
		return st, err
	}
	if dbPath != "" {
		if txid, ok := localTXID(dbPath); ok {
			st.LocalTXID = txid
		}
	}
	return st, nil
}

func replicaStatus(ctx context.Context, o Options, r *litestream.Replica) (Status, error) {
	st := Status{Replica: o.Describe()}
	created, updated, err := r.TimeBounds(ctx)
	if err != nil {
		return st, fmt.Errorf("read replica: %w", unwrapCrypt(err))
	}
	st.OldestRestorable, st.LastReplicated = created, updated
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		it, err := r.Client.LTXFiles(ctx, level, 0, false)
		if err != nil {
			return st, fmt.Errorf("read replica: %w", err)
		}
		for it.Next() {
			info := it.Item()
			if uint64(info.MaxTXID) > st.ReplicaTXID {
				st.ReplicaTXID = uint64(info.MaxTXID)
			}
			if level == litestream.SnapshotLevel {
				st.Snapshots++
				if info.CreatedAt.After(st.LatestSnapshot) {
					st.LatestSnapshot = info.CreatedAt
				}
			}
		}
		if err := it.Close(); err != nil {
			return st, err
		}
	}
	return st, nil
}

// localTXID reads the newest local LTX file name in Litestream's folder next to the database
// (.telltale.db-litestream/ltx/0) without opening anything.
func localTXID(dbPath string) (uint64, bool) {
	dir := filepath.Join(filepath.Dir(dbPath), "."+filepath.Base(dbPath)+litestream.MetaDirSuffix, "ltx", "0")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0, false
	}
	var max ltx.TXID
	for _, e := range ents {
		if _, hi, err := ltx.ParseFilename(e.Name()); err == nil && hi > max {
			max = hi
		}
	}
	return uint64(max), max > 0
}

// RestoreOptions are the arguments of `telltale restore`.
type RestoreOptions struct {
	To        string    // target file (required)
	Timestamp time.Time // zero: the latest state
	// Force allows replacing an existing file at To. Replacing the live database also needs the server stopped
	// (the backup lock free).
	Force bool
	// LivePath is the live database (data_dir/telltale.db), to protect it.
	LivePath string
}

// Restore writes the database as of opt.Timestamp (or the latest replicated state) to opt.To. The restore is
// built in a temporary file next to To, checked with PRAGMA integrity_check, and only then moved into place.
func Restore(ctx context.Context, o Options, opt RestoreOptions) (RestoreResult, error) {
	if opt.To == "" {
		return RestoreResult{}, errors.New("--to <path> is required")
	}
	to, err := filepath.Abs(opt.To)
	if err != nil {
		return RestoreResult{}, err
	}
	live := ""
	if opt.LivePath != "" {
		live, _ = filepath.Abs(opt.LivePath)
	}
	isLive := live != "" && to == live
	exists := false
	if _, err := os.Stat(to); err == nil {
		exists = true
	}
	if exists && !opt.Force {
		if isLive {
			return RestoreResult{}, fmt.Errorf("%s is the live database: stop the server, then add --force to replace it", to)
		}
		return RestoreResult{}, fmt.Errorf("%s already exists: choose another --to, or add --force to replace it", to)
	}
	var lock *fileLock
	if isLive {
		// Replacing the live database: the server (and any backup command) must be stopped.
		lock, err = acquireLock(o.DataDir)
		if err != nil {
			return RestoreResult{}, fmt.Errorf("cannot replace the live database: %w", err)
		}
		defer func() { _ = lock.release() }()
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return RestoreResult{}, err
	}

	tmp := filepath.Join(filepath.Dir(to), fmt.Sprintf(".%s.restore-%d", filepath.Base(to), time.Now().UnixNano()))
	defer removeDB(tmp)
	res, err := restoreTo(ctx, o, tmp, opt.Timestamp)
	if err != nil {
		return res, err
	}
	if res.Integrity != "ok" {
		return res, fmt.Errorf("restored copy failed PRAGMA integrity_check: %s (nothing was replaced)", res.Integrity)
	}
	if exists {
		removeDB(to) // the old file and its -wal/-shm, which belong to the old database
	}
	if isLive {
		// Litestream's local state describes the old database; it starts afresh with the restored one.
		_ = os.RemoveAll(filepath.Join(filepath.Dir(to), "."+filepath.Base(to)+litestream.MetaDirSuffix))
	}
	if err := os.Rename(tmp, to); err != nil {
		return res, err
	}
	res.Path = to
	return res, nil
}

// RestoreResult describes a finished restore.
type RestoreResult struct {
	Path      string
	Took      time.Duration
	Integrity string // "ok" or the first problems PRAGMA integrity_check reported
	Size      int64
}

// restoreTo restores into path (which must not exist) and runs the integrity check.
func restoreTo(ctx context.Context, o Options, path string, ts time.Time) (RestoreResult, error) {
	start := time.Now()
	client, err := newClient(o)
	if err != nil {
		return RestoreResult{}, err
	}
	if err := client.Init(ctx); err != nil {
		return RestoreResult{}, err
	}
	r := litestream.NewReplicaWithClient(nil, client)
	ropt := litestream.NewRestoreOptions()
	ropt.OutputPath = path
	ropt.Timestamp = ts
	if !ts.IsZero() {
		created, updated, err := r.TimeBounds(ctx)
		if err != nil {
			return RestoreResult{}, unwrapCrypt(err)
		}
		if created.IsZero() {
			return RestoreResult{}, errors.New("the replica has no backups yet")
		}
		if ts.Before(created) || ts.After(updated) {
			return RestoreResult{}, fmt.Errorf("--timestamp %s is outside the backup window %s to %s",
				ts.UTC().Format(time.RFC3339), created.UTC().Format(time.RFC3339), updated.UTC().Format(time.RFC3339))
		}
	}
	if err := r.Restore(ctx, ropt); err != nil {
		if strings.Contains(err.Error(), "no matching backup files") || strings.Contains(err.Error(), "no snapshot") {
			return RestoreResult{}, fmt.Errorf("the replica has no backups yet: %w", err)
		}
		return RestoreResult{}, fmt.Errorf("restore: %w", unwrapCrypt(err))
	}
	_ = os.Chmod(path, 0o600)
	res := RestoreResult{Path: path}
	if fi, err := os.Stat(path); err == nil {
		res.Size = fi.Size()
	}
	res.Integrity, err = integrityCheck(ctx, path)
	res.Took = time.Since(start)
	return res, err
}

func unwrapCrypt(err error) error {
	switch {
	case errors.Is(err, ErrEncrypted):
		return ErrEncrypted
	case errors.Is(err, ErrNotEncrypted):
		return ErrNotEncrypted
	}
	return err
}

func integrityCheck(ctx context.Context, path string) (string, error) {
	db, err := openRO(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check(20)")
	if err != nil {
		return "", fmt.Errorf("integrity check: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return "", err
		}
		out = append(out, s)
	}
	return strings.Join(out, "; "), rows.Err()
}

func openRO(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// removeDB deletes a SQLite file and its -wal, -shm and -journal companions.
func removeDB(path string) {
	for _, s := range []string{"", "-wal", "-shm", "-journal"} {
		_ = os.Remove(path + s)
	}
}

// VerifyTables are the tables whose row counts verification compares (when present in the backup).
var VerifyTables = []string{"schema_migrations", "organisation", "projects", "users", "issues", "events", "activity_log"}

// TableCount is one row of a verification report.
type TableCount struct {
	Table     string
	Backup    int64
	Live      int64
	LiveKnown bool
}

// VerifyResult is the outcome of a test restore.
type VerifyResult struct {
	At        time.Time
	Took      time.Duration
	Integrity string
	Tables    []TableCount
	OK        bool
	Problems  []string
	Notes     []string
}

// Verify restores the latest backup to a temporary file in data_dir, runs PRAGMA integrity_check and compares row
// counts with the live database at livePath. With exact (the server is stopped, so nothing changes) the counts
// must match; otherwise a difference is only noted, since the server keeps writing while the copy is taken.
func Verify(ctx context.Context, o Options, livePath string, exact bool) (VerifyResult, error) {
	res := VerifyResult{At: time.Now()}
	tmp := filepath.Join(o.DataDir, fmt.Sprintf(".verify-%d.db", time.Now().UnixNano()))
	defer removeDB(tmp)
	rr, err := restoreTo(ctx, o, tmp, time.Time{})
	res.Took, res.Integrity = rr.Took, rr.Integrity
	if err != nil {
		return res, err
	}
	if rr.Integrity != "ok" {
		res.Problems = append(res.Problems, "integrity_check: "+rr.Integrity)
	}

	bdb, err := openRO(tmp)
	if err != nil {
		return res, err
	}
	defer func() { _ = bdb.Close() }()
	var ldb *sql.DB
	if livePath != "" {
		if _, err := os.Stat(livePath); err == nil {
			if ldb, err = openRO(livePath); err != nil {
				return res, err
			}
			defer func() { _ = ldb.Close() }()
		}
	}
	for _, t := range VerifyTables {
		if !hasTable(ctx, bdb, t) {
			if ldb != nil && hasTable(ctx, ldb, t) {
				res.Problems = append(res.Problems, fmt.Sprintf("table %s is missing from the backup", t))
			}
			continue
		}
		tc := TableCount{Table: t}
		if tc.Backup, err = count(ctx, bdb, t); err != nil {
			res.Problems = append(res.Problems, fmt.Sprintf("count %s in backup: %v", t, err))
			continue
		}
		if ldb != nil && hasTable(ctx, ldb, t) {
			if tc.Live, err = count(ctx, ldb, t); err == nil {
				tc.LiveKnown = true
			}
		}
		if tc.LiveKnown && tc.Live != tc.Backup {
			msg := fmt.Sprintf("table %s: %d rows in the backup, %d live", t, tc.Backup, tc.Live)
			if exact {
				res.Problems = append(res.Problems, msg)
			} else {
				res.Notes = append(res.Notes, msg+" (the server is writing; differences of the last seconds are expected)")
			}
		}
		res.Tables = append(res.Tables, tc)
	}
	res.Took = time.Since(res.At)
	res.OK = len(res.Problems) == 0
	return res, nil
}

func hasTable(ctx context.Context, db *sql.DB, name string) bool {
	var n int
	err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = ?", name).Scan(&n)
	return err == nil && n == 1
}

func count(ctx context.Context, db *sql.DB, table string) (int64, error) {
	var n int64
	// table comes from VerifyTables (constants), never from input.
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&n)
	return n, err
}
