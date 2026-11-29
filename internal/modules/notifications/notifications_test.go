package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/config"
)

func TestSealer(t *testing.T) {
	s := testSealer(t)
	sealed, err := s.Seal([]byte("made-up-secret"), []byte("notification_channel:1"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("made-up-secret")) {
		t.Fatal("plaintext in sealed value")
	}
	if got, err := s.Open(sealed, []byte("notification_channel:1")); err != nil || string(got) != "made-up-secret" {
		t.Fatalf("open = %q, %v", got, err)
	}
	if _, err := s.Open(sealed, []byte("notification_channel:2")); err == nil {
		t.Fatal("opened with another channel's aad")
	}
	if _, err := NewAESSealer([]byte("short")); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestChannelCRUDSecretsNeverReturned(t *testing.T) {
	h := newHarness(t, false)
	ctx := context.Background()
	if len(h.svc.Schemas()) != 4 {
		t.Fatalf("schemas = %+v", h.svc.Schemas())
	}
	ch, err := h.svc.CreateChannel(ctx, admin, NewChannel{Kind: KindWebhook, Name: "Ops hook",
		Settings: map[string]string{"url": "https://hooks.example.test/x", "signing_secret": "made-up-signing-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	if ch.Settings["url"] != "https://hooks.example.test/x" || !ch.SecretsSet["signing_secret"] {
		t.Fatalf("channel = %+v", ch)
	}
	if _, ok := ch.Settings["signing_secret"]; ok {
		t.Fatal("secret returned")
	}
	js, _ := json.Marshal(ch)
	if strings.Contains(string(js), "made-up-signing-secret") {
		t.Fatal("secret in JSON")
	}
	var cfgCol string
	var secrets []byte
	if err := h.db.Read().QueryRowContext(ctx, `SELECT config, secrets FROM notification_channels WHERE id = ?`, ch.ID).Scan(&cfgCol, &secrets); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cfgCol, "made-up") || bytes.Contains(secrets, []byte("made-up")) || len(secrets) == 0 {
		t.Fatalf("secret stored in clear: config=%s", cfgCol)
	}

	// Update without the secret keeps it; a new URL is applied.
	newURL := map[string]string{"url": "https://hooks.example.test/y"}
	ch, err = h.svc.UpdateChannel(ctx, admin, ch.ID, ChannelUpdate{Settings: newURL})
	if err != nil {
		t.Fatal(err)
	}
	r, _ := loadChannel(ctx, h.db.Read(), ch.ID)
	set, _ := h.svc.settings(r)
	if set["signing_secret"] != "made-up-signing-secret" || set["url"] != "https://hooks.example.test/y" {
		t.Fatalf("settings after update = %v", set)
	}
	// Clearing a required secret is refused.
	if _, err := h.svc.UpdateChannel(ctx, admin, ch.ID, ChannelUpdate{Settings: map[string]string{"signing_secret": ""}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("clear required secret: %v", err)
	}
	// Duplicate name.
	if _, err := h.svc.CreateChannel(ctx, admin, NewChannel{Kind: KindSlack, Name: "Ops hook",
		Settings: map[string]string{"webhook_url": "https://hooks.slack.example.test/a"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	// Validation.
	if _, err := h.svc.CreateChannel(ctx, admin, NewChannel{Kind: KindEmail, Name: "Mail", Settings: map[string]string{"to": "not an address"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad e-mail: %v", err)
	}
	if _, err := h.svc.CreateChannel(ctx, admin, NewChannel{Kind: "pager", Name: "P"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown kind: %v", err)
	}
	// Agents may not delete.
	agent := activity.AgentActor(9, "fixer", activity.ViaMCP, activity.TrustFull)
	if err := h.svc.DeleteChannel(ctx, agent, ch.ID); !errors.Is(err, ErrAgentForbidden) {
		t.Fatalf("agent delete: %v", err)
	}
	if err := h.svc.DeleteChannel(ctx, admin, ch.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.GetChannel(ctx, ch.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if n := h.int(t, `SELECT count(*) FROM activity_log WHERE action LIKE 'notification_channel.%' AND actor_type = 'user'`); n != 3 {
		t.Fatalf("activity rows = %d", n)
	}
	if n := h.int(t, `SELECT count(*) FROM activity_log WHERE details LIKE '%made-up%'`); n != 0 {
		t.Fatal("secret in activity details")
	}
}

func TestWebhookSignedDelivery(t *testing.T) {
	h := newHarness(t, false)
	ctx := context.Background()
	const secret = "made-up-signing-secret"
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := VerifyWebhook(secret, r.Header.Get(HeaderTimestamp), r.Header.Get(HeaderSignature), body, t0, WebhookTolerance); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		got.Store(map[string]string{"delivery": r.Header.Get(HeaderDelivery), "event": r.Header.Get(HeaderEvent), "body": string(body)})
	}))
	defer srv.Close()
	ch, err := h.svc.CreateChannel(ctx, admin, NewChannel{Kind: KindWebhook, Name: "Hook",
		Settings: map[string]string{"url": srv.URL, "signing_secret": secret}})
	if err != nil {
		t.Fatal(err)
	}
	ids, err := h.svc.Notify(ctx, Notification{ChannelIDs: []int64{ch.ID}, Source: SourceAlert, RuleID: 7, SubjectType: "issue", SubjectID: 42,
		Message: Message{Event: "issue_created", Title: "New issue in web-shop", Headline: "TypeError: x is undefined", Level: "error",
			URL: "https://errors.example.test/issues/42", Data: map[string]any{"issue_id": 42}}})
	if err != nil || len(ids) != 1 {
		t.Fatalf("notify = %v, %v", ids, err)
	}
	if n, err := h.svc.ProcessDue(ctx); err != nil || n != 1 {
		t.Fatalf("process = %d, %v", n, err)
	}
	d, _ := h.svc.GetDelivery(ctx, ids[0])
	if d.Status != StatusDelivered || d.ResponseCode != 200 || d.Attempts != 1 || d.RuleID != 7 || d.SubjectID != 42 {
		t.Fatalf("delivery = %+v", d)
	}
	m := got.Load().(map[string]string)
	if m["event"] != "issue_created" || m["delivery"] == "" {
		t.Fatalf("headers = %v", m)
	}
	var p WebhookPayload
	if err := json.Unmarshal([]byte(m["body"]), &p); err != nil || p.ID != ids[0] || p.App != "Acme Errors" || p.Headline == "" {
		t.Fatalf("payload = %+v, %v", p, err)
	}
	// Replay: an old timestamp is refused by the verifier.
	if err := VerifyWebhook(secret, "1000", SignWebhook(secret, "1000", []byte(m["body"])), []byte(m["body"]), t0, WebhookTolerance); err == nil {
		t.Fatal("old timestamp accepted")
	}
	if err := VerifyWebhook(secret, "1000", "sha256=00", []byte("x"), time.Unix(1000, 0), WebhookTolerance); err == nil {
		t.Fatal("bad signature accepted")
	}
}

func TestRetryBackoffAndPermanentFailure(t *testing.T) {
	h := newHarness(t, false)
	ctx := context.Background()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			http.Error(w, "no such hook", 404)
			return
		}
		if calls.Add(1) == 1 {
			http.Error(w, "busy", 503)
			return
		}
	}))
	defer srv.Close()
	ok, _ := h.svc.CreateChannel(ctx, admin, NewChannel{Kind: KindSlack, Name: "Slack", Settings: map[string]string{"webhook_url": "https://placeholder.example.test"}})
	bad, _ := h.svc.CreateChannel(ctx, admin, NewChannel{Kind: KindSlack, Name: "Slack bad", Settings: map[string]string{"webhook_url": "https://placeholder.example.test"}})
	// Point the channels at the plain-HTTP test server (the form only takes https for Slack).
	for id, u := range map[int64]string{ok.ID: srv.URL, bad.ID: srv.URL + "/bad"} {
		sealed, _ := h.svc.sealSecrets(id, map[string]string{"webhook_url": u})
		if err := h.exec(ctx, `UPDATE notification_channels SET secrets = ? WHERE id = ?`, sealed, id); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := h.svc.Notify(ctx, Notification{ChannelIDs: []int64{ok.ID, bad.ID, ok.ID}, Source: SourceAlert,
		Message: Message{Event: "issue_regressed", Title: "Regression", Headline: "boom"}})
	if err != nil || len(ids) != 2 {
		t.Fatalf("notify = %v, %v", ids, err)
	}
	if _, err := h.svc.ProcessDue(ctx); err != nil {
		t.Fatal(err)
	}
	d0, _ := h.svc.GetDelivery(ctx, ids[0])
	d1, _ := h.svc.GetDelivery(ctx, ids[1])
	if d0.Status != StatusPending || d0.Attempts != 1 || d0.ResponseCode != 503 || d0.NextAttempt == nil || !d0.NextAttempt.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("first = %+v", d0)
	}
	if d1.Status != StatusFailed || d1.ResponseCode != 404 || !strings.Contains(d1.LastError, "404") {
		t.Fatalf("permanent = %+v", d1)
	}
	// Not due yet.
	if n, _ := h.svc.ProcessDue(ctx); n != 0 {
		t.Fatalf("picked %d before backoff", n)
	}
	h.clock.Advance(31 * time.Second)
	if n, _ := h.svc.ProcessDue(ctx); n != 1 {
		t.Fatalf("picked %d after backoff", n)
	}
	d0, _ = h.svc.GetDelivery(ctx, ids[0])
	if d0.Status != StatusDelivered || d0.Attempts != 2 || d0.DeliveredAt == nil {
		t.Fatalf("retried = %+v", d0)
	}
	list, err := h.svc.ListDeliveries(ctx, DeliveryFilter{ChannelID: ok.ID})
	if err != nil || len(list) != 1 || list[0].Event != "issue_regressed" {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

func TestMaxAttempts(t *testing.T) {
	h := newHarness(t, false)
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 502) }))
	defer srv.Close()
	ch, _ := h.svc.CreateChannel(ctx, admin, NewChannel{Kind: KindWebhook, Name: "Hook",
		Settings: map[string]string{"url": srv.URL, "signing_secret": "made-up-signing-secret"}})
	ids, _ := h.svc.Notify(ctx, Notification{ChannelIDs: []int64{ch.ID}, Source: SourceAlert, Message: Message{Event: "x", Title: "x"}})
	for i := 0; i < 5; i++ {
		_, _ = h.svc.ProcessDue(ctx)
		h.clock.Advance(3 * time.Hour)
	}
	d, _ := h.svc.GetDelivery(ctx, ids[0])
	if d.Status != StatusFailed || d.Attempts != 3 {
		t.Fatalf("delivery = %+v", d)
	}
}

func TestTelegramAndSlackBodies(t *testing.T) {
	var tgPath, tgBody, slackBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.HasPrefix(r.URL.Path, "/bot") {
			tgPath.Store(r.URL.Path)
			tgBody.Store(string(b))
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		slackBody.Store(string(b))
	}))
	defer srv.Close()
	env := Env{Config: config.Notifications{TelegramAPIURL: srv.URL}, HTTP: NewHTTPClient(true, 5*time.Second)}
	tg, _ := Adapters.Open(KindTelegram, env)
	sl, _ := Adapters.Open(KindSlack, env)
	m := Message{Event: "issue_created", Title: "New issue", Headline: "KeyError: 'a.b'", URL: "https://errors.example.test/issues/1",
		Fields: []Field{{Name: "Level", Value: "error"}}, Brand: BuildBrand("Acme", nil, "https://errors.example.test", "")}
	if _, err := tg.Send(context.Background(), Settings{"bot_token": "123:made-up", "chat_id": "-100123"}, m); err != nil {
		t.Fatal(err)
	}
	if tgPath.Load() != "/bot123:made-up/sendMessage" {
		t.Fatalf("path = %v", tgPath.Load())
	}
	var tb map[string]any
	_ = json.Unmarshal([]byte(tgBody.Load().(string)), &tb)
	if tb["parse_mode"] != "MarkdownV2" || tb["chat_id"] != "-100123" || !strings.Contains(tb["text"].(string), `KeyError: 'a\.b'`) {
		t.Fatalf("telegram body = %v", tb)
	}
	if _, err := sl.Send(context.Background(), Settings{"webhook_url": srv.URL}, m); err != nil {
		t.Fatal(err)
	}
	var sb map[string]any
	_ = json.Unmarshal([]byte(slackBody.Load().(string)), &sb)
	if sb["text"] == "" || len(sb["blocks"].([]any)) < 3 {
		t.Fatalf("slack body = %v", sb)
	}
	if err := sl.Validate(Settings{"webhook_url": "http://hooks.example.test"}); err == nil {
		t.Fatal("slack http URL accepted")
	}
}

func TestTelegramErrorHidesToken(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close() // nothing listens: connection refused
	tg, _ := Adapters.Open(KindTelegram, Env{Config: config.Notifications{TelegramAPIURL: "http://" + addr}, HTTP: NewHTTPClient(true, time.Second)})
	_, err := tg.Send(context.Background(), Settings{"bot_token": "123:made-up-token", "chat_id": "1"}, Message{Title: "x"})
	if err == nil || strings.Contains(err.Error(), "made-up-token") {
		t.Fatalf("err = %v", err)
	}
}

func TestPrivateTargetsBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	_, err := postJSON(context.Background(), NewHTTPClient(false, time.Second), srv.URL, []byte("{}"), nil)
	var p *PermanentError
	if !errors.Is(err, ErrPrivateTarget) || !errors.As(err, &p) {
		t.Fatalf("err = %v", err)
	}
	if _, err := postJSON(context.Background(), NewHTTPClient(true, time.Second), srv.URL, []byte("{}"), nil); err != nil {
		t.Fatalf("allowed: %v", err)
	}
}

