package config

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SelfMonitoring holds the `self_monitoring:` section (task 7.6): Telltale watches its own health (disk, queue,
// backups, writer, notifications) and raises internal alerts through the event bus. Every key is optional.
// Nothing leaves the machine unless report_to_dsn is set.
type SelfMonitoring struct {
	// Enabled turns the health checks and internal alerts on (default true). Metrics are always served.
	Enabled bool `yaml:"enabled"`
	// Interval is how often the checks run.
	Interval time.Duration `yaml:"interval"`
	// MinFreeDiskPercent and MinFreeDiskMiB: alert when free space on data_dir drops below either.
	MinFreeDiskPercent float64 `yaml:"min_free_disk_percent"`
	MinFreeDiskMiB     int     `yaml:"min_free_disk_mib"`
	// QueueFullPercent and QueueFullFor: alert when the ingest queue stays at or above this fill for this long.
	QueueFullPercent int           `yaml:"queue_full_percent"`
	QueueFullFor     time.Duration `yaml:"queue_full_for"`
	// BackupLagMax: alert when the last replicated change is older than this (only when backups are on).
	BackupLagMax time.Duration `yaml:"backup_lag_max"`
	// NotificationBacklogMax: alert when this many notifications wait to be delivered.
	NotificationBacklogMax int `yaml:"notification_backlog_max"`
	// Cooldown is the minimum time between two alerts for the same check; a still-failing check is repeated
	// after it.
	Cooldown time.Duration `yaml:"cooldown"`
	// ReportToDSN sends Telltale's own panics and errors to a Sentry-compatible DSN (for example a project in
	// this very instance, or another one). Empty (default) = nothing is sent anywhere.
	ReportToDSN string `yaml:"report_to_dsn"`
	// ReportEnvironment tags reported events (default "production").
	ReportEnvironment string `yaml:"report_environment"`
}

// DefaultSelfMonitoring returns the defaults: checks on, reporting off.
func DefaultSelfMonitoring() SelfMonitoring {
	return SelfMonitoring{
		Enabled:                true,
		Interval:               15 * time.Second,
		MinFreeDiskPercent:     10,
		MinFreeDiskMiB:         2048,
		QueueFullPercent:       80,
		QueueFullFor:           time.Minute,
		BackupLagMax:           10 * time.Minute,
		NotificationBacklogMax: 100,
		Cooldown:               time.Hour,
		ReportEnvironment:      "production",
	}
}

// DSNParts splits ReportToDSN into the envelope URL and the public key; ok is false when it is empty.
func (s SelfMonitoring) DSNParts() (envelopeURL, publicKey string, ok bool) {
	if s.ReportToDSN == "" {
		return "", "", false
	}
	u, err := url.Parse(s.ReportToDSN)
	if err != nil {
		return "", "", false
	}
	id := strings.Trim(u.Path, "/")
	prefix := ""
	if i := strings.LastIndex(id, "/"); i >= 0 {
		prefix, id = "/"+id[:i], id[i+1:]
	}
	return fmt.Sprintf("%s://%s%s/api/%s/envelope/", u.Scheme, u.Host, prefix, id), u.User.Username(), true
}

func (s SelfMonitoring) validate() []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("self_monitoring."+format, a...)) }
	if s.Interval < time.Second || s.Interval > time.Hour {
		bad("interval %s must be between 1s and 1h", s.Interval)
	}
	if s.MinFreeDiskPercent < 0 || s.MinFreeDiskPercent > 90 {
		bad("min_free_disk_percent %g must be between 0 and 90", s.MinFreeDiskPercent)
	}
	if s.MinFreeDiskMiB < 0 {
		bad("min_free_disk_mib %d must not be negative", s.MinFreeDiskMiB)
	}
	if s.QueueFullPercent < 1 || s.QueueFullPercent > 100 {
		bad("queue_full_percent %d must be between 1 and 100", s.QueueFullPercent)
	}
	if s.QueueFullFor < 0 || s.QueueFullFor > time.Hour {
		bad("queue_full_for %s must be between 0 and 1h", s.QueueFullFor)
	}
	if s.BackupLagMax < time.Second {
		bad("backup_lag_max %s must be at least 1s", s.BackupLagMax)
	}
	if s.NotificationBacklogMax < 1 {
		bad("notification_backlog_max %d must be at least 1", s.NotificationBacklogMax)
	}
	if s.Cooldown < time.Second {
		bad("cooldown %s must be at least 1s", s.Cooldown)
	}
	if s.ReportToDSN != "" {
		u, err := url.Parse(s.ReportToDSN)
		id := ""
		if err == nil {
			id = u.Path[strings.LastIndex(u.Path, "/")+1:]
		}
		if _, convErr := strconv.Atoi(id); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			u.User.Username() == "" || convErr != nil {
			bad("report_to_dsn must look like https://<public_key>@host/<project_id>")
		}
	}
	return errs
}
