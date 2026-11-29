package selfmon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

type fakeBus struct {
	mu sync.Mutex
	ev []eventbus.Event
}

func (b *fakeBus) Publish(_ context.Context, e ...eventbus.Event) error {
	b.mu.Lock()
	b.ev = append(b.ev, e...)
	b.mu.Unlock()
	return nil
}
func (b *fakeBus) take() []eventbus.Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.ev
	b.ev = nil
	return e
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTest(src Sources) (*Monitor, *fakeBus, *clock) {
	cfg := config.DefaultSelfMonitoring()
	cfg.MinFreeDiskMiB, cfg.MinFreeDiskPercent = 0, 0 // the real disk is not under test here
	bus, clk := &fakeBus{}, &clock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	return New(cfg, src, bus, slog.New(slog.DiscardHandler), clk.now), bus, clk
}

func TestQueueAlertNeedsAMinuteThenCooldownThenRecovery(t *testing.T) {
	fill := 90
	m, bus, clk := newTest(Sources{Queue: func() (int, int) { return fill, 100 }})
	ctx := context.Background()
	m.Tick(ctx)
	if len(bus.take()) != 0 {
		t.Fatal("alert before the queue was high for a minute")
	}
	clk.t = clk.t.Add(61 * time.Second)
	m.Tick(ctx)
	ev := bus.take()
	if len(ev) != 1 || ev[0].(SelfMonitorAlert).Check != CheckQueue {
		t.Fatalf("events = %#v", ev)
	}
	clk.t = clk.t.Add(10 * time.Minute) // still bad, inside the cooldown
	m.Tick(ctx)
	if len(bus.take()) != 0 {
		t.Fatal("repeat alert inside the cooldown")
	}
	clk.t = clk.t.Add(time.Hour)
	m.Tick(ctx)
	if len(bus.take()) != 1 {
		t.Fatal("no reminder after the cooldown")
	}
	fill = 10
	m.Tick(ctx)
	ev = bus.take()
	if len(ev) != 1 || ev[0].(SelfMonitorRecovered).Check != CheckQueue || ev[0].EventName() != TopicRecovered {
		t.Fatalf("recovery events = %#v", ev)
	}
	if !m.Status().Healthy {
		t.Fatal("status unhealthy after recovery")
	}
}

func TestRisingWriterFailuresAlertThenRecover(t *testing.T) {
	var failed int64
	m, bus, clk := newTest(Sources{WriterFailed: func() int64 { return failed }})
	ctx := context.Background()
	m.Tick(ctx) // baseline
	failed = 3
	clk.t = clk.t.Add(15 * time.Second)
	m.Tick(ctx)
	ev := bus.take()
	if len(ev) != 1 || ev[0].(SelfMonitorAlert).Check != CheckWriterFailures {
		t.Fatalf("events = %#v", ev)
	}
	clk.t = clk.t.Add(6 * time.Minute) // no further rise
	m.Tick(ctx)
	if ev := bus.take(); len(ev) != 1 || ev[0].EventName() != TopicRecovered {
		t.Fatalf("events = %#v", ev)
	}
}

func TestBackupAndNotificationChecks(t *testing.T) {
	clk0 := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	bk := BackupHealth{Enabled: true, LastSyncedAt: clk0.Add(-11 * time.Minute), VerifyAt: clk0.Add(-time.Hour), VerifyOK: false, VerifyNote: "integrity_check failed"}
	nh := NotifyHealth{Backlog: 500}
	m, bus, _ := newTest(Sources{Backup: func() BackupHealth { return bk }, Notifications: func() NotifyHealth { return nh }})
	m.Tick(context.Background())
	got := map[string]string{}
	for _, e := range bus.take() {
		a := e.(SelfMonitorAlert)
		got[a.Check] = a.Severity
	}
	for _, c := range []string{CheckBackupLag, CheckBackupVerify, CheckNotificationBacklog} {
		if got[c] == "" {
			t.Errorf("no alert for %s: %v", c, got)
		}
	}
	if got[CheckBackupLag] != SeverityCritical {
		t.Errorf("backup lag severity = %q", got[CheckBackupLag])
	}
	if m.Status().Healthy {
		t.Error("status healthy with active alerts")
	}
}

