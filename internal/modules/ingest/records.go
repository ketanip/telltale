package ingest

import "time"

// Fields flattens the record into spec section 7 record field names (see ports.go for value types).
func (r EventRecord) Fields() map[string]any {
	m := map[string]any{}
	putStr(m, "event_id", r.EventID)
	putTime(m, "timestamp", r.Timestamp)
	putTime(m, "received", r.Received)
	putStr(m, "level", r.Level)
	putStr(m, "platform", r.Platform)
	putStr(m, "logger", r.Logger)
	putStr(m, "transaction", r.Transaction)
	putStr(m, "server_name", r.ServerName)
	putStr(m, "release", r.Release)
	putStr(m, "dist", r.Dist)
	putStr(m, "environment", r.Environment)
	putStr(m, "message", r.Message)
	m["handled"] = r.Handled
	if e := r.Exception; e != nil {
		putStr(m, "exception.type", e.Type)
		putStr(m, "exception.value", e.Value)
		putStr(m, "exception.module", e.Module)
		putStr(m, "exception.mechanism.type", e.MechanismType)
		putBool(m, "exception.mechanism.handled", e.MechanismHandled)
		putBool(m, "exception.mechanism.synthetic", e.MechanismSynthetic)
	}
	m["exceptions_count"] = int64(r.ExceptionsCount)
	if f := r.Frame; f != nil {
		putStr(m, "frame.filename", f.Filename)
		putStr(m, "frame.abs_path", f.AbsPath)
		putStr(m, "frame.module", f.Module)
		putStr(m, "frame.function", f.Function)
		putInt(m, "frame.lineno", f.Lineno)
		putInt(m, "frame.colno", f.Colno)
		putBool(m, "frame.in_app", f.InApp)
		putStr(m, "frame.context_line", f.ContextLine)
	}
	m["frames_count"] = int64(r.FramesCount)
	putStr(m, "user.id", r.UserID)
	putStr(m, "user.email", r.UserEmail)
	putStr(m, "user.username", r.UserUsername)
	putStr(m, "user.ip_address", r.UserIPAddress)
	tags := make(map[string]string, len(r.Tags))
	for k, v := range r.Tags {
		tags[k] = v
	}
	m["tags"] = tags
	if r.Fingerprint != nil {
		m["fingerprint"] = append([]string(nil), r.Fingerprint...)
	}
	putStr(m, "contexts.os.name", r.OSName)
	putStr(m, "contexts.os.version", r.OSVersion)
	putStr(m, "contexts.browser.name", r.BrowserName)
	putStr(m, "contexts.browser.version", r.BrowserVersion)
	putStr(m, "contexts.runtime.name", r.RuntimeName)
	putStr(m, "contexts.runtime.version", r.RuntimeVersion)
	putStr(m, "contexts.device.family", r.DeviceFamily)
	putStr(m, "contexts.device.model", r.DeviceModel)
	putStr(m, "contexts.trace.trace_id", r.TraceID)
	putStr(m, "contexts.trace.span_id", r.SpanID)
	putStr(m, "request.url", r.RequestURL)
	putStr(m, "request.method", r.RequestMethod)
	m["breadcrumbs_count"] = int64(r.BreadcrumbsCount)
	putStr(m, "sdk.name", r.SDKName)
	putStr(m, "sdk.version", r.SDKVersion)
	if r.DebugIDs != nil {
		ids := make([]map[string]any, len(r.DebugIDs))
		for i, d := range r.DebugIDs {
			ids[i] = map[string]any{"code_file": d.CodeFile, "debug_id": d.DebugID}
		}
		m["debug_ids"] = ids
	}
	return m
}

// Fields flattens the record into spec section 7.2 record field names.
func (r CheckInRecord) Fields() map[string]any {
	m := map[string]any{}
	putStr(m, "check_in_id", r.CheckInID)
	putStr(m, "monitor_slug", r.MonitorSlug)
	putStr(m, "status", r.Status)
	putFloat(m, "duration", r.Duration)
	putStr(m, "release", r.Release)
	putStr(m, "environment", r.Environment)
	putStr(m, "trace_id", r.TraceID)
	if c := r.Config; c != nil {
		putStr(m, "monitor_config.schedule.type", c.ScheduleType)
		switch c.ScheduleType {
		case "crontab":
			putStr(m, "monitor_config.schedule.value", c.ScheduleCrontab)
		case "interval":
			m["monitor_config.schedule.value"] = c.ScheduleInterval
			putStr(m, "monitor_config.schedule.unit", c.ScheduleUnit)
		}
		putInt(m, "monitor_config.checkin_margin", c.CheckinMargin)
		putInt(m, "monitor_config.max_runtime", c.MaxRuntime)
		putStr(m, "monitor_config.timezone", c.Timezone)
		putInt(m, "monitor_config.failure_issue_threshold", c.FailureIssueThreshold)
		putInt(m, "monitor_config.recovery_threshold", c.RecoveryThreshold)
	}
	return m
}

// Fields flattens the record into spec section 7.3 record field names.
func (r SessionRecord) Fields() map[string]any {
	m := map[string]any{}
	putStr(m, "sid", r.SID)
	putStr(m, "did", r.DID)
	putInt(m, "seq", r.Seq)
	m["init"] = r.Init
	putTime(m, "started", r.Started)
	putTime(m, "timestamp", r.Timestamp)
	putFloat(m, "duration", r.Duration)
	putStr(m, "status", r.Status)
	m["errors"] = r.Errors
	putStr(m, "release", r.Release)
	putStr(m, "environment", r.Environment)
	putStr(m, "ip_address", r.IPAddress)
	return m
}

// Fields flattens the bucket into spec section 7.3 aggregate record field names.
func (r SessionAggregateRecord) Fields() map[string]any {
	m := map[string]any{}
	putTime(m, "started", r.Started)
	putStr(m, "did", r.DID)
	m["exited"] = r.Exited
	m["errored"] = r.Errored
	m["abnormal"] = r.Abnormal
	m["crashed"] = r.Crashed
	m["unhandled"] = r.Unhandled
	putStr(m, "release", r.Release)
	putStr(m, "environment", r.Environment)
	return m
}

// Fields flattens the record into spec section 7.6 record field names.
func (r ClientReportRecord) Fields() map[string]any {
	m := map[string]any{}
	putTime(m, "timestamp", r.Timestamp)
	d := make([]map[string]any, len(r.Discarded))
	for i, x := range r.Discarded {
		d[i] = map[string]any{"reason": x.Reason, "category": x.Category, "quantity": x.Quantity}
	}
	m["discarded"] = d
	return m
}

func putStr(m map[string]any, k, v string) {
	if v != "" {
		m[k] = v
	}
}

func putTime(m map[string]any, k string, v time.Time) {
	if !v.IsZero() {
		m[k] = v.UTC()
	}
}

func putBool(m map[string]any, k string, v *bool) {
	if v != nil {
		m[k] = *v
	}
}

func putInt(m map[string]any, k string, v *int64) {
	if v != nil {
		m[k] = *v
	}
}

func putFloat(m map[string]any, k string, v *float64) {
	if v != nil {
		m[k] = *v
	}
}
