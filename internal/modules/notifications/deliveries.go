package notifications

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Delivery sources.
const (
	SourceAlert      = "alert"
	SourceEscalation = "escalation"
	SourceTest       = "test"
	SourceDigest     = "digest"
)

// Delivery statuses.
const (
	StatusPending   = "pending"
	StatusDelivered = "delivered"
	StatusFailed    = "failed"  // gave up after max attempts, or a permanent error
	StatusSkipped   = "skipped" // channel disabled or deleted, user without e-mail, opted out, e-mail not configured
)

// Notification asks for a message to be delivered to channels and people. People get e-mail at their own
// address, unless their preferences turn alert e-mails off (sources alert and escalation).
type Notification struct {
	ChannelIDs  []int64
	UserIDs     []int64
	Message     Message
	Source      string // SourceAlert, SourceEscalation, SourceDigest
	RuleID      int64  // 0 = none
	SubjectType string // "issue" | "monitor" | ""
	SubjectID   int64
}

// Delivery is one row of the delivery log.
type Delivery struct {
	ID           int64
	ChannelID    int64 // 0 = a person's e-mail
	UserID       int64 // 0 = a channel
	Kind         string
	Source       string
	RuleID       int64
	SubjectType  string
	SubjectID    int64
	Event        string
	Title        string
	Status       string
	Attempts     int
	NextAttempt  *time.Time
	ResponseCode int
	LastError    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	DeliveredAt  *time.Time
}

// Notify queues n: one delivery row per channel and per person, in one transaction, then wakes the worker.
// It returns the new delivery ids. It never sends inline, so callers (the alert engine) never wait on a
// remote service.
func (s *Service) Notify(ctx context.Context, n Notification) ([]int64, error) {
	var ids []int64
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var err error
		ids, err = s.NotifyTx(ctx, tx, n)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.Wake()
	return ids, nil
}

