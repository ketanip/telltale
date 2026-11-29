package api

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/modules/notifications"
)

// ---- models ---------------------------------------------------------------------------------------------

// ChannelField is one field of a channel kind's settings form.
type ChannelField struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Type        string `json:"type" enum:"text,url,emails"`
	Required    bool   `json:"required"`
	Secret      bool   `json:"secret" doc:"Encrypted at rest and write-only: the API only reports whether it is set."`
	Help        string `json:"help,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
	MaxLength   int    `json:"max_length,omitempty"`
}

// ChannelKind describes one kind of notification channel and its settings.
type ChannelKind struct {
	Kind        string         `json:"kind" doc:"email, slack, webhook or telegram."`
	Label       string         `json:"label"`
	Description string         `json:"description"`
	Fields      []ChannelField `json:"fields"`
}

// Channel is a notification channel. Secret settings are never returned: secrets_set says which are set.
type Channel struct {
	ID         int64             `json:"id"`
	Kind       string            `json:"kind"`
	Name       string            `json:"name"`
	Enabled    bool              `json:"enabled"`
	Settings   map[string]string `json:"settings" doc:"The non-secret settings by field key."`
	SecretsSet map[string]bool   `json:"secrets_set" doc:"Secret field key to whether a value is stored; the values are write-only."`
	CreatedAt  time.Time         `json:"created_at"`
	UpdatedAt  time.Time         `json:"updated_at"`
}

// Delivery is one row of the notification delivery log.
type Delivery struct {
	ID            int64      `json:"id"`
	ChannelID     int64      `json:"channel_id,omitempty" doc:"Absent for a person's e-mail."`
	UserID        int64      `json:"user_id,omitempty" doc:"Absent for a channel."`
	Kind          string     `json:"kind"`
	Source        string     `json:"source" enum:"alert,escalation,test,digest"`
	RuleID        int64      `json:"rule_id,omitempty"`
	SubjectType   string     `json:"subject_type,omitempty" enum:"issue,monitor"`
	SubjectID     int64      `json:"subject_id,omitempty"`
	Event         string     `json:"event,omitempty"`
	Title         string     `json:"title,omitempty"`
	Status        string     `json:"status" enum:"pending,delivered,failed,skipped"`
	Attempts      int        `json:"attempts"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	ResponseCode  int        `json:"response_code,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	DeliveredAt   *time.Time `json:"delivered_at,omitempty"`
}

func deliveryOut(d notifications.Delivery) Delivery {
	return Delivery{ID: d.ID, ChannelID: d.ChannelID, UserID: d.UserID, Kind: d.Kind, Source: d.Source, RuleID: d.RuleID,
		SubjectType: d.SubjectType, SubjectID: d.SubjectID, Event: d.Event, Title: d.Title, Status: d.Status,
		Attempts: d.Attempts, NextAttemptAt: tptr(d.NextAttempt), ResponseCode: d.ResponseCode, LastError: d.LastError,
		CreatedAt: d.CreatedAt.UTC(), UpdatedAt: d.UpdatedAt.UTC(), DeliveredAt: tptr(d.DeliveredAt)}
}

// deliveryPage turns a service page into a response body with a keyset cursor (the last id).
func deliveryPage(ds []notifications.Delivery, limit int) ([]Delivery, string) {
	out := make([]Delivery, 0, len(ds))
	for _, d := range ds {
		out = append(out, deliveryOut(d))
	}
	next := ""
	if limit > 0 && len(ds) == limit {
		next = strconv.FormatInt(ds[len(ds)-1].ID, 10)
	}
	return out, next
}

func channelOut(c notifications.Channel) Channel {
	s, sec := c.Settings, c.SecretsSet
	if s == nil {
		s = map[string]string{}
	}
	if sec == nil {
		sec = map[string]bool{}
	}
	return Channel{ID: c.ID, Kind: c.Kind, Name: c.Name, Enabled: c.Enabled, Settings: s, SecretsSet: sec,
		CreatedAt: c.CreatedAt.UTC(), UpdatedAt: c.UpdatedAt.UTC()}
}

// NotificationPreferences are the signed-in person's notification settings.
type NotificationPreferences struct {
	EmailAlerts  bool       `json:"email_alerts" doc:"E-mail me alerts about issues I am assigned to, watch or own."`
	WeeklyDigest bool       `json:"weekly_digest" doc:"Send me the weekly summary."`
	LastDigestAt *time.Time `json:"last_digest_at,omitempty"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty" doc:"Absent while the defaults (both on) were never saved."`
}

