package api

import (
	"context"
	"net/http"
	"time"

	"github.com/ketanip/telltale/internal/modules/alerts"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
)

// AlertFilters narrow an alert rule: every non-empty filter must match, any value of one filter matches.
type AlertFilters struct {
	Environments []string          `json:"environments,omitempty"`
	Levels       []string          `json:"levels,omitempty" doc:"fatal, error, warning, info, debug."`
	Releases     []string          `json:"releases,omitempty"`
	Tags         map[string]string `json:"tags,omitempty"`
}

// AlertTriggerConfig holds the parameters of the frequency and user_count triggers.
type AlertTriggerConfig struct {
	Threshold     int64 `json:"threshold,omitempty" doc:"Events (frequency) or users (user_count) needed to fire."`
	WindowSeconds int64 `json:"window_seconds,omitempty" doc:"frequency only: 3600 to 2592000."`
}

// AlertRule is an alert rule of a project.
type AlertRule struct {
	ID                   int64              `json:"id"`
	ProjectID            int64              `json:"project_id"`
	Name                 string             `json:"name"`
	Trigger              string             `json:"trigger" doc:"issue_created, issue_regressed, issue_unsnoozed, frequency, user_count, monitor_missed, monitor_failed or monitor_recovered."`
	Config               AlertTriggerConfig `json:"config"`
	Filters              AlertFilters       `json:"filters"`
	ChannelIDs           []int64            `json:"channel_ids"`
	EscalationChannelIDs []int64            `json:"escalation_channel_ids"`
	NotifyAssignee       bool               `json:"notify_assignee"`
	NotifyWatchers       bool               `json:"notify_watchers"`
	NotifyOwners         bool               `json:"notify_owners"`
	ThrottleSeconds      *int               `json:"throttle_seconds,omitempty" doc:"Absent = the organisation's alert throttle."`
	EscalateAfterSeconds *int               `json:"escalate_after_seconds,omitempty" doc:"Absent = no escalation."`
	Enabled              bool               `json:"enabled"`
	CreatedAt            time.Time          `json:"created_at"`
	UpdatedAt            time.Time          `json:"updated_at"`
}

func idList(in []int64) []int64 {
	if in == nil {
		return []int64{}
	}
	return in
}

func ruleToOut(r alerts.Rule) AlertRule {
	return AlertRule{ID: r.ID, ProjectID: r.ProjectID, Name: r.Name, Trigger: r.Trigger,
		Config:  AlertTriggerConfig{Threshold: r.Config.Threshold, WindowSeconds: r.Config.WindowSeconds},
		Filters: AlertFilters(r.Filters), ChannelIDs: idList(r.ChannelIDs), EscalationChannelIDs: idList(r.EscalationChannelIDs),
		NotifyAssignee: r.NotifyAssignee, NotifyWatchers: r.NotifyWatchers, NotifyOwners: r.NotifyOwners,
		ThrottleSeconds: r.ThrottleSeconds, EscalateAfterSeconds: r.EscalateAfterSeconds, Enabled: r.Enabled,
		CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC()}
}

// AlertMute is an issue's alert mute state.
type AlertMute struct {
	Muted      bool       `json:"muted"`
	MutedUntil *time.Time `json:"muted_until,omitempty" doc:"Absent while muted until unmuted."`
	CreatedAt  *time.Time `json:"created_at,omitempty"`
}

type alertRuleRefIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	RuleID  int64  `path:"rule_id"`
}

type alertRulesOut struct {
	Body struct {
		Rules []AlertRule `json:"rules"`
	}
}

type alertRuleOutBody struct{ Body AlertRule }

type createAlertRuleIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Body    struct {
		Name                 string             `json:"name" minLength:"1" maxLength:"100"`
		Trigger              string             `json:"trigger"`
		Config               AlertTriggerConfig `json:"config,omitempty"`
		Filters              AlertFilters       `json:"filters,omitempty"`
		ChannelIDs           []int64            `json:"channel_ids,omitempty" doc:"Notification channels to notify (see list-channels)."`
		EscalationChannelIDs []int64            `json:"escalation_channel_ids,omitempty"`
		NotifyAssignee       bool               `json:"notify_assignee,omitempty"`
		NotifyWatchers       bool               `json:"notify_watchers,omitempty"`
		NotifyOwners         bool               `json:"notify_owners,omitempty"`
		ThrottleSeconds      *int               `json:"throttle_seconds,omitempty" minimum:"0"`
		EscalateAfterSeconds *int               `json:"escalate_after_seconds,omitempty" minimum:"60"`
		Disabled             bool               `json:"disabled,omitempty"`
	}
}

type updateAlertRuleIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	RuleID  int64  `path:"rule_id"`
	Body    struct {
		Name                 *string             `json:"name,omitempty" maxLength:"100"`
		Config               *AlertTriggerConfig `json:"config,omitempty"`
		Filters              *AlertFilters       `json:"filters,omitempty" doc:"Replaces all filters."`
		ChannelIDs           *[]int64            `json:"channel_ids,omitempty" doc:"Replaces the list."`
		EscalationChannelIDs *[]int64            `json:"escalation_channel_ids,omitempty" doc:"Replaces the list."`
		NotifyAssignee       *bool               `json:"notify_assignee,omitempty"`
		NotifyWatchers       *bool               `json:"notify_watchers,omitempty"`
		NotifyOwners         *bool               `json:"notify_owners,omitempty"`
		ThrottleSeconds      *int                `json:"throttle_seconds,omitempty" minimum:"0"`
		ClearThrottle        bool                `json:"clear_throttle,omitempty" doc:"Use the organisation's throttle again."`
		EscalateAfterSeconds *int                `json:"escalate_after_seconds,omitempty" minimum:"60"`
		ClearEscalation      bool                `json:"clear_escalation,omitempty"`
		Enabled              *bool               `json:"enabled,omitempty"`
	}
}

type testAlertRuleOut struct {
	Body struct {
		Deliveries []Delivery `json:"deliveries" doc:"One per notify channel; people are not e-mailed by a test."`
	}
}

type ruleDeliveriesIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	RuleID  int64  `path:"rule_id"`
	Cursor  string `query:"cursor" doc:"next_cursor of the previous page."`
	Limit   int    `query:"limit" minimum:"0" maximum:"200" doc:"Page size, default 50."`
}

type muteIssueIn struct {
	Issue string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Body  struct {
		Until *time.Time `json:"until,omitempty" doc:"Mute until this time (in the future); absent = until unmuted."`
	}
}

type alertMuteOut struct{ Body AlertMute }

// ---- registration ---------------------------------------------------------------------------------------