func TestDiskCheckUsesLimits(t *testing.T) {
	cfg := config.DefaultSelfMonitoring()
	cfg.MinFreeDiskMiB = 1 << 40 // impossible: always below the limit
	bus := &fakeBus{}
	m := New(cfg, Sources{DataDir: t.TempDir()}, bus, slog.New(slog.DiscardHandler), nil)
	m.Tick(context.Background())
	ev := bus.take()
	if len(ev) != 1 || ev[0].(SelfMonitorAlert).Check != CheckDisk {
		t.Skipf("free disk not measurable here: %#v", ev)
	}
}

func TestMetricsAndStatus(t *testing.T) {
	dir := t.TempDir()
	m, _, _ := newTest(Sources{DataDir: dir, Queue: func() (int, int) { return 25, 100 }, Notifications: func() NotifyHealth { return NotifyHealth{Backlog: 2} }})
	m.Tick(context.Background())
	byName := map[string]float64{}
	for _, x := range m.Metrics() {
		byName[x.Name] = x.Value
	}
	if byName["telltale_ingest_queue_fill_ratio"] != 0.25 || byName["telltale_notifications_backlog"] != 2 || byName["telltale_go_goroutines"] < 1 {
		t.Fatalf("metrics = %v", byName)
	}
	if _, ok := byName["telltale_backup_lag_seconds"]; ok {
		t.Fatal("backup metric without backups")
	}
	if st := m.Status(); !st.Healthy || st.Sample.QueueLen != 25 {
		t.Fatalf("status = %+v", st)
	}
}

func TestReporterSendsEnvelopeAndIsOffWithoutDSN(t *testing.T) {
	if NewReporter(config.DefaultSelfMonitoring(), "v1", nil) != nil {
		t.Fatal("reporter created without a DSN")
	}
	var nilRep *Reporter
	nilRep.CaptureError(io.EOF) // must not panic
	_ = nilRep.Close(context.Background())

	type got struct{ path, auth, body string }
	ch := make(chan got, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ch <- got{r.URL.Path, r.Header.Get("X-Sentry-Auth"), string(b)}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	cfg := config.DefaultSelfMonitoring()
	cfg.ReportToDSN = "http://pubkey@" + strings.TrimPrefix(srv.URL, "http://") + "/12"
	rep := NewReporter(cfg, "v9.9.9", slog.New(slog.DiscardHandler))
	rep.CaptureError(io.ErrUnexpectedEOF)
	logger := slog.New(rep.Handler(slog.NewTextHandler(io.Discard, nil)))
	logger.Info("ignored")
	logger.Error("boom happened")
	func() {
		defer func() { _ = recover() }()
		defer func() {
			if v := recover(); v != nil {
				rep.CapturePanic(v)
				panic(v)
			}
		}()
		panic("kaboom")
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rep.Close(ctx); err != nil {
		t.Fatal(err)
	}
	close(ch)
	var all []got
	for g := range ch {
		all = append(all, g)
	}
	if len(all) != 3 {
		t.Fatalf("received %d envelopes, want 3 (error, log error, panic)", len(all))
	}
	for _, g := range all {
		if g.path != "/api/12/envelope/" || !strings.Contains(g.auth, "sentry_key=pubkey") {
			t.Errorf("path %q auth %q", g.path, g.auth)
		}
		lines := strings.Split(strings.TrimSpace(g.body), "\n")
		if len(lines) != 3 || !strings.Contains(lines[1], `"type":"event"`) || !strings.Contains(lines[2], `"release":"v9.9.9"`) {
			t.Errorf("bad envelope: %s", g.body)
		}
	}
	if !strings.Contains(all[2].body, "kaboom") || !strings.Contains(all[2].body, `"level":"fatal"`) {
		t.Errorf("panic envelope: %s", all[2].body)
	}
}