func TestEmailPlainAndPersonal(t *testing.T) {
	h := newHarness(t, true)
	ctx := context.Background()
	ch, err := h.svc.CreateChannel(ctx, admin, NewChannel{Kind: KindEmail, Name: "On-call",
		Settings: map[string]string{"to": "oncall@example.test, Team <team@example.test>"}})
	if err != nil {
		t.Fatal(err)
	}
	// User 2 opted out of alert e-mails; user 3 has no address.
	off := false
	if _, err := h.svc.UpdatePreferences(ctx, activity.UserActor(2, "bo", activity.ViaUI), 2, PreferencesUpdate{EmailAlerts: &off}); err != nil {
		t.Fatal(err)
	}
	ids, err := h.svc.Notify(ctx, Notification{ChannelIDs: []int64{ch.ID}, UserIDs: []int64{1, 2, 3}, Source: SourceAlert,
		Message: Message{Event: "issue_created", Title: "New issue in web-shop", Headline: "<script>alert(1)</script>", Level: "error",
			URL: "https://errors.example.test/issues/9"}})
	if err != nil || len(ids) != 3 { // channel, user 1, user 3 (user 2 opted out)
		t.Fatalf("notify = %v, %v", ids, err)
	}
	if _, err := h.svc.ProcessDue(ctx); err != nil {
		t.Fatal(err)
	}
	mails := h.smtp.messages()
	if len(mails) != 2 {
		t.Fatalf("mails = %d", len(mails))
	}
	var chanMail, userMail mailMsg
	for _, m := range mails {
		if len(m.to) == 2 {
			chanMail = m
		} else {
			userMail = m
		}
	}
	if chanMail.to[0] != "oncall@example.test" || chanMail.to[1] != "team@example.test" || userMail.to[0] != "ada@example.test" {
		t.Fatalf("recipients = %v / %v", chanMail.to, userMail.to)
	}
	data := chanMail.data
	for _, want := range []string{"Subject: [Acme Errors] New issue in web-shop", "multipart/alternative", "text/plain", "text/html",
		"Auto-Submitted: auto-generated", "&lt;script&gt;"} {
		if !strings.Contains(data, want) {
			t.Errorf("mail lacks %q", want)
		}
	}
	if strings.Contains(data, "<script>alert") && strings.Contains(data, "text/html") {
		// The text part may hold the raw title; the HTML part must not.
		html := data[strings.Index(data, "text/html"):]
		if strings.Contains(html, "<script>alert") {
			t.Error("unescaped HTML in e-mail")
		}
	}
	d3, _ := h.svc.GetDelivery(ctx, ids[2])
	if d3.Status != StatusSkipped || d3.UserID != 3 {
		t.Fatalf("no-address delivery = %+v", d3)
	}
	// SMTP 5xx is permanent.
	h.smtp.reject = "550 no such user"
	ids, _ = h.svc.Notify(ctx, Notification{UserIDs: []int64{1}, Source: SourceAlert, Message: Message{Event: "x", Title: "x"}})
	_, _ = h.svc.ProcessDue(ctx)
	d, _ := h.svc.GetDelivery(ctx, ids[0])
	if d.Status != StatusFailed || d.ResponseCode != 550 {
		t.Fatalf("rejected = %+v", d)
	}
}

