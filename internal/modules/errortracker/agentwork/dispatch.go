package agentwork

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// Delivery events and statuses.
const (
	EventIssueCreated   = "issue_created"
	EventIssueRegressed = "issue_regressed"
	EventTest           = "test"

	StatusPending   = "pending"
	StatusDelivered = "delivered"
	StatusFailed    = "failed"
	StatusSkipped   = "skipped"

	// ReasonRateLimited is last_error of a delivery skipped by max_per_hour.
	ReasonRateLimited = "rate_limited"
)

// Paths the payload links to, below config.BaseURL() (D19).
const (
	IssueUIPath        = "/issues/%d"
	IssueAPIPath       = "/api/v1/issues/%d"
	AgentContextPath   = "/api/v1/issues/%d/export/agent"
	IssueExportPath    = "/api/v1/issues/%d/export"
	ClaimPath          = "/api/v1/issues/%d/claim"
	NotesPath          = "/api/v1/issues/%d/notes"
	FixesPath          = "/api/v1/issues/%d/fixes"
	MCPPath            = "/mcp"
	userAgent          = "Telltale-AgentTrigger/1"
	queueSize          = 1024
	dueBatch           = 50
	maxErrorLen        = 500
	maxResponseSnippet = 300
)

var backoff = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour}

// Payload is the JSON body POSTed to an agent endpoint. delivery_id and sent_at are set when it is sent.
type Payload struct {
	DeliveryID int64          `json:"delivery_id"`
	Event      string         `json:"event"` // issue_created | issue_regressed | test
	SentAt     time.Time      `json:"sent_at"`
	Trigger    PayloadTrigger `json:"trigger"`
	Project    PayloadProject `json:"project"`
	Issue      PayloadIssue   `json:"issue"`
	Links      PayloadLinks   `json:"links"`
}

// PayloadTrigger names the trigger that fired.
type PayloadTrigger struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// PayloadProject is the issue's project.
type PayloadProject struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
}

// PayloadIssue is the issue the event is about.
type PayloadIssue struct {
	ID          int64      `json:"id"`
	ShortID     string     `json:"short_id"`
	Title       string     `json:"title"`
	Culprit     string     `json:"culprit,omitempty"`
	Level       string     `json:"level,omitempty"`
	Platform    string     `json:"platform,omitempty"`
	Release     string     `json:"release,omitempty"`
	EventID     string     `json:"event_id,omitempty"`
	FirstSeen   *time.Time `json:"first_seen,omitempty"`
	RegressedAt *time.Time `json:"regressed_at,omitempty"`
	Previous    string     `json:"previous_resolution,omitempty"`
}

// PayloadLinks are the agent context links: everything an agent needs to start (D16).
type PayloadLinks struct {
	Issue        string `json:"issue"`         // the issue page (UI)
	API          string `json:"api"`           // GET the issue
	AgentContext string `json:"agent_context"` // Markdown "copy for agent" (issue, stack trace, breadcrumbs, notes)
	ExportJSON   string `json:"export_json"`
	Claim        string `json:"claim"` // POST to claim with a lease
	Notes        string `json:"notes"` // POST structured notes
	Fixes        string `json:"fixes"` // POST a fix link
	MCP          string `json:"mcp"`   // remote MCP endpoint
}

func (s *Triggers) links(issueID int64) PayloadLinks {
	b := s.d.BaseURL
	f := func(p string) string { return b + fmt.Sprintf(p, issueID) }
	return PayloadLinks{Issue: f(IssueUIPath), API: f(IssueAPIPath), AgentContext: f(AgentContextPath),
		ExportJSON: f(IssueExportPath), Claim: f(ClaimPath), Notes: f(NotesPath), Fixes: f(FixesPath),
		MCP: b + MCPPath}
}

// Delivery is one row of the trigger delivery log.
type Delivery struct {
	ID           int64
	TriggerID    int64
	IssueID      int64 // 0 = test
	Event        string
	Status       string
	Attempts     int
	NextAttempt  *time.Time
	ResponseCode int
	LastError    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	DeliveredAt  *time.Time
}

