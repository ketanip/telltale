package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/benbjohnson/litestream"
)

// Service replicates the live database while the server runs: Litestream's sync and compaction goroutines, the
// daily snapshot and, when backup.verify_interval is set, a periodic test restore.
//
// Lifecycle (cmd/telltale serve): New after the database is open and migrated; Start before serving; Close after
// the batch writer has drained (so the last accepted events are in the WAL) — before or after the application
// closes its own connections, Litestream holds its own. Close performs a final sync to the replica.
type Service struct {
	opts   Options
	dbPath string
	log    *slog.Logger

	// OnVerify, when set before Start, is called after every periodic verification (alerts hook, task 7.2).
	OnVerify func(VerifyResult)

	lock  *fileLock
	ldb   *litestream.DB
	store *litestream.Store

	stop context.CancelFunc
	wg   sync.WaitGroup

	mu         sync.Mutex
	lastVerify *VerifyResult
}

// New prepares replication of the SQLite database at dbPath. Nothing runs until Start.
func New(opts Options, dbPath string, logger *slog.Logger) (*Service, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.Replica == "" {
		return nil, ErrNotConfigured
	}
	return &Service{opts: opts, dbPath: dbPath, log: logger.With("component", "backup")}, nil
}

// open builds the Litestream database and store for dbPath. monitor false runs nothing in the background
// (the one-shot commands sync explicitly).
func open(o Options, dbPath string, log *slog.Logger, monitor bool) (*litestream.DB, *litestream.Store, error) {
	client, err := newClient(o)
	if err != nil {
		return nil, nil, err
	}
	ll := slog.New(quietHandler{log.Handler()})
	client.SetLogger(ll)

	ldb := litestream.NewDB(dbPath)
	ldb.BusyTimeout = o.BusyTimeout
	if !monitor {
		ldb.MonitorInterval = 0
		ldb.CheckpointInterval = 0
	} else {
		ldb.MonitorInterval = o.SyncInterval
	}
	r := litestream.NewReplicaWithClient(ldb, client)
	r.SyncInterval = o.SyncInterval
	r.MonitorEnabled = monitor
	ldb.Replica = r

	levels := make(litestream.CompactionLevels, len(litestream.DefaultCompactionLevels))
	for i, l := range litestream.DefaultCompactionLevels {
		c := *l
		levels[i] = &c
	}
	st := litestream.NewStore([]*litestream.DB{ldb}, levels)
	st.Logger = ll
	st.SnapshotInterval = o.SnapshotInterval
	st.SnapshotRetention = o.Retention
	st.CompactionMonitorEnabled = monitor
	if !monitor {
		st.L0RetentionCheckInterval = 0
	}
	ldb.SetLogger(ll)
	return ldb, st, nil
}

// Start takes the backup lock (one replicator per database) and starts replicating.
func (s *Service) Start(ctx context.Context) error {
	lock, err := acquireLock(s.opts.DataDir)
	if err != nil {
		return err
	}
	ldb, st, err := open(s.opts, s.dbPath, s.log, true)
	if err != nil {
		_ = lock.release()
		return err
	}
	if err := st.Open(ctx); err != nil {
		_ = lock.release()
		return fmt.Errorf("start backups: %w", err)
	}
	s.lock, s.ldb, s.store = lock, ldb, st
	s.log.Info("backups replicating", "replica", s.opts.Describe(), "sync_interval", s.opts.SyncInterval,
		"snapshot_interval", s.opts.SnapshotInterval, "retention", s.opts.Retention, "verify_interval", s.opts.VerifyInterval)
	if s.opts.Key == nil {
		s.log.Warn("backups are not encrypted: set backup.encryption.key_file to encrypt them before they leave this server")
	}

	vctx, cancel := context.WithCancel(context.Background())
	s.stop = cancel
	if s.opts.VerifyInterval > 0 {
		s.wg.Add(1)
		go s.verifyLoop(vctx)
	}
	return nil
}

func (s *Service) verifyLoop(ctx context.Context) {
	defer s.wg.Done()
	t := time.NewTicker(s.opts.VerifyInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		res, err := Verify(ctx, s.opts, s.dbPath, false)
		if errors.Is(err, context.Canceled) {
			return
		}
		if err != nil {
			res.OK = false
			res.Problems = append(res.Problems, err.Error())
		}
		if res.OK {
			s.log.Info("backup verified", "took", res.Took.Round(time.Millisecond), "integrity", res.Integrity)
		} else {
			s.log.Error("backup verification failed", "problems", res.Problems)
		}
		s.mu.Lock()
		r := res
		s.lastVerify = &r
		s.mu.Unlock()
		if s.OnVerify != nil {
			s.OnVerify(res)
		}
	}
}

