package ingest

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Event normalisation (spec 7.1). normalizeEvent works in place on the decoded payload at step 9;
// extractEvent reads the record from the (filtered, IP-inferred, scrubbed) payload at step 13.

// envCtx is the envelope-level context shared by the item normalisers.
type envCtx struct {
	received      time.Time
	drift         time.Duration // added to item timestamps (spec 7.4)
	headerEventID string        // normalised envelope header event_id, "" if absent
	headerSDK     map[string]any
	headerTraceID string
	newID         func() string
}

const (
	maxEventFuture = 60 * time.Second
	maxEventPast   = 30 * 24 * time.Hour
)

var levelAliases = map[string]string{
	"fatal": "fatal", "error": "error", "warning": "warning", "info": "info", "debug": "debug",
	"warn": "warning", "critical": "fatal", "log": "info",
}

// normalizeEvent validates and normalises an event payload in place. It returns a non-empty outcome
// kind when the item must not be kept.
func normalizeEvent(m map[string]any, c *envCtx) (OutcomeKind, string) {
	if t, _ := getString(m, "type"); t == "transaction" {
		return OutcomeDropped, ""
	}
	// event_id: the envelope header wins (it is what the response echoes).
	id := c.headerEventID
	if id == "" {
		if s, ok := getString(m, "event_id"); ok {
			id, _ = normalizeUUID(s)
		}
	}
	if id == "" {
		id = c.newID()
	}
	m["event_id"] = id

	// timestamp (7.4)
	ts := c.received
	if v, ok := m["timestamp"]; ok {
		if t, ok := parseTimestamp(v); ok {
			t = t.Add(c.drift)
			if t.After(c.received.Add(maxEventFuture)) || t.Before(c.received.Add(-maxEventPast)) {
				meta, _ := m["_meta"].(map[string]any)
				if meta == nil {
					meta = map[string]any{}
				}
				meta["timestamp"] = map[string]any{"original": v, "corrected": true}
				m["_meta"] = meta
			} else {
				ts = t
			}
		}
	}
	m["timestamp"] = formatTime(ts)

	lvl := "error"
	if s, ok := getString(m, "level"); ok {
		if l, ok := levelAliases[strings.ToLower(strings.TrimSpace(s))]; ok {
			lvl = l
		}
	}
	m["level"] = lvl

	if s, ok := getString(m, "platform"); ok && strings.TrimSpace(s) != "" {
		m["platform"] = strings.ToLower(strings.TrimSpace(s))
	} else {
		m["platform"] = "other"
	}
	limitStringField(m, "logger", 64)
	limitStringField(m, "transaction", 200)
	limitStringField(m, "server_name", 256)

	normalizeReleaseEnv(m)
	if d, ok := getString(m, "dist"); ok && m["release"] != nil {
		m["dist"] = truncateRunes(strings.TrimSpace(d), 64)
	} else {
		delete(m, "dist")
	}

	normalizeMessage(m)
	normalizeExceptions(m)
	normalizeThreads(m)
	normalizeDebugMeta(m)
	normalizeTags(m)
	if _, ok := m["contexts"].(map[string]any); !ok {
		delete(m, "contexts")
	} else {
		for k, v := range getMap(m, "contexts") {
			if _, ok := v.(map[string]any); !ok {
				delete(getMap(m, "contexts"), k)
			}
		}
	}
	normalizeUser(getMap(m, "user"))
	if _, ok := m["user"].(map[string]any); !ok {
		delete(m, "user")
	}
	normalizeRequest(m)
	normalizeBreadcrumbs(m)
	normalizeFingerprint(m)
	if mods := getMap(m, "modules"); mods != nil && len(mods) > 1000 {
		n := 0
		for k := range mods {
			if n >= 1000 {
				delete(mods, k)
			}
			n++
		}
	}
	if _, ok := m["sdk"].(map[string]any); !ok {
		if c.headerSDK != nil {
			m["sdk"] = c.headerSDK
		} else {
			delete(m, "sdk")
		}
	}
	if ex, ok := m["extra"]; ok {
		if _, isObj := ex.(map[string]any); !isObj {
			delete(m, "extra")
		} else if b, err := json.Marshal(ex); err != nil || len(b) > 256<<10 {
			m["extra"] = map[string]any{"_truncated": true}
		}
	}
	// Trace id from the envelope header when the payload has none.
	if c.headerTraceID != "" {
		ctxs := getMap(m, "contexts")
		tr := getMap(ctxs, "trace")
		if s, _ := getString(tr, "trace_id"); s == "" {
			if ctxs == nil {
				ctxs = map[string]any{}
				m["contexts"] = ctxs
			}
			if tr == nil {
				tr = map[string]any{"type": "trace"}
				ctxs["trace"] = tr
			}
			tr["trace_id"] = c.headerTraceID
		}
	}
	return "", ""
}