func (a *API) registerAlerts() {
	t := tagAlerts
	ar, aw := tokens.ScopeAlertsRead, tokens.ScopeAlertsWrite
	reg(a, op{id: "list-alert-rules", method: http.MethodGet, path: "/projects/{project}/alert-rules", tag: t, acc: read(ar),
		summary: "List a project's alert rules", errs: []int{http.StatusNotFound}}, a.listAlertRules)
	reg(a, op{id: "get-alert-rule", method: http.MethodGet, path: "/projects/{project}/alert-rules/{rule_id}", tag: t, acc: read(ar),
		summary: "Get an alert rule", errs: []int{http.StatusNotFound}}, a.getAlertRule)
	reg(a, op{id: "create-alert-rule", method: http.MethodPost, path: "/projects/{project}/alert-rules", tag: t,
		acc: adminWrite(aw, "alert_rule.create"), status: http.StatusCreated, summary: "Create an alert rule",
		desc: "A rule needs a channel or people to notify. frequency needs threshold and window_seconds; user_count needs threshold.",
		errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.createAlertRule)
	reg(a, op{id: "update-alert-rule", method: http.MethodPatch, path: "/projects/{project}/alert-rules/{rule_id}", tag: t,
		acc: adminWrite(aw, "alert_rule.update"), summary: "Change an alert rule (its trigger and project never change)",
		errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.updateAlertRule)
	reg(a, op{id: "delete-alert-rule", method: http.MethodDelete, path: "/projects/{project}/alert-rules/{rule_id}", tag: t,
		acc: adminWrite(aw, "alert_rule.delete"), status: http.StatusNoContent, summary: "Delete an alert rule",
		desc: "Agents may never delete (D16).", errs: []int{http.StatusNotFound}}, a.deleteAlertRule)
	reg(a, op{id: "test-alert-rule", method: http.MethodPost, path: "/projects/{project}/alert-rules/{rule_id}/test", tag: t,
		acc: adminWrite(aw, "alert_rule.test"), summary: "Send a test message to every channel of a rule",
		errs: []int{http.StatusNotFound}}, a.testAlertRule)
	reg(a, op{id: "list-alert-rule-deliveries", method: http.MethodGet, path: "/projects/{project}/alert-rules/{rule_id}/deliveries", tag: t,
		acc: read(ar), summary: "List the delivery log of a rule, newest first", desc: "Keyset paging with next_cursor.",
		errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.listRuleDeliveries)
	reg(a, op{id: "get-issue-alert-mute", method: http.MethodGet, path: "/issues/{issue}/alert-mute", tag: t, acc: read(ar),
		summary: "Whether an issue's alerts are muted", errs: []int{http.StatusNotFound}}, a.getIssueMute)
	reg(a, op{id: "mute-issue-alerts", method: http.MethodPut, path: "/issues/{issue}/alert-mute", tag: t,
		acc: write(aw, "issue.alerts_mute"), summary: "Stop all alerts and escalations of an issue until a time or until unmuted (send {} for no end)",
		errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.muteIssue)
	reg(a, op{id: "unmute-issue-alerts", method: http.MethodDelete, path: "/issues/{issue}/alert-mute", tag: t,
		acc: write(aw, "issue.alerts_unmute"), status: http.StatusNoContent, summary: "Lift an issue's alert mute",
		errs: []int{http.StatusNotFound}}, a.unmuteIssue)
}

// ---- handlers -------------------------------------------------------------------------------------------

// projectAlertRule loads a rule and checks it belongs to the project in the path.
func (a *API) projectAlertRule(ctx context.Context, project string, ruleID int64) (alerts.Rule, error) {
	p, err := a.project(ctx, project)
	if err != nil {
		return alerts.Rule{}, err
	}
	r, err := a.d.Alerts.GetRule(ctx, ruleID)
	if err != nil {
		return r, a.fail(ctx, err)
	}
	if r.ProjectID != p.ID {
		return r, problem(http.StatusNotFound, "not_found", "no such alert rule in this project")
	}
	return r, nil
}

func (a *API) listAlertRules(ctx context.Context, in *projectRefIn) (*alertRulesOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	rs, err := a.d.Alerts.ListRules(ctx, p.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &alertRulesOut{}
	out.Body.Rules = make([]AlertRule, 0, len(rs))
	for _, r := range rs {
		out.Body.Rules = append(out.Body.Rules, ruleToOut(r))
	}
	return out, nil
}

func (a *API) getAlertRule(ctx context.Context, in *alertRuleRefIn) (*alertRuleOutBody, error) {
	r, err := a.projectAlertRule(ctx, in.Project, in.RuleID)
	if err != nil {
		return nil, err
	}
	return &alertRuleOutBody{Body: ruleToOut(r)}, nil
}

func (a *API) createAlertRule(ctx context.Context, in *createAlertRuleIn) (*alertRuleOutBody, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	b := in.Body
	r, err := a.d.Alerts.CreateRule(ctx, callerFrom(ctx).actor(), alerts.RuleInput{ProjectID: p.ID, Name: b.Name, Trigger: b.Trigger,
		Config:  alerts.TriggerConfig{Threshold: b.Config.Threshold, WindowSeconds: b.Config.WindowSeconds},
		Filters: alerts.Filters(b.Filters), ChannelIDs: b.ChannelIDs, EscalationChannelIDs: b.EscalationChannelIDs,
		NotifyAssignee: b.NotifyAssignee, NotifyWatchers: b.NotifyWatchers, NotifyOwners: b.NotifyOwners,
		ThrottleSeconds: b.ThrottleSeconds, EscalateAfterSeconds: b.EscalateAfterSeconds, Disabled: b.Disabled})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &alertRuleOutBody{Body: ruleToOut(r)}, nil
}

func (a *API) updateAlertRule(ctx context.Context, in *updateAlertRuleIn) (*alertRuleOutBody, error) {
	if _, err := a.projectAlertRule(ctx, in.Project, in.RuleID); err != nil {
		return nil, err
	}
	b := in.Body
	up := alerts.RuleUpdate{Name: b.Name, ChannelIDs: b.ChannelIDs, EscalationChannelIDs: b.EscalationChannelIDs,
		NotifyAssignee: b.NotifyAssignee, NotifyWatchers: b.NotifyWatchers, NotifyOwners: b.NotifyOwners,
		ThrottleSeconds: b.ThrottleSeconds, ClearThrottle: b.ClearThrottle,
		EscalateAfterSeconds: b.EscalateAfterSeconds, ClearEscalation: b.ClearEscalation, Enabled: b.Enabled}
	if b.Config != nil {
		up.Config = &alerts.TriggerConfig{Threshold: b.Config.Threshold, WindowSeconds: b.Config.WindowSeconds}
	}
	if b.Filters != nil {
		f := alerts.Filters(*b.Filters)
		up.Filters = &f
	}
	r, err := a.d.Alerts.UpdateRule(ctx, callerFrom(ctx).actor(), in.RuleID, up)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &alertRuleOutBody{Body: ruleToOut(r)}, nil
}

func (a *API) deleteAlertRule(ctx context.Context, in *alertRuleRefIn) (*noContent, error) {
	if _, err := a.projectAlertRule(ctx, in.Project, in.RuleID); err != nil {
		return nil, err
	}
	if err := a.d.Alerts.DeleteRule(ctx, callerFrom(ctx).actor(), in.RuleID); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) testAlertRule(ctx context.Context, in *alertRuleRefIn) (*testAlertRuleOut, error) {
	if _, err := a.projectAlertRule(ctx, in.Project, in.RuleID); err != nil {
		return nil, err
	}
	ds, err := a.d.Alerts.TestRule(ctx, callerFrom(ctx).actor(), in.RuleID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &testAlertRuleOut{}
	out.Body.Deliveries, _ = deliveryPage(ds, 0)
	return out, nil
}

func (a *API) listRuleDeliveries(ctx context.Context, in *ruleDeliveriesIn) (*deliveriesOut, error) {
	if _, err := a.projectAlertRule(ctx, in.Project, in.RuleID); err != nil {
		return nil, err
	}
	before, err := cursorID(in.Cursor)
	if err != nil {
		return nil, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	ds, err := a.d.Alerts.ListDeliveries(ctx, in.RuleID, before, limit)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &deliveriesOut{}
	out.Body.Deliveries, out.Body.NextCursor = deliveryPage(ds, limit)
	return out, nil
}

func (a *API) getIssueMute(ctx context.Context, in *issueRefIn) (*alertMuteOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	m, err := a.d.Alerts.GetMute(ctx, id)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &alertMuteOut{Body: muteOut(m)}, nil
}

func muteOut(m *alerts.Mute) AlertMute {
	if m == nil {
		return AlertMute{}
	}
	c := m.CreatedAt.UTC()
	return AlertMute{Muted: true, MutedUntil: tptr(m.MutedUntil), CreatedAt: &c}
}

func (a *API) muteIssue(ctx context.Context, in *muteIssueIn) (*alertMuteOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	if err := a.d.Alerts.MuteIssue(ctx, callerFrom(ctx).actor(), id, in.Body.Until); err != nil {
		return nil, a.fail(ctx, err)
	}
	m, err := a.d.Alerts.GetMute(ctx, id)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &alertMuteOut{Body: muteOut(m)}, nil
}

func (a *API) unmuteIssue(ctx context.Context, in *issueRefIn) (*noContent, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	if err := a.d.Alerts.UnmuteIssue(ctx, callerFrom(ctx).actor(), id); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}