// LastVerify returns the result of the latest periodic verification, if one ran.
func (s *Service) LastVerify() (VerifyResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastVerify == nil {
		return VerifyResult{}, false
	}
	return *s.lastVerify, true
}

// Sync copies every committed change to the replica now and waits for the upload.
func (s *Service) Sync(ctx context.Context) error {
	if s.store == nil {
		return errors.New("backups not started")
	}
	_, err := s.store.SyncDB(ctx, s.dbPath, true)
	return err
}

// SnapshotNow syncs and then writes a full snapshot to the replica (`telltale backup now`, SIGUSR1).
func (s *Service) SnapshotNow(ctx context.Context) (Snapshot, error) {
	if err := s.Sync(ctx); err != nil {
		return Snapshot{}, err
	}
	info, err := s.ldb.Snapshot(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: %w", err)
	}
	s.log.Info("backup snapshot written", "txid", info.MaxTXID.String(), "size", info.Size)
	return Snapshot{TXID: uint64(info.MaxTXID), Size: info.Size, At: info.CreatedAt}, nil
}

// Status reports the replica's state as seen by the running server.
func (s *Service) Status(ctx context.Context) (Status, error) {
	if s.ldb == nil {
		return Status{}, errors.New("backups not started")
	}
	st, err := replicaStatus(ctx, s.opts, s.ldb.Replica)
	if err != nil {
		return st, err
	}
	if _, txid, err := s.ldb.MaxLTX(); err == nil {
		st.LocalTXID = uint64(txid)
	}
	st.LastSyncedAt = s.ldb.LastSuccessfulSyncAt()
	return st, nil
}

// Close stops the verify loop, makes a final sync to the replica and releases the lock. Call it after the batch
// writer has drained.
func (s *Service) Close(ctx context.Context) error {
	if s.stop != nil {
		s.stop()
		s.wg.Wait()
	}
	var errs []error
	if s.store != nil {
		start := time.Now()
		if err := s.store.Close(ctx); err != nil {
			errs = append(errs, fmt.Errorf("stop backups: %w", err))
		} else {
			s.log.Info("backups stopped after final sync", "took", time.Since(start).Round(time.Millisecond))
		}
		s.store = nil
	}
	if s.lock != nil {
		errs = append(errs, s.lock.release())
		s.lock = nil
	}
	return errors.Join(errs...)
}

// Snapshot describes a snapshot written by SnapshotNow or BackupNow.
type Snapshot struct {
	TXID uint64
	Size int64
	At   time.Time
}

// BackupNow is `telltale backup now` while the server is stopped: it takes the backup lock, copies every change
// still missing on the replica, writes a full snapshot and stops.
func BackupNow(ctx context.Context, o Options, dbPath string, logger *slog.Logger) (Snapshot, error) {
	if logger == nil {
		logger = slog.Default()
	}
	lock, err := acquireLock(o.DataDir)
	if err != nil {
		return Snapshot{}, err
	}
	defer func() { _ = lock.release() }()
	ldb, st, err := open(o, dbPath, logger, false)
	if err != nil {
		return Snapshot{}, err
	}
	if err := st.Open(ctx); err != nil {
		return Snapshot{}, err
	}
	s := &Service{opts: o, dbPath: dbPath, log: logger, ldb: ldb, store: st}
	snap, err := s.SnapshotNow(ctx)
	return snap, errors.Join(err, st.Close(ctx))
}

// quietHandler logs Litestream's routine Info messages at Debug, keeping warnings and errors.
type quietHandler struct{ slog.Handler }

func (h quietHandler) Enabled(ctx context.Context, l slog.Level) bool {
	if l == slog.LevelInfo {
		l = slog.LevelDebug
	}
	return h.Handler.Enabled(ctx, l)
}

func (h quietHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level == slog.LevelInfo {
		r.Level = slog.LevelDebug
	}
	return h.Handler.Handle(ctx, r)
}

func (h quietHandler) WithAttrs(a []slog.Attr) slog.Handler {
	return quietHandler{h.Handler.WithAttrs(a)}
}
func (h quietHandler) WithGroup(n string) slog.Handler { return quietHandler{h.Handler.WithGroup(n)} }