// NotifyTx queues n inside the caller's db.Write transaction (so the alert engine can persist its state and
// the deliveries atomically). Call Wake after the transaction commits.
func (s *Service) NotifyTx(ctx context.Context, tx bun.Tx, n Notification) ([]int64, error) {
	switch n.Source {
	case SourceAlert, SourceEscalation, SourceDigest:
	default:
		return nil, fmt.Errorf("%w: source %q", ErrInvalid, n.Source)
	}
	if n.Message.At.IsZero() {
		n.Message.At = s.now()
	}
	mj, err := json.Marshal(n.Message)
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	var subjType any
	var subjID any
	if n.SubjectType != "" {
		subjType, subjID = n.SubjectType, n.SubjectID
	}
	var rule any
	if n.RuleID != 0 {
		rule = n.RuleID
	}
	var ids []int64
	insert := func(channel, user any, kind, status string, reason any) error {
		var next any
		if status == StatusPending {
			next = now
		}
		var id int64
		err := tx.QueryRowContext(ctx, `INSERT INTO notification_deliveries (channel_id, user_id, kind, source, rule_id,
			subject_type, subject_id, message, status, next_attempt_at, last_error, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			channel, user, kind, n.Source, rule, subjType, subjID, string(mj), status, next, reason, now, now).Scan(&id)
		ids = append(ids, id)
		return err
	}
	seenC := map[int64]bool{}
	for _, cid := range n.ChannelIDs {
		if seenC[cid] {
			continue
		}
		seenC[cid] = true
		var kind string
		var enabled int
		err := tx.QueryRowContext(ctx, `SELECT kind, is_enabled FROM notification_channels WHERE id = ?`, cid).Scan(&kind, &enabled)
		if errors.Is(err, sql.ErrNoRows) {
			continue // deleted since the rule was loaded
		}
		if err != nil {
			return nil, err
		}
		status, reason := StatusPending, any(nil)
		if enabled == 0 {
			status, reason = StatusSkipped, "channel disabled"
		}
		if err := insert(cid, nil, kind, status, reason); err != nil {
			return nil, err
		}
	}
	seenU := map[int64]bool{}
	for _, uid := range n.UserIDs {
		if seenU[uid] || uid <= 0 {
			continue
		}
		seenU[uid] = true
		if n.Source != SourceDigest {
			p, err := loadPrefs(ctx, tx, uid)
			if err != nil {
				return nil, err
			}
			if !p.EmailAlerts {
				continue // opted out: not logged, nothing was meant to be sent
			}
		}
		if err := insert(nil, uid, KindEmail, StatusPending, nil); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// Wake makes the worker look for due deliveries now.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run is the delivery worker: it sends due deliveries (Workers at a time), retries with backoff, and prunes
// the log once an hour. It returns when ctx is done.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	lastPrune := time.Time{}
	for {
		for {
			n, err := s.ProcessDue(ctx)
			if err != nil && ctx.Err() == nil {
				s.log.Error("notifications: delivery worker", "err", err)
			}
			if n < 100 || ctx.Err() != nil {
				break
			}
		}
		if s.now().Sub(lastPrune) >= time.Hour {
			if _, err := s.Prune(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("notifications: prune delivery log", "err", err)
			}
			lastPrune = s.now()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
	}
}

// ProcessDue sends up to 100 due deliveries and returns how many it picked up.
func (s *Service) ProcessDue(ctx context.Context) (int, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id FROM notification_deliveries
		WHERE status = 'pending' AND next_attempt_at <= ? ORDER BY next_attempt_at LIMIT 100`, s.now().UnixMilli())
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	sem := make(chan struct{}, s.d.Workers)
	var wg sync.WaitGroup
	for _, id := range ids {
		s.mu.Lock()
		busy := s.inFlight[id]
		s.inFlight[id] = true
		s.mu.Unlock()
		if busy {
			continue
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(id int64) {
			defer func() {
				<-sem
				s.mu.Lock()
				delete(s.inFlight, id)
				s.mu.Unlock()
				wg.Done()
			}()
			if err := s.attempt(ctx, id); err != nil && ctx.Err() == nil {
				s.log.Error("notifications: delivery", "delivery", id, "err", err)
			}
		}(id)
	}
	wg.Wait()
	return len(ids), nil
}

type deliveryRow struct {
	id                  int64
	channel, user       sql.NullInt64
	kind, message       string
	status              string
	attempts            int
	subjectType, source string
}

// attempt sends one delivery once and records the result.
func (s *Service) attempt(ctx context.Context, id int64) error {
	var r deliveryRow
	var subj sql.NullString
	err := s.db.Read().QueryRowContext(ctx, `SELECT id, channel_id, user_id, kind, message, status, attempts, subject_type, source
		FROM notification_deliveries WHERE id = ?`, id).
		Scan(&r.id, &r.channel, &r.user, &r.kind, &r.message, &r.status, &r.attempts, &subj, &r.source)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.status != StatusPending {
		return nil
	}
	var m Message
	if err := json.Unmarshal([]byte(r.message), &m); err != nil {
		return s.finish(ctx, id, r.attempts+1, StatusFailed, Result{}, "bad stored message: "+err.Error())
	}
	m.DeliveryID = id
	res, sendErr, skip := s.sendOne(ctx, r.channel, r.user, r.kind, m)
	attempts := r.attempts + 1
	switch {
	case skip != "":
		return s.finish(ctx, id, attempts, StatusSkipped, res, skip)
	case sendErr == nil:
		return s.finish(ctx, id, attempts, StatusDelivered, res, "")
	default:
		var p *PermanentError
		if errors.As(sendErr, &p) || attempts >= s.d.MaxAttempts {
			return s.finish(ctx, id, attempts, StatusFailed, res, sendErr.Error())
		}
		return s.retryLater(ctx, id, attempts, res, sendErr.Error())
	}
}

// sendOne resolves the target and sends. skip is a reason when there is nothing to send to.
func (s *Service) sendOne(ctx context.Context, channel, user sql.NullInt64, kind string, m Message) (Result, error, string) {
	ad, ok := s.d.Adapters[kind]
	if !ok {
		return Result{}, nil, "no adapter for channel kind " + kind
	}
	var set Settings
	if channel.Valid {
		r, err := loadChannel(ctx, s.db.Read(), channel.Int64)
		if errors.Is(err, ErrNotFound) {
			return Result{}, nil, "channel deleted"
		}
		if err != nil {
			return Result{}, err, ""
		}
		if r.enabled == 0 {
			return Result{}, nil, "channel disabled"
		}
		if set, err = s.settings(r); err != nil {
			return Result{}, Permanent(err), ""
		}
	} else {
		if s.d.Users == nil {
			return Result{}, nil, "no user directory"
		}
		rc, err := s.d.Users.Recipient(ctx, user.Int64)
		if err != nil {
			return Result{}, err, ""
		}
		if !rc.Active || rc.Email == "" {
			return Result{}, nil, "user has no e-mail address or is deactivated"
		}
		set = Settings{"to": rc.Email}
	}
	brand, err := s.d.Branding.NotificationBrand(ctx)
	if err != nil {
		return Result{}, err, ""
	}
	m.Brand = brand
	sctx, cancel := context.WithTimeout(ctx, s.d.SendTimeout)
	defer cancel()
	res, err := ad.Send(sctx, set, m)
	if errors.Is(err, ErrEmailOff) {
		return res, nil, "e-mail is not configured"
	}
	return res, err, ""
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
	s = strings.ToValidUTF8(s, "?")
	if len(s) > 1000 {
		s = truncate(s, 990)
	}
	return s
}

func (s *Service) finish(ctx context.Context, id int64, attempts int, status string, res Result, msg string) error {
	now := s.now().UnixMilli()
	var delivered any
	if status == StatusDelivered {
		delivered = now
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET status = ?, attempts = ?, next_attempt_at = NULL,
			response_code = ?, last_error = ?, updated_at = ?, delivered_at = ? WHERE id = ? AND status = 'pending'`,
			status, attempts, nullCode(res.Code), clip(msg), now, delivered, id)
		return err
	})
}

func (s *Service) retryLater(ctx context.Context, id int64, attempts int, res Result, msg string) error {
	now := s.now()
	next := now.Add(backoff(attempts)).UnixMilli()
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET attempts = ?, next_attempt_at = ?, response_code = ?,
			last_error = ?, updated_at = ? WHERE id = ? AND status = 'pending'`,
			attempts, next, nullCode(res.Code), clip(msg), now.UnixMilli(), id)
		return err
	})
}

