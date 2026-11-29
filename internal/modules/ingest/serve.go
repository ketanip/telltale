package ingest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// The request pipeline, in the order of spec section 10.

type handler struct {
	d      Deps
	o      Options
	prefix string
	sem    chan struct{}
	log    *slog.Logger
	reqSeq atomic.Uint64
	newID  func() string
}

type noopFilter struct{}

func (noopFilter) FilterEvent(context.Context, FilterInput) (string, bool) { return "", false }

type noopScrubber struct{}

func (noopScrubber) Scrub(context.Context, ScrubInput) {}

func newHandler(d Deps, o Options) *handler {
	if d.Keys == nil || d.Queue == nil || d.Quotas == nil || d.Outcomes == nil || d.Clock == nil {
		panic("ingest: NewHandler needs Keys, Queue, Quotas, Outcomes and Clock")
	}
	if d.Filter == nil {
		d.Filter = noopFilter{}
	}
	if d.Scrubber == nil {
		d.Scrubber = noopScrubber{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	o = o.withDefaults()
	return &handler{
		d: d, o: o, prefix: normalizePrefix(o.PathPrefix), log: d.Logger,
		sem:   make(chan struct{}, o.MaxInFlight),
		newID: func() string { return newEventID(rand.Read) },
	}
}

func normalizePrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimRight(p, "/")
}

// matchPath returns the project id of `{prefix}/api/{id}/envelope[/]`. found=false when the path is not
// an envelope path at all; ok=false when it is, but the id is not a positive decimal integer.
func (h *handler) matchPath(path string) (id int64, ok bool) {
	rest, found := strings.CutPrefix(path, h.prefix+"/api/")
	if !found {
		return 0, false
	}
	rest = strings.TrimSuffix(rest, "/")
	idStr, tail, found := strings.Cut(rest, "/")
	if !found || tail != "envelope" || idStr == "" {
		return 0, false
	}
	for i := 0; i < len(idStr); i++ {
		if idStr[i] < '0' || idStr[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// reply is one response being built.
type reply struct {
	w         http.ResponseWriter
	origin    string // request Origin header, "" if none
	origins   []string
	resolved  bool // origins known
	closeConn bool
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rp := &reply{w: w, origin: r.Header.Get("Origin")}
	projectID, ok := h.matchPath(r.URL.Path)
	if !ok {
		h.writeError(r.Context(), rp, http.StatusNotFound, "not found", 0)
		return
	}
	switch r.Method {
	case http.MethodOptions:
		h.preflight(w, r, projectID)
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "POST, OPTIONS")
		h.writeError(r.Context(), rp, http.StatusMethodNotAllowed, "method not allowed", projectID)
		return
	}
	// Step 2: in-flight cap.
	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	default:
		h.writeRateLimited(r.Context(), rp, projectID, []RateLimit{h.backpressureLimit(h.d.Clock.Now())}, "server busy")
		return
	}
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler {
				panic(v)
			}
			id := h.reqSeq.Add(1)
			h.log.Error("ingest: internal error", "request_id", id, "project_id", projectID, "panic", fmt.Sprint(v))
			h.writeError(r.Context(), rp, http.StatusInternalServerError, "internal error", projectID)
		}
	}()
	// Whole-body read deadline (spec 2: 60 s, slow clients are cut off). Network deadlines are wall-clock
	// by nature, so this is the one place that uses time.Now; recorders without deadlines ignore it.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.o.BodyReadTimeout))
	h.post(rp, r, projectID)
}

func (h *handler) backpressureLimit(now time.Time) RateLimit {
	return RateLimit{Scope: ScopeOrganization, Reason: ReasonBackpressure, Until: now.Add(h.o.BackpressureRetryAfter)}
}