func TestEmailStartTLS(t *testing.T) {
	srvTLS, cliTLS := selfSigned(t)
	f := startSMTP(t, srvTLS)
	host, port, _ := net.SplitHostPort(f.addr)
	smtpCfg := config.SMTP{Host: host, Port: atoi(port), Security: config.SMTPStartTLS, Timeout: 5 * time.Second,
		From: "telltale@example.test", Username: "", Password: ""}
	ad, _ := Adapters.Open(KindEmail, Env{Config: config.Notifications{SMTP: smtpCfg}, TLS: cliTLS})
	m := Message{Title: "Test", Brand: BuildBrand("Acme", nil, "https://errors.example.test", "")}
	if _, err := ad.Send(context.Background(), Settings{"to": "a@example.test"}, m); err != nil {
		t.Fatal(err)
	}
	if len(f.messages()) != 1 {
		t.Fatal("no mail over STARTTLS")
	}
	// A server without STARTTLS is refused in starttls mode.
	plain := startSMTP(t, nil)
	host, port, _ = net.SplitHostPort(plain.addr)
	smtpCfg.Host, smtpCfg.Port = host, atoi(port)
	ad, _ = Adapters.Open(KindEmail, Env{Config: config.Notifications{SMTP: smtpCfg}, TLS: cliTLS})
	_, err := ad.Send(context.Background(), Settings{"to": "a@example.test"}, m)
	var p *PermanentError
	if !errors.As(err, &p) || len(plain.messages()) != 0 {
		t.Fatalf("plain server in starttls mode: %v", err)
	}
}

