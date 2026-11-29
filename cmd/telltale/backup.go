package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/ketanip/telltale/internal/modules/ops/backup"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

const backupUsage = "usage: telltale backup status|now|verify [--config path]   or   telltale backup genkey <file>"

// backupCmd runs `telltale backup <sub>`.
func backupCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(backupUsage)
	}
	sub, rest := args[0], args[1:]
	if sub == "genkey" {
		if len(rest) != 1 {
			return errors.New("usage: telltale backup genkey <file>")
		}
		return genKey(rest[0], os.Stdout)
	}
	cfg, err := loadConfig("backup "+sub, rest)
	if err != nil {
		return err
	}
	o, err := backup.FromConfig(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	live := livePath(cfg)
	switch sub {
	case "status":
		return backupStatus(ctx, o, live, os.Stdout)
	case "now":
		return backupNow(ctx, o, live, os.Stdout)
	case "verify":
		return backupVerify(ctx, o, live, os.Stdout)
	default:
		return errors.New(backupUsage)
	}
}

func backupStatus(ctx context.Context, o backup.Options, live string, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	st, err := backup.ReplicaStatus(ctx, o, live)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "replica\t%s\n", st.Replica)
	if st.LastReplicated.IsZero() {
		fmt.Fprintf(tw, "backups\tnone yet (they start when `telltale serve` runs, or with `telltale backup now`)\n")
		return tw.Flush()
	}
	fmt.Fprintf(tw, "restore window\t%s to %s\n", ts(st.OldestRestorable), ts(st.LastReplicated))
	fmt.Fprintf(tw, "last change replicated\t%s (%s ago)\n", ts(st.LastReplicated), ago(st.LastReplicated))
	fmt.Fprintf(tw, "snapshots\t%d, latest %s (%s ago)\n", st.Snapshots, ts(st.LatestSnapshot), ago(st.LatestSnapshot))
	fmt.Fprintf(tw, "replica position\ttransaction %d\n", st.ReplicaTXID)
	if st.LocalTXID > 0 {
		lag := "in sync"
		if st.LocalTXID > st.ReplicaTXID {
			lag = fmt.Sprintf("%d transaction(s) not yet uploaded", st.LocalTXID-st.ReplicaTXID)
		}
		fmt.Fprintf(tw, "local position\ttransaction %d (%s)\n", st.LocalTXID, lag)
	}
	if pid := backup.Holder(o.DataDir); pid > 0 {
		fmt.Fprintf(tw, "replicating\tyes, process %d\n", pid)
	} else {
		fmt.Fprintf(tw, "replicating\tno (the server is not running)\n")
	}
	return tw.Flush()
}

func backupNow(ctx context.Context, o backup.Options, live string, w io.Writer) error {
	if pid := backup.Holder(o.DataDir); pid > 0 {
		before := time.Now()
		if _, err := backup.RequestSnapshot(o.DataDir); err != nil {
			return err
		}
		fmt.Fprintf(w, "asked the running server (process %d) for a snapshot; waiting for it to reach the replica…\n", pid)
		deadline := time.Now().Add(10 * time.Minute)
		for time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
			st, err := backup.ReplicaStatus(ctx, o, "")
			if err == nil && st.LatestSnapshot.After(before.Add(-time.Second)) {
				fmt.Fprintf(w, "snapshot written at %s (transaction %d)\n", ts(st.LatestSnapshot), st.ReplicaTXID)
				return nil
			}
		}
		return errors.New("no new snapshot appeared within 10 minutes: check the server log (journalctl -u telltale)")
	}
	if _, err := os.Stat(live); err != nil {
		return fmt.Errorf("database %s: %w (run `telltale migrate` first)", live, err)
	}
	if err := checkOwner(o.DataDir); err != nil {
		return err
	}
	snap, err := backup.BackupNow(ctx, o, live, nil)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "snapshot written to %s: transaction %d, %d bytes\n", o.Describe(), snap.TXID, snap.Size)
	return nil
}