// signal is one issue event waiting to be matched against triggers.
type signal struct {
	event string
	issue PayloadIssue
	proj  int64
}

// Subscribe registers the dispatcher on the issue events. The handler only queues (it never blocks the
// bus); Run does the work. Call the returned func to unsubscribe.
func (s *Triggers) Subscribe(bus eventbus.Subscriber) (cancel func()) {
	s.mu.Lock()
	if s.signals == nil {
		s.signals = make(chan signal, queueSize)
	}
	s.mu.Unlock()
	return bus.Subscribe(func(_ context.Context, e eventbus.Event) {
		var sig signal
		switch ev := e.(type) {
		case errortracker.IssueCreated:
			fs := ev.FirstSeen.UTC()
			sig = signal{event: EventIssueCreated, proj: ev.ProjectID, issue: PayloadIssue{ID: ev.IssueID, Title: ev.Title,
				Culprit: ev.Culprit, Level: ev.Level, Platform: ev.Platform, Release: ev.Release, EventID: ev.EventID, FirstSeen: &fs}}
			sig.issue.ShortID = strconv.FormatInt(ev.ShortID, 10)
		case errortracker.IssueRegressed:
			ra := ev.RegressedAt.UTC()
			sig = signal{event: EventIssueRegressed, proj: ev.ProjectID, issue: PayloadIssue{ID: ev.IssueID, Title: ev.Title,
				Release: ev.Release, EventID: ev.EventID, RegressedAt: &ra, Previous: ev.PreviousResolution}}
			sig.issue.ShortID = strconv.FormatInt(ev.ShortID, 10)
		default:
			return
		}
		select {
		case s.signals <- sig:
		default:
			s.log.Warn("agentwork: trigger queue full, event dropped", "issue", sig.issue.ID, "event", sig.event)
		}
	}, errortracker.TopicIssueCreated, errortracker.TopicIssueRegressed)
}

// Run matches queued issue events against triggers and sends due deliveries until ctx ends; it also prunes
// the delivery log once an hour.
func (s *Triggers) Run(ctx context.Context) {
	s.mu.Lock()
	if s.signals == nil {
		s.signals = make(chan signal, queueSize)
	}
	sigs := s.signals
	s.mu.Unlock()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case sig := <-sigs:
			if _, err := s.Dispatch(ctx, sig.event, sig.proj, sig.issue); err != nil && ctx.Err() == nil {
				s.log.Error("agentwork: trigger dispatch failed", "issue", sig.issue.ID, "err", err)
			}
		case <-s.wake:
		case <-tick.C:
		case <-prune.C:
			if _, err := s.Prune(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("agentwork: delivery prune failed", "err", err)
			}
			continue
		}
		if _, err := s.ProcessDue(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("agentwork: trigger deliveries failed", "err", err)
		}
	}
}