func TestSendTest(t *testing.T) {
	h := newHarness(t, false)
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	ch, _ := h.svc.CreateChannel(ctx, admin, NewChannel{Kind: KindWebhook, Name: "Hook", Disabled: true,
		Settings: map[string]string{"url": srv.URL, "signing_secret": "made-up-signing-secret"}})
	d, err := h.svc.SendTest(ctx, admin, ch.ID)
	if err != nil || d.Status != StatusDelivered || d.Source != SourceTest || d.Event != "test" {
		t.Fatalf("test = %+v, %v", d, err)
	}
	srv.Close()
	d, err = h.svc.SendTest(ctx, admin, ch.ID)
	if err != nil || d.Status != StatusFailed || d.LastError == "" {
		t.Fatalf("failed test = %+v, %v", d, err)
	}
	if n := h.int(t, `SELECT count(*) FROM activity_log WHERE action = 'notification_channel.test'`); n != 2 {
		t.Fatalf("activity = %d", n)
	}
	// A disabled channel's alert deliveries are skipped.
	ids, _ := h.svc.Notify(ctx, Notification{ChannelIDs: []int64{ch.ID}, Source: SourceAlert, Message: Message{Title: "x"}})
	got, _ := h.svc.GetDelivery(ctx, ids[0])
	if got.Status != StatusSkipped {
		t.Fatalf("disabled = %+v", got)
	}
}