func backupVerify(ctx context.Context, o backup.Options, live string, w io.Writer) error {
	if err := checkOwner(o.DataDir); err != nil {
		return err
	}
	exact := backup.Holder(o.DataDir) == 0 // the server is stopped: nothing changes, counts must match
	fmt.Fprintf(w, "restoring the latest backup from %s into a temporary file…\n", o.Describe())
	res, err := backup.Verify(ctx, o, live, exact)
	if err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "integrity_check\t%s\n", res.Integrity)
	fmt.Fprintf(tw, "table\tbackup rows\tlive rows\n")
	for _, t := range res.Tables {
		l := "-"
		if t.LiveKnown {
			l = fmt.Sprint(t.Live)
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\n", t.Table, t.Backup, l)
	}
	_ = tw.Flush()
	for _, n := range res.Notes {
		fmt.Fprintf(w, "note: %s\n", n)
	}
	if !res.OK {
		for _, p := range res.Problems {
			fmt.Fprintf(w, "PROBLEM: %s\n", p)
		}
		return errors.New("backup verification failed")
	}
	fmt.Fprintf(w, "backup verified in %s\n", res.Took.Round(time.Millisecond))
	return nil
}

// genKey writes a new random 32-byte key as 64 hex characters to path (0600). It never overwrites.
func genKey(path string, w io.Writer) error {
	k := make([]byte, config.BackupKeySize)
	if _, err := rand.Read(k); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create key file: %w", err)
	}
	if _, err := fmt.Fprintln(f, hex.EncodeToString(k)); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Fprintf(w, "wrote %s. Set backup.encryption.key_file to it, and keep a copy OFF this server (a password\n"+
		"manager or a safe): without the key no backup can be restored.\n", path)
	return nil
}

// restoreCmd runs `telltale restore --to path [--timestamp t] [--force] [--config path]`.
func restoreCmd(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	path := fs.String("config", "", "path to telltale.yml (default: next to the binary)")
	to := fs.String("to", "", "file to restore into (required)")
	at := fs.String("timestamp", "", "restore the state as of this RFC 3339 time, e.g. 2026-11-29T14:05:00Z (default: latest)")
	force := fs.Bool("force", false, "replace an existing file (the live database only while the server is stopped)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %v", fs.Args())
	}
	if *to == "" {
		return errors.New("--to <path> is required (restore never writes over the live database unless you name it and add --force)")
	}
	var when time.Time
	if *at != "" {
		t, err := time.Parse(time.RFC3339, *at)
		if err != nil {
			return fmt.Errorf("--timestamp %q: use RFC 3339, e.g. 2026-11-29T14:05:00Z", *at)
		}
		when = t
	}
	cfg, err := readConfig(*path)
	if err != nil {
		return err
	}
	o, err := backup.FromConfig(cfg)
	if err != nil {
		return err
	}
	live := livePath(cfg)
	if abs, _ := filepath.Abs(*to); abs == live {
		if err := checkOwner(o.DataDir); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := backup.Restore(ctx, o, backup.RestoreOptions{To: *to, Timestamp: when, Force: *force, LivePath: live})
	if err != nil {
		return err
	}
	fmt.Printf("restored to %s (%d bytes, integrity ok) in %s\n", res.Path, res.Size, res.Took.Round(time.Millisecond))
	if res.Path == live {
		fmt.Println("This is now the live database. Run `telltale migrate` if the backup is older than this binary, then start the server.")
	} else {
		fmt.Printf("To use it: stop the server, then either restore again with --to %s --force,\n"+
			"or move this file over it (and delete telltale.db-wal and telltale.db-shm next to it).\n", live)
	}
	return nil
}

func ts(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func ago(t time.Time) string { return time.Since(t).Round(time.Second).String() }

// livePath is the absolute path of the live database, data_dir/telltale.db.
func livePath(cfg *config.Config) string {
	p, err := filepath.Abs(filepath.Join(cfg.DataDir, db.FileName))
	if err != nil {
		return filepath.Join(cfg.DataDir, db.FileName)
	}
	return p
}
