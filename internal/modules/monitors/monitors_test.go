package monitors_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/modules/monitors"
)

var nightly = &ingest.MonitorConfig{ScheduleType: "crontab", ScheduleCrontab: "0 2 * * *", Timezone: "Europe/Berlin",
	CheckinMargin: i64(5), MaxRuntime: i64(30), FailureIssueThreshold: i64(1), RecoveryThreshold: i64(1)}

func TestScheduleNext(t *testing.T) {
	berlin, _ := time.LoadLocation("Europe/Berlin")
	s := monitors.Schedule{Type: "crontab", Crontab: "0 2 * * *"}
	if got := s.Next(t0, berlin); !got.Equal(time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("crontab next = %s", got)
	}
	iv := monitors.Schedule{Type: "interval", Value: 2, Unit: "hour"}
	if got := iv.Next(t0, nil); !got.Equal(t0.Add(2 * time.Hour)) {
		t.Fatalf("interval next = %s", got)
	}
}

func TestCheckInUpsertRunAndMissed(t *testing.T) {
	e := newEnv(t, monitors.Options{})
	// Unknown slug without config: rejected, nothing stored.
	e.checkIns(ci{n: 1, slug: "nope", status: "ok"})
	if n := e.int(`SELECT count(*) FROM monitors`); n != 0 || len(e.rej.reasons) != 1 || e.rej.reasons[0] != "nope:unknown_monitor" {
		t.Fatalf("monitors %d, rejects %v", n, e.rej.reasons)
	}

	// First in_progress with monitor_config creates the monitor (system actor ingest).
	e.checkIns(ci{n: 2, slug: "nightly-report", status: "in_progress", config: nightly})
	m := e.monitor("nightly-report")
	if m.Kind != "cron" || m.Schedule.Crontab != "0 2 * * *" || m.Timezone != "Europe/Berlin" || m.CheckinMargin != 5 {
		t.Fatalf("monitor %+v", m)
	}
	if got := e.str(`SELECT actor_type || '/' || actor_name || '/' || json_extract(details, '$.source') FROM activity_log WHERE action = 'monitor.create'`); got != "system/ingest/monitor_config" {
		t.Fatalf("create activity %s", got)
	}
	wantSlot := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	if m.NextExpectedAt == nil || !m.NextExpectedAt.Equal(wantSlot) || !m.NextDueAt.Equal(wantSlot.Add(5*time.Minute)) {
		t.Fatalf("next %v due %v", m.NextExpectedAt, m.NextDueAt)
	}

	// The run finishes: same check_in_id, ok, duration from the SDK.
	e.clk.Advance(90 * time.Second)
	d := 88.5
	e.checkIns(ci{n: 2, slug: "nightly-report", status: "ok", duration: &d})
	if got := e.str(`SELECT status || '/' || duration_ms FROM check_ins WHERE check_in_id IS NOT NULL`); got != "ok/88500" {
		t.Fatalf("check-in %s", got)
	}
	// A repeated result is ignored.
	e.checkIns(ci{n: 2, slug: "nightly-report", status: "error"})
	if got := e.str(`SELECT status FROM check_ins WHERE check_in_id IS NOT NULL`); got != "ok" {
		t.Fatalf("second result overwrote: %s", got)
	}

	// Nothing by slot + margin: missed, event, activity.
	e.clk.Set(wantSlot.Add(5*time.Minute + time.Second))
	if err := e.svc.Tick(ctx()); err != nil {
		t.Fatal(err)
	}
	m = e.monitor("nightly-report")
	if m.Status != "missed" || m.ConsecutiveFailures != 1 || !m.NextExpectedAt.Equal(wantSlot.Add(24*time.Hour)) {
		t.Fatalf("after miss %+v", m)
	}
	ev, ok := e.pub.last().(monitors.MonitorMissed)
	if !ok || ev.Slug != "nightly-report" || !ev.ExpectedAt.Equal(wantSlot) || ev.PrevStatus != "ok" {
		t.Fatalf("event %#v", e.pub.last())
	}
	if n := e.int(`SELECT count(*) FROM check_ins WHERE status = 'missed' AND expected_at = ?`, wantSlot.UnixMilli()); n != 1 {
		t.Fatalf("missed rows %d", n)
	}
	if got := e.str(`SELECT actor_name || '/' || json_extract(details, '$.status') FROM activity_log WHERE action = 'monitor.status'`); got != "monitors/missed" {
		t.Fatalf("status activity %s", got)
	}
	// A second tick does not miss again.
	if err := e.svc.Tick(ctx()); err != nil {
		t.Fatal(err)
	}
	if n := e.int(`SELECT count(*) FROM check_ins WHERE status = 'missed'`); n != 1 {
		t.Fatalf("missed rows after second tick %d", n)
	}

	// A good run recovers it.
	e.checkIns(ci{n: 3, slug: "nightly-report", status: "ok"})
	if _, ok := e.pub.last().(monitors.MonitorRecovered); !ok || e.monitor("nightly-report").Status != "ok" {
		t.Fatalf("not recovered: %v", e.pub.names())
	}
}

