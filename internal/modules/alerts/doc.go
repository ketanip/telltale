// Package alerts evaluates alert rules against domain events and asks notifications to deliver (Phase 8,
// D13, D15).
//
// A rule belongs to a project and has one trigger: issue_created, issue_regressed, issue_unsnoozed,
// frequency (N events within a window, from issue_hourly_counts), user_count (N affected users, once per
// issue), or a plugged-in trigger such as the Phase 9 monitor triggers. Filters (environments, levels,
// releases, tags) narrow it; actions notify channels and/or the issue's assignee, watchers and owners by
// e-mail. Throttling: a rule fires at most once per subject per throttle (rule value or the organisation's
// alert_throttle_seconds). Escalation: when the subject is still unresolved escalate_after_seconds after
// firing, the escalation channels are notified once. Issues can be muted (issue_alert_mutes). State lives in
// alert_state, so restarts neither repeat nor lose throttles and escalations.
//
// Signals come from the event bus after the batch writer committed (Subscribe; the handler only enqueues, so
// it never blocks the writer), from the minute sweep (Run → Sweep: thresholds and escalations), or from any
// module through RegisterSource (sources.go), which is how monitors plug in without being imported.
//
// Read: model.go (rules, triggers, Signal), ports.go (IssueFacts, Notifier, OrgSettings), service.go (CRUD,
// mutes, test), engine.go (evaluation, throttling, escalation), sources.go (event → signal). The SQL adapter
// of IssueFacts is issuesql.
package alerts
