package agentwork

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker/search"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
)

// Sealer encrypts trigger signing secrets at rest (rule 10): the notifications AES-256-GCM sealer
// (notifications.NewAESSealer) satisfies it.
type Sealer interface {
	Seal(plain, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// Matcher reports whether an issue matches a search query within its project.
type Matcher interface {
	Matches(ctx context.Context, projectID, issueID int64, query string) (bool, error)
}

// SearchMatcher is the Matcher over the issue search: it runs the query in the issue's project, sorted by
// last seen, and looks for the issue in the first MatchWindow results. A trigger fires right after the
// issue got an event, so it sorts at or near the top; under a flood of newer events it may be missed.
type SearchMatcher struct{ Search search.Searcher }

// MatchWindow is how many of the newest matching issues SearchMatcher looks at.
const MatchWindow = search.MaxLimit

// Matches implements Matcher.
func (m SearchMatcher) Matches(ctx context.Context, projectID, issueID int64, query string) (bool, error) {
	q, err := search.Parse(query)
	if err != nil {
		return false, err
	}
	q.ProjectIDs, q.Sort = []int64{projectID}, search.SortLastSeen
	res, err := m.Search.Run(ctx, q, search.Page{Limit: MatchWindow})
	if err != nil {
		return false, err
	}
	for _, i := range res.Issues {
		if i.ID == issueID {
			return true, nil
		}
	}
	return false, nil
}

// Trigger defaults and limits.
const (
	DefaultMaxPerHour = 30
	MaxMaxPerHour     = 3600
	minSecret         = 16
	maxSecret         = 256
	maxTriggerURL     = 2048
)

// Trigger is an agent trigger as the API shows it (the secret is never returned, rule 10).
type Trigger struct {
	ID          int64
	ProjectID   int64
	Name        string
	OnCreated   bool
	OnRegressed bool
	Query       string
	URL         string
	MaxPerHour  int
	Enabled     bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// TriggerInput creates or (with pointers left nil) updates a trigger. Secret is the HMAC signing secret,
// 16 to 256 characters; required on create, write-only.
type TriggerInput struct {
	Name        *string
	OnCreated   *bool
	OnRegressed *bool
	Query       *string
	URL         *string
	Secret      *string
	MaxPerHour  *int
	Enabled     *bool
}

// TriggerDeps are the ports of Triggers / Dispatcher.
type TriggerDeps struct {
	DB      DB
	Clock   clock.Clock
	Sealer  Sealer // required
	Matcher Matcher
	// HTTP sends the webhooks; use notifications.NewHTTPClient(allow_private_targets, timeout) for its
	// SSRF guard. nil = a 10 s client without the guard (tests only).
	HTTP *http.Client
	// BaseURL is config.BaseURL(): every link in a payload is built from it (D19).
	BaseURL string
	Logger  *slog.Logger
	// Retention of the delivery log; 0 = 30 days.
	Retention time.Duration
	// MaxAttempts per delivery; 0 = 6.
	MaxAttempts int
}

// Triggers manages agent triggers and sends their webhooks (Dispatcher methods are on the same type).
type Triggers struct {
	d   TriggerDeps
	db  DB
	clk clock.Clock
	log *slog.Logger

	wake     chan struct{}
	mu       sync.Mutex
	inFlight map[int64]bool
	signals  chan signal
}

// NewTriggers returns the trigger service.
func NewTriggers(d TriggerDeps) (*Triggers, error) {
	if d.DB == nil || d.Sealer == nil {
		return nil, errors.New("agentwork: triggers need DB and Sealer")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.HTTP == nil {
		d.HTTP = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	if d.Retention <= 0 {
		d.Retention = 30 * 24 * time.Hour
	}
	if d.MaxAttempts <= 0 {
		d.MaxAttempts = 6
	}
	d.BaseURL = strings.TrimRight(d.BaseURL, "/")
	return &Triggers{d: d, db: d.DB, clk: d.Clock, log: d.Logger, wake: make(chan struct{}, 1), inFlight: map[int64]bool{}}, nil
}

func triggerAAD(id int64) []byte { return []byte("agent_trigger:" + strconv.FormatInt(id, 10)) }

const triggerColumns = `id, project_id, name, on_created, on_regressed, query, url, max_per_hour, is_enabled, created_at, updated_at`

func scanTrigger(r interface{ Scan(...any) error }) (Trigger, error) {
	var t Trigger
	var oc, or, en int
	var created, updated int64
	err := r.Scan(&t.ID, &t.ProjectID, &t.Name, &oc, &or, &t.Query, &t.URL, &t.MaxPerHour, &en, &created, &updated)
	t.OnCreated, t.OnRegressed, t.Enabled = oc == 1, or == 1, en == 1
	t.CreatedAt, t.UpdatedAt = fromMS(created), fromMS(updated)
	return t, err
}

func loadTrigger(ctx context.Context, q bun.IDB, id int64) (Trigger, error) {
	t, err := scanTrigger(q.QueryRowContext(ctx, `SELECT `+triggerColumns+` FROM agent_triggers WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return t, fmt.Errorf("%w: trigger %d", ErrNotFound, id)
	}
	return t, err
}

func triggerActor(a activity.Actor) error {
	if err := validActor(a); err != nil {
		return err
	}
	if a.IsAgent() {
		return fmt.Errorf("%w: agents may not configure agent triggers (they send issue data to any URL)", ErrAgentForbidden)
	}
	return nil
}

// apply validates in onto t (create when isNew). It returns the secret to seal ("" = keep).
func applyTrigger(t *Trigger, in TriggerInput, isNew bool) (string, error) {
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if c := utf8.RuneCountInString(n); c < 1 || c > 100 {
			return "", fmt.Errorf("%w: a name is 1 to 100 characters", ErrInvalid)
		}
		t.Name = n
	}
	if in.OnCreated != nil {
		t.OnCreated = *in.OnCreated
	}
	if in.OnRegressed != nil {
		t.OnRegressed = *in.OnRegressed
	}
	if in.Query != nil {
		q := strings.TrimSpace(*in.Query)
		if q != "" {
			if _, err := search.Parse(q); err != nil {
				return "", fmt.Errorf("%w: query: %v", ErrInvalid, err)
			}
		}
		t.Query = q
	}
	if in.URL != nil {
		u := strings.TrimSpace(*in.URL)
		if err := checkURL(u); err != nil || len(u) > maxTriggerURL {
			return "", fmt.Errorf("%w: the URL must be an absolute http(s) URL", ErrInvalid)
		}
		t.URL = u
	}
	if in.MaxPerHour != nil {
		if *in.MaxPerHour < 1 || *in.MaxPerHour > MaxMaxPerHour {
			return "", fmt.Errorf("%w: max_per_hour is 1 to %d", ErrInvalid, MaxMaxPerHour)
		}
		t.MaxPerHour = *in.MaxPerHour
	}
	if in.Enabled != nil {
		t.Enabled = *in.Enabled
	}
	if !t.OnCreated && !t.OnRegressed {
		return "", fmt.Errorf("%w: pick at least one of on_created and on_regressed", ErrInvalid)
	}
	var secret string
	if in.Secret != nil {
		secret = *in.Secret
		if n := len(secret); n < minSecret || n > maxSecret {
			return "", fmt.Errorf("%w: the signing secret is %d to %d characters", ErrInvalid, minSecret, maxSecret)
		}
	}
	if isNew {
		if t.Name == "" || t.URL == "" {
			return "", fmt.Errorf("%w: name and url are required", ErrInvalid)
		}
		if secret == "" {
			return "", fmt.Errorf("%w: a signing secret is required", ErrInvalid)
		}
	}
	return secret, nil
}

func triggerDetails(t Trigger) map[string]any {
	return map[string]any{"name": t.Name, "on_created": t.OnCreated, "on_regressed": t.OnRegressed, "query": t.Query,
		"max_per_hour": t.MaxPerHour, "enabled": t.Enabled}
}

// Create makes a trigger in a project and records agent_trigger.create. People only.
func (s *Triggers) Create(ctx context.Context, actor activity.Actor, projectID int64, in TriggerInput) (Trigger, error) {
	if err := triggerActor(actor); err != nil {
		return Trigger{}, err
	}
	t := Trigger{ProjectID: projectID, OnCreated: true, OnRegressed: true, MaxPerHour: DefaultMaxPerHour, Enabled: true}
	secret, err := applyTrigger(&t, in, true)
	if err != nil {
		return Trigger{}, err
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clk.Now()
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE id = ?`, projectID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%w: project %d", ErrNotFound, projectID)
		}
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO agent_triggers (project_id, name, on_created, on_regressed, query, url, secret,
			max_per_hour, is_enabled, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, X'', ?, ?, ?, ?) RETURNING id`,
			projectID, t.Name, b2i(t.OnCreated), b2i(t.OnRegressed), t.Query, t.URL, t.MaxPerHour, b2i(t.Enabled), ms(now), ms(now)).Scan(&id); err != nil {
			return err
		}
		sealed, err := s.d.Sealer.Seal([]byte(secret), triggerAAD(id))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_triggers SET secret = ? WHERE id = ?`, sealed, id); err != nil {
			return err
		}
		t.ID, t.CreatedAt, t.UpdatedAt = id, now.UTC(), now.UTC()
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "agent_trigger.create", TargetType: "agent_trigger",
			TargetID: id, ProjectID: projectID, Details: triggerDetails(t)})
	})
	if err != nil {
		return Trigger{}, err
	}
	return t, nil
}

// Update changes a trigger (nil fields stay) and records agent_trigger.update. People only.
func (s *Triggers) Update(ctx context.Context, actor activity.Actor, id int64, in TriggerInput) (Trigger, error) {
	if err := triggerActor(actor); err != nil {
		return Trigger{}, err
	}
	var out Trigger
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clk.Now()
		t, err := loadTrigger(ctx, tx, id)
		if err != nil {
			return err
		}
		before := triggerDetails(t)
		secret, err := applyTrigger(&t, in, false)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_triggers SET name = ?, on_created = ?, on_regressed = ?, query = ?, url = ?,
			max_per_hour = ?, is_enabled = ?, updated_at = ? WHERE id = ?`, t.Name, b2i(t.OnCreated), b2i(t.OnRegressed), t.Query, t.URL,
			t.MaxPerHour, b2i(t.Enabled), ms(now), id); err != nil {
			return err
		}
		d := map[string]any{"before": before, "after": triggerDetails(t)}
		if secret != "" {
			sealed, err := s.d.Sealer.Seal([]byte(secret), triggerAAD(id))
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE agent_triggers SET secret = ? WHERE id = ?`, sealed, id); err != nil {
				return err
			}
			d["secret_changed"] = true
		}
		t.UpdatedAt = now.UTC()
		out = t
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "agent_trigger.update", TargetType: "agent_trigger",
			TargetID: id, ProjectID: t.ProjectID, Details: d})
	})
	return out, err
}

// Delete removes a trigger and its delivery log and records agent_trigger.delete. People only (D16).
func (s *Triggers) Delete(ctx context.Context, actor activity.Actor, id int64) error {
	if err := triggerActor(actor); err != nil {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clk.Now()
		t, err := loadTrigger(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_triggers WHERE id = ?`, id); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "agent_trigger.delete", TargetType: "agent_trigger",
			TargetID: id, ProjectID: t.ProjectID, Details: triggerDetails(t)})
	})
}

// Get returns one trigger.
func (s *Triggers) Get(ctx context.Context, id int64) (Trigger, error) {
	return loadTrigger(ctx, s.db.Read(), id)
}

// List returns the triggers of a project (projectID 0 = every project), oldest first.
func (s *Triggers) List(ctx context.Context, projectID int64) ([]Trigger, error) {
	q := `SELECT ` + triggerColumns + ` FROM agent_triggers`
	var args []any
	if projectID != 0 {
		q += ` WHERE project_id = ?`
		args = append(args, projectID)
	}
	rows, err := s.db.Read().QueryContext(ctx, q+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Trigger{}
	for rows.Next() {
		t, err := scanTrigger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
