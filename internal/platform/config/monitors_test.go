package config

import (
	"strings"
	"testing"
	"time"
)

func TestMonitorsDefaults(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Monitors != DefaultMonitors() {
		t.Fatalf("monitors = %+v", cfg.Monitors)
	}
	if cfg.Monitors.AllowPrivateTargets {
		t.Fatal("private targets allowed by default")
	}
}

func TestMonitorsOverridesAndValidation(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\nmonitors: {allow_private_targets: true, max_uptime_timeout: 5s, uptime_concurrency: 2}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Monitors.AllowPrivateTargets || cfg.Monitors.MaxUptimeTimeout != 5*time.Second || cfg.Monitors.UptimeConcurrency != 2 {
		t.Fatalf("monitors = %+v", cfg.Monitors)
	}
	_, err = Parse([]byte("url: http://localhost:7419\nmonitors: {max_uptime_timeout: 2m, check_in_retention_days: -1}\n"))
	if err == nil || !strings.Contains(err.Error(), "max_uptime_timeout") || !strings.Contains(err.Error(), "check_in_retention_days") {
		t.Fatalf("err = %v", err)
	}
}
