// Package monitors owns cron monitors (SDK check_in items), heartbeat URLs for jobs without an SDK,
// uptime checks and status badges (Phase 9, tasks 9.1-9.4); it detects missed, failed and timed-out runs.
//
// Pieces and how wire.go uses them:
//
//   - Service (New): monitor CRUD for the management API, UI, CLI and MCP. Every change writes an
//     activity entry with its actor in the same transaction (D18).
//   - Service.CheckIns() is the errortracker.UnitHandler for check_in work units (WriterDeps.CheckIns).
//     It runs inside the batch writer goroutine: one db.Write per batch. A check-in for an unknown slug
//     creates the monitor when it carries monitor_config (like Sentry's upsert), otherwise it is dropped
//     and reported to the optional Rejects port.
//   - Service.Run(ctx): the scheduler. Every tick it marks missed check-ins (slot + margin passed), times
//     out runs longer than max_runtime, runs due uptime checks and prunes old check-ins.
//   - HeartbeatHandler: GET|POST {prefix}/api/v1/heartbeat/{token} records a ping.
//   - BadgeHandler: GET {prefix}/api/v1/badge/{token}.svg, a public SVG status badge.
//
// Domain events (events.go) are published after the transaction that caused them commits:
// MonitorFailed, MonitorMissed, MonitorTimeout when a monitor goes from ok to failing (after
// failure_threshold consecutive failures) and MonitorRecovered when it comes back (after
// recovery_threshold consecutive successes).
//
// Uptime requests never reach loopback, private, link-local or other non-public addresses unless
// telltale.yml monitors.allow_private_targets is true; the check is made on the address actually dialled,
// so DNS rebinding and redirects cannot get around it.
package monitors