func prefsOut(p notifications.Preferences) NotificationPreferences {
	o := NotificationPreferences{EmailAlerts: p.EmailAlerts, WeeklyDigest: p.WeeklyDigest, LastDigestAt: tptr(p.LastDigestAt)}
	if !p.UpdatedAt.IsZero() {
		t := p.UpdatedAt.UTC()
		o.UpdatedAt = &t
	}
	return o
}

// ---- inputs and outputs -----------------------------------------------------------------------------------

type channelKindsOut struct {
	Body struct {
		Kinds []ChannelKind `json:"kinds"`
	}
}

type channelsOut struct {
	Body struct {
		Channels []Channel `json:"channels"`
	}
}

type channelOutBody struct{ Body Channel }

type channelRefIn struct {
	ChannelID int64 `path:"channel_id"`
}

type createChannelIn struct {
	Body struct {
		Kind     string            `json:"kind" doc:"A kind from list-channel-kinds."`
		Name     string            `json:"name" minLength:"1" maxLength:"100"`
		Settings map[string]string `json:"settings" doc:"Every field of the kind's schema by key; secrets in plain text (stored encrypted, never returned)."`
		Disabled bool              `json:"disabled,omitempty"`
	}
}

type updateChannelIn struct {
	ChannelID int64 `path:"channel_id"`
	Body      struct {
		Name     *string           `json:"name,omitempty" maxLength:"100"`
		Enabled  *bool             `json:"enabled,omitempty"`
		Settings map[string]string `json:"settings,omitempty" doc:"A missing key keeps the stored value (secrets included); \"\" clears it; any other value replaces it."`
	}
}

type deliveryOutBody struct{ Body Delivery }

type deliveryRefIn struct {
	DeliveryID int64 `path:"delivery_id"`
}

type listDeliveriesIn struct {
	ChannelID int64  `query:"channel_id" doc:"Only this channel."`
	RuleID    int64  `query:"rule_id" doc:"Only deliveries caused by this alert rule."`
	Status    string `query:"status" enum:"pending,delivered,failed,skipped" doc:"Only this status."`
	Cursor    string `query:"cursor" doc:"next_cursor of the previous page."`
	Limit     int    `query:"limit" minimum:"0" maximum:"200" doc:"Page size, default 50."`
}

type deliveriesOut struct {
	Body struct {
		Deliveries []Delivery `json:"deliveries"`
		NextCursor string     `json:"next_cursor,omitempty"`
	}
}

type updatePrefsIn struct {
	Body struct {
		EmailAlerts  *bool `json:"email_alerts,omitempty"`
		WeeklyDigest *bool `json:"weekly_digest,omitempty"`
	}
}

type prefsOutBody struct{ Body NotificationPreferences }

// ---- registration ---------------------------------------------------------------------------------------

