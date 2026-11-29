package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/modules/monitors"
)

// MonitorSchedule says when a cron or heartbeat monitor expects a check-in (crontab or interval); uptime
// monitors use an interval in seconds.
type MonitorSchedule struct {
	Type    string `json:"type" enum:"crontab,interval"`
	Crontab string `json:"crontab,omitempty" doc:"5-field crontab or @hourly, @daily, …; cron monitors only."`
	Value   int64  `json:"value,omitempty" doc:"Interval length."`
	Unit    string `json:"unit,omitempty" enum:"second,minute,hour,day,week,month,year" doc:"Interval unit; uptime monitors use second."`
}

// MonitorUptime is an uptime monitor's request and its last result.
type MonitorUptime struct {
	URL             string `json:"url"`
	Method          string `json:"method" enum:"GET,HEAD,POST"`
	ExpectedStatus  int    `json:"expected_status,omitempty" doc:"The status that counts as up; absent = any 2xx."`
	TimeoutMs       int64  `json:"timeout_ms"`
	FollowRedirects bool   `json:"follow_redirects"`
	LastStatusCode  int    `json:"last_status_code,omitempty"`
	LastDurationMs  int64  `json:"last_duration_ms,omitempty"`
	LastError       string `json:"last_error,omitempty"`
}

// Monitor is a cron, heartbeat or uptime monitor.
type Monitor struct {
	ID                   int64           `json:"id"`
	ProjectID            int64           `json:"project_id"`
	Slug                 string          `json:"slug"`
	Name                 string          `json:"name"`
	Kind                 string          `json:"kind" enum:"cron,heartbeat,uptime"`
	Status               string          `json:"status" enum:"ok,error,missed,timeout,paused,disabled"`
	Schedule             MonitorSchedule `json:"schedule"`
	Timezone             string          `json:"timezone"`
	CheckinMargin        int             `json:"checkin_margin" doc:"Minutes a check-in may be late."`
	MaxRuntime           int             `json:"max_runtime" doc:"Minutes a started job may run."`
	FailureThreshold     int             `json:"failure_threshold"`
	RecoveryThreshold    int             `json:"recovery_threshold"`
	ConsecutiveFailures  int             `json:"consecutive_failures"`
	ConsecutiveSuccesses int             `json:"consecutive_successes"`
	LastCheckInAt        *time.Time      `json:"last_check_in_at,omitempty"`
	LastCheckInStatus    string          `json:"last_check_in_status,omitempty"`
	NextExpectedAt       *time.Time      `json:"next_expected_at,omitempty"`
	NextDueAt            *time.Time      `json:"next_due_at,omitempty"`
	Uptime               *MonitorUptime  `json:"uptime,omitempty" doc:"Uptime monitors only."`
	PingURL              string          `json:"ping_url,omitempty" doc:"Heartbeat monitors only: GET or POST it (?status=ok|error|in_progress) to check in. The URL is the secret; rotate-monitor-tokens replaces it."`
	BadgeURL             string          `json:"badge_url" doc:"Public status badge (SVG). The URL is the secret; rotate-monitor-tokens replaces it."`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
}

func (a *API) monitorOut(m *monitors.Monitor) Monitor {
	base := a.d.Config.BaseURL()
	o := Monitor{ID: m.ID, ProjectID: m.ProjectID, Slug: m.Slug, Name: m.Name, Kind: m.Kind, Status: m.Status,
		Schedule: MonitorSchedule{Type: m.Schedule.Type, Crontab: m.Schedule.Crontab, Value: m.Schedule.Value, Unit: m.Schedule.Unit},
		Timezone: m.Timezone, CheckinMargin: m.CheckinMargin, MaxRuntime: m.MaxRuntime, FailureThreshold: m.FailureThreshold,
		RecoveryThreshold: m.RecoveryThreshold, ConsecutiveFailures: m.ConsecutiveFailures,
		ConsecutiveSuccesses: m.ConsecutiveSuccesses, LastCheckInAt: tptr(m.LastCheckInAt), LastCheckInStatus: m.LastCheckInStatus,
		NextExpectedAt: tptr(m.NextExpectedAt), NextDueAt: tptr(m.NextDueAt),
		BadgeURL:  base + "/api/v1/badge/" + m.BadgeToken + ".svg",
		CreatedAt: m.CreatedAt.UTC(), UpdatedAt: m.UpdatedAt.UTC()}
	if m.Kind == monitors.KindHeartbeat && m.PingToken != "" {
		o.PingURL = base + "/api/v1/heartbeat/" + m.PingToken
	}
	if u := m.Uptime; u != nil {
		o.Uptime = &MonitorUptime{URL: u.URL, Method: u.Method, ExpectedStatus: u.ExpectedStatus,
			TimeoutMs: u.Timeout.Milliseconds(), FollowRedirects: u.FollowRedirects, LastStatusCode: m.UptimeLastResult.StatusCode,
			LastDurationMs: m.UptimeLastResult.DurationMs, LastError: m.UptimeLastResult.Error}
	}
	return o
}