func limitStringField(m map[string]any, k string, max int) {
	if s, ok := getString(m, k); ok {
		m[k] = truncateRunes(s, max)
	} else {
		delete(m, k)
	}
}

// validRelease applies spec 7.1 release rules.
func validRelease(s string) bool {
	if s == "" || s == "." || s == ".." || strings.EqualFold(s, "latest") || len([]rune(s)) > 200 {
		return false
	}
	return !strings.ContainsAny(s, "\n\r\t/\\")
}

func validEnvironment(s string) bool {
	return s != "" && len([]rune(s)) <= 64 && !strings.ContainsAny(s, "/\n\r\t")
}

// normalizeReleaseEnv trims release/environment and removes invalid ones.
func normalizeReleaseEnv(m map[string]any) {
	if s, ok := getString(m, "release"); ok && validRelease(strings.TrimSpace(s)) {
		m["release"] = strings.TrimSpace(s)
	} else {
		delete(m, "release")
	}
	if s, ok := getString(m, "environment"); ok && validEnvironment(strings.TrimSpace(s)) {
		m["environment"] = strings.TrimSpace(s)
	} else {
		delete(m, "environment")
	}
}

const maxMessage = 8192

// normalizeMessage folds message / logentry into logentry {formatted, message?, params?}.
func normalizeMessage(m map[string]any) {
	le := getMap(m, "logentry")
	var msg string
	if le != nil {
		msg = formatLogentry(le)
	}
	if msg == "" {
		switch v := m["message"].(type) {
		case string:
			msg = v
		case map[string]any:
			msg = formatLogentry(v)
		}
	}
	delete(m, "message")
	if msg == "" {
		if le != nil && len(le) == 0 {
			delete(m, "logentry")
		}
		if le == nil {
			delete(m, "logentry")
		}
		return
	}
	if le == nil {
		le = map[string]any{}
		m["logentry"] = le
	}
	le["formatted"] = truncateRunes(msg, maxMessage)
}

func formatLogentry(le map[string]any) string {
	if f, ok := getString(le, "formatted"); ok && f != "" {
		return f
	}
	msg, _ := getString(le, "message")
	params := getList(le, "params")
	if msg == "" || len(params) == 0 {
		return msg
	}
	strs := make([]string, len(params))
	for i, p := range params {
		if s, ok := stringify(p); ok {
			strs[i] = s
		} else {
			b, _ := json.Marshal(p)
			strs[i] = string(b)
		}
	}
	var b strings.Builder
	pi := 0
	for i := 0; i < len(msg); i++ {
		if i+1 < len(msg) && pi < len(strs) {
			two := msg[i : i+2]
			if two == "%s" || two == "%d" || two == "%r" || two == "%f" || two == "{}" {
				b.WriteString(strs[pi])
				pi++
				i++
				continue
			}
		}
		b.WriteByte(msg[i])
	}
	return b.String()
}

const (
	maxExceptions = 25
	maxFrames     = 250
	keepFramesTop = 50
	keepFramesEnd = 200
	maxCtxLines   = 5
)

