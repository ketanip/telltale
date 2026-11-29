package api_test

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Shared helpers of the notification, alert, monitor and release API tests. All data is made up.

// activityRow is the newest activity_log row of an action.
type activityRow struct {
	ActorType, ActorName, Via, TrustLevel string
}

func (e *env) lastActivity(action string) activityRow {
	e.t.Helper()
	var r activityRow
	var via, trust *string
	err := e.a.DB.Read().QueryRowContext(e.ctx, `SELECT actor_type, actor_name, via, trust_level FROM activity_log
		WHERE action = ? ORDER BY id DESC LIMIT 1`, action).Scan(&r.ActorType, &r.ActorName, &via, &trust)
	if err != nil {
		e.t.Fatalf("no activity %s: %v", action, err)
	}
	if via != nil {
		r.Via = *via
	}
	if trust != nil {
		r.TrustLevel = *trust
	}
	return r
}

func (e *env) project(cookie, slug string) int64 {
	e.t.Helper()
	var cp struct{ Project struct{ ID int64 } }
	e.want(e.do("POST", "/api/v1/projects", map[string]string{"slug": slug, "name": "Made up " + slug}, req{cookie: cookie, origin: true}), 201).json(e.t, &cp)
	return cp.Project.ID
}

func (e *env) admin_(cookie string) req { return req{cookie: cookie, origin: true} }

func (e *env) webhookChannel(cookie, name string) (id int64) {
	e.t.Helper()
	var ch struct{ ID int64 }
	e.want(e.do("POST", "/api/v1/notification-channels", map[string]any{"kind": "webhook", "name": name,
		"settings": map[string]string{"url": "http://127.0.0.1:9/hook", "signing_secret": "made-up-signing-secret-1"}}, e.admin_(cookie)), 201).json(e.t, &ch)
	return ch.ID
}