// SendTest sends a test message to a channel now (not queued, not retried), logs it as a delivery with
// source test, records notification_channel.test activity and returns the delivery. A failed send is not an
// error of SendTest: the delivery says what went wrong.
func (s *Service) SendTest(ctx context.Context, a activity.Actor, channelID int64) (Delivery, error) {
	if err := validActor(a); err != nil {
		return Delivery{}, err
	}
	r, err := loadChannel(ctx, s.db.Read(), channelID)
	if err != nil {
		return Delivery{}, err
	}
	m := Message{Event: "test", Title: "Test notification", Headline: "This channel works",
		Text: "Sent from the channel settings by " + a.Name + ". Alerts for this channel will look like this.",
		URL:  strings.TrimRight(s.d.BaseURL, "/"), Level: "info", At: s.now(),
		Fields: []Field{{Name: "Channel", Value: r.name}, {Name: "Kind", Value: r.kind}}}
	mj, _ := json.Marshal(m)
	now := s.now().UnixMilli()
	var id int64
	// Insert first so the message carries its delivery id. The row starts as failed (the worker never picks it
	// up) and says so if the process stops before the send finishes.
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		return tx.QueryRowContext(ctx, `INSERT INTO notification_deliveries (channel_id, kind, source, message, status,
			last_error, created_at, updated_at) VALUES (?, ?, 'test', ?, 'failed', 'test did not finish', ?, ?) RETURNING id`,
			channelID, r.kind, string(mj), now, now).Scan(&id)
	})
	if err != nil {
		return Delivery{}, err
	}
	m.DeliveryID = id
	r.enabled = 1 // a test also works on a disabled channel
	res, sendErr, skip := s.sendOneRow(ctx, r, m)
	status, msg := StatusDelivered, ""
	switch {
	case skip != "":
		status, msg = StatusSkipped, skip
	case sendErr != nil:
		status, msg = StatusFailed, sendErr.Error()
	}
	done := s.now().UnixMilli()
	var delivered any
	if status == StatusDelivered {
		delivered = done
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET status = ?, attempts = 1, next_attempt_at = NULL,
			response_code = ?, last_error = ?, updated_at = ?, delivered_at = ? WHERE id = ?`,
			status, nullCode(res.Code), clip(msg), done, delivered, id); err != nil {
			return err
		}
		return activity.Record(ctx, tx, time.UnixMilli(done).UTC(), a, activity.Entry{Action: "notification_channel.test",
			TargetType: "notification_channel", TargetID: channelID,
			Details: map[string]any{"name": r.name, "status": status, "delivery_id": id}})
	})
	if err != nil {
		return Delivery{}, err
	}
	return s.GetDelivery(ctx, id)
}

func (s *Service) sendOneRow(ctx context.Context, r channelRow, m Message) (Result, error, string) {
	ad, ok := s.d.Adapters[r.kind]
	if !ok {
		return Result{}, nil, "no adapter for channel kind " + r.kind
	}
	set, err := s.settings(r)
	if err != nil {
		return Result{}, err, ""
	}
	brand, err := s.d.Branding.NotificationBrand(ctx)
	if err != nil {
		return Result{}, err, ""
	}
	m.Brand = brand
	sctx, cancel := context.WithTimeout(ctx, s.d.SendTimeout)
	defer cancel()
	res, err := ad.Send(sctx, set, m)
	if errors.Is(err, ErrEmailOff) {
		return res, nil, "e-mail is not configured"
	}
	return res, err, ""
}

// DeliveryFilter selects delivery log rows, newest first. Before is a cursor: only ids below it.
type DeliveryFilter struct {
	ChannelID int64
	RuleID    int64
	Status    string
	Before    int64
	Limit     int // 1-200, default 50
}

const deliveryCols = `id, channel_id, user_id, kind, source, rule_id, subject_type, subject_id, message, status, attempts,
	next_attempt_at, response_code, last_error, created_at, updated_at, delivered_at`

func scanDelivery(r interface{ Scan(...any) error }) (Delivery, error) {
	var d Delivery
	var ch, us, rule, sid, next, code, delivered sql.NullInt64
	var stype, lastErr sql.NullString
	var created, updated int64
	var msg string
	if err := r.Scan(&d.ID, &ch, &us, &d.Kind, &d.Source, &rule, &stype, &sid, &msg, &d.Status, &d.Attempts, &next, &code,
		&lastErr, &created, &updated, &delivered); err != nil {
		return d, err
	}
	d.ChannelID, d.UserID, d.RuleID, d.SubjectID = ch.Int64, us.Int64, rule.Int64, sid.Int64
	d.SubjectType, d.LastError, d.ResponseCode = stype.String, lastErr.String, int(code.Int64)
	d.CreatedAt, d.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	if next.Valid {
		t := time.UnixMilli(next.Int64).UTC()
		d.NextAttempt = &t
	}
	if delivered.Valid {
		t := time.UnixMilli(delivered.Int64).UTC()
		d.DeliveredAt = &t
	}
	var m Message
	if json.Unmarshal([]byte(msg), &m) == nil {
		d.Event, d.Title = m.Event, m.Title
	}
	return d, nil
}

// GetDelivery returns one delivery.
func (s *Service) GetDelivery(ctx context.Context, id int64) (Delivery, error) {
	d, err := scanDelivery(s.db.Read().QueryRowContext(ctx, `SELECT `+deliveryCols+` FROM notification_deliveries WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, fmt.Errorf("%w: delivery %d", ErrNotFound, id)
	}
	return d, err
}

