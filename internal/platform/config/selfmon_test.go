package config

import (
	"strings"
	"testing"
	"time"
)

func TestSelfMonitoringDefaultsAreOffTheNetwork(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SelfMonitoring != DefaultSelfMonitoring() {
		t.Fatalf("self_monitoring = %+v", cfg.SelfMonitoring)
	}
	if cfg.SelfMonitoring.ReportToDSN != "" {
		t.Fatal("reporting must be off by default")
	}
	if _, _, ok := cfg.SelfMonitoring.DSNParts(); ok {
		t.Fatal("DSNParts ok without a DSN")
	}
}

func TestSelfMonitoringOverrides(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\nself_monitoring: {interval: 5s, cooldown: 10m, report_to_dsn: 'https://abc123@errors.example.com/7'}\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.SelfMonitoring
	if s.Interval != 5*time.Second || s.Cooldown != 10*time.Minute || !s.Enabled {
		t.Fatalf("self_monitoring = %+v", s)
	}
	u, key, ok := s.DSNParts()
	if !ok || u != "https://errors.example.com/api/7/envelope/" || key != "abc123" {
		t.Fatalf("DSNParts = %q %q %v", u, key, ok)
	}
}

func TestSelfMonitoringValidation(t *testing.T) {
	_, err := Parse([]byte("url: http://localhost:7419\nself_monitoring: {interval: 0s, queue_full_percent: 0, report_to_dsn: nope}\n"))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"self_monitoring.interval", "queue_full_percent", "report_to_dsn"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
