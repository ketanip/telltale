package selfmon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ketanip/telltale/internal/platform/config"
)

// Reporter sends Telltale's own panics and error logs to a Sentry-compatible DSN. It is a tiny envelope sender (one
// "event" item per envelope) so Telltale needs no Sentry SDK. Off unless self_monitoring.report_to_dsn is set:
// NewReporter returns nil then, and every method is safe on a nil Reporter.
//
// Only the error text and the Go stack are sent: no request data, no user data, no log attributes.
type Reporter struct {
	url, key, release, env string
	client                 *http.Client
	log                    *slog.Logger

	mu       sync.Mutex // guards queue sends against Close, and the rate window
	closed   bool
	queue    chan []byte
	wg       sync.WaitGroup
	window   time.Time
	inWindow int
}

// maxPerMinute caps what a crash loop can send.
const maxPerMinute = 30

// NewReporter returns nil when reporting is off.
func NewReporter(cfg config.SelfMonitoring, release string, log *slog.Logger) *Reporter {
	u, key, ok := cfg.DSNParts()
	if !ok {
		return nil
	}
	if log == nil {
		log = slog.Default()
	}
	r := &Reporter{url: u, key: key, release: release, env: cfg.ReportEnvironment, log: log,
		client: &http.Client{Timeout: 10 * time.Second}, queue: make(chan []byte, 64)}
	r.wg.Add(1)
	go r.loop()
	return r
}

// CaptureError reports err (level "error").
func (r *Reporter) CaptureError(err error) {
	if r == nil || err == nil {
		return
	}
	r.capture("error", fmt.Sprintf("%T", err), err.Error(), 3)
}

// CapturePanic reports a recovered panic value (level "fatal").
func (r *Reporter) CapturePanic(v any) {
	if r == nil {
		return
	}
	r.capture("fatal", "panic", fmt.Sprint(v), 3)
}

// Recover is for `defer rep.Recover()` at the top of a goroutine: it reports the panic, flushes, and re-panics so
// the process still crashes as before.
func (r *Reporter) Recover() {
	if v := recover(); v != nil {
		if r != nil {
			r.CapturePanic(v)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = r.Close(ctx)
			cancel()
		}
		panic(v)
	}
}

// Handler wraps a slog.Handler: records at error level and above are also reported. The reporter's own failures
// log at warn, so they never loop.
func (r *Reporter) Handler(next slog.Handler) slog.Handler {
	if r == nil {
		return next
	}
	return reportHandler{next: next, r: r}
}

type reportHandler struct {
	next slog.Handler
	r    *Reporter
}

func (h reportHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }
func (h reportHandler) Handle(ctx context.Context, rec slog.Record) error {
	if rec.Level >= slog.LevelError {
		h.r.capture("error", "log.error", rec.Message, 5)
	}
	return h.next.Handle(ctx, rec)
}
func (h reportHandler) WithAttrs(a []slog.Attr) slog.Handler {
	return reportHandler{next: h.next.WithAttrs(a), r: h.r}
}
func (h reportHandler) WithGroup(n string) slog.Handler {
	return reportHandler{next: h.next.WithGroup(n), r: h.r}
}

// Close stops accepting events and waits (until ctx ends) for the queue to drain.
func (r *Reporter) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.queue)
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Reporter) capture(level, typ, value string, skip int) {
	body, err := r.envelope(level, typ, value, skip)
	if err != nil {
		r.log.Warn("self-monitor: cannot build report", "err", err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	now := time.Now()
	if now.Sub(r.window) > time.Minute {
		r.window, r.inWindow = now, 0
	}
	if r.inWindow++; r.inWindow > maxPerMinute {
		return
	}
	select {
	case r.queue <- body:
	default: // full: drop rather than block the failing code
	}
}

type frame struct {
	Filename string `json:"filename"`
	Function string `json:"function"`
	Lineno   int    `json:"lineno"`
	InApp    bool   `json:"in_app"`
}

func (r *Reporter) envelope(level, typ, value string, skip int) ([]byte, error) {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(skip, pcs)
	var frames []frame
	if n > 0 {
		fr := runtime.CallersFrames(pcs[:n])
		for {
			f, more := fr.Next()
			frames = append(frames, frame{Filename: f.File, Function: f.Function, Lineno: f.Line,
				InApp: strings.Contains(f.Function, "ketanip/telltale")})
			if !more {
				break
			}
		}
	}
	for i, j := 0, len(frames)-1; i < j; i, j = i+1, j-1 { // Sentry wants the oldest frame first
		frames[i], frames[j] = frames[j], frames[i]
	}
	id := newID()
	now := time.Now().UTC()
	ev := map[string]any{
		"event_id":    id,
		"timestamp":   now.Format(time.RFC3339),
		"platform":    "go",
		"level":       level,
		"release":     r.release,
		"environment": r.env,
		"logger":      "telltale",
		"sdk":         map[string]string{"name": "telltale.selfmon", "version": "1"},
		"exception": map[string]any{"values": []any{map[string]any{
			"type": typ, "value": value, "stacktrace": map[string]any{"frames": frames},
		}}},
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, `{"event_id":%q,"sent_at":%q}`+"\n", id, now.Format(time.RFC3339))
	fmt.Fprintf(&b, `{"type":"event","length":%d}`+"\n", len(payload))
	b.Write(payload)
	b.WriteByte('\n')
	return b.Bytes(), nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (r *Reporter) loop() {
	defer r.wg.Done()
	for body := range r.queue {
		req, err := http.NewRequest(http.MethodPost, r.url, bytes.NewReader(body))
		if err != nil {
			r.log.Warn("self-monitor: report failed", "err", err)
			continue
		}
		req.Header.Set("Content-Type", "application/x-sentry-envelope")
		req.Header.Set("X-Sentry-Auth", fmt.Sprintf("Sentry sentry_version=7, sentry_client=telltale-selfmon/1, sentry_key=%s", r.key))
		resp, err := r.client.Do(req)
		if err != nil {
			r.log.Warn("self-monitor: report failed", "err", err)
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 {
			r.log.Warn("self-monitor: report refused", "status", resp.StatusCode)
		}
	}
}