func (s *Triggers) wakeUp() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Dispatch queues deliveries for one issue event: every enabled trigger of the project for that event
// whose query matches gets a pending row, or a skipped/rate_limited one past its max_per_hour. issue.ShortID
// may be the bare number; the project slug prefix is added here. It returns the new delivery ids.
func (s *Triggers) Dispatch(ctx context.Context, event string, projectID int64, issue PayloadIssue) ([]int64, error) {
	col := "on_created"
	if event == EventIssueRegressed {
		col = "on_regressed"
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+triggerColumns+` FROM agent_triggers WHERE project_id = ? AND is_enabled = 1
		AND `+col+` = 1 ORDER BY id`, projectID)
	if err != nil {
		return nil, err
	}
	var ts []Trigger
	for rows.Next() {
		t, err := scanTrigger(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		ts = append(ts, t)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(ts) == 0 {
		return nil, nil
	}
	var matched []Trigger
	for _, t := range ts {
		if t.Query != "" {
			if s.d.Matcher == nil {
				continue
			}
			ok, err := s.d.Matcher.Matches(ctx, projectID, issue.ID, t.Query)
			if err != nil {
				s.log.Warn("agentwork: trigger query failed", "trigger", t.ID, "err", err)
				continue
			}
			if !ok {
				continue
			}
		}
		matched = append(matched, t)
	}
	if len(matched) == 0 {
		return nil, nil
	}
	var slug string
	if err := s.db.Read().QueryRowContext(ctx, `SELECT slug FROM projects WHERE id = ?`, projectID).Scan(&slug); err != nil {
		return nil, err
	}
	if !strings.Contains(issue.ShortID, "-") {
		issue.ShortID = strings.ToUpper(slug) + "-" + issue.ShortID
	}
	var ids []int64
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		ids = nil
		now := s.clk.Now()
		for _, t := range matched {
			p := Payload{Event: event, Trigger: PayloadTrigger{ID: t.ID, Name: t.Name}, Project: PayloadProject{ID: projectID, Slug: slug},
				Issue: issue, Links: s.links(issue.ID)}
			var used int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM agent_trigger_deliveries WHERE trigger_id = ?
				AND created_at > ? AND status <> 'skipped' LIMIT ?)`, t.ID, ms(now.Add(-time.Hour)), t.MaxPerHour).Scan(&used); err != nil {
				return err
			}
			status, reason := StatusPending, ""
			if used >= t.MaxPerHour {
				status, reason = StatusSkipped, ReasonRateLimited
			}
			id, err := insertDelivery(ctx, tx, t.ID, issue.ID, event, p, status, reason, now)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.wakeUp()
	return ids, nil
}

func insertDelivery(ctx context.Context, tx bun.IDB, triggerID, issueID int64, event string, p Payload, status, reason string, now time.Time) (int64, error) {
	pj, err := json.Marshal(p)
	if err != nil {
		return 0, err
	}
	var next, issue any
	if status == StatusPending {
		next = ms(now)
	}
	if issueID != 0 {
		issue = issueID
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO agent_trigger_deliveries (trigger_id, issue_id, event, payload, status, next_attempt_at,
		last_error, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, triggerID, issue, event, string(pj),
		status, next, nullStr(reason), ms(now), ms(now)).Scan(&id)
	return id, err
}

// ProcessDue sends every due pending delivery (up to a batch) and returns how many it attempted.
func (s *Triggers) ProcessDue(ctx context.Context) (int, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id FROM agent_trigger_deliveries WHERE status = 'pending' AND next_attempt_at <= ?
		ORDER BY next_attempt_at LIMIT ?`, ms(s.clk.Now()), dueBatch)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		s.mu.Lock()
		busy := s.inFlight[id]
		s.inFlight[id] = true
		s.mu.Unlock()
		if busy {
			continue
		}
		err := s.attempt(ctx, id)
		s.mu.Lock()
		delete(s.inFlight, id)
		s.mu.Unlock()
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

type permanent struct{ error }

// attempt sends delivery id once and records the outcome.
func (s *Triggers) attempt(ctx context.Context, id int64) error {
	var triggerID int64
	var payload, status string
	var attempts int
	err := s.db.Read().QueryRowContext(ctx, `SELECT trigger_id, payload, status, attempts FROM agent_trigger_deliveries WHERE id = ?`, id).
		Scan(&triggerID, &payload, &status, &attempts)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && status != StatusPending) {
		return nil
	}
	if err != nil {
		return err
	}
	var url string
	var enabled int
	var sealed []byte
	err = s.db.Read().QueryRowContext(ctx, `SELECT url, is_enabled, secret FROM agent_triggers WHERE id = ?`, triggerID).Scan(&url, &enabled, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // trigger deleted: the cascade removed the row
	}
	if err != nil {
		return err
	}
	if enabled == 0 {
		return s.finish(ctx, id, attempts, StatusSkipped, 0, "trigger disabled")
	}
	secret, err := s.d.Sealer.Open(sealed, triggerAAD(triggerID))
	if err != nil {
		return s.finish(ctx, id, attempts, StatusFailed, 0, "cannot open the signing secret")
	}
	code, sendErr := s.send(ctx, id, url, string(secret), payload)
	attempts++
	switch {
	case sendErr == nil:
		return s.finish(ctx, id, attempts, StatusDelivered, code, "")
	case errors.As(sendErr, new(permanent)) || attempts >= s.d.MaxAttempts:
		return s.finish(ctx, id, attempts, StatusFailed, code, sendErr.Error())
	default:
		wait := backoff[min(attempts-1, len(backoff)-1)]
		return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			now := s.clk.Now()
			_, err := tx.ExecContext(ctx, `UPDATE agent_trigger_deliveries SET attempts = ?, next_attempt_at = ?, response_code = ?,
				last_error = ?, updated_at = ? WHERE id = ? AND status = 'pending'`, attempts, ms(now.Add(wait)), nullCode(code),
				clip(sendErr.Error()), ms(now), id)
			return err
		})
	}
}