func TestNotificationChannelsAndDeliveries(t *testing.T) {
	e := newEnv(t)
	c := e.admin()
	ar := e.token(c, map[string]any{"kind": "api", "name": "made-up-reader", "scopes": []string{"alerts:read"}})
	full := e.token(c, map[string]any{"kind": "agent", "name": "made-up-agent", "scopes": []string{"alerts:write"}, "trust_level": "full"})

	var kinds struct {
		Kinds []struct {
			Kind   string
			Fields []struct {
				Key    string
				Secret bool
			}
		}
	}
	e.want(e.do("GET", "/api/v1/notification-channel-kinds", nil, req{bearer: ar}), 200).json(t, &kinds)
	found := map[string]bool{}
	for _, k := range kinds.Kinds {
		found[k.Kind] = len(k.Fields) > 0
	}
	for _, k := range []string{"email", "slack", "webhook", "telegram"} {
		if !found[k] {
			t.Fatalf("kind %s missing: %+v", k, kinds)
		}
	}

	// A read-only token cannot create; a bad kind is a 400.
	body := map[string]any{"kind": "webhook", "name": "Made up hook",
		"settings": map[string]string{"url": "http://127.0.0.1:9/hook", "signing_secret": "made-up-signing-secret-1"}}
	if r := e.want(e.do("POST", "/api/v1/notification-channels", body, req{bearer: ar}), 403); r.problemCode(t) != "missing_scope" {
		t.Fatalf("code = %s", r.body)
	}
	if r := e.want(e.do("POST", "/api/v1/notification-channels", map[string]any{"kind": "pager", "name": "x", "settings": map[string]string{}}, e.admin_(c)), 400); r.problemCode(t) != "invalid_input" {
		t.Fatalf("code = %s", r.body)
	}

	// Create with a session: secrets are never returned.
	r := e.want(e.do("POST", "/api/v1/notification-channels", body, e.admin_(c)), 201)
	if strings.Contains(string(r.body), "made-up-signing-secret-1") {
		t.Fatalf("secret leaked: %s", r.body)
	}
	var ch struct {
		ID         int64
		Name       string
		Enabled    bool
		Settings   map[string]string
		SecretsSet map[string]bool `json:"secrets_set"`
	}
	r.json(t, &ch)
	if ch.Name != "Made up hook" || !ch.Enabled || !ch.SecretsSet["signing_secret"] || ch.Settings["url"] == "" || ch.Settings["signing_secret"] != "" {
		t.Fatalf("channel = %+v", ch)
	}
	if a := e.lastActivity("notification_channel.create"); a.ActorType != "user" || a.Via != "ui" {
		t.Fatalf("activity = %+v", a)
	}

	// Get / update (keep the secret by omitting it) / list, read with a read-only token.
	path := fmt.Sprintf("/api/v1/notification-channels/%d", ch.ID)
	r = e.want(e.do("PATCH", path, map[string]any{"name": "Renamed hook", "enabled": false}, e.admin_(c)), 200)
	r.json(t, &ch)
	if ch.Name != "Renamed hook" || ch.Enabled || !ch.SecretsSet["signing_secret"] {
		t.Fatalf("updated = %+v", ch)
	}
	r = e.want(e.do("GET", "/api/v1/notification-channels", nil, req{bearer: ar}), 200)
	if !strings.Contains(string(r.body), "Renamed hook") || strings.Contains(string(r.body), "made-up-signing-secret-1") {
		t.Fatalf("list = %s", r.body)
	}
	e.want(e.do("GET", path, nil, req{bearer: ar}), 200)
	if r := e.want(e.do("GET", "/api/v1/notification-channels/999", nil, req{bearer: ar}), 404); r.problemCode(t) != "not_found" {
		t.Fatalf("code = %s", r.body)
	}

	// Test send: the private target is refused, so the delivery says failed (not an API error).
	var d struct {
		ID        int64
		ChannelID int64 `json:"channel_id"`
		Status    string
		Source    string
		LastError string `json:"last_error"`
	}
	e.want(e.do("POST", path+"/test", nil, e.admin_(c)), 200).json(t, &d)
	if d.Source != "test" || d.Status != "failed" || d.ChannelID != ch.ID || d.LastError == "" {
		t.Fatalf("test delivery = %+v", d)
	}
	if a := e.lastActivity("notification_channel.test"); a.ActorType != "user" {
		t.Fatalf("activity = %+v", a)
	}
	var list struct {
		Deliveries []struct{ ID int64 }
		NextCursor string `json:"next_cursor"`
	}
	e.want(e.do("GET", fmt.Sprintf("/api/v1/notification-deliveries?channel_id=%d&status=failed&limit=1", ch.ID), nil, req{bearer: ar}), 200).json(t, &list)
	if len(list.Deliveries) != 1 || list.Deliveries[0].ID != d.ID || list.NextCursor == "" {
		t.Fatalf("deliveries = %+v", list)
	}
	e.want(e.do("GET", "/api/v1/notification-deliveries?cursor="+list.NextCursor, nil, req{bearer: ar}), 200)
	if r := e.want(e.do("GET", "/api/v1/notification-deliveries?cursor=abc", nil, req{bearer: ar}), 400); r.problemCode(t) != "invalid_cursor" {
		t.Fatalf("code = %s", r.body)
	}
	e.want(e.do("GET", fmt.Sprintf("/api/v1/notification-deliveries/%d", d.ID), nil, req{bearer: ar}), 200)
	e.want(e.do("GET", "/api/v1/notification-deliveries/99999", nil, req{bearer: ar}), 404)

	// A full-trust agent writes as the agent but may never delete.
	var ac struct{ ID int64 }
	e.want(e.do("POST", "/api/v1/notification-channels", map[string]any{"kind": "webhook", "name": "Agent hook",
		"settings": map[string]string{"url": "http://127.0.0.1:9/a", "signing_secret": "made-up-signing-secret-2"}}, req{bearer: full}), 201).json(t, &ac)
	if a := e.lastActivity("notification_channel.create"); a.ActorType != "agent" || a.ActorName != "made-up-agent" || a.Via != "api" || a.TrustLevel != "full" {
		t.Fatalf("agent activity = %+v", a)
	}
	if r := e.want(e.do("DELETE", fmt.Sprintf("/api/v1/notification-channels/%d", ac.ID), nil, req{bearer: full}), 403); r.problemCode(t) != "agent_forbidden" {
		t.Fatalf("code = %s", r.body)
	}
	e.want(e.do("DELETE", path, nil, e.admin_(c)), 204)
	if a := e.lastActivity("notification_channel.delete"); a.ActorType != "user" || a.Via != "ui" {
		t.Fatalf("activity = %+v", a)
	}
	e.want(e.do("GET", path, nil, req{bearer: ar}), 404)

	// Preferences are the person's own: session only, tokens are refused.
	var p struct {
		EmailAlerts  bool `json:"email_alerts"`
		WeeklyDigest bool `json:"weekly_digest"`
	}
	e.want(e.do("GET", "/api/v1/notification-preferences", nil, req{cookie: c}), 200).json(t, &p)
	if !p.EmailAlerts || !p.WeeklyDigest {
		t.Fatalf("defaults = %+v", p)
	}
	e.want(e.do("PATCH", "/api/v1/notification-preferences", map[string]any{"email_alerts": false}, e.admin_(c)), 200).json(t, &p)
	if p.EmailAlerts || !p.WeeklyDigest {
		t.Fatalf("prefs = %+v", p)
	}
	if r := e.want(e.do("GET", "/api/v1/notification-preferences", nil, req{bearer: ar}), 403); r.problemCode(t) != "session_required" {
		t.Fatalf("code = %s", r.body)
	}
	if a := e.lastActivity("notification_preferences.update"); a.ActorType != "user" {
		t.Fatalf("activity = %+v", a)
	}
}