func TestPreferencesAndPrune(t *testing.T) {
	h := newHarness(t, false)
	ctx := context.Background()
	p, _ := h.svc.GetPreferences(ctx, 5)
	if !p.EmailAlerts || !p.WeeklyDigest {
		t.Fatalf("defaults = %+v", p)
	}
	off := false
	p, err := h.svc.UpdatePreferences(ctx, activity.UserActor(5, "eve", activity.ViaUI), 5, PreferencesUpdate{WeeklyDigest: &off})
	if err != nil || !p.EmailAlerts || p.WeeklyDigest {
		t.Fatalf("update = %+v, %v", p, err)
	}
	if _, err := h.svc.UpdatePreferences(ctx, activity.AgentActor(1, "a", activity.ViaMCP, activity.TrustFull), 5, PreferencesUpdate{}); !errors.Is(err, ErrAgentForbidden) {
		t.Fatalf("agent: %v", err)
	}
	ids, _ := h.svc.Notify(ctx, Notification{UserIDs: []int64{3}, Source: SourceAlert, Message: Message{Title: "x"}})
	_, _ = h.svc.ProcessDue(ctx) // skipped: no address
	h.clock.Advance(31 * 24 * time.Hour)
	if n, err := h.svc.Prune(ctx); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	if _, err := h.svc.GetDelivery(ctx, ids[0]); !errors.Is(err, ErrNotFound) {
		t.Fatal("pruned row still there")
	}
}