func (s *Triggers) finish(ctx context.Context, id int64, attempts int, status string, code int, msg string) error {
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clk.Now()
		var delivered any
		if status == StatusDelivered {
			delivered = ms(now)
		}
		_, err := tx.ExecContext(ctx, `UPDATE agent_trigger_deliveries SET status = ?, attempts = ?, next_attempt_at = NULL,
			response_code = ?, last_error = ?, delivered_at = ?, updated_at = ? WHERE id = ? AND status = 'pending'`,
			status, attempts, nullCode(code), clip(msg), delivered, ms(now), id)
		return err
	})
}

// send POSTs the stored payload with delivery_id and sent_at set, signed like notification webhooks.
func (s *Triggers) send(ctx context.Context, id int64, url, secret, payload string) (int, error) {
	var p map[string]any
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return 0, permanent{errors.New("stored payload is not JSON")}
	}
	now := s.clk.Now()
	p["delivery_id"] = id
	p["sent_at"] = now.UTC().Format(time.RFC3339Nano)
	body, err := json.Marshal(p)
	if err != nil {
		return 0, permanent{err}
	}
	ts := strconv.FormatInt(now.Unix(), 10)
	ev, _ := p["event"].(string)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(body)))
	if err != nil {
		return 0, permanent{errors.New("invalid target URL")}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set(notifications.HeaderTimestamp, ts)
	req.Header.Set(notifications.HeaderSignature, notifications.SignWebhook(secret, ts, body))
	req.Header.Set(notifications.HeaderDelivery, strconv.FormatInt(id, 10))
	req.Header.Set(notifications.HeaderEvent, "agent."+ev)
	resp, err := s.d.HTTP.Do(req)
	if err != nil {
		if errors.Is(err, notifications.ErrPrivateTarget) {
			return 0, permanent{notifications.ErrPrivateTarget}
		}
		var ue *neturl.Error
		if errors.As(err, &ue) {
			err = ue.Err // never the URL: it may carry a token
		}
		return 0, fmt.Errorf("POST: %w", err)
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseSnippet))
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	c := resp.StatusCode
	switch {
	case c >= 200 && c < 300:
		return c, nil
	case c == http.StatusRequestTimeout || c == http.StatusTooManyRequests || c >= 500:
		return c, fmt.Errorf("HTTP %d: %s", c, strings.TrimSpace(string(snippet)))
	default:
		return c, permanent{fmt.Errorf("HTTP %d: %s", c, strings.TrimSpace(string(snippet)))}
	}
}

func nullCode(c int) any {
	if c == 0 {
		return nil
	}
	return c
}

func clip(s string) any {
	if s == "" {
		return nil
	}
	if len(s) > maxErrorLen {
		s = s[:maxErrorLen]
	}
	return s
}

