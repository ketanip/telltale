package ingest

import (
	"strings"
	"time"
)

// Normalisation and extraction of check_in (7.2), session / sessions (7.3) and client_report (7.6).

// ---------------------------------------------------------------------------------------------------------
// check_in
// ---------------------------------------------------------------------------------------------------------

var checkInStatuses = map[string]bool{"in_progress": true, "ok": true, "error": true}

var intervalUnits = map[string]bool{"year": true, "month": true, "week": true, "day": true, "hour": true, "minute": true}

const maxSlug = 50

// normalizeSlug lowercases and replaces characters outside [a-z0-9_-] with '-' (spec 7.2).
func normalizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return truncateRunes(b.String(), maxSlug)
}

func normalizeCheckIn(m map[string]any, c *envCtx) (OutcomeKind, string) {
	id, _ := getString(m, "check_in_id")
	norm, ok := normalizeUUID(id)
	if !ok {
		return OutcomeInvalid, InvalidMissingField
	}
	m["check_in_id"] = norm
	slug, _ := getString(m, "monitor_slug")
	slug = normalizeSlug(slug)
	if slug == "" || strings.Trim(slug, "-") == "" {
		return OutcomeInvalid, InvalidMissingField
	}
	m["monitor_slug"] = slug
	st, _ := getString(m, "status")
	if !checkInStatuses[st] {
		return OutcomeInvalid, InvalidField
	}
	if v, ok := m["duration"]; ok {
		if f, ok := toFloat(v); ok && f >= 0 {
			m["duration"] = f
		} else {
			delete(m, "duration")
		}
	}
	normalizeReleaseEnv(m)
	if mc, ok := m["monitor_config"].(map[string]any); ok {
		if !normalizeMonitorConfig(mc) {
			delete(m, "monitor_config")
		}
	} else {
		delete(m, "monitor_config")
	}
	if c.headerTraceID != "" {
		ctxs := getMap(m, "contexts")
		tr := getMap(ctxs, "trace")
		if s, _ := getString(tr, "trace_id"); s == "" {
			if ctxs == nil {
				ctxs = map[string]any{}
				m["contexts"] = ctxs
			}
			if tr == nil {
				tr = map[string]any{}
				ctxs["trace"] = tr
			}
			tr["trace_id"] = c.headerTraceID
		}
	}
	return "", ""
}

// normalizeMonitorConfig returns false when the config is unusable (no valid schedule).
func normalizeMonitorConfig(mc map[string]any) bool {
	sch := getMap(mc, "schedule")
	if sch == nil {
		return false
	}
	switch t, _ := getString(sch, "type"); t {
	case "crontab":
		v, ok := getString(sch, "value")
		if !ok || strings.TrimSpace(v) == "" {
			return false
		}
		sch["value"] = strings.TrimSpace(v)
		delete(sch, "unit")
	case "interval":
		n, ok := toInt(sch["value"])
		unit, _ := getString(sch, "unit")
		if !ok || n < 1 || !intervalUnits[unit] {
			return false
		}
		sch["value"] = n
	default:
		return false
	}
	for _, k := range []string{"checkin_margin", "max_runtime"} {
		if v, ok := mc[k]; ok {
			if n, ok := toInt(v); ok && n >= 0 {
				mc[k] = n
			} else {
				delete(mc, k)
			}
		}
	}
	for _, k := range []string{"failure_issue_threshold", "recovery_threshold"} {
		if v, ok := mc[k]; ok {
			if n, ok := toInt(v); ok && n >= 1 {
				mc[k] = n
			} else {
				delete(mc, k)
			}
		}
	}
	if v, ok := mc["timezone"]; ok {
		// Not checked against the tz database: a static binary may run without one.
		if s, ok := v.(string); !ok || strings.TrimSpace(s) == "" || len(s) > 64 {
			delete(mc, "timezone")
		}
	}
	return true
}