// preflight answers OPTIONS (spec 3) without auth.
func (h *handler) preflight(w http.ResponseWriter, r *http.Request, projectID int64) {
	hd := w.Header()
	origin := r.Header.Get("Origin")
	if origin != "" {
		origins, found, err := h.d.Keys.ProjectOrigins(r.Context(), projectID)
		if err != nil || !found {
			origins = nil
		}
		if originAllowed(origin, origins) {
			hd.Set("Access-Control-Allow-Origin", origin)
		}
	}
	hd.Add("Vary", "Origin")
	hd.Set("Access-Control-Allow-Methods", corsAllowMethods)
	hd.Set("Access-Control-Allow-Headers", preflightAllowHeaders(r.Header.Values("Access-Control-Request-Headers")))
	hd.Set("Access-Control-Max-Age", corsMaxAge)
	w.WriteHeader(http.StatusNoContent)
}

// corsOrigin returns the Origin to echo on this response, "" for none.
func (h *handler) corsOrigin(ctx context.Context, rp *reply, projectID int64) string {
	if rp.origin == "" {
		return ""
	}
	if !rp.resolved {
		rp.resolved = true
		if projectID > 0 {
			if o, found, err := h.d.Keys.ProjectOrigins(ctx, projectID); err == nil && found {
				rp.origins = o
			}
		}
	}
	if originAllowed(rp.origin, rp.origins) {
		return rp.origin
	}
	return ""
}

func (h *handler) writeJSON(ctx context.Context, rp *reply, status int, body any, projectID int64) {
	hd := rp.w.Header()
	setCORS(hd, h.corsOrigin(ctx, rp, projectID))
	hd.Set("Content-Type", "application/json")
	if rp.closeConn {
		hd.Set("Connection", "close")
	}
	b, _ := json.Marshal(body)
	rp.w.WriteHeader(status)
	_, _ = rp.w.Write(b)
}

func (h *handler) writeError(ctx context.Context, rp *reply, status int, detail string, projectID int64) {
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		rp.w.Header().Set("X-Sentry-Error", detail)
	}
	h.writeJSON(ctx, rp, status, map[string]string{"detail": detail}, projectID)
}

func (h *handler) writeRateLimited(ctx context.Context, rp *reply, projectID int64, limits []RateLimit, detail string) {
	now := h.d.Clock.Now()
	hd := rp.w.Header()
	hd.Set("X-Sentry-Rate-Limits", formatRateLimits(limits, now))
	hd.Set("Retry-After", strconv.FormatInt(maxRetryAfter(limits, now), 10))
	h.writeError(ctx, rp, http.StatusTooManyRequests, detail, projectID)
}

// retryAfter is the whole seconds until t, at least 1.
func retryAfter(t, now time.Time) int64 {
	s := int64(math.Ceil(t.Sub(now).Seconds()))
	if s < 1 {
		s = 1
	}
	return s
}

func maxRetryAfter(limits []RateLimit, now time.Time) int64 {
	var m int64 = 1
	for _, l := range limits {
		if s := retryAfter(l.Until, now); s > m {
			m = s
		}
	}
	return m
}