func TestAlertRulesAndMutes(t *testing.T) {
	e := newEnv(t)
	c := e.admin()
	issueID := e.issue(c, "shop")
	ar := e.token(c, map[string]any{"kind": "api", "name": "made-up-reader", "scopes": []string{"alerts:read", "issues:read"}})
	full := e.token(c, map[string]any{"kind": "agent", "name": "made-up-agent", "scopes": []string{"alerts:write", "issues:read"}, "trust_level": "full"})
	ch := e.webhookChannel(c, "Rule hook")

	base := "/api/v1/projects/shop/alert-rules"
	// Needs somebody to notify.
	if r := e.want(e.do("POST", base, map[string]any{"name": "Nobody", "trigger": "issue_created"}, e.admin_(c)), 400); r.problemCode(t) != "invalid_input" {
		t.Fatalf("code = %s", r.body)
	}
	if r := e.want(e.do("POST", base, map[string]any{"name": "Made up rule", "trigger": "issue_created", "channel_ids": []int64{ch}}, req{bearer: ar}), 403); r.problemCode(t) != "missing_scope" {
		t.Fatalf("code = %s", r.body)
	}
	var rule struct {
		ID         int64
		ProjectID  int64 `json:"project_id"`
		Trigger    string
		ChannelIDs []int64 `json:"channel_ids"`
		Enabled    bool
	}
	e.want(e.do("POST", base, map[string]any{"name": "Made up rule", "trigger": "issue_created", "channel_ids": []int64{ch},
		"filters": map[string]any{"environments": []string{"production"}}}, e.admin_(c)), 201).json(t, &rule)
	if rule.ID == 0 || rule.Trigger != "issue_created" || len(rule.ChannelIDs) != 1 || !rule.Enabled {
		t.Fatalf("rule = %+v", rule)
	}
	if a := e.lastActivity("alert_rule.create"); a.ActorType != "user" || a.Via != "ui" {
		t.Fatalf("activity = %+v", a)
	}
	rp := fmt.Sprintf("%s/%d", base, rule.ID)
	var got struct {
		Name    string
		Enabled bool
		Filters struct{ Environments []string }
	}
	e.want(e.do("PATCH", rp, map[string]any{"name": "Renamed rule", "enabled": false}, e.admin_(c)), 200).json(t, &got)
	if got.Name != "Renamed rule" || got.Enabled || len(got.Filters.Environments) != 1 {
		t.Fatalf("updated = %+v", got)
	}
	e.want(e.do("GET", rp, nil, req{bearer: ar}), 200)
	var lst struct{ Rules []struct{ ID int64 } }
	e.want(e.do("GET", base, nil, req{bearer: ar}), 200).json(t, &lst)
	if len(lst.Rules) != 1 {
		t.Fatalf("list = %+v", lst)
	}
	// A rule of another project is not found through this one.
	e.project(c, "other")
	e.want(e.do("GET", fmt.Sprintf("/api/v1/projects/other/alert-rules/%d", rule.ID), nil, req{bearer: ar}), 404)

	// Test sends one delivery per channel; the rule's delivery log lists none (tests have no rule id).
	var tr struct {
		Deliveries []struct{ Source, Status string }
	}
	e.want(e.do("POST", rp+"/test", nil, e.admin_(c)), 200).json(t, &tr)
	if len(tr.Deliveries) != 1 || tr.Deliveries[0].Source != "test" {
		t.Fatalf("test = %+v", tr)
	}
	e.want(e.do("GET", rp+"/deliveries", nil, req{bearer: ar}), 200)

	// Agent: may write, never delete.
	if r := e.want(e.do("DELETE", rp, nil, req{bearer: full}), 403); r.problemCode(t) != "agent_forbidden" {
		t.Fatalf("code = %s", r.body)
	}

	// Mutes.
	mp := fmt.Sprintf("/api/v1/issues/%d/alert-mute", issueID)
	var m struct {
		Muted      bool
		MutedUntil *time.Time `json:"muted_until"`
	}
	e.want(e.do("GET", mp, nil, req{bearer: ar}), 200).json(t, &m)
	if m.Muted {
		t.Fatalf("muted at first: %+v", m)
	}
	if r := e.want(e.do("PUT", mp, map[string]any{"until": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}, req{bearer: full}), 400); r.problemCode(t) != "invalid_input" {
		t.Fatalf("code = %s", r.body)
	}
	e.want(e.do("PUT", mp, map[string]any{}, req{bearer: full}), 200).json(t, &m)
	if !m.Muted || m.MutedUntil != nil {
		t.Fatalf("open mute = %+v", m)
	}
	until := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	e.want(e.do("PUT", mp, map[string]any{"until": until}, req{bearer: full}), 200).json(t, &m)
	if !m.Muted || m.MutedUntil == nil {
		t.Fatalf("mute = %+v", m)
	}
	if a := e.lastActivity("issue.alerts_mute"); a.ActorType != "agent" || a.Via != "api" {
		t.Fatalf("agent activity = %+v", a)
	}
	e.want(e.do("DELETE", mp, nil, req{bearer: full}), 204)
	e.want(e.do("GET", mp, nil, req{bearer: ar}), 200).json(t, &m)
	if m.Muted {
		t.Fatalf("still muted: %+v", m)
	}
	e.want(e.do("GET", "/api/v1/issues/999999/alert-mute", nil, req{bearer: ar}), 404)

	e.want(e.do("DELETE", rp, nil, e.admin_(c)), 204)
	if a := e.lastActivity("alert_rule.delete"); a.ActorType != "user" {
		t.Fatalf("activity = %+v", a)
	}
	e.want(e.do("GET", rp, nil, req{bearer: ar}), 404)
}