func extractCheckIn(m map[string]any) CheckInRecord {
	var r CheckInRecord
	r.CheckInID, _ = getString(m, "check_in_id")
	r.MonitorSlug, _ = getString(m, "monitor_slug")
	r.Status, _ = getString(m, "status")
	if f, ok := toFloat(m["duration"]); ok {
		r.Duration = &f
	}
	r.Release, _ = getString(m, "release")
	r.Environment, _ = getString(m, "environment")
	r.TraceID, _ = getString(getMap(getMap(m, "contexts"), "trace"), "trace_id")
	if mc := getMap(m, "monitor_config"); mc != nil {
		cfg := &MonitorConfig{}
		sch := getMap(mc, "schedule")
		cfg.ScheduleType, _ = getString(sch, "type")
		if cfg.ScheduleType == "crontab" {
			cfg.ScheduleCrontab, _ = getString(sch, "value")
		} else {
			cfg.ScheduleInterval, _ = toInt(sch["value"])
			cfg.ScheduleUnit, _ = getString(sch, "unit")
		}
		cfg.CheckinMargin = optInt(mc["checkin_margin"])
		cfg.MaxRuntime = optInt(mc["max_runtime"])
		cfg.Timezone, _ = getString(mc, "timezone")
		cfg.FailureIssueThreshold = optInt(mc["failure_issue_threshold"])
		cfg.RecoveryThreshold = optInt(mc["recovery_threshold"])
		r.Config = cfg
	}
	return r
}

func optInt(v any) *int64 {
	if v == nil {
		return nil
	}
	if n, ok := toInt(v); ok {
		return &n
	}
	return nil
}

// ---------------------------------------------------------------------------------------------------------
// session / sessions
// ---------------------------------------------------------------------------------------------------------

var sessionStatuses = map[string]bool{
	"ok": true, "exited": true, "crashed": true, "abnormal": true, "errored": true, "unhandled": true,
}

const (
	maxSessionAge    = 5 * 24 * time.Hour
	maxSessionFuture = time.Minute
	maxAggBuckets    = 100
)

func sessionTimeOK(t, received time.Time) bool {
	return !t.Before(received.Add(-maxSessionAge)) && !t.After(received.Add(maxSessionFuture))
}

// normalizeSessionAttrs validates attrs (release required). It returns false when invalid.
func normalizeSessionAttrs(m map[string]any) bool {
	attrs := getMap(m, "attrs")
	if attrs == nil {
		return false
	}
	normalizeReleaseEnv(attrs)
	_, ok := getString(attrs, "release")
	return ok
}

func normalizeSession(m map[string]any, c *envCtx) (OutcomeKind, string) {
	sid, _ := getString(m, "sid")
	norm, ok := normalizeUUID(sid)
	if !ok {
		return OutcomeInvalid, InvalidMissingField
	}
	m["sid"] = norm
	started, ok := parseTimestamp(m["started"])
	if !ok {
		return OutcomeInvalid, InvalidMissingField
	}
	started = started.Add(c.drift)
	ts := c.received
	if v, ok := m["timestamp"]; ok {
		if t, ok := parseTimestamp(v); ok {
			ts = t.Add(c.drift)
		}
	}
	if !sessionTimeOK(started, c.received) || !sessionTimeOK(ts, c.received) {
		return OutcomeInvalid, InvalidTimestamp
	}
	m["started"], m["timestamp"] = formatTime(started), formatTime(ts)
	st, _ := getString(m, "status")
	if st == "" {
		st = "ok"
	}
	if !sessionStatuses[st] {
		return OutcomeInvalid, InvalidField
	}
	m["status"] = st
	if !normalizeSessionAttrs(m) {
		return OutcomeInvalid, InvalidMissingField
	}
	if v, ok := m["did"]; ok {
		if s, ok := stringify(v); ok && s != "" {
			m["did"] = s
		} else {
			delete(m, "did")
		}
	}
	if v, ok := m["seq"]; ok {
		if n, ok := toInt(v); ok {
			m["seq"] = n
		} else {
			delete(m, "seq")
		}
	}
	if _, ok := m["init"].(bool); !ok {
		m["init"] = false
	}
	if v, ok := m["duration"]; ok {
		if f, ok := toFloat(v); ok && f >= 0 {
			m["duration"] = f
		} else {
			delete(m, "duration")
		}
	}
	n, ok := toInt(m["errors"])
	if !ok || n < 0 {
		n = 0
	}
	m["errors"] = n
	return "", ""
}

