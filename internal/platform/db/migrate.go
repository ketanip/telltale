package db

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/uptrace/bun"
)

//go:embed migrations
var embedded embed.FS

// Migration is one versioned schema change.
type Migration struct {
	Version  int    // 1, 2, 3… (the NNNN in the file name)
	Name     string // the part after NNNN_, e.g. "meta"
	SQL      string
	Checksum string // hex SHA-256 of SQL
}

// ID is the file stem, e.g. "0001_meta".
func (m Migration) ID() string { return fmt.Sprintf("%04d_%s", m.Version, m.Name) }

var migrationFile = regexp.MustCompile(`^(\d{4})_([a-z0-9]+(?:_[a-z0-9]+)*)\.up\.sql$`)

// loadMigrations reads dir in fsys. Every file must be NNNN_name.up.sql and the versions
// must run 1, 2, 3… without gaps or duplicates; anything else is an error, so a misnamed
// file fails the build's tests instead of being skipped.
func loadMigrations(fsys fs.FS, dir string) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	var migs []Migration
	for _, e := range entries { // ReadDir sorts by name
		m := migrationFile.FindStringSubmatch(e.Name())
		if e.IsDir() || m == nil {
			return nil, fmt.Errorf("migration %s/%s: name must be NNNN_name.up.sql (lower case, digits, underscores)", dir, e.Name())
		}
		v, _ := strconv.Atoi(m[1])
		if want := len(migs) + 1; v != want {
			return nil, fmt.Errorf("migration %s/%s: version %04d, want %04d (versions start at 0001 with no gaps or duplicates)", dir, e.Name(), v, want)
		}
		raw, err := fs.ReadFile(fsys, dir+"/"+e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		if strings.TrimSpace(string(raw)) == "" {
			return nil, fmt.Errorf("migration %s/%s is empty", dir, e.Name())
		}
		sum := sha256.Sum256(raw)
		migs = append(migs, Migration{Version: v, Name: m[2], SQL: string(raw), Checksum: hex.EncodeToString(sum[:])})
	}
	return migs, nil
}

// The bookkeeping table. It is created by the runner, not by a migration, so that
// migration 0001 is an ordinary one.
const createMigrationsTable = `CREATE TABLE IF NOT EXISTS schema_migrations (
	version    INTEGER PRIMARY KEY,
	name       TEXT    NOT NULL,
	checksum   TEXT    NOT NULL,
	applied_at TEXT    NOT NULL
) STRICT`

type appliedRow struct {
	Version  int
	Name     string
	Checksum string
}

// applied reads schema_migrations; a missing table means nothing is applied yet.
func applied(ctx context.Context, db bun.IDB) ([]appliedRow, error) {
	var n int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&n); err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	if n == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT version, name, checksum FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	defer rows.Close()
	var out []appliedRow
	for rows.Next() {
		var r appliedRow
		if err := rows.Scan(&r.Version, &r.Name, &r.Checksum); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// pending compares what the database has applied with what the binary carries. It fails if
// the database is ahead of the binary or an applied migration was edited (rule 5).
func pending(migs []Migration, done []appliedRow) ([]Migration, error) {
	if len(done) > len(migs) {
		return nil, fmt.Errorf("database schema is at version %04d but this binary only knows %04d: run a newer telltale or restore a matching backup",
			done[len(done)-1].Version, len(migs))
	}
	for i, r := range done {
		m := migs[i]
		if r.Version != m.Version {
			return nil, fmt.Errorf("schema_migrations has version %04d where %04d was expected", r.Version, m.Version)
		}
		if r.Checksum != m.Checksum {
			return nil, fmt.Errorf("migration %s was changed after it was applied; merged migrations are never edited, add a new one", m.ID())
		}
	}
	return migs[len(done):], nil
}

// Pending lists the migrations this binary would apply, in order. It reads only.
func (d *DB) Pending(ctx context.Context) ([]Migration, error) {
	done, err := applied(ctx, d.reader)
	if err != nil {
		return nil, err
	}
	return pending(d.migrations, done)
}

// Version is the highest applied migration version (0 for an empty database).
func (d *DB) Version(ctx context.Context) (int, error) {
	done, err := applied(ctx, d.reader)
	if err != nil || len(done) == 0 {
		return 0, err
	}
	return done[len(done)-1].Version, nil
}

// Migrate applies every pending migration, each in its own IMMEDIATE transaction with its
// schema_migrations row, and returns the ones it applied. Running it again applies nothing.
// The pending set is recomputed inside each transaction, so two concurrent `telltale migrate`
// runs cannot apply the same migration twice.
func (d *DB) Migrate(ctx context.Context) ([]Migration, error) {
	var ran []Migration
	for {
		var next *Migration
		err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			if _, err := tx.Tx.ExecContext(ctx, createMigrationsTable); err != nil {
				return fmt.Errorf("create schema_migrations: %w", err)
			}
			done, err := applied(ctx, tx)
			if err != nil {
				return err
			}
			todo, err := pending(d.migrations, done)
			if err != nil || len(todo) == 0 {
				return err
			}
			m := todo[0]
			next = &m
			// tx.Tx: plain database/sql, so Bun's formatter never rewrites '?' in the SQL.
			if _, err := tx.Tx.ExecContext(ctx, m.SQL); err != nil {
				return fmt.Errorf("migration %s: %w", m.ID(), err)
			}
			bad, err := NonStrictTables(ctx, tx)
			if err != nil {
				return err
			}
			if len(bad) > 0 {
				return fmt.Errorf("migration %s: tables must be STRICT, not: %s", m.ID(), strings.Join(bad, ", "))
			}
			_, err = tx.Tx.ExecContext(ctx,
				`INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, ?)`,
				m.Version, m.Name, m.Checksum, time.Now().UTC().Format(time.RFC3339Nano))
			return err
		})
		if err != nil {
			return ran, err
		}
		if next == nil {
			return ran, nil
		}
		ran = append(ran, *next)
	}
}

// NonStrictTables lists ordinary tables in the main schema that are not STRICT. Virtual
// tables (FTS5) and their shadow tables are exempt: SQLite cannot make them STRICT.
func NonStrictTables(ctx context.Context, db bun.IDB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_list
		WHERE schema = 'main' AND type = 'table' AND strict = 0 AND name NOT LIKE 'sqlite\_%' ESCAPE '\'
		ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