// Test sends a test payload to a trigger now (synchronously) and returns the logged delivery. People only;
// records agent_trigger.test.
func (s *Triggers) Test(ctx context.Context, actor activity.Actor, id int64) (Delivery, error) {
	if err := triggerActor(actor); err != nil {
		return Delivery{}, err
	}
	var did int64
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clk.Now()
		t, err := loadTrigger(ctx, tx, id)
		if err != nil {
			return err
		}
		var slug string
		if err := tx.QueryRowContext(ctx, `SELECT slug FROM projects WHERE id = ?`, t.ProjectID).Scan(&slug); err != nil {
			return err
		}
		p := Payload{Event: EventTest, Trigger: PayloadTrigger{ID: t.ID, Name: t.Name}, Project: PayloadProject{ID: t.ProjectID, Slug: slug},
			Issue: PayloadIssue{ShortID: strings.ToUpper(slug) + "-0", Title: "Test delivery from Telltale"}, Links: s.links(0)}
		if did, err = insertDelivery(ctx, tx, t.ID, 0, EventTest, p, StatusPending, "", now); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "agent_trigger.test", TargetType: "agent_trigger",
			TargetID: id, ProjectID: t.ProjectID, Details: map[string]any{"delivery_id": did}})
	})
	if err != nil {
		return Delivery{}, err
	}
	s.mu.Lock()
	s.inFlight[did] = true
	s.mu.Unlock()
	err = s.attempt(ctx, did)
	s.mu.Lock()
	delete(s.inFlight, did)
	s.mu.Unlock()
	if err != nil {
		return Delivery{}, err
	}
	return s.GetDelivery(ctx, did)
}

const deliveryColumns = `id, trigger_id, issue_id, event, status, attempts, next_attempt_at, response_code, last_error,
	created_at, updated_at, delivered_at`

func scanDelivery(r interface{ Scan(...any) error }) (Delivery, error) {
	var d Delivery
	var issue, next, code, delivered sql.NullInt64
	var lastErr sql.NullString
	var created, updated int64
	err := r.Scan(&d.ID, &d.TriggerID, &issue, &d.Event, &d.Status, &d.Attempts, &next, &code, &lastErr, &created, &updated, &delivered)
	d.IssueID, d.ResponseCode, d.LastError = issue.Int64, int(code.Int64), lastErr.String
	d.NextAttempt, d.DeliveredAt = nullMS(next), nullMS(delivered)
	d.CreatedAt, d.UpdatedAt = fromMS(created), fromMS(updated)
	return d, err
}

// GetDelivery returns one delivery.
func (s *Triggers) GetDelivery(ctx context.Context, id int64) (Delivery, error) {
	d, err := scanDelivery(s.db.Read().QueryRowContext(ctx, `SELECT `+deliveryColumns+` FROM agent_trigger_deliveries WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, fmt.Errorf("%w: delivery %d", ErrNotFound, id)
	}
	return d, err
}

// ListDeliveries returns a trigger's deliveries newest first, at most limit (1..100, 0 = 50), older than
// beforeID when it is set (keyset paging by id).
func (s *Triggers) ListDeliveries(ctx context.Context, triggerID int64, limit int, beforeID int64) ([]Delivery, error) {
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 100)
	if _, err := loadTrigger(ctx, s.db.Read(), triggerID); err != nil {
		return nil, err
	}
	q := `SELECT ` + deliveryColumns + ` FROM agent_trigger_deliveries WHERE trigger_id = ?`
	args := []any{triggerID}
	if beforeID > 0 {
		q += ` AND id < ?`
		args = append(args, beforeID)
	}
	rows, err := s.db.Read().QueryContext(ctx, q+` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Delivery{}
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Prune deletes finished deliveries older than the retention.
func (s *Triggers) Prune(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM agent_trigger_deliveries WHERE created_at < ? AND status <> 'pending'`,
			ms(s.clk.Now().Add(-s.d.Retention)))
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}