func TestMonitorsAPI(t *testing.T) {
	e := newEnv(t)
	c := e.admin()
	e.project(c, "jobs")
	mr := e.token(c, map[string]any{"kind": "api", "name": "made-up-reader", "scopes": []string{"monitors:read"}})
	mw := e.token(c, map[string]any{"kind": "api", "name": "made-up-writer", "scopes": []string{"monitors:write"}})
	full := e.token(c, map[string]any{"kind": "agent", "name": "made-up-agent", "scopes": []string{"monitors:write"}, "trust_level": "full"})

	base := "/api/v1/projects/jobs/monitors"
	if r := e.want(e.do("POST", base, map[string]any{"slug": "nightly", "kind": "heartbeat"}, req{bearer: mr}), 403); r.problemCode(t) != "missing_scope" {
		t.Fatalf("code = %s", r.body)
	}
	if r := e.want(e.do("POST", base, map[string]any{"slug": "bad", "kind": "uptime"}, req{bearer: mw}), 400); r.problemCode(t) != "invalid_input" {
		t.Fatalf("code = %s", r.body)
	}
	var m struct {
		ID       int64
		Slug     string
		Kind     string
		Status   string
		PingURL  string `json:"ping_url"`
		BadgeURL string `json:"badge_url"`
		Schedule struct {
			Type  string
			Value int64
			Unit  string
		}
	}
	e.want(e.do("POST", base, map[string]any{"slug": "nightly", "name": "Nightly backup", "kind": "heartbeat",
		"schedule": map[string]any{"type": "interval", "value": 1, "unit": "hour"}}, req{bearer: mw}), 201).json(t, &m)
	if m.Slug != "nightly" || m.Schedule.Unit != "hour" || m.Status != "ok" ||
		!strings.HasPrefix(m.PingURL, testURL+"/api/v1/heartbeat/") || !strings.HasPrefix(m.BadgeURL, testURL+"/api/v1/badge/") || !strings.HasSuffix(m.BadgeURL, ".svg") {
		t.Fatalf("monitor = %+v", m)
	}
	if a := e.lastActivity("monitor.create"); a.ActorType != "user" || a.Via != "api" {
		t.Fatalf("activity = %+v", a)
	}
	if r := e.want(e.do("POST", base, map[string]any{"slug": "nightly", "kind": "heartbeat"}, req{bearer: mw}), 409); r.problemCode(t) != "conflict" {
		t.Fatalf("code = %s", r.body)
	}

	// The heartbeat URL works, and the check-in shows with keyset paging.
	ping := strings.TrimPrefix(m.PingURL, testURL)
	e.want(e.do("GET", ping, nil, req{}), 200)
	e.want(e.do("GET", ping+"?status=error", nil, req{}), 200)
	var ci struct {
		CheckIns []struct {
			ID     int64
			Status string
		} `json:"check_ins"`
		NextCursor string `json:"next_cursor"`
	}
	mp := base + "/nightly"
	e.want(e.do("GET", mp+"/check-ins?limit=1", nil, req{bearer: mr}), 200).json(t, &ci)
	if len(ci.CheckIns) != 1 || ci.NextCursor == "" {
		t.Fatalf("page 1 = %+v", ci)
	}
	first := ci.CheckIns[0].ID
	e.want(e.do("GET", mp+"/check-ins?limit=1&cursor="+ci.NextCursor, nil, req{bearer: mr}), 200).json(t, &ci)
	if len(ci.CheckIns) != 1 || ci.CheckIns[0].ID == first {
		t.Fatalf("page 2 = %+v", ci)
	}
	if r := e.want(e.do("GET", mp+"/check-ins?cursor=zz", nil, req{bearer: mr}), 400); r.problemCode(t) != "invalid_cursor" {
		t.Fatalf("code = %s", r.body)
	}

	// Get by id, update (partial), pause / resume / disable.
	e.want(e.do("GET", fmt.Sprintf("%s/%d", base, m.ID), nil, req{bearer: mr}), 200)
	e.want(e.do("GET", base+"/missing", nil, req{bearer: mr}), 404)
	var up struct {
		Name     string
		Schedule struct{ Value int64 }
	}
	e.want(e.do("PATCH", mp, map[string]any{"schedule": map[string]any{"type": "interval", "value": 2, "unit": "hour"}, "name": "Nightly job"}, req{bearer: mw}), 200).json(t, &up)
	if up.Name != "Nightly job" || up.Schedule.Value != 2 {
		t.Fatalf("updated = %+v", up)
	}
	for _, st := range [][2]string{{"pause", "paused"}, {"resume", "ok"}, {"disable", "disabled"}} {
		var s struct{ Status string }
		e.want(e.do("POST", mp+"/"+st[0], nil, req{bearer: mw}), 200).json(t, &s)
		if s.Status != st[1] {
			t.Fatalf("%s -> %s", st[0], s.Status)
		}
	}
	if r := e.want(e.do("POST", mp+"/pause", nil, req{bearer: mr}), 403); r.problemCode(t) != "missing_scope" {
		t.Fatalf("code = %s", r.body)
	}

	// Rotating replaces both URLs.
	var rot struct {
		PingURL  string `json:"ping_url"`
		BadgeURL string `json:"badge_url"`
	}
	e.want(e.do("POST", mp+"/resume", nil, req{bearer: mw}), 200)
	e.want(e.do("POST", mp+"/rotate-tokens", nil, req{bearer: mw}), 200).json(t, &rot)
	if rot.PingURL == m.PingURL || rot.BadgeURL == m.BadgeURL || rot.PingURL == "" {
		t.Fatalf("rotated = %+v", rot)
	}
	e.want(e.do("GET", ping, nil, req{}), 404)

	// Uptime monitor and its history.
	var um struct {
		Kind   string
		Uptime struct {
			URL       string
			Method    string
			TimeoutMs int64 `json:"timeout_ms"`
		}
		PingURL string `json:"ping_url"`
	}
	e.want(e.do("POST", base, map[string]any{"slug": "site", "kind": "uptime", "uptime": map[string]any{"url": "https://example.test/health"}}, req{bearer: mw}), 201).json(t, &um)
	if um.Uptime.URL != "https://example.test/health" || um.Uptime.Method != "GET" || um.Uptime.TimeoutMs == 0 || um.PingURL != "" {
		t.Fatalf("uptime monitor = %+v", um)
	}
	var h struct {
		Buckets       []any `json:"buckets"`
		UptimePercent *float64
	}
	e.want(e.do("GET", base+"/site/uptime", nil, req{bearer: mr}), 200).json(t, &h)
	if len(h.Buckets) != 0 || h.UptimePercent != nil {
		t.Fatalf("history = %+v", h)
	}
	if r := e.want(e.do("GET", base+"/site/uptime?from=2030-01-02T00:00:00Z&to=2030-01-01T00:00:00Z", nil, req{bearer: mr}), 400); r.problemCode(t) != "invalid_input" {
		t.Fatalf("code = %s", r.body)
	}

	// Agents may never delete; a person's token may.
	if r := e.want(e.do("DELETE", mp, nil, req{bearer: full}), 403); r.problemCode(t) != "agent_forbidden" {
		t.Fatalf("code = %s", r.body)
	}
	e.want(e.do("POST", mp+"/pause", nil, req{bearer: full}), 200)
	if a := e.lastActivity("monitor.pause"); a.ActorType != "agent" || a.ActorName != "made-up-agent" || a.Via != "api" {
		t.Fatalf("agent activity = %+v", a)
	}
	e.want(e.do("DELETE", mp, nil, req{bearer: mw, header: map[string]string{"X-Telltale-Via": "cli"}}), 204)
	if a := e.lastActivity("monitor.delete"); a.ActorType != "user" || a.Via != "cli" {
		t.Fatalf("activity = %+v", a)
	}
	e.want(e.do("GET", mp, nil, req{bearer: mr}), 404)
}