// formatRateLimits renders X-Sentry-Rate-Limits (spec 8.1).
func formatRateLimits(limits []RateLimit, now time.Time) string {
	parts := make([]string, 0, len(limits))
	for _, l := range limits {
		cats := make([]string, len(l.Categories))
		for i, c := range l.Categories {
			cats[i] = string(c)
		}
		p := fmt.Sprintf("%d:%s:%s", retryAfter(l.Until, now), strings.Join(cats, ";"), l.Scope)
		if l.Reason != "" {
			p += ":" + l.Reason
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ", ")
}

// dedupeLimits merges limits with the same categories, scope and reason, keeping the latest Until.
func dedupeLimits(in []RateLimit) []RateLimit {
	type key struct{ cats, scope, reason string }
	idx := map[key]int{}
	var out []RateLimit
	for _, l := range in {
		cs := make([]string, len(l.Categories))
		for i, c := range l.Categories {
			cs[i] = string(c)
		}
		sort.Strings(cs)
		k := key{strings.Join(cs, ";"), string(l.Scope), l.Reason}
		if i, ok := idx[k]; ok {
			if l.Until.After(out[i].Until) {
				out[i].Until = l.Until
			}
			continue
		}
		idx[k] = len(out)
		out = append(out, l)
	}
	return out
}

// categoryOf maps an item type to its data category (spec 5.4).
func categoryOf(t string) Category {
	switch t {
	case "event":
		return CategoryError
	case "check_in":
		return CategoryMonitor
	case "session", "sessions":
		return CategorySession
	case "client_report":
		return CategoryInternal
	case "span", "otel_span":
		return CategorySpan
	case "transaction":
		return CategoryTransaction
	case "log", "otel_log":
		return CategoryLogItem
	case "trace_metric":
		return CategoryTraceMetric
	case "feedback":
		return CategoryFeedback
	case "user_report":
		return CategoryUserReport
	case "attachment":
		return CategoryAttachment
	case "replay_event", "replay_recording", "replay_video":
		return CategoryReplay
	case "profile":
		return CategoryProfile
	case "profile_chunk":
		return CategoryProfileChunk
	case "statsd", "metric_buckets", "metric_meta":
		return CategoryMetricBucket
	}
	return CategoryDefault
}

func isHandled(t string) bool {
	switch ItemType(t) {
	case ItemEvent, ItemCheckIn, ItemSession, ItemSessions, ItemClientReport:
		return true
	}
	return false
}

// auth checks a resolved key against the URL project (spec 4.2).
func checkKey(info KeyInfo, projectID int64) (int, string) {
	switch {
	case !info.KeyEnabled:
		return http.StatusForbidden, "key disabled"
	case info.ProjectID != projectID:
		return http.StatusForbidden, "project id mismatch"
	case !info.ProjectEnabled:
		return http.StatusForbidden, "project disabled"
	}
	return 0, ""
}

// resolve validates and resolves a raw key. status 0 means success.
func (h *handler) resolve(ctx context.Context, raw string, projectID int64) (KeyInfo, int, string) {
	key, ok := normalizeKey(raw)
	if !ok {
		return KeyInfo{}, http.StatusUnauthorized, "invalid key"
	}
	info, err := h.d.Keys.ResolveKey(ctx, key)
	if errors.Is(err, ErrKeyNotFound) {
		return KeyInfo{}, http.StatusUnauthorized, "invalid key"
	}
	if err != nil {
		h.log.Error("ingest: key lookup failed", "project_id", projectID, "error", err)
		return KeyInfo{}, http.StatusInternalServerError, "internal error"
	}
	if st, detail := checkKey(info, projectID); st != 0 {
		return info, st, detail
	}
	return info, 0, ""
}

func (h *handler) subject(info KeyInfo) QuotaSubject {
	dailyCap := h.o.DefaultDailyCap
	if info.DailyCap != nil {
		dailyCap = *info.DailyCap
	}
	return QuotaSubject{
		ProjectID: info.ProjectID, KeyID: info.KeyID, KeyRateLimit: info.KeyRateLimit,
		DailyCap: dailyCap, SpikeSampling: info.SpikeSampling,
	}
}

// work is one envelope item travelling through steps 9–13.
type work struct {
	idx     int
	typ     string
	cat     Category
	item    Item
	payload map[string]any
	kind    OutcomeKind // "" while still a candidate for keeping
	reason  string
	cr      ClientReportRecord
	quota   bool // quota consumed
}

func (h *handler) post(rp *reply, r *http.Request, projectID int64) {
	ctx := r.Context()
	received := h.d.Clock.Now()
	ta := findTransportAuth(r)

	// Step 3: transport auth.
	var info KeyInfo
	authed := false
	if ta.key != "" {
		var st int
		var detail string
		info, st, detail = h.resolve(ctx, ta.key, projectID)
		if st != 0 {
			h.writeError(ctx, rp, st, detail, projectID)
			return
		}
		authed = true
		rp.origins, rp.resolved = info.AllowedOrigins, true
	}

	// Step 4: early limits.
	if r.ContentLength > h.o.MaxBodySize {
		rp.closeConn = true
		h.writeError(ctx, rp, http.StatusRequestEntityTooLarge, "body too large", projectID)
		return
	}
	encodings, err := parseContentEncoding(r.Header.Values("Content-Encoding"))
	if err != nil {
		h.writeError(ctx, rp, http.StatusUnsupportedMediaType, "unsupported content encoding", projectID)
		return
	}
	if authed {
		if l := allCategoryLimits(h.d.Quotas.Active(h.subject(info), received)); len(l) > 0 {
			h.writeRateLimited(ctx, rp, projectID, l, "rate limited")
			return
		}
	}

	// Step 5: decompression.
	bd, err := newBodyDecoder(r.Body, encodings, h.o.MaxBodySize, h.o.MaxEnvelopeSize)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			rp.closeConn = true
			h.writeError(ctx, rp, http.StatusRequestEntityTooLarge, "body too large", projectID)
			return
		}
		h.writeError(ctx, rp, http.StatusBadRequest, "invalid compression", projectID)
		return
	}
	defer bd.Close()
	p := NewParser(bd, ParseLimits{MaxHeader: 64 << 10, MaxItemHeader: 16 << 10, MaxItems: h.o.MaxItems})

	// Step 6: envelope header, dsn auth.
	hdr, err := p.Header()
	if err != nil {
		h.failRead(ctx, rp, err, bd, projectID)
		return
	}
	headerEventID := ""
	if raw, ok := hdr.Raw["event_id"]; ok && string(raw) != "null" {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			h.writeError(ctx, rp, http.StatusBadRequest, "invalid event_id", projectID)
			return
		}
		id, ok := normalizeUUID(s)
		if !ok {
			h.writeError(ctx, rp, http.StatusBadRequest, "invalid event_id", projectID)
			return
		}
		headerEventID = id
	}
	if !authed {
		var dsn string
		if raw, ok := hdr.Raw["dsn"]; ok {
			_ = json.Unmarshal(raw, &dsn)
		}
		if dsn == "" {
			h.writeError(ctx, rp, http.StatusUnauthorized, "missing authentication", projectID)
			return
		}
		key, _, ok := parseDSN(dsn)
		if !ok {
			h.writeError(ctx, rp, http.StatusUnauthorized, "invalid key", projectID)
			return
		}
		var st int
		var detail string
		info, st, detail = h.resolve(ctx, key, projectID)
		if st != 0 {
			h.writeError(ctx, rp, st, detail, projectID)
			return
		}
		rp.origins, rp.resolved = info.AllowedOrigins, true
		if l := allCategoryLimits(h.d.Quotas.Active(h.subject(info), received)); len(l) > 0 {
			h.writeRateLimited(ctx, rp, projectID, l, "rate limited")
			return
		}
	}

	// Step 7: origin.
	if o, present := requestOrigin(r); present && !originAllowed(o, info.AllowedOrigins) {
		h.writeError(ctx, rp, http.StatusForbidden, "origin not allowed", projectID)
		return
	}

	// Step 8: item frames.
	eventSeen := false
	policy := func(ih ItemHeader) int64 {
		switch ItemType(ih.Type) {
		case ItemEvent:
			if eventSeen {
				return -1
			}
			eventSeen = true
			return h.o.MaxEventSize
		case ItemCheckIn:
			return h.o.MaxCheckInSize
		case ItemSession, ItemSessions:
			return h.o.MaxSessionSize
		case ItemClientReport:
			return h.o.MaxClientReportSize
		}
		return -1
	}
	var items []*work
	for {
		it, err := p.Next(policy)
		if err != nil {
			if err == io.EOF {
				break
			}
			h.failRead(ctx, rp, err, bd, projectID)
			return
		}
		items = append(items, &work{idx: len(items), typ: it.Header.Type, cat: categoryOf(it.Header.Type), item: it})
	}

	env := h.envContext(hdr, headerEventID, received)
	subj := h.subject(info)
	var hit []RateLimit

	// Step 9: active category limits, parse, validate, normalise.
	active := h.d.Quotas.Active(subj, received)
	firstEvent := true
	for _, wk := range items {
		if !isHandled(wk.typ) {
			wk.kind = OutcomeDropped
			continue
		}
		if wk.typ == string(ItemEvent) {
			if !firstEvent {
				wk.kind, wk.reason = OutcomeInvalid, InvalidDuplicateEvent
				continue
			}
			firstEvent = false
		}
		if wk.cat != CategoryInternal {
			if l, ok := coveringLimit(active, wk.cat); ok {
				wk.kind, wk.reason = OutcomeRateLimited, l.Reason
				hit = append(hit, l)
				continue
			}
		}
		if wk.item.TooLarge {
			wk.kind = OutcomeTooLarge
			continue
		}
		m, reason := decodeObject(wk.item.Payload)
		wk.item.Payload = nil
		if reason != "" {
			wk.kind, wk.reason = OutcomeInvalid, reason
			continue
		}
		wk.payload = m
		switch ItemType(wk.typ) {
		case ItemEvent:
			wk.kind, wk.reason = normalizeEvent(m, env)
		case ItemCheckIn:
			wk.kind, wk.reason = normalizeCheckIn(m, env)
		case ItemSession:
			wk.kind, wk.reason = normalizeSession(m, env)
		case ItemSessions:
			wk.kind, wk.reason = normalizeSessions(m, env)
		case ItemClientReport:
			wk.cr, wk.kind, wk.reason = clientReport(m, env)
		}
	}

	// Step 10: inbound filters (events only).
	ua := r.Header.Get("User-Agent")
	for _, wk := range items {
		if wk.kind == "" && wk.typ == string(ItemEvent) {
			if name, filtered := h.d.Filter.FilterEvent(ctx, FilterInput{Key: info, Event: wk.payload, UserAgent: ua}); filtered {
				wk.kind, wk.reason = OutcomeFiltered, name
			}
		}
	}

	// Step 11: quota consumption and spike sampling.
	var qItems []QuotaItem
	var qWork []*work
	for _, wk := range items {
		if wk.kind == "" && wk.cat != CategoryInternal {
			qi := QuotaItem{Category: wk.cat}
			if wk.typ == string(ItemCheckIn) {
				qi.MonitorSlug, _ = getString(wk.payload, "monitor_slug")
			}
			qItems = append(qItems, qi)
			qWork = append(qWork, wk)
		}
	}
	if len(qItems) > 0 {
		decisions := h.d.Quotas.Consume(subj, qItems, received)
		for i, wk := range qWork {
			var dec QuotaDecision
			if i < len(decisions) {
				dec = decisions[i]
			}
			switch {
			case dec.Sampled:
				wk.kind = OutcomeSampled
			case dec.Allowed:
				wk.quota = true
			default:
				wk.kind = OutcomeRateLimited
				if dec.Limit != nil {
					wk.reason = dec.Limit.Reason
					hit = append(hit, *dec.Limit)
				}
			}
		}
	}

	// Step 12: IP inference, then scrubbing.
	ip := clientIP(r, h.o.TrustedProxies)
	for _, wk := range items {
		if wk.kind != "" || wk.typ == string(ItemClientReport) {
			continue
		}
		switch ItemType(wk.typ) {
		case ItemEvent:
			inferEventIP(wk.payload, ip)
		case ItemSession, ItemSessions:
			inferSessionIP(wk.payload, ip)
		}
		h.d.Scrubber.Scrub(ctx, ScrubInput{Key: info, Type: ItemType(wk.typ), Payload: wk.payload})
	}

	// Step 13: build work units, enqueue all or nothing.
	var units []WorkUnit
	var kept []*work
	for _, wk := range items {
		if wk.kind != "" {
			continue
		}
		meta := UnitMeta{ProjectID: info.ProjectID, KeyID: info.KeyID, Received: received, ItemIndex: wk.idx, SentryClient: ta.client}
		var u WorkUnit
		switch ItemType(wk.typ) {
		case ItemEvent:
			rec := extractEvent(wk.payload, received)
			b, err := json.Marshal(wk.payload)
			if err != nil {
				wk.kind, wk.reason = OutcomeInvalid, InvalidJSON
				h.refund(subj, wk)
				continue
			}
			u = &EventItem{UnitMeta: meta, Record: rec, Payload: b}
		case ItemCheckIn:
			b, err := json.Marshal(wk.payload)
			if err != nil {
				wk.kind, wk.reason = OutcomeInvalid, InvalidJSON
				h.refund(subj, wk)
				continue
			}
			u = &CheckInItem{UnitMeta: meta, Record: extractCheckIn(wk.payload), Payload: b}
		case ItemSession:
			u = &SessionItem{UnitMeta: meta, Record: extractSession(wk.payload)}
		case ItemSessions:
			u = &SessionAggregateItem{UnitMeta: meta, Buckets: extractSessions(wk.payload)}
		case ItemClientReport:
			u = &ClientReportItem{UnitMeta: meta, Record: wk.cr}
		}
		units = append(units, u)
		kept = append(kept, wk)
	}
	status := http.StatusOK
	if len(units) > 0 && !h.d.Queue.TryEnqueue(units) {
		for _, wk := range kept {
			h.refund(subj, wk)
			wk.kind, wk.reason = OutcomeRateLimited, ReasonBackpressure
		}
		status = http.StatusTooManyRequests
	} else {
		for _, wk := range kept {
			wk.kind = OutcomeKept
		}
	}

	// Step 14: outcomes and the answer.
	handled, limited := 0, 0
	outcomes := make([]Outcome, len(items))
	for i, wk := range items {
		outcomes[i] = Outcome{ItemIndex: wk.idx, ItemType: wk.typ, Category: wk.cat, Kind: wk.kind, Reason: wk.reason}
		if isHandled(wk.typ) {
			handled++
			if wk.kind == OutcomeRateLimited {
				limited++
			}
		}
	}
	if status == http.StatusOK && handled > 0 && limited == handled {
		status = http.StatusTooManyRequests
	}
	h.d.Outcomes.RecordOutcomes(ctx, OutcomeBatch{
		ProjectID: info.ProjectID, KeyID: info.KeyID, Received: received, Status: status, Outcomes: outcomes,
	})

	if status == http.StatusTooManyRequests {
		if len(kept) > 0 && kept[0].reason == ReasonBackpressure {
			h.writeRateLimited(ctx, rp, projectID, []RateLimit{h.backpressureLimit(h.d.Clock.Now())}, "server busy")
			return
		}
		h.writeRateLimited(ctx, rp, projectID, dedupeLimits(hit), "rate limited")
		return
	}
	if len(hit) > 0 {
		rp.w.Header().Set("X-Sentry-Rate-Limits", formatRateLimits(dedupeLimits(hit), h.d.Clock.Now()))
	}
	body := map[string]string{}
	if headerEventID != "" {
		body["id"] = headerEventID
	}
	h.writeJSON(ctx, rp, http.StatusOK, body, projectID)
}

