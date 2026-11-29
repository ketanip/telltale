// Package server builds the HTTP server and mounts the routes modules expose.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// HealthCheck is one dependency /healthz or /readyz reports on, e.g. {"db", db.Ping}.
type HealthCheck struct {
	Name  string
	Check func(ctx context.Context) error
}

// Metric is one sample for /metrics (Prometheus text format, no labels). Type is "counter" or "gauge".
type Metric struct {
	Name  string
	Help  string
	Type  string
	Value float64
}

// Route mounts a module's handlers on the server's mux (e.g. ingest.Mount). The mux uses Go 1.22+
// patterns; /healthz, /readyz and /metrics are taken.
type Route func(mux *http.ServeMux)

// Config is what New builds the server from.
type Config struct {
	Addr    string
	Version string
	// Health checks are answered by /healthz (liveness of dependencies, e.g. the database).
	Health []HealthCheck
	// Ready checks are answered by /readyz: whether this instance should receive traffic now (database
	// reachable and the batch writer running). The Health checks are not repeated; list them again if
	// readiness should include them.
	Ready []HealthCheck
	// Metrics returns the samples for /metrics; nil serves an empty page.
	Metrics func() []Metric
	// Routes are mounted in order after the built-in ones.
	Routes []Route
	// HSTS sends Strict-Transport-Security on every response. Set it when the public url is https (the
	// header is ignored by browsers over plain HTTP, but must never be sent for an http:// deployment that
	// shares its host name with other plain-HTTP services).
	HSTS bool
}

// New returns the HTTP server. /healthz and /readyz answer 200 with {"status":"ok", "version":…,
// "<check>":"ok"…}, or 503 with status "unavailable" and "<check>":"error" when a check fails (the
// error itself is never returned). /metrics serves Config.Metrics in Prometheus text format.
//
// ReadTimeout and WriteTimeout stay 0: ingest enforces its own whole-body read deadline (spec 2), and a
// server-wide timeout would cut slow but legitimate SDK uploads. ReadHeaderTimeout bounds slowloris.
func New(c Config) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", checksHandler(c.Version, c.Health))
	mux.HandleFunc("GET /readyz", checksHandler(c.Version, c.Ready))
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		var ms []Metric
		if c.Metrics != nil {
			ms = c.Metrics()
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(FormatMetrics(ms)))
	})
	for _, r := range c.Routes {
		r(mux)
	}
	return &http.Server{
		Addr:              c.Addr,
		Handler:           SecurityHeaders(mux, c.HSTS),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// SecurityHeaders sets the headers every response carries (security review 2026-11-29, S4): nosniff, no
// framing (clickjacking), a referrer policy that never sends paths or query strings to other sites, and
// HSTS when hsts. Handlers may override any of them (branding images and status badges set their own
// Content-Security-Policy; the UI's index.html gets its CSP from SPA).
func SecurityHeaders(next http.Handler, hsts bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		if hsts {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

func checksHandler(version string, checks []HealthCheck) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		body := map[string]string{"status": "ok", "version": version}
		code := http.StatusOK
		for _, c := range checks {
			if err := c.Check(ctx); err != nil {
				body[c.Name] = "error"
				body["status"] = "unavailable"
				code = http.StatusServiceUnavailable
				continue
			}
			body[c.Name] = "ok"
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(body)
	}
}

// FormatMetrics renders samples in the Prometheus text exposition format (version 0.0.4).
func FormatMetrics(ms []Metric) string {
	var b strings.Builder
	for _, m := range ms {
		typ := m.Type
		if typ != "counter" {
			typ = "gauge"
		}
		if m.Help != "" {
			fmt.Fprintf(&b, "# HELP %s %s\n", m.Name, strings.ReplaceAll(m.Help, "\n", " "))
		}
		fmt.Fprintf(&b, "# TYPE %s %s\n%s %s\n", m.Name, typ, m.Name, strconv.FormatFloat(m.Value, 'g', -1, 64))
	}
	return b.String()
}
