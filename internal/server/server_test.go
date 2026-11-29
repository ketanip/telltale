package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func get(srv *http.Server, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHealthz(t *testing.T) {
	rec := get(New(Config{Addr: ":0", Version: "test"}), "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"status":"ok"`) || !strings.Contains(body, `"version":"test"`) {
		t.Fatalf("body = %s", body)
	}
}

func TestHealthzAndReadyzReportChecks(t *testing.T) {
	ok := HealthCheck{Name: "db", Check: func(context.Context) error { return nil }}
	bad := HealthCheck{Name: "writer", Check: func(context.Context) error { return errors.New("down") }}
	srv := New(Config{Version: "test", Health: []HealthCheck{ok}, Ready: []HealthCheck{ok, bad}})

	if rec := get(srv, "/healthz"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"db":"ok"`) {
		t.Fatalf("healthz: %d %s", rec.Code, rec.Body)
	}
	rec := get(srv, "/readyz")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"writer":"error"`) ||
		!strings.Contains(rec.Body.String(), `"db":"ok"`) || strings.Contains(rec.Body.String(), "down") {
		t.Fatalf("readyz: %d %s", rec.Code, rec.Body)
	}
}

func TestMetricsAndRoutes(t *testing.T) {
	srv := New(Config{
		Metrics: func() []Metric {
			return []Metric{
				{Name: "telltale_events_total", Help: "Events stored.", Type: "counter", Value: 3},
				{Name: "telltale_queue_units", Type: "gauge", Value: 0.5},
			}
		},
		Routes: []Route{func(mux *http.ServeMux) {
			mux.HandleFunc("POST /api/{id}/envelope/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
		}},
	})
	rec := get(srv, "/metrics")
	want := "# HELP telltale_events_total Events stored.\n# TYPE telltale_events_total counter\ntelltale_events_total 3\n" +
		"# TYPE telltale_queue_units gauge\ntelltale_queue_units 0.5\n"
	if rec.Code != http.StatusOK || rec.Body.String() != want || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("metrics: %d %q", rec.Code, rec.Body)
	}
	r := httptest.NewRecorder()
	srv.Handler.ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/api/1/envelope/", nil))
	if r.Code != http.StatusTeapot {
		t.Fatalf("route not mounted: %d", r.Code)
	}
	if srv.ReadTimeout != 0 || srv.WriteTimeout != 0 || srv.ReadHeaderTimeout == 0 {
		t.Fatalf("timeouts: read %s write %s header %s", srv.ReadTimeout, srv.WriteTimeout, srv.ReadHeaderTimeout)
	}
}
