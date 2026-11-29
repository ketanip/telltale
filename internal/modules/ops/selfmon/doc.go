// Package selfmon is Telltale watching itself (task 7.6).
//
// A Monitor samples health through small funcs supplied by the composition root (database and WAL size, free disk
// on data_dir, ingest queue fill, writer failures, outcome drops, notification backlog and failures, backup lag
// and the last test restore, goroutines and memory). It exposes the samples as server.Metric values and as a JSON
// Status, and it evaluates thresholds on every tick. A crossed threshold publishes a SelfMonitorAlert on the event
// bus (topic ops.self_monitor); a check that stays bad repeats only after the cooldown; a check that clears
// publishes SelfMonitorRecovered (topic ops.self_monitor_recovered).
//
// Reporter (optional, off by default) sends Telltale's own panics and error logs to a Sentry DSN with a tiny
// envelope sender. Nothing leaves the machine unless self_monitoring.report_to_dsn is set.
//
// This package imports no other module: every source is a func or small interface in Sources.
package selfmon