func TestReleasesAPI(t *testing.T) {
	e := newEnv(t)
	c := e.admin()
	pid := e.project(c, "web")
	pr := e.token(c, map[string]any{"kind": "api", "name": "made-up-reader", "scopes": []string{"projects:read"}})
	pw := e.token(c, map[string]any{"kind": "api", "name": "made-up-writer", "scopes": []string{"projects:write"}})
	ro := e.token(c, map[string]any{"kind": "agent", "name": "made-up-viewer", "scopes": []string{"projects:write"}, "trust_level": "read_only"})

	sys := systemActor()
	for _, v := range []string{"1.0.0", "1.1.0"} {
		if _, _, err := e.a.Releases.UpsertRelease(e.ctx, sys, nil, releaseInput(v, pid)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.a.Releases.CreateDeploy(e.ctx, sys, nil, deployInput("1.1.0", "production")); err != nil {
		t.Fatal(err)
	}

	var rl struct {
		Releases []struct {
			Version     string
			DeployCount int64 `json:"deploy_count"`
		}
		NextCursor string `json:"next_cursor"`
	}
	e.want(e.do("GET", "/api/v1/projects/web/releases?limit=1", nil, req{bearer: pr}), 200).json(t, &rl)
	if len(rl.Releases) != 1 || rl.Releases[0].Version != "1.1.0" || rl.Releases[0].DeployCount != 1 || rl.NextCursor == "" {
		t.Fatalf("page 1 = %+v", rl)
	}
	e.want(e.do("GET", "/api/v1/projects/web/releases?limit=1&cursor="+rl.NextCursor, nil, req{bearer: pr}), 200).json(t, &rl)
	if len(rl.Releases) != 1 || rl.Releases[0].Version != "1.0.0" {
		t.Fatalf("page 2 = %+v", rl)
	}
	e.want(e.do("GET", "/api/v1/releases?query=1.1", nil, req{bearer: pr}), 200)

	var rel struct {
		Version    string
		LastDeploy struct{ Environment string } `json:"last_deploy"`
		Health     struct{ Sessions int64 }
	}
	e.want(e.do("GET", "/api/v1/projects/web/releases/1.1.0", nil, req{bearer: pr}), 200).json(t, &rel)
	if rel.Version != "1.1.0" || rel.LastDeploy.Environment != "production" {
		t.Fatalf("release = %+v", rel)
	}
	e.want(e.do("GET", "/api/v1/projects/web/releases/9.9.9", nil, req{bearer: pr}), 404)
	var dl struct {
		Deploys []struct{ Environment string }
	}
	e.want(e.do("GET", "/api/v1/projects/web/releases/1.1.0/deploys", nil, req{bearer: pr}), 200).json(t, &dl)
	if len(dl.Deploys) != 1 || dl.Deploys[0].Environment != "production" {
		t.Fatalf("deploys = %+v", dl)
	}

	var rh struct {
		Totals struct{ Sessions int64 }
		Series []any
	}
	e.want(e.do("GET", "/api/v1/projects/web/release-health?release=1.1.0", nil, req{bearer: pr}), 200).json(t, &rh)
	if rh.Totals.Sessions != 0 || rh.Series == nil {
		t.Fatalf("health = %+v", rh)
	}
	if r := e.want(e.do("GET", "/api/v1/projects/web/release-health?from=2030-01-02T00:00:00Z&to=2030-01-01T00:00:00Z", nil, req{bearer: pr}), 400); r.problemCode(t) != "invalid_input" {
		t.Fatalf("code = %s", r.body)
	}

	// Environments: hide / unhide with a write token; a read-only token and a read-only agent cannot.
	var envs struct {
		Environments []struct {
			Name   string
			Hidden bool
		}
	}
	e.want(e.do("GET", "/api/v1/projects/web/environments", nil, req{bearer: pr}), 200).json(t, &envs)
	if len(envs.Environments) != 1 || envs.Environments[0].Name != "production" || envs.Environments[0].Hidden {
		t.Fatalf("environments = %+v", envs)
	}
	if r := e.want(e.do("POST", "/api/v1/projects/web/environments/production/hide", nil, req{bearer: pr}), 403); r.problemCode(t) != "missing_scope" {
		t.Fatalf("code = %s", r.body)
	}
	if r := e.want(e.do("POST", "/api/v1/projects/web/environments/production/hide", nil, req{bearer: ro}), 403); r.problemCode(t) != "read_only" {
		t.Fatalf("code = %s", r.body)
	}
	var one struct{ Hidden bool }
	e.want(e.do("POST", "/api/v1/projects/web/environments/production/hide", nil, req{bearer: pw}), 200).json(t, &one)
	if !one.Hidden {
		t.Fatalf("hide = %+v", one)
	}
	if a := e.lastActivity("environment.hide"); a.ActorType != "user" || a.Via != "api" {
		t.Fatalf("activity = %+v", a)
	}
	e.want(e.do("POST", "/api/v1/projects/web/environments/production/unhide", nil, req{bearer: pw}), 200).json(t, &one)
	if one.Hidden {
		t.Fatalf("unhide = %+v", one)
	}
	e.want(e.do("POST", "/api/v1/projects/web/environments/nope/hide", nil, req{bearer: pw}), 404)
}