func TestLastSchedule(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Skip("no tzdata")
	}
	now := time.Date(2026, 12, 2, 8, 0, 0, 0, loc) // Wednesday
	got := lastSchedule(now, time.Monday, 9)
	if want := time.Date(2026, 11, 30, 9, 0, 0, 0, loc); !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	now = time.Date(2026, 11, 30, 9, 0, 0, 0, loc)
	if got := lastSchedule(now, time.Monday, 9); !got.Equal(now) {
		t.Fatalf("at the hour: %v", got)
	}
	now = time.Date(2026, 11, 30, 8, 59, 0, 0, loc)
	if got := lastSchedule(now, time.Monday, 9); !got.Equal(time.Date(2026, 11, 23, 9, 0, 0, 0, loc)) {
		t.Fatalf("before the hour: %v", got)
	}
}

func TestTemplates(t *testing.T) {
	if got := telegramEscape("a_b*c.d!"); got != `a\_b\*c\.d\!` {
		t.Fatal(got)
	}
	m := Message{Title: "T\r\nBcc: x@example.test", Brand: BuildBrand("Acme", []string{"logo_dark"}, "https://e.example.test/", "")}
	if m.Brand.LogoURL != "https://e.example.test/api/v1/branding/assets/logo_dark" || m.Brand.SettingsURL != "https://e.example.test/settings/notifications" {
		t.Fatalf("brand = %+v", m.Brand)
	}
	subj, _, html, err := renderEmail(m)
	if err != nil || strings.ContainsAny(subj, "\r\n") || !strings.Contains(html, m.Brand.LogoURL) {
		t.Fatalf("subject %q, err %v", subj, err)
	}
	d := &Digest{NewIssues: 2, Top: []DigestIssue{{ShortID: "WEB-1", Title: "boom", URL: "https://e.example.test/issues/1", Events: 5}}}
	_, text, html, err := renderEmail(Message{Title: "Weekly", Digest: d, Brand: m.Brand})
	if err != nil || !strings.Contains(text, "WEB-1") || !strings.Contains(html, "Top issues") {
		t.Fatalf("digest e-mail: %v\n%s", err, text)
	}
}