func normalizeExceptions(m map[string]any) {
	var values []any
	switch v := m["exception"].(type) {
	case map[string]any:
		values = getList(v, "values")
	case []any:
		values = v
	default:
		delete(m, "exception")
		return
	}
	var out []any
	for _, x := range values {
		e, ok := x.(map[string]any)
		if !ok {
			continue
		}
		for _, k := range []string{"type", "value", "module"} {
			if s, ok := getString(e, k); ok {
				if k == "value" {
					s = truncateRunes(s, maxMessage)
				}
				e[k] = s
			} else if k == "value" {
				if s, ok := stringify(e[k]); ok {
					e[k] = truncateRunes(s, maxMessage)
				} else {
					delete(e, k)
				}
			} else {
				delete(e, k)
			}
		}
		if mech, ok := e["mechanism"].(map[string]any); ok {
			if _, ok := mech["handled"].(bool); !ok {
				delete(mech, "handled")
			}
			if _, ok := mech["synthetic"].(bool); !ok {
				delete(mech, "synthetic")
			}
			if _, ok := mech["type"].(string); !ok {
				delete(mech, "type")
			}
		} else {
			delete(e, "mechanism")
		}
		normalizeStacktrace(e)
		out = append(out, e)
	}
	if len(out) == 0 {
		delete(m, "exception")
		return
	}
	if len(out) > maxExceptions {
		out = out[len(out)-maxExceptions:]
	}
	m["exception"] = map[string]any{"values": out}
}

func normalizeThreads(m map[string]any) {
	var values []any
	switch v := m["threads"].(type) {
	case map[string]any:
		values = getList(v, "values")
	case []any:
		values = v
	default:
		delete(m, "threads")
		return
	}
	var out []any
	for _, x := range values {
		t, ok := x.(map[string]any)
		if !ok {
			continue
		}
		normalizeStacktrace(t)
		out = append(out, t)
	}
	if len(out) == 0 {
		delete(m, "threads")
		return
	}
	m["threads"] = map[string]any{"values": out}
}

// normalizeStacktrace normalises holder["stacktrace"] (an exception value or a thread).
func normalizeStacktrace(holder map[string]any) {
	st, ok := holder["stacktrace"].(map[string]any)
	if !ok {
		delete(holder, "stacktrace")
		return
	}
	frames := getList(st, "frames")
	var out []any
	for _, x := range frames {
		f, ok := x.(map[string]any)
		if !ok {
			continue
		}
		for _, k := range []string{"lineno", "colno"} {
			if v, ok := f[k]; ok {
				if n, ok := toInt(v); ok {
					f[k] = n
				} else {
					delete(f, k)
				}
			}
		}
		if v, ok := f["in_app"]; ok {
			if _, ok := v.(bool); !ok {
				delete(f, "in_app")
			}
		}
		for _, k := range []string{"filename", "abs_path", "module", "function", "context_line", "platform", "package"} {
			if v, ok := f[k]; ok {
				if _, ok := v.(string); !ok {
					delete(f, k)
				}
			}
		}
		if pre := getList(f, "pre_context"); len(pre) > maxCtxLines {
			f["pre_context"] = pre[len(pre)-maxCtxLines:]
		}
		if post := getList(f, "post_context"); len(post) > maxCtxLines {
			f["post_context"] = post[:maxCtxLines]
		}
		out = append(out, f)
	}
	if len(out) > maxFrames {
		trimmed := make([]any, 0, keepFramesTop+keepFramesEnd)
		trimmed = append(trimmed, out[:keepFramesTop]...)
		trimmed = append(trimmed, out[len(out)-keepFramesEnd:]...)
		out = trimmed
	}
	if out == nil {
		out = []any{}
	}
	st["frames"] = out
}