func TestTimeoutAndFailureThreshold(t *testing.T) {
	e := newEnv(t, monitors.Options{})
	cfg := *nightly
	cfg.FailureIssueThreshold = i64(2)
	cfg.MaxRuntime = i64(10)
	e.checkIns(ci{n: 1, slug: "backup", status: "error", config: &cfg})
	if m := e.monitor("backup"); m.Status != "ok" || m.ConsecutiveFailures != 1 || len(e.pub.names()) != 0 {
		t.Fatalf("one error below threshold: %+v %v", m, e.pub.names())
	}
	e.checkIns(ci{n: 2, slug: "backup", status: "in_progress"})
	e.clk.Advance(11 * time.Minute)
	if err := e.svc.Tick(ctx()); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.pub.last().(monitors.MonitorTimeout); !ok {
		t.Fatalf("events %v", e.pub.names())
	}
	if m := e.monitor("backup"); m.Status != "timeout" || m.ConsecutiveFailures != 2 {
		t.Fatalf("after timeout %+v", m)
	}
	// A late ok for the timed-out run does not change it.
	e.checkIns(ci{n: 2, slug: "backup", status: "ok"})
	if got := e.str(`SELECT status FROM check_ins WHERE check_in_id = ?`, mustHex(2)); got != "timeout" {
		t.Fatalf("late result: %s", got)
	}
}

func mustHex(n int) []byte {
	b := make([]byte, 16)
	b[15] = byte(n + 1)
	return b
}