// MonitorUptimeInput is the request an uptime monitor makes.
type MonitorUptimeInput struct {
	URL             string `json:"url" doc:"Absolute http(s) URL."`
	Method          string `json:"method,omitempty" enum:"GET,HEAD,POST" doc:"Default GET."`
	ExpectedStatus  int    `json:"expected_status,omitempty" minimum:"0" maximum:"599" doc:"0 or absent = any 2xx."`
	TimeoutMs       int64  `json:"timeout_ms,omitempty" minimum:"0" doc:"Default 10000; must be shorter than the interval."`
	FollowRedirects *bool  `json:"follow_redirects,omitempty"`
}

// CheckIn is one check-in of a monitor.
type CheckIn struct {
	ID         int64      `json:"id"`
	CheckInID  string     `json:"check_in_id,omitempty" doc:"The SDK's check-in id (32 hex); absent for pings and server-made rows."`
	Status     string     `json:"status" enum:"in_progress,ok,error,missed,timeout"`
	ExpectedAt *time.Time `json:"expected_at,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	DurationMs *int64     `json:"duration_ms,omitempty"`
}

// UptimeBucket is one hour of uptime results.
type UptimeBucket struct {
	Start    time.Time `json:"start"`
	Checks   int64     `json:"checks"`
	Failures int64     `json:"failures"`
	MeanMs   int64     `json:"mean_ms"`
}

type monitorsOut struct {
	Body struct {
		Monitors []Monitor `json:"monitors"`
	}
}

type monitorOutBody struct{ Body Monitor }

type monitorRefIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Monitor string `path:"monitor" doc:"Monitor slug or id"`
}

type createMonitorIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Body    struct {
		Slug              string              `json:"slug" minLength:"1" maxLength:"50" pattern:"^[a-z0-9_-]+$"`
		Name              string              `json:"name,omitempty" maxLength:"100" doc:"Default: the slug."`
		Kind              string              `json:"kind" enum:"cron,heartbeat,uptime"`
		Schedule          *MonitorSchedule    `json:"schedule,omitempty" doc:"Required for cron monitors; heartbeat defaults to every 60 minutes, uptime to every 60 seconds."`
		Timezone          string              `json:"timezone,omitempty" doc:"IANA name for crontabs; default UTC."`
		CheckinMargin     int                 `json:"checkin_margin,omitempty" minimum:"0" doc:"Minutes a check-in may be late; default 1."`
		MaxRuntime        int                 `json:"max_runtime,omitempty" minimum:"0" doc:"Minutes; default 30."`
		FailureThreshold  int                 `json:"failure_threshold,omitempty" minimum:"0" doc:"Failures before the monitor fails; default 1 (uptime 3)."`
		RecoveryThreshold int                 `json:"recovery_threshold,omitempty" minimum:"0" doc:"Successes before it recovers; default 1."`
		Uptime            *MonitorUptimeInput `json:"uptime,omitempty" doc:"Required for uptime monitors."`
	}
}

type updateMonitorIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Monitor string `path:"monitor" doc:"Monitor slug or id"`
	Body    struct {
		Slug              *string             `json:"slug,omitempty" maxLength:"50" pattern:"^[a-z0-9_-]+$"`
		Name              *string             `json:"name,omitempty" maxLength:"100"`
		Schedule          *MonitorSchedule    `json:"schedule,omitempty"`
		Timezone          *string             `json:"timezone,omitempty"`
		CheckinMargin     *int                `json:"checkin_margin,omitempty" minimum:"0"`
		MaxRuntime        *int                `json:"max_runtime,omitempty" minimum:"0"`
		FailureThreshold  *int                `json:"failure_threshold,omitempty" minimum:"0"`
		RecoveryThreshold *int                `json:"recovery_threshold,omitempty" minimum:"0"`
		Uptime            *MonitorUptimeInput `json:"uptime,omitempty" doc:"Fields given replace the stored ones."`
	}
}

type checkInsIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Monitor string `path:"monitor" doc:"Monitor slug or id"`
	Cursor  string `query:"cursor" doc:"next_cursor of the previous page."`
	Limit   int    `query:"limit" minimum:"0" maximum:"500" doc:"Page size, default 50."`
}

type checkInsOut struct {
	Body struct {
		CheckIns   []CheckIn `json:"check_ins"`
		NextCursor string    `json:"next_cursor,omitempty"`
	}
}

type uptimeHistoryIn struct {
	Project string    `path:"project" doc:"Project id or slug"`
	Monitor string    `path:"monitor" doc:"Monitor slug or id"`
	From    time.Time `query:"from" doc:"Start (RFC 3339); default 24 hours before to."`
	To      time.Time `query:"to" doc:"End, exclusive (RFC 3339); default now."`
}

type uptimeHistoryOut struct {
	Body struct {
		From          time.Time      `json:"from"`
		To            time.Time      `json:"to"`
		Buckets       []UptimeBucket `json:"buckets" doc:"Hourly results; hours without checks are absent."`
		Checks        int64          `json:"checks"`
		Failures      int64          `json:"failures"`
		UptimePercent *float64       `json:"uptime_percent,omitempty" doc:"Share of successful checks; absent without checks."`
	}
}

// ---- registration ---------------------------------------------------------------------------------------

func (a *API) registerMonitors() {
	t := tagMonitors
	mr, mw := tokens.ScopeMonitorsRead, tokens.ScopeMonitorsWrite
	const p = "/projects/{project}/monitors"
	nf := []int{http.StatusNotFound}
	reg(a, op{id: "list-monitors", method: http.MethodGet, path: p, tag: t, acc: read(mr),
		summary: "List a project's monitors", errs: nf}, a.listMonitors)
	reg(a, op{id: "get-monitor", method: http.MethodGet, path: p + "/{monitor}", tag: t, acc: read(mr),
		summary: "Get a monitor by slug or id", errs: nf}, a.getMonitor)
	reg(a, op{id: "create-monitor", method: http.MethodPost, path: p, tag: t, acc: write(mw, "monitor.create"),
		status: http.StatusCreated, summary: "Create a cron, heartbeat or uptime monitor",
		desc: "Heartbeat monitors return ping_url; every monitor returns badge_url, both built from the server url.",
		errs: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict}}, a.createMonitor)
	reg(a, op{id: "update-monitor", method: http.MethodPatch, path: p + "/{monitor}", tag: t, acc: write(mw, "monitor.update"),
		summary: "Change a monitor's settings (its kind never changes)",
		errs:    []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict}}, a.updateMonitor)
	reg(a, op{id: "pause-monitor", method: http.MethodPost, path: p + "/{monitor}/pause", tag: t, acc: write(mw, "monitor.pause"),
		summary: "Pause a monitor: no check-ins are expected and no alerts are raised", errs: nf}, a.pauseMonitor)
	reg(a, op{id: "resume-monitor", method: http.MethodPost, path: p + "/{monitor}/resume", tag: t, acc: write(mw, "monitor.resume"),
		summary: "Resume a paused or disabled monitor with fresh health", errs: nf}, a.resumeMonitor)
	reg(a, op{id: "disable-monitor", method: http.MethodPost, path: p + "/{monitor}/disable", tag: t, acc: write(mw, "monitor.disable"),
		summary: "Disable a monitor: kept for its history only", errs: nf}, a.disableMonitor)
	reg(a, op{id: "rotate-monitor-tokens", method: http.MethodPost, path: p + "/{monitor}/rotate-tokens", tag: t,
		acc: write(mw, "monitor.rotate_tokens"), summary: "Replace the badge URL and, for heartbeats, the ping URL",
		desc: "The old URLs stop working at once.", errs: nf}, a.rotateMonitorTokens)
	reg(a, op{id: "delete-monitor", method: http.MethodDelete, path: p + "/{monitor}", tag: t, acc: write(mw, "monitor.delete"),
		status: http.StatusNoContent, summary: "Delete a monitor with its check-ins and uptime results",
		desc: "Agents may never delete (D16).", errs: nf}, a.deleteMonitor)
	reg(a, op{id: "list-monitor-check-ins", method: http.MethodGet, path: p + "/{monitor}/check-ins", tag: t, acc: read(mr),
		summary: "List a monitor's check-ins, newest first", desc: "Keyset paging with next_cursor.",
		errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.listCheckIns)
	reg(a, op{id: "get-monitor-uptime", method: http.MethodGet, path: p + "/{monitor}/uptime", tag: t, acc: read(mr),
		summary: "Hourly uptime history of a monitor",
		desc:    "Results of uptime monitors in [from, to), at most 90 days.", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.getMonitorUptime)
}

// ---- helpers --------------------------------------------------------------------------------------------

// projectMonitor resolves a monitor of the project in the path by slug, then by numeric id.
func (a *API) projectMonitor(ctx context.Context, project, ref string) (*monitors.Monitor, error) {
	p, err := a.project(ctx, project)
	if err != nil {
		return nil, err
	}
	m, err := a.d.Monitors.GetBySlug(ctx, p.ID, ref)
	if err == nil {
		return m, nil
	}
	if id, perr := strconv.ParseInt(ref, 10, 64); perr == nil && id > 0 {
		if m, err = a.d.Monitors.Get(ctx, id); err == nil && m.ProjectID == p.ID {
			return m, nil
		}
	}
	return nil, a.fail(ctx, monitors.ErrNotFound)
}

func scheduleIn(s *MonitorSchedule) monitors.Schedule {
	if s == nil {
		return monitors.Schedule{}
	}
	return monitors.Schedule{Type: s.Type, Crontab: s.Crontab, Value: s.Value, Unit: s.Unit}
}

// mergeUptime applies the given fields of in onto cur (nil cur = a new request).
func mergeUptime(cur *monitors.Uptime, in *MonitorUptimeInput) *monitors.Uptime {
	if in == nil {
		return cur
	}
	u := monitors.Uptime{}
	if cur != nil {
		u = *cur
	}
	if in.URL != "" {
		u.URL = in.URL
	}
	if in.Method != "" {
		u.Method = in.Method
	}
	if in.ExpectedStatus != 0 {
		u.ExpectedStatus = in.ExpectedStatus
	}
	if in.TimeoutMs != 0 {
		u.Timeout = time.Duration(in.TimeoutMs) * time.Millisecond
	}
	if in.FollowRedirects != nil {
		u.FollowRedirects = *in.FollowRedirects
	}
	return &u
}

func (a *API) monitorBody(ctx context.Context, id int64) (*monitorOutBody, error) {
	m, err := a.d.Monitors.Get(ctx, id)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &monitorOutBody{Body: a.monitorOut(m)}, nil
}

// ---- handlers -------------------------------------------------------------------------------------------

func (a *API) listMonitors(ctx context.Context, in *projectRefIn) (*monitorsOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	ms, err := a.d.Monitors.List(ctx, p.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &monitorsOut{}
	out.Body.Monitors = make([]Monitor, 0, len(ms))
	for _, m := range ms {
		out.Body.Monitors = append(out.Body.Monitors, a.monitorOut(m))
	}
	return out, nil
}

func (a *API) getMonitor(ctx context.Context, in *monitorRefIn) (*monitorOutBody, error) {
	m, err := a.projectMonitor(ctx, in.Project, in.Monitor)
	if err != nil {
		return nil, err
	}
	return &monitorOutBody{Body: a.monitorOut(m)}, nil
}

func (a *API) createMonitor(ctx context.Context, in *createMonitorIn) (*monitorOutBody, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	b := in.Body
	m, err := a.d.Monitors.Create(ctx, callerFrom(ctx).actor(), p.ID, monitors.Input{Slug: b.Slug, Name: b.Name, Kind: b.Kind,
		Schedule: scheduleIn(b.Schedule), Timezone: b.Timezone, CheckinMargin: b.CheckinMargin, MaxRuntime: b.MaxRuntime,
		FailureThreshold: b.FailureThreshold, RecoveryThreshold: b.RecoveryThreshold, Uptime: mergeUptime(nil, b.Uptime)})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &monitorOutBody{Body: a.monitorOut(m)}, nil
}

func (a *API) updateMonitor(ctx context.Context, in *updateMonitorIn) (*monitorOutBody, error) {
	cur, err := a.projectMonitor(ctx, in.Project, in.Monitor)
	if err != nil {
		return nil, err
	}
	b := in.Body
	inp := monitors.Input{Slug: cur.Slug, Name: cur.Name, Schedule: cur.Schedule, Timezone: cur.Timezone,
		CheckinMargin: cur.CheckinMargin, MaxRuntime: cur.MaxRuntime, FailureThreshold: cur.FailureThreshold,
		RecoveryThreshold: cur.RecoveryThreshold, Uptime: cur.Uptime}
	if b.Slug != nil {
		inp.Slug = *b.Slug
	}
	if b.Name != nil {
		inp.Name = *b.Name
	}
	if b.Schedule != nil {
		inp.Schedule = scheduleIn(b.Schedule)
	}
	if b.Timezone != nil {
		inp.Timezone = *b.Timezone
	}
	if b.CheckinMargin != nil {
		inp.CheckinMargin = *b.CheckinMargin
	}
	if b.MaxRuntime != nil {
		inp.MaxRuntime = *b.MaxRuntime
	}
	if b.FailureThreshold != nil {
		inp.FailureThreshold = *b.FailureThreshold
	}
	if b.RecoveryThreshold != nil {
		inp.RecoveryThreshold = *b.RecoveryThreshold
	}
	inp.Uptime = mergeUptime(cur.Uptime, b.Uptime)
	if _, err := a.d.Monitors.Update(ctx, callerFrom(ctx).actor(), cur.ID, inp); err != nil {
		return nil, a.fail(ctx, err)
	}
	return a.monitorBody(ctx, cur.ID)
}

// setMonitorState runs Pause, Resume or Disable and returns the monitor.
func (a *API) setMonitorState(ctx context.Context, in *monitorRefIn,
	f func(context.Context, *monitors.Service, int64) (bool, error)) (*monitorOutBody, error) {
	m, err := a.projectMonitor(ctx, in.Project, in.Monitor)
	if err != nil {
		return nil, err
	}
	if _, err := f(ctx, a.d.Monitors, m.ID); err != nil {
		return nil, a.fail(ctx, err)
	}
	return a.monitorBody(ctx, m.ID)
}

func (a *API) pauseMonitor(ctx context.Context, in *monitorRefIn) (*monitorOutBody, error) {
	actor := callerFrom(ctx).actor()
	return a.setMonitorState(ctx, in, func(ctx context.Context, s *monitors.Service, id int64) (bool, error) {
		return s.Pause(ctx, actor, id)
	})
}

func (a *API) resumeMonitor(ctx context.Context, in *monitorRefIn) (*monitorOutBody, error) {
	actor := callerFrom(ctx).actor()
	return a.setMonitorState(ctx, in, func(ctx context.Context, s *monitors.Service, id int64) (bool, error) {
		return s.Resume(ctx, actor, id)
	})
}

func (a *API) disableMonitor(ctx context.Context, in *monitorRefIn) (*monitorOutBody, error) {
	actor := callerFrom(ctx).actor()
	return a.setMonitorState(ctx, in, func(ctx context.Context, s *monitors.Service, id int64) (bool, error) {
		return s.Disable(ctx, actor, id)
	})
}

func (a *API) rotateMonitorTokens(ctx context.Context, in *monitorRefIn) (*monitorOutBody, error) {
	m, err := a.projectMonitor(ctx, in.Project, in.Monitor)
	if err != nil {
		return nil, err
	}
	nm, err := a.d.Monitors.RotateTokens(ctx, callerFrom(ctx).actor(), m.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &monitorOutBody{Body: a.monitorOut(nm)}, nil
}

func (a *API) deleteMonitor(ctx context.Context, in *monitorRefIn) (*noContent, error) {
	m, err := a.projectMonitor(ctx, in.Project, in.Monitor)
	if err != nil {
		return nil, err
	}
	if err := a.d.Monitors.Delete(ctx, callerFrom(ctx).actor(), m.ID); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

// checkInCursor is "<started unix ms>:<id>" of the last row of a page, base64url without padding.
func checkInCursor(c monitors.CheckIn) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d:%d", c.StartedAt.UnixMilli(), c.ID)))
}

func parseCheckInCursor(s string) (time.Time, int64, error) {
	bad := problem(http.StatusBadRequest, "invalid_cursor", "the cursor is not valid")
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, 0, bad
	}
	ms, id, ok := strings.Cut(string(raw), ":")
	msv, e1 := strconv.ParseInt(ms, 10, 64)
	idv, e2 := strconv.ParseInt(id, 10, 64)
	if !ok || e1 != nil || e2 != nil || idv <= 0 {
		return time.Time{}, 0, bad
	}
	return time.UnixMilli(msv).UTC(), idv, nil
}

func (a *API) listCheckIns(ctx context.Context, in *checkInsIn) (*checkInsOut, error) {
	m, err := a.projectMonitor(ctx, in.Project, in.Monitor)
	if err != nil {
		return nil, err
	}
	var before time.Time
	var beforeID int64
	if in.Cursor != "" {
		if before, beforeID, err = parseCheckInCursor(in.Cursor); err != nil {
			return nil, err
		}
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	cs, err := a.d.Monitors.ListCheckIns(ctx, m.ID, before, beforeID, limit)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &checkInsOut{}
	out.Body.CheckIns = make([]CheckIn, 0, len(cs))
	for _, c := range cs {
		out.Body.CheckIns = append(out.Body.CheckIns, CheckIn{ID: c.ID, CheckInID: c.CheckInID, Status: c.Status,
			ExpectedAt: tptr(c.ExpectedAt), StartedAt: c.StartedAt.UTC(), FinishedAt: tptr(c.FinishedAt), DurationMs: c.DurationMs})
	}
	if len(cs) == limit {
		out.Body.NextCursor = checkInCursor(cs[len(cs)-1])
	}
	return out, nil
}

func (a *API) getMonitorUptime(ctx context.Context, in *uptimeHistoryIn) (*uptimeHistoryOut, error) {
	m, err := a.projectMonitor(ctx, in.Project, in.Monitor)
	if err != nil {
		return nil, err
	}
	to, from := in.To, in.From
	if to.IsZero() {
		to = a.clk.Now()
	}
	if from.IsZero() {
		from = to.Add(-24 * time.Hour)
	}
	if !from.Before(to) || to.Sub(from) > 90*24*time.Hour {
		return nil, problem(http.StatusBadRequest, "invalid_input", "from must be before to, at most 90 days apart")
	}
	bs, err := a.d.Monitors.UptimeHistory(ctx, m.ID, from, to)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &uptimeHistoryOut{}
	out.Body.From, out.Body.To = from.UTC(), to.UTC()
	out.Body.Buckets = make([]UptimeBucket, 0, len(bs))
	for _, b := range bs {
		out.Body.Buckets = append(out.Body.Buckets, UptimeBucket(b))
		out.Body.Checks += b.Checks
		out.Body.Failures += b.Failures
	}
	if out.Body.Checks > 0 {
		v := 100 * (1 - float64(out.Body.Failures)/float64(out.Body.Checks))
		out.Body.UptimePercent = &v
	}
	return out, nil
}