func normalizeDebugMeta(m map[string]any) {
	dm := getMap(m, "debug_meta")
	if dm == nil {
		delete(m, "debug_meta")
		return
	}
	for _, x := range getList(dm, "images") {
		img, ok := x.(map[string]any)
		if !ok {
			continue
		}
		if s, ok := getString(img, "debug_id"); ok {
			if h, ok := normalizeUUID(s); ok {
				img["debug_id"] = dashedUUID(h)
			}
		}
	}
}

const (
	maxTags     = 100
	maxTagKey   = 200
	maxTagValue = 200
)

// normalizeTags turns tags (object or list of pairs) into an object of strings.
func normalizeTags(m map[string]any) {
	type kv struct{ k, v string }
	var pairs []kv
	add := func(k string, v any) {
		s, ok := stringify(v)
		if !ok || k == "" || strings.HasPrefix(k, "sentry:") {
			return
		}
		pairs = append(pairs, kv{truncateEllipsis(k, maxTagKey), truncateEllipsis(s, maxTagValue)})
	}
	switch t := m["tags"].(type) {
	case map[string]any:
		for k, v := range t {
			add(k, v)
		}
	case []any:
		for _, p := range t {
			if pair, ok := p.([]any); ok && len(pair) == 2 {
				if k, ok := stringify(pair[0]); ok {
					add(k, pair[1])
				}
			}
		}
	default:
		delete(m, "tags")
		return
	}
	out := make(map[string]any, len(pairs))
	for _, p := range pairs {
		if len(out) >= maxTags {
			break
		}
		out[p.k] = p.v
	}
	m["tags"] = out
}

func normalizeUser(u map[string]any) {
	if u == nil {
		return
	}
	if v, ok := u["id"]; ok {
		if s, ok := stringify(v); ok && s != "" {
			u["id"] = s
		} else {
			delete(u, "id")
		}
	}
	for _, k := range []string{"email", "username", "ip_address", "name"} {
		if v, ok := u[k]; ok {
			if _, ok := v.(string); !ok {
				delete(u, k)
			}
		}
	}
}

func normalizeRequest(m map[string]any) {
	r := getMap(m, "request")
	if r == nil {
		delete(m, "request")
		return
	}
	if s, ok := getString(r, "url"); ok {
		r["url"] = truncateRunes(s, 2048)
	} else {
		delete(r, "url")
	}
	if s, ok := getString(r, "method"); ok {
		r["method"] = strings.ToUpper(strings.TrimSpace(s))
	} else {
		delete(r, "method")
	}
}

const maxBreadcrumbs = 100

func normalizeBreadcrumbs(m map[string]any) {
	var values []any
	switch v := m["breadcrumbs"].(type) {
	case map[string]any:
		values = getList(v, "values")
	case []any:
		values = v
	default:
		delete(m, "breadcrumbs")
		return
	}
	var out []any
	for _, x := range values {
		if b, ok := x.(map[string]any); ok {
			out = append(out, b)
		}
	}
	if len(out) > maxBreadcrumbs {
		out = out[len(out)-maxBreadcrumbs:]
	}
	if out == nil {
		out = []any{}
	}
	m["breadcrumbs"] = map[string]any{"values": out}
}

func normalizeFingerprint(m map[string]any) {
	v, ok := m["fingerprint"]
	if !ok {
		return
	}
	list, ok := v.([]any)
	if !ok {
		delete(m, "fingerprint")
		return
	}
	out := make([]any, 0, len(list))
	for _, x := range list {
		if len(out) >= 50 {
			break
		}
		if s, ok := stringify(x); ok {
			out = append(out, truncateRunes(s, 1024))
		}
	}
	m["fingerprint"] = out
}

// ---------------------------------------------------------------------------------------------------------
// Extraction
// ---------------------------------------------------------------------------------------------------------