func TestCRUDPauseResumeDelete(t *testing.T) {
	e := newEnv(t, monitors.Options{})
	m, err := e.svc.Create(ctx(), alice, 1, monitors.Input{Slug: "billing-sync", Kind: "cron",
		Schedule: monitors.Schedule{Type: "interval", Value: 15, Unit: "minute"}})
	if err != nil {
		t.Fatal(err)
	}
	if m.NextDueAt != nil || m.BadgeToken == "" || m.PingToken != "" {
		t.Fatalf("new monitor %+v", m)
	}
	if _, err := e.svc.Create(ctx(), alice, 1, monitors.Input{Slug: "billing-sync", Kind: "cron",
		Schedule: monitors.Schedule{Type: "interval", Value: 15, Unit: "minute"}}); !errors.Is(err, monitors.ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := e.svc.Create(ctx(), alice, 1, monitors.Input{Slug: "bad", Kind: "cron",
		Schedule: monitors.Schedule{Type: "crontab", Crontab: "every day"}}); !errors.Is(err, monitors.ErrInvalid) {
		t.Fatalf("bad crontab: %v", err)
	}
	e.checkIns(ci{n: 1, slug: "billing-sync", status: "ok"})
	if m = e.monitor("billing-sync"); !m.NextExpectedAt.Equal(t0.Add(15 * time.Minute)) {
		t.Fatalf("next %v", m.NextExpectedAt)
	}
	up, err := e.svc.Update(ctx(), alice, m.ID, monitors.Input{Slug: "billing-sync", Name: "Billing sync",
		Schedule: monitors.Schedule{Type: "interval", Value: 30, Unit: "minute"}})
	if err != nil || up.Name != "Billing sync" || !up.NextExpectedAt.Equal(t0.Add(30*time.Minute)) {
		t.Fatalf("update %+v %v", up, err)
	}
	if ok, err := e.svc.Pause(ctx(), alice, m.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	e.checkIns(ci{n: 2, slug: "billing-sync", status: "ok"})
	if e.rej.reasons[len(e.rej.reasons)-1] != "billing-sync:monitor_inactive" {
		t.Fatalf("paused check-in: %v", e.rej.reasons)
	}
	if m = e.monitor("billing-sync"); m.Status != "paused" || m.NextDueAt != nil {
		t.Fatalf("paused %+v", m)
	}
	if ok, err := e.svc.Resume(ctx(), alice, m.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := e.svc.Delete(ctx(), alice, m.ID); err != nil {
		t.Fatal(err)
	}
	if n := e.int(`SELECT count(*) FROM check_ins`); n != 0 {
		t.Fatalf("check-ins left %d", n)
	}
	if got := e.str(`SELECT group_concat(action, ',') FROM (SELECT action FROM activity_log WHERE actor_type = 'user' ORDER BY id)`); got != "monitor.create,monitor.update,monitor.pause,monitor.resume,monitor.delete" {
		t.Fatalf("activity %s", got)
	}
}

func TestHeartbeatAndBadge(t *testing.T) {
	e := newEnv(t, monitors.Options{HeartbeatPerMinute: 2})
	m, err := e.svc.Create(ctx(), alice, 1, monitors.Input{Slug: "queue-worker", Kind: "heartbeat",
		Schedule: monitors.Schedule{Type: "interval", Value: 5, Unit: "minute"}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	monitors.Mount(mux, e.svc, "")
	do := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	// Badge before any ping: waiting.
	if w := do("GET", "/api/v1/badge/"+m.BadgeToken+".svg"); w.Code != 200 || !strings.Contains(w.Body.String(), "waiting") ||
		w.Header().Get("Content-Type") != "image/svg+xml; charset=utf-8" {
		t.Fatalf("badge %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "/api/v1/heartbeat/"+m.PingToken); w.Code != 200 {
		t.Fatalf("ping %d %s", w.Code, w.Body.String())
	}
	if got := e.monitor("queue-worker"); !got.NextDueAt.Equal(t0.Add(6 * time.Minute)) {
		t.Fatalf("due %v", got.NextDueAt)
	}
	if w := do("GET", "/api/v1/heartbeat/"+m.PingToken+"?status=error"); w.Code != 200 {
		t.Fatalf("error ping %d", w.Code)
	}
	if _, ok := e.pub.last().(monitors.MonitorFailed); !ok {
		t.Fatalf("events %v", e.pub.names())
	}
	if w := do("GET", "/api/v1/heartbeat/"+m.PingToken); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("rate limit %d", w.Code)
	}
	if w := do("GET", "/api/v1/heartbeat/aaaaaaaaaaaaaaaaaaaaaaaaaa"); w.Code != 404 {
		t.Fatalf("unknown token %d", w.Code)
	}
	if w := do("GET", "/api/v1/badge/"+m.BadgeToken+".svg"); !strings.Contains(w.Body.String(), ">down<") {
		t.Fatalf("badge after error %s", w.Body.String())
	}
	if w := do("GET", "/api/v1/badge/aaaaaaaaaaaaaaaaaaaaaaaaaa.svg"); w.Code != 404 {
		t.Fatalf("unknown badge %d", w.Code)
	}
	// Labels are escaped.
	if svg := monitors.BadgeSVG(`<script>`, "up", "#2e9e44"); strings.Contains(svg, "<script>") {
		t.Fatal("label not escaped")
	}
	// Missed heartbeat.
	e.clk.Advance(7 * time.Minute)
	if err := e.svc.Tick(ctx()); err != nil {
		t.Fatal(err)
	}
	if got := e.monitor("queue-worker"); got.Status != "missed" || got.ConsecutiveFailures != 2 {
		t.Fatalf("heartbeat after silence %+v", got)
	}
}

func TestUptimeChecks(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != monitors.UserAgent {
			t.Errorf("user agent %q", r.Header.Get("User-Agent"))
		}
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	e := newEnv(t, monitors.Options{AllowPrivateTargets: true, MaxUptimeMonitors: 1})
	m, err := e.svc.Create(ctx(), alice, 1, monitors.Input{Slug: "shop-home", Kind: "uptime", FailureThreshold: 2,
		Schedule: monitors.Schedule{Type: "interval", Value: 30, Unit: "second"},
		Uptime:   &monitors.Uptime{URL: srv.URL + "/health", Timeout: 2 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Create(ctx(), alice, 1, monitors.Input{Slug: "two", Kind: "uptime",
		Uptime: &monitors.Uptime{URL: srv.URL}}); !errors.Is(err, monitors.ErrLimit) {
		t.Fatalf("limit: %v", err)
	}
	if _, err := e.svc.Create(ctx(), alice, 1, monitors.Input{Slug: "fast", Kind: "uptime",
		Schedule: monitors.Schedule{Type: "interval", Value: 10, Unit: "second"}, Uptime: &monitors.Uptime{URL: srv.URL}}); !errors.Is(err, monitors.ErrInvalid) {
		t.Fatalf("10s interval: %v", err)
	}
	run := func() {
		t.Helper()
		if err := e.svc.RunUptime(ctx()); err != nil {
			t.Fatal(err)
		}
	}
	run()
	got := e.monitor("shop-home")
	if got.Status != "ok" || got.UptimeLastResult.StatusCode != 200 || !got.NextDueAt.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("after first check %+v", got)
	}
	run() // not due yet: nothing
	if n := e.int(`SELECT checks FROM uptime_hourly WHERE monitor_id = ?`, m.ID); n != 1 {
		t.Fatalf("checks %d", n)
	}
	fail.Store(true)
	for range 2 {
		e.clk.Advance(30 * time.Second)
		run()
	}
	if _, ok := e.pub.last().(monitors.MonitorFailed); !ok {
		t.Fatalf("events %v", e.pub.names())
	}
	got = e.monitor("shop-home")
	if got.Status != "error" || got.UptimeLastResult.Error != "status 503" {
		t.Fatalf("after failures %+v", got)
	}
	if n := e.int(`SELECT failures FROM uptime_hourly WHERE monitor_id = ?`, m.ID); n != 2 {
		t.Fatalf("failures %d", n)
	}
	fail.Store(false)
	e.clk.Advance(30 * time.Second)
	run()
	if _, ok := e.pub.last().(monitors.MonitorRecovered); !ok {
		t.Fatalf("events %v", e.pub.names())
	}
	hist, err := e.svc.UptimeHistory(ctx(), m.ID, t0.Add(-time.Hour), t0.Add(time.Hour))
	if err != nil || len(hist) != 1 || hist[0].Checks != 4 {
		t.Fatalf("history %+v %v", hist, err)
	}
}

func TestUptimeBlocksPrivateTargets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	c := monitors.NewUptimeClient(false)
	req, _ := http.NewRequest("GET", srv.URL, nil)
	if _, err := c.Do(req); err == nil || !errors.Is(err, monitors.ErrBlockedTarget) {
		t.Fatalf("loopback not blocked: %v", err)
	}
	// Redirect to a blocked address is blocked too (the guard runs on every dial).
	for addr, public := range map[string]bool{
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "0.0.0.0": false, "::1": false, "fe80::1": false, "fc00::1": false, "::ffff:10.0.0.1": false,
		"64:ff9b::a00:1": false, "8.8.8.8": true, "2606:4700:4700::1111": true,
	} {
		if got := monitors.PublicAddr(netip.MustParseAddr(addr)); got != public {
			t.Errorf("PublicAddr(%s) = %v", addr, got)
		}
	}
}

func TestPrune(t *testing.T) {
	e := newEnv(t, monitors.Options{CheckInRetention: 24 * time.Hour})
	e.checkIns(ci{n: 1, slug: "job", status: "ok", config: nightly})
	e.clk.Advance(48 * time.Hour)
	e.checkIns(ci{n: 2, slug: "job", status: "ok"})
	n, err := e.svc.Prune(ctx())
	if err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}
}