func (a *API) registerNotifications() {
	t := tagNotifications
	ar, aw := tokens.ScopeAlertsRead, tokens.ScopeAlertsWrite
	reg(a, op{id: "list-channel-kinds", method: http.MethodGet, path: "/notification-channel-kinds", tag: t, acc: read(ar),
		summary: "List the kinds of notification channel with their settings schemas",
		desc:    "Each kind lists its fields (key, type, required, secret). Use it to build a create-channel request."}, a.listChannelKinds)
	reg(a, op{id: "list-channels", method: http.MethodGet, path: "/notification-channels", tag: t, acc: read(ar),
		summary: "List notification channels",
		desc:    "Secret settings are never returned; secrets_set says which are stored."}, a.listChannels)
	reg(a, op{id: "get-channel", method: http.MethodGet, path: "/notification-channels/{channel_id}", tag: t, acc: read(ar),
		summary: "Get a notification channel", errs: []int{http.StatusNotFound}}, a.getChannel)
	reg(a, op{id: "create-channel", method: http.MethodPost, path: "/notification-channels", tag: t, acc: adminWrite(aw, "channel.create"),
		status: http.StatusCreated, summary: "Create a notification channel",
		errs: []int{http.StatusBadRequest, http.StatusConflict}}, a.createChannel)
	reg(a, op{id: "update-channel", method: http.MethodPatch, path: "/notification-channels/{channel_id}", tag: t,
		acc: adminWrite(aw, "channel.update"), summary: "Rename, enable or disable a channel, or change its settings",
		errs: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict}}, a.updateChannel)
	reg(a, op{id: "delete-channel", method: http.MethodDelete, path: "/notification-channels/{channel_id}", tag: t,
		acc: adminWrite(aw, "channel.delete"), status: http.StatusNoContent,
		summary: "Delete a channel, its deliveries and its place in alert rules",
		desc:    "Agents may never delete (D16).", errs: []int{http.StatusNotFound}}, a.deleteChannel)
	reg(a, op{id: "send-channel-test", method: http.MethodPost, path: "/notification-channels/{channel_id}/test", tag: t,
		acc: adminWrite(aw, "channel.test"), summary: "Send a test message through a channel now",
		desc: "Not queued and not retried. A failed send is not an API error: the returned delivery has status failed and last_error.",
		errs: []int{http.StatusNotFound}}, a.sendChannelTest)
	reg(a, op{id: "list-notification-deliveries", method: http.MethodGet, path: "/notification-deliveries", tag: t, acc: read(ar),
		summary: "List the delivery log, newest first", desc: "Keyset paging with next_cursor.",
		errs: []int{http.StatusBadRequest}}, a.listDeliveries)
	reg(a, op{id: "get-notification-delivery", method: http.MethodGet, path: "/notification-deliveries/{delivery_id}", tag: t, acc: read(ar),
		summary: "Get one delivery", errs: []int{http.StatusNotFound}}, a.getDelivery)
	reg(a, op{id: "get-notification-preferences", method: http.MethodGet, path: "/notification-preferences", tag: t, acc: sessionOnly(),
		summary: "Get my notification preferences", desc: "Personal settings belong to the person: session only."}, a.getPrefs)
	reg(a, op{id: "update-notification-preferences", method: http.MethodPatch, path: "/notification-preferences", tag: t, acc: sessionOnly(),
		summary: "Change my notification preferences", desc: "Personal settings belong to the person: session only."}, a.updatePrefs)
}

// ---- handlers -------------------------------------------------------------------------------------------

func (a *API) listChannelKinds(ctx context.Context, _ *struct{}) (*channelKindsOut, error) {
	out := &channelKindsOut{}
	schemas := a.d.Notifications.Schemas()
	out.Body.Kinds = make([]ChannelKind, 0, len(schemas))
	for _, s := range schemas {
		k := ChannelKind{Kind: s.Kind, Label: s.Label, Description: s.Description, Fields: make([]ChannelField, 0, len(s.Fields))}
		for _, f := range s.Fields {
			k.Fields = append(k.Fields, ChannelField{Key: f.Key, Label: f.Label, Type: string(f.Type), Required: f.Required,
				Secret: f.Secret, Help: f.Help, Placeholder: f.Placeholder, MaxLength: f.MaxLength})
		}
		out.Body.Kinds = append(out.Body.Kinds, k)
	}
	return out, nil
}