// extractEvent builds the record from a normalised (and scrubbed) payload, adds the derived tags to the
// payload's tags, and returns the record.
func extractEvent(m map[string]any, received time.Time) EventRecord {
	r := EventRecord{Received: received}
	r.EventID, _ = getString(m, "event_id")
	if s, ok := getString(m, "timestamp"); ok {
		r.Timestamp, _ = parseTimeString(s)
	}
	r.Level, _ = getString(m, "level")
	r.Platform, _ = getString(m, "platform")
	r.Logger, _ = getString(m, "logger")
	r.Transaction, _ = getString(m, "transaction")
	r.ServerName, _ = getString(m, "server_name")
	r.Release, _ = getString(m, "release")
	r.Dist, _ = getString(m, "dist")
	r.Environment, _ = getString(m, "environment")
	r.Message, _ = getString(getMap(m, "logentry"), "formatted")

	r.Handled = true
	values := getList(getMap(m, "exception"), "values")
	r.ExceptionsCount = len(values)
	var frames []any
	for i, x := range values {
		e, _ := x.(map[string]any)
		mech := getMap(e, "mechanism")
		if h, ok := mech["handled"].(bool); ok && !h {
			r.Handled = false
		}
		if i == len(values)-1 {
			info := &ExceptionInfo{}
			info.Type, _ = getString(e, "type")
			info.Value, _ = getString(e, "value")
			info.Module, _ = getString(e, "module")
			if mech != nil {
				info.MechanismType, _ = getString(mech, "type")
				h := true
				if v, ok := mech["handled"].(bool); ok {
					h = v
				}
				info.MechanismHandled = &h
				if v, ok := mech["synthetic"].(bool); ok {
					info.MechanismSynthetic = &v
				}
			}
			r.Exception = info
			frames = getList(getMap(e, "stacktrace"), "frames")
		}
	}
	if len(frames) == 0 {
		frames = threadFrames(m)
	}
	r.FramesCount = len(frames)
	r.Frame = topFrame(frames)

	if u := getMap(m, "user"); u != nil {
		r.UserID, _ = getString(u, "id")
		r.UserEmail, _ = getString(u, "email")
		r.UserUsername, _ = getString(u, "username")
		r.UserIPAddress, _ = getString(u, "ip_address")
	}
	ctxs := getMap(m, "contexts")
	r.OSName, _ = getString(getMap(ctxs, "os"), "name")
	r.OSVersion, _ = getString(getMap(ctxs, "os"), "version")
	r.BrowserName, _ = getString(getMap(ctxs, "browser"), "name")
	r.BrowserVersion, _ = getString(getMap(ctxs, "browser"), "version")
	r.RuntimeName, _ = getString(getMap(ctxs, "runtime"), "name")
	r.RuntimeVersion, _ = getString(getMap(ctxs, "runtime"), "version")
	r.DeviceFamily, _ = getString(getMap(ctxs, "device"), "family")
	r.DeviceModel, _ = getString(getMap(ctxs, "device"), "model")
	r.TraceID, _ = getString(getMap(ctxs, "trace"), "trace_id")
	r.SpanID, _ = getString(getMap(ctxs, "trace"), "span_id")
	if req := getMap(m, "request"); req != nil {
		r.RequestURL, _ = getString(req, "url")
		r.RequestMethod, _ = getString(req, "method")
	}
	r.BreadcrumbsCount = len(getList(getMap(m, "breadcrumbs"), "values"))
	if sdk := getMap(m, "sdk"); sdk != nil {
		r.SDKName, _ = getString(sdk, "name")
		r.SDKVersion, _ = getString(sdk, "version")
	}
	if fp, ok := m["fingerprint"].([]any); ok {
		r.Fingerprint = make([]string, 0, len(fp))
		for _, x := range fp {
			if s, ok := x.(string); ok {
				r.Fingerprint = append(r.Fingerprint, s)
			}
		}
	}
	for _, x := range getList(getMap(m, "debug_meta"), "images") {
		img, _ := x.(map[string]any)
		if t, _ := getString(img, "type"); t != "sourcemap" {
			continue
		}
		cf, _ := getString(img, "code_file")
		id, _ := getString(img, "debug_id")
		if cf == "" && id == "" {
			continue
		}
		r.DebugIDs = append(r.DebugIDs, DebugID{CodeFile: cf, DebugID: id})
	}

	// Tags: the event's own, plus derived ones the event did not set (spec 7.1).
	tagsObj, _ := m["tags"].(map[string]any)
	if tagsObj == nil {
		tagsObj = map[string]any{}
	}
	derive := func(k, v string) {
		if v == "" {
			return
		}
		if _, set := tagsObj[k]; !set && len(tagsObj) < maxTags+10 {
			tagsObj[k] = truncateEllipsis(v, maxTagValue)
		}
	}
	derive("level", r.Level)
	derive("environment", r.Environment)
	derive("release", r.Release)
	derive("os.name", r.OSName)
	derive("browser.name", r.BrowserName)
	derive("runtime.name", r.RuntimeName)
	derive("device.family", r.DeviceFamily)
	if r.RequestURL != "" {
		if u, err := url.Parse(r.RequestURL); err == nil {
			u.RawQuery, u.Fragment, u.User = "", "", nil
			derive("url", u.String())
		}
	}
	if r.ExceptionsCount > 0 {
		if r.Handled {
			derive("handled", "yes")
		} else {
			derive("handled", "no")
		}
	}
	switch {
	case r.UserID != "":
		derive("user", "id:"+r.UserID)
	case r.UserEmail != "":
		derive("user", "email:"+r.UserEmail)
	case r.UserUsername != "":
		derive("user", "username:"+r.UserUsername)
	case r.UserIPAddress != "":
		derive("user", "ip:"+r.UserIPAddress)
	}
	m["tags"] = tagsObj
	r.Tags = make(map[string]string, len(tagsObj))
	for k, v := range tagsObj {
		if s, ok := stringify(v); ok {
			r.Tags[k] = s
		}
	}
	return r
}