func (h *handler) refund(subj QuotaSubject, wk *work) {
	if !wk.quota {
		return
	}
	wk.quota = false
	qi := QuotaItem{Category: wk.cat}
	if wk.typ == string(ItemCheckIn) {
		qi.MonitorSlug, _ = getString(wk.payload, "monitor_slug")
	}
	h.d.Quotas.Refund(subj, []QuotaItem{qi}, h.d.Clock.Now())
}

func allCategoryLimits(ls []RateLimit) []RateLimit {
	var out []RateLimit
	for _, l := range ls {
		if len(l.Categories) == 0 {
			out = append(out, l)
		}
	}
	return out
}

func coveringLimit(ls []RateLimit, c Category) (RateLimit, bool) {
	var best RateLimit
	found := false
	for _, l := range ls {
		if l.Covers(c) && (!found || l.Until.After(best.Until)) {
			best, found = l, true
		}
	}
	return best, found
}

// failRead answers a parse/read error with the right status (spec 6, 11).
func (h *handler) failRead(ctx context.Context, rp *reply, err error, bd *bodyDecoder, projectID int64) {
	st := bd.state
	var fe *FrameError
	var ce compressionError
	switch {
	case st.bodyTooLarge:
		rp.closeConn = true
		h.writeError(ctx, rp, http.StatusRequestEntityTooLarge, "body too large", projectID)
	case st.envelopeTooLarge:
		rp.closeConn = true
		h.writeError(ctx, rp, http.StatusRequestEntityTooLarge, "envelope too large", projectID)
	case errors.As(err, &fe):
		if fe.Status == http.StatusRequestEntityTooLarge {
			rp.closeConn = true
		}
		h.writeError(ctx, rp, fe.Status, fe.Detail, projectID)
	case st.sourceErr != nil:
		rp.closeConn = true
		h.writeError(ctx, rp, http.StatusBadRequest, "invalid body", projectID)
	case errors.As(err, &ce), bd.encoded:
		h.writeError(ctx, rp, http.StatusBadRequest, "invalid compression", projectID)
	default:
		h.writeError(ctx, rp, http.StatusBadRequest, "invalid body", projectID)
	}
}