func (a *API) listChannels(ctx context.Context, _ *struct{}) (*channelsOut, error) {
	cs, err := a.d.Notifications.ListChannels(ctx)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &channelsOut{}
	out.Body.Channels = make([]Channel, 0, len(cs))
	for _, c := range cs {
		out.Body.Channels = append(out.Body.Channels, channelOut(c))
	}
	return out, nil
}

func (a *API) getChannel(ctx context.Context, in *channelRefIn) (*channelOutBody, error) {
	c, err := a.d.Notifications.GetChannel(ctx, in.ChannelID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &channelOutBody{Body: channelOut(c)}, nil
}

func (a *API) createChannel(ctx context.Context, in *createChannelIn) (*channelOutBody, error) {
	b := in.Body
	c, err := a.d.Notifications.CreateChannel(ctx, callerFrom(ctx).actor(), notifications.NewChannel{
		Kind: b.Kind, Name: b.Name, Settings: b.Settings, Disabled: b.Disabled})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &channelOutBody{Body: channelOut(c)}, nil
}

func (a *API) updateChannel(ctx context.Context, in *updateChannelIn) (*channelOutBody, error) {
	b := in.Body
	c, err := a.d.Notifications.UpdateChannel(ctx, callerFrom(ctx).actor(), in.ChannelID, notifications.ChannelUpdate{
		Name: b.Name, Enabled: b.Enabled, Settings: b.Settings})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &channelOutBody{Body: channelOut(c)}, nil
}

func (a *API) deleteChannel(ctx context.Context, in *channelRefIn) (*noContent, error) {
	if err := a.d.Notifications.DeleteChannel(ctx, callerFrom(ctx).actor(), in.ChannelID); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) sendChannelTest(ctx context.Context, in *channelRefIn) (*deliveryOutBody, error) {
	d, err := a.d.Notifications.SendTest(ctx, callerFrom(ctx).actor(), in.ChannelID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &deliveryOutBody{Body: deliveryOut(d)}, nil
}

// cursorID parses a delivery cursor (the id of the last row of the previous page).
func cursorID(c string) (int64, error) {
	if c == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(c, 10, 64)
	if err != nil || id <= 0 {
		return 0, problem(http.StatusBadRequest, "invalid_cursor", "the cursor is not valid")
	}
	return id, nil
}

func (a *API) listDeliveries(ctx context.Context, in *listDeliveriesIn) (*deliveriesOut, error) {
	before, err := cursorID(in.Cursor)
	if err != nil {
		return nil, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	ds, err := a.d.Notifications.ListDeliveries(ctx, notifications.DeliveryFilter{ChannelID: in.ChannelID, RuleID: in.RuleID,
		Status: in.Status, Before: before, Limit: limit})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &deliveriesOut{}
	out.Body.Deliveries, out.Body.NextCursor = deliveryPage(ds, limit)
	return out, nil
}

func (a *API) getDelivery(ctx context.Context, in *deliveryRefIn) (*deliveryOutBody, error) {
	d, err := a.d.Notifications.GetDelivery(ctx, in.DeliveryID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &deliveryOutBody{Body: deliveryOut(d)}, nil
}

func (a *API) getPrefs(ctx context.Context, _ *struct{}) (*prefsOutBody, error) {
	p, err := a.d.Notifications.GetPreferences(ctx, callerFrom(ctx).userID())
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &prefsOutBody{Body: prefsOut(p)}, nil
}

func (a *API) updatePrefs(ctx context.Context, in *updatePrefsIn) (*prefsOutBody, error) {
	c := callerFrom(ctx)
	p, err := a.d.Notifications.UpdatePreferences(ctx, c.actor(), c.userID(), notifications.PreferencesUpdate{
		EmailAlerts: in.Body.EmailAlerts, WeeklyDigest: in.Body.WeeklyDigest})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &prefsOutBody{Body: prefsOut(p)}, nil
}