// threadFrames picks the stack of the crashed thread, else the current one, else the first.
func threadFrames(m map[string]any) []any {
	threads := getList(getMap(m, "threads"), "values")
	pick := func(flag string) []any {
		for _, x := range threads {
			t, _ := x.(map[string]any)
			if b, _ := t[flag].(bool); b {
				if f := getList(getMap(t, "stacktrace"), "frames"); len(f) > 0 {
					return f
				}
			}
		}
		return nil
	}
	if f := pick("crashed"); f != nil {
		return f
	}
	if f := pick("current"); f != nil {
		return f
	}
	for _, x := range threads {
		t, _ := x.(map[string]any)
		if f := getList(getMap(t, "stacktrace"), "frames"); len(f) > 0 {
			return f
		}
	}
	return nil
}

// topFrame is the last frame with in_app:true, else the last frame.
func topFrame(frames []any) *FrameInfo {
	if len(frames) == 0 {
		return nil
	}
	var chosen map[string]any
	for i := len(frames) - 1; i >= 0; i-- {
		f, _ := frames[i].(map[string]any)
		if b, _ := f["in_app"].(bool); b {
			chosen = f
			break
		}
	}
	if chosen == nil {
		chosen, _ = frames[len(frames)-1].(map[string]any)
	}
	fi := &FrameInfo{}
	fi.Filename, _ = getString(chosen, "filename")
	fi.AbsPath, _ = getString(chosen, "abs_path")
	fi.Module, _ = getString(chosen, "module")
	fi.Function, _ = getString(chosen, "function")
	fi.ContextLine, _ = getString(chosen, "context_line")
	if n, ok := toInt(chosen["lineno"]); ok {
		fi.Lineno = &n
	}
	if n, ok := toInt(chosen["colno"]); ok {
		fi.Colno = &n
	}
	if b, ok := chosen["in_app"].(bool); ok {
		fi.InApp = &b
	}
	return fi
}

// newEventID returns a random 32-hex id.
func newEventID(rand func([]byte) (int, error)) string {
	var b [16]byte
	if _, err := rand(b[:]); err != nil {
		panic(fmt.Sprintf("ingest: random id: %v", err))
	}
	return fmt.Sprintf("%x", b[:])
}