const clockDriftThreshold = 55 * time.Minute

func (h *handler) envContext(hdr EnvelopeHeader, eventID string, received time.Time) *envCtx {
	c := &envCtx{received: received, headerEventID: eventID, newID: h.newID}
	if raw, ok := hdr.Raw["sent_at"]; ok {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			if t, ok := parseTimestamp(v); ok {
				if d := received.Sub(t); d >= clockDriftThreshold || d <= -clockDriftThreshold {
					c.drift = d
				}
			}
		}
	}
	if raw, ok := hdr.Raw["sdk"]; ok {
		var sdk map[string]any
		if json.Unmarshal(raw, &sdk) == nil && sdk != nil {
			c.headerSDK = sdk
		}
	}
	if raw, ok := hdr.Raw["trace"]; ok {
		var tr map[string]any
		if json.Unmarshal(raw, &tr) == nil {
			c.headerTraceID, _ = getString(tr, "trace_id")
		}
	}
	return c
}

const autoIP = "{{auto}}"

// inferEventIP applies spec 7.5.
func inferEventIP(m map[string]any, ip string) {
	infer, _ := getString(getMap(getMap(m, "sdk"), "settings"), "infer_ip")
	user := getMap(m, "user")
	cur, has := getString(user, "ip_address")
	setIP := func() {
		if ip == "" {
			if user != nil {
				delete(user, "ip_address")
			}
			return
		}
		if user == nil {
			user = map[string]any{}
			m["user"] = user
		}
		user["ip_address"] = ip
	}
	switch infer {
	case "never":
		if has && cur == autoIP {
			delete(user, "ip_address")
		}
	case "auto":
		if !has || cur == autoIP {
			setIP()
		}
	default:
		if has && cur == autoIP {
			setIP()
		}
	}
}

func inferSessionIP(m map[string]any, ip string) {
	attrs := getMap(m, "attrs")
	if cur, _ := getString(attrs, "ip_address"); cur == autoIP {
		if ip == "" {
			delete(attrs, "ip_address")
		} else {
			attrs["ip_address"] = ip
		}
	}
}