func extractSession(m map[string]any) SessionRecord {
	var r SessionRecord
	r.SID, _ = getString(m, "sid")
	r.DID, _ = getString(m, "did")
	r.Seq = optInt(m["seq"])
	r.Init, _ = m["init"].(bool)
	if s, ok := getString(m, "started"); ok {
		r.Started, _ = parseTimeString(s)
	}
	if s, ok := getString(m, "timestamp"); ok {
		r.Timestamp, _ = parseTimeString(s)
	}
	if f, ok := toFloat(m["duration"]); ok {
		r.Duration = &f
	}
	r.Status, _ = getString(m, "status")
	r.Errors, _ = toInt(m["errors"])
	attrs := getMap(m, "attrs")
	r.Release, _ = getString(attrs, "release")
	r.Environment, _ = getString(attrs, "environment")
	r.IPAddress, _ = getString(attrs, "ip_address")
	return r
}

// normalizeSessions validates an aggregate item; buckets outside the time window are removed.
func normalizeSessions(m map[string]any, c *envCtx) (OutcomeKind, string) {
	aggs, ok := m["aggregates"].([]any)
	if !ok {
		return OutcomeInvalid, InvalidMissingField
	}
	if len(aggs) > maxAggBuckets {
		return OutcomeTooLarge, ""
	}
	if !normalizeSessionAttrs(m) {
		return OutcomeInvalid, InvalidMissingField
	}
	var kept []any
	for _, x := range aggs {
		b, ok := x.(map[string]any)
		if !ok {
			continue
		}
		t, ok := parseTimestamp(b["started"])
		if !ok {
			continue
		}
		t = t.Add(c.drift)
		if !sessionTimeOK(t, c.received) {
			continue
		}
		b["started"] = formatTime(t)
		for _, k := range []string{"exited", "errored", "abnormal", "crashed", "unhandled"} {
			n, ok := toInt(b[k])
			if !ok || n < 0 {
				n = 0
			}
			b[k] = n
		}
		if v, ok := b["did"]; ok {
			if s, ok := stringify(v); ok && s != "" {
				b["did"] = s
			} else {
				delete(b, "did")
			}
		}
		kept = append(kept, b)
	}
	if len(kept) == 0 {
		return OutcomeInvalid, InvalidTimestamp
	}
	m["aggregates"] = kept
	return "", ""
}

func extractSessions(m map[string]any) []SessionAggregateRecord {
	attrs := getMap(m, "attrs")
	rel, _ := getString(attrs, "release")
	env, _ := getString(attrs, "environment")
	var out []SessionAggregateRecord
	for _, x := range getList(m, "aggregates") {
		b, _ := x.(map[string]any)
		r := SessionAggregateRecord{Release: rel, Environment: env}
		if s, ok := getString(b, "started"); ok {
			r.Started, _ = parseTimeString(s)
		}
		r.DID, _ = getString(b, "did")
		r.Exited, _ = toInt(b["exited"])
		r.Errored, _ = toInt(b["errored"])
		r.Abnormal, _ = toInt(b["abnormal"])
		r.Crashed, _ = toInt(b["crashed"])
		r.Unhandled, _ = toInt(b["unhandled"])
		out = append(out, r)
	}
	return out
}

// ---------------------------------------------------------------------------------------------------------
// client_report
// ---------------------------------------------------------------------------------------------------------

// clientReport validates and extracts a client report in one step (it is never scrubbed or filtered).
func clientReport(m map[string]any, c *envCtx) (ClientReportRecord, OutcomeKind, string) {
	r := ClientReportRecord{Timestamp: c.received}
	if t, ok := parseTimestamp(m["timestamp"]); ok {
		r.Timestamp = t.Add(c.drift)
	}
	r.Discarded = []DiscardedCount{}
	for _, key := range []string{"discarded_events", "rate_limited_events", "filtered_events", "filtered_sampling_events"} {
		for _, x := range getList(m, key) {
			e, ok := x.(map[string]any)
			if !ok {
				continue
			}
			reason, ok1 := getString(e, "reason")
			cat, ok2 := getString(e, "category")
			q, ok3 := toInt(e["quantity"])
			if !ok1 || !ok2 || !ok3 || q <= 0 || reason == "" || cat == "" {
				continue
			}
			r.Discarded = append(r.Discarded, DiscardedCount{
				Reason: truncateRunes(reason, 64), Category: truncateRunes(cat, 64), Quantity: q,
			})
		}
	}
	return r, "", ""
}
