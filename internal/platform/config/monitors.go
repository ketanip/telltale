package config

import (
	"errors"
	"fmt"
	"time"
)

// Monitors holds the `monitors:` section (Phase 9: cron check-ins, heartbeats, uptime checks, badges).
// Every key is optional; DefaultMonitors holds the defaults. wire.go maps it onto monitors.Options.
type Monitors struct {
	// AllowPrivateTargets lets uptime checks reach loopback, private (RFC 1918, fc00::/7), link-local,
	// CGNAT and other non-public addresses. Off by default: an uptime URL could otherwise be used to
	// probe the network Telltale runs in (SSRF).
	AllowPrivateTargets bool `yaml:"allow_private_targets"`
	// MaxUptimeMonitors is the most uptime monitors the whole install may have.
	MaxUptimeMonitors int `yaml:"max_uptime_monitors"`
	// UptimeConcurrency is how many uptime requests run at the same time.
	UptimeConcurrency int `yaml:"uptime_concurrency"`
	// MaxUptimeTimeout caps the per-monitor request timeout.
	MaxUptimeTimeout time.Duration `yaml:"max_uptime_timeout"`
	// CheckInRetentionDays is how long check-ins and hourly uptime results are kept.
	CheckInRetentionDays int `yaml:"check_in_retention_days"`
	// HeartbeatPerMinute is the most heartbeat pings accepted per monitor per minute; more get 429.
	HeartbeatPerMinute int `yaml:"heartbeat_per_minute"`
}

// Monitor limits that are not configurable.
const (
	MinUptimeInterval      = 30 * time.Second
	MaxUptimeTimeoutCeil   = 60 * time.Second
	maxUptimeMonitorsLimit = 10000
)

// DefaultMonitors returns the defaults.
func DefaultMonitors() Monitors {
	return Monitors{
		MaxUptimeMonitors:    200,
		UptimeConcurrency:    8,
		MaxUptimeTimeout:     30 * time.Second,
		CheckInRetentionDays: 90,
		HeartbeatPerMinute:   60,
	}
}

func (m *Monitors) applyDefaults() {
	d := DefaultMonitors()
	if m.MaxUptimeMonitors == 0 {
		m.MaxUptimeMonitors = d.MaxUptimeMonitors
	}
	if m.UptimeConcurrency == 0 {
		m.UptimeConcurrency = d.UptimeConcurrency
	}
	if m.MaxUptimeTimeout == 0 {
		m.MaxUptimeTimeout = d.MaxUptimeTimeout
	}
	if m.CheckInRetentionDays == 0 {
		m.CheckInRetentionDays = d.CheckInRetentionDays
	}
	if m.HeartbeatPerMinute == 0 {
		m.HeartbeatPerMinute = d.HeartbeatPerMinute
	}
}

func (m Monitors) validate() []error {
	var errs []error
	if m.MaxUptimeMonitors < 0 || m.MaxUptimeMonitors > maxUptimeMonitorsLimit {
		errs = append(errs, fmt.Errorf("monitors.max_uptime_monitors %d must be 1-%d", m.MaxUptimeMonitors, maxUptimeMonitorsLimit))
	}
	if m.UptimeConcurrency < 1 || m.UptimeConcurrency > 256 {
		errs = append(errs, fmt.Errorf("monitors.uptime_concurrency %d must be 1-256", m.UptimeConcurrency))
	}
	if m.MaxUptimeTimeout < 100*time.Millisecond || m.MaxUptimeTimeout > MaxUptimeTimeoutCeil {
		errs = append(errs, fmt.Errorf("monitors.max_uptime_timeout %s must be 100ms-%s", m.MaxUptimeTimeout, MaxUptimeTimeoutCeil))
	}
	if m.CheckInRetentionDays < 1 || m.CheckInRetentionDays > 3650 {
		errs = append(errs, fmt.Errorf("monitors.check_in_retention_days %d must be 1-3650", m.CheckInRetentionDays))
	}
	if m.HeartbeatPerMinute < 1 || m.HeartbeatPerMinute > 6000 {
		errs = append(errs, errors.New("monitors.heartbeat_per_minute must be 1-6000"))
	}
	return errs
}