// ListDeliveries returns delivery log rows, newest first.
func (s *Service) ListDeliveries(ctx context.Context, f DeliveryFilter) ([]Delivery, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	var where []string
	var args []any
	if f.ChannelID != 0 {
		where, args = append(where, "channel_id = ?"), append(args, f.ChannelID)
	}
	if f.RuleID != 0 {
		where, args = append(where, "rule_id = ?"), append(args, f.RuleID)
	}
	if f.Status != "" {
		where, args = append(where, "status = ?"), append(args, f.Status)
	}
	if f.Before > 0 {
		where, args = append(where, "id < ?"), append(args, f.Before)
	}
	q := `SELECT ` + deliveryCols + ` FROM notification_deliveries`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	// Newest first; created_at then id (ids only grow) walks the (…, created_at) indexes, whose entries end
	// in the rowid, without a sort.
	q += " ORDER BY created_at DESC, id DESC LIMIT ?"
	args = append(args, f.Limit)
	rows, err := s.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Prune deletes finished deliveries older than the retention, 1,000 per transaction so ingest interleaves.
func (s *Service) Prune(ctx context.Context) (int64, error) {
	cutoff := s.now().Add(-s.d.Retention).UnixMilli()
	var total int64
	for {
		var n int64
		err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			res, err := tx.ExecContext(ctx, `DELETE FROM notification_deliveries WHERE id IN (SELECT id FROM notification_deliveries
				WHERE created_at < ? AND status <> 'pending' LIMIT 1000)`, cutoff)
			if err != nil {
				return err
			}
			n, err = res.RowsAffected()
			return err
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < 1000 {
			return total, nil
		}
	}
}
