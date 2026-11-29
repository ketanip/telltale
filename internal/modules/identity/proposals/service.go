package proposals

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
)

// TTL is how long a proposal waits for a person before it expires (D16).
const TTL = 7 * 24 * time.Hour

// Statuses.
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusRejected = "rejected"
	StatusExpired  = "expired"
	StatusFailed   = "failed"
)

// TargetProposal is the target type stored when the change has no single target (bulk operations).
const TargetProposal = "proposal"

// Errors.
var (
	ErrNotFound   = errors.New("proposals: not found")
	ErrNotPending = errors.New("proposals: already decided")
	ErrExpired    = errors.New("proposals: expired")
	ErrInvalid    = errors.New("proposals: invalid input")
	ErrCursor     = errors.New("proposals: invalid cursor")
)

// DB is the database the service needs; *db.DB satisfies it.
type DB interface {
	Write(ctx context.Context, fn func(ctx context.Context, tx bun.Tx) error) error
	Read() bun.IDB
}

// Budget checks an agent's daily action budget inside the write transaction (tokens.Service.CheckBudget).
type Budget interface {
	CheckBudget(ctx context.Context, tx bun.IDB, p tokens.Principal) (int, error)
}

// Options configure the service. Budget nil skips the budget check on Create.
type Options struct {
	Clock  clock.Clock
	Budget Budget
	Logger *slog.Logger
}

// Service stores and decides proposals.
type Service struct {
	db     DB
	clk    clock.Clock
	budget Budget
	log    *slog.Logger

	decide sync.Mutex // one approval or rejection at a time: a proposal is never replayed twice
}

// New returns a Service on d.
func New(d DB, o Options) *Service {
	if o.Clock == nil {
		o.Clock = clock.System{}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Service{db: d, clk: o.Clock, budget: o.Budget, log: o.Logger}
}

// Proposal is one stored proposal.
type Proposal struct {
	ID          int64
	TokenID     int64
	AgentName   string
	Via         string
	Action      string
	TargetType  string
	TargetID    int64 // 0 = none
	ProjectID   int64 // 0 = org-wide or unknown
	OperationID string
	Method      string
	PathParams  map[string]string
	Payload     json.RawMessage // nil = no body

	Status          string // the stored status; see Effective
	DecidedByUserID int64
	DecidedByName   string
	DecisionNote    string
	CreatedAt       time.Time
	ExpiresAt       time.Time
	DecidedAt       *time.Time
	Result          json.RawMessage // JSON object, nil until decided
}

// Effective is the status to show at now: a pending proposal past its expiry is expired even before the
// sweep has marked it.
func (p Proposal) Effective(now time.Time) string {
	if p.Status == StatusPending && !now.Before(p.ExpiresAt) {
		return StatusExpired
	}
	return p.Status
}

// NewProposal is a change an approval-mode agent asked for.
type NewProposal struct {
	Token       tokens.Principal // the agent
	Via         string           // api, cli or mcp
	Action      string
	TargetType  string // "" = no single target (stored as "proposal")
	TargetID    int64
	ProjectID   int64
	OperationID string
	Method      string
	PathParams  map[string]string
	Payload     json.RawMessage // nil or empty = no body; otherwise valid JSON
}

func (s *Service) agentActor(p Proposal, trust string) activity.Actor {
	return activity.AgentActor(p.TokenID, p.AgentName, p.Via, trust)
}

// entryTarget is the activity target of a proposal's entries: the change's target, or the proposal itself.
func entryTarget(p Proposal) (string, int64) {
	if p.TargetType == TargetProposal || p.TargetID == 0 {
		return TargetProposal, p.ID
	}
	return p.TargetType, p.TargetID
}

// Create stores a proposal and writes proposal.create by the agent, in one transaction. The agent's daily
// budget is checked in that transaction (a proposal is an action: it costs one unit, and the replay on
// approval costs another).
func (s *Service) Create(ctx context.Context, in NewProposal) (Proposal, error) {
	if !in.Token.IsAgent() {
		return Proposal{}, fmt.Errorf("%w: only agent tokens make proposals", ErrInvalid)
	}
	switch in.Via {
	case activity.ViaAPI, activity.ViaCLI, activity.ViaMCP:
	default:
		return Proposal{}, fmt.Errorf("%w: via must be api, cli or mcp", ErrInvalid)
	}
	method := strings.ToUpper(in.Method)
	switch method {
	case "POST", "PUT", "PATCH", "DELETE":
	default:
		return Proposal{}, fmt.Errorf("%w: method %q is not a change", ErrInvalid, in.Method)
	}
	if in.Action == "" || len(in.Action) > 100 || in.OperationID == "" || len(in.OperationID) > 100 {
		return Proposal{}, fmt.Errorf("%w: action and operation are required", ErrInvalid)
	}
	var payload json.RawMessage
	if len(strings.TrimSpace(string(in.Payload))) > 0 {
		if !json.Valid(in.Payload) {
			return Proposal{}, fmt.Errorf("%w: the request body is not JSON", ErrInvalid)
		}
		payload = append(json.RawMessage(nil), in.Payload...)
	}
	params := in.PathParams
	if params == nil {
		params = map[string]string{}
	}
	pj, err := json.Marshal(params)
	if err != nil {
		return Proposal{}, err
	}
	tt, tid := in.TargetType, in.TargetID
	if tt == "" {
		tt, tid = TargetProposal, 0
	}
	now := s.clk.Now()
	p := Proposal{TokenID: in.Token.TokenID, AgentName: in.Token.Name, Via: in.Via, Action: in.Action,
		TargetType: tt, TargetID: tid, ProjectID: in.ProjectID, OperationID: in.OperationID, Method: method,
		PathParams: params, Payload: payload, Status: StatusPending,
		CreatedAt: time.UnixMilli(now.UnixMilli()), ExpiresAt: time.UnixMilli(now.Add(TTL).UnixMilli())}
	actor := s.agentActor(p, in.Token.TrustLevel)
	if err := actor.Validate(); err != nil {
		return Proposal{}, fmt.Errorf("%w: agent: %v", ErrInvalid, err)
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if s.budget != nil {
			if _, err := s.budget.CheckBudget(ctx, tx, in.Token); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO proposals
			(token_id, agent_name, via, action, target_type, target_id, project_id, operation_id, method,
			 path_params, payload, status, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?)`,
			p.TokenID, p.AgentName, p.Via, p.Action, p.TargetType, nullID(p.TargetID), nullID(p.ProjectID),
			p.OperationID, p.Method, string(pj), nullRaw(p.Payload), p.CreatedAt.UnixMilli(), p.ExpiresAt.UnixMilli())
		if err != nil {
			return err
		}
		if p.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		ttype, tidv := entryTarget(p)
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "proposal.create", TargetType: ttype,
			TargetID: tidv, ProjectID: p.ProjectID, Details: map[string]any{
				"proposal_id": p.ID, "proposed_action": p.Action, "operation": p.OperationID,
				"expires_at": p.ExpiresAt.UTC().Format(time.RFC3339)}})
	})
	if err != nil {
		if errors.Is(err, tokens.ErrBudgetExhausted) {
			return Proposal{}, err
		}
		return Proposal{}, fmt.Errorf("create proposal: %w", err)
	}
	return p, nil
}

const columns = `id, token_id, agent_name, via, action, target_type, target_id, project_id, operation_id, method,
	path_params, payload, status, decided_by_user_id, decided_by_name, decision_note, created_at, expires_at,
	decided_at, result`

// Get returns one proposal.
func (s *Service) Get(ctx context.Context, id int64) (Proposal, error) {
	return s.get(ctx, s.db.Read(), id)
}

func (s *Service) get(ctx context.Context, q bun.IDB, id int64) (Proposal, error) {
	p, err := scan(q.QueryRowContext(ctx, `SELECT `+columns+` FROM proposals WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Proposal{}, ErrNotFound
	}
	return p, err
}

// Filter selects proposals for List.
type Filter struct {
	// Status: pending (not yet expired), approved, rejected, expired (swept or past expiry), failed; ""
	// = all.
	Status  string
	TokenID int64 // 0 = every agent
	Limit   int   // default 25, at most 100
	Cursor  string
}

// List returns proposals newest first and the cursor of the next page ("" when there is none).
func (s *Service) List(ctx context.Context, f Filter) ([]Proposal, string, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 25
	}
	if limit > 100 {
		limit = 100
	}
	now := s.clk.Now().UnixMilli()
	q := `SELECT ` + columns + ` FROM proposals WHERE 1 = 1`
	var args []any
	switch f.Status {
	case "":
	case StatusPending:
		q += ` AND status = 'pending' AND created_at > ?`
		args = append(args, now-TTL.Milliseconds())
	case StatusExpired:
		q += ` AND (status = 'expired' OR (status = 'pending' AND created_at <= ?))`
		args = append(args, now-TTL.Milliseconds())
	case StatusApproved, StatusRejected, StatusFailed:
		q += ` AND status = ?`
		args = append(args, f.Status)
	default:
		return nil, "", fmt.Errorf("%w: unknown status %q", ErrInvalid, f.Status)
	}
	if f.TokenID != 0 {
		q += ` AND token_id = ?`
		args = append(args, f.TokenID)
	}
	if f.Cursor != "" {
		at, id, err := decodeCursor(f.Cursor)
		if err != nil {
			return nil, "", err
		}
		q += ` AND (created_at < ? OR (created_at = ? AND id < ?))`
		args = append(args, at, at, id)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var out []Proposal
	for rows.Next() {
		p, err := scan(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeCursor(last.CreatedAt.UnixMilli(), last.ID)
	}
	return out, next, nil
}

// Outcome is what applying an approved proposal did.
type Outcome struct {
	// Applied: the change happened (status approved). false: it was refused (status failed).
	Applied bool
	// Result is a JSON object stored with the proposal: {"status":200} or {"status":403,"code":...,"detail":...}.
	Result map[string]any
}

// ApplyFunc applies an approved proposal (the API replays the operation as the agent). Returning an error
// leaves the proposal pending (a temporary problem: budget used up today, database busy); an Outcome with
// Applied false marks it failed.
type ApplyFunc func(ctx context.Context, p Proposal) (Outcome, error)

// Approve decides proposal id as approved by approver (a person), applies it through apply and records the
// outcome: status approved or failed, decided_by the approver, and a proposal.approve entry by the approver
// with details.proposed_by naming the agent. ErrNotPending when it was already decided, ErrExpired when it is
// past its expiry (then marked expired).
func (s *Service) Approve(ctx context.Context, approver activity.Actor, id int64, note string, apply ApplyFunc) (Proposal, error) {
	if err := checkDecider(approver, note); err != nil {
		return Proposal{}, err
	}
	s.decide.Lock()
	defer s.decide.Unlock()
	p, err := s.Get(ctx, id)
	if err != nil {
		return Proposal{}, err
	}
	if err := s.checkPending(ctx, p); err != nil {
		return Proposal{}, err
	}
	out, err := apply(ctx, p)
	if err != nil {
		return Proposal{}, err
	}
	status, outcome := StatusApproved, "applied"
	if !out.Applied {
		status, outcome = StatusFailed, "failed"
	}
	if out.Result == nil {
		out.Result = map[string]any{}
	}
	details := map[string]any{"proposal_id": p.ID, "proposed_action": p.Action, "operation": p.OperationID,
		"proposed_by": proposedBy(p), "outcome": outcome, "result": out.Result}
	if note != "" {
		details["note"] = note
	}
	return s.finish(ctx, p, approver, status, note, out.Result, "proposal.approve", details)
}

// Reject decides proposal id as rejected by approver and writes proposal.reject by the approver.
func (s *Service) Reject(ctx context.Context, approver activity.Actor, id int64, note string) (Proposal, error) {
	if err := checkDecider(approver, note); err != nil {
		return Proposal{}, err
	}
	s.decide.Lock()
	defer s.decide.Unlock()
	p, err := s.Get(ctx, id)
	if err != nil {
		return Proposal{}, err
	}
	if err := s.checkPending(ctx, p); err != nil {
		return Proposal{}, err
	}
	details := map[string]any{"proposal_id": p.ID, "proposed_action": p.Action, "operation": p.OperationID,
		"proposed_by": proposedBy(p)}
	if note != "" {
		details["note"] = note
	}
	return s.finish(ctx, p, approver, StatusRejected, note, nil, "proposal.reject", details)
}

func checkDecider(a activity.Actor, note string) error {
	if a.Type != activity.ActorUser {
		return fmt.Errorf("%w: only people approve or reject proposals", ErrInvalid)
	}
	if err := a.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if len(note) > 2000 {
		return fmt.Errorf("%w: the note is longer than 2000 characters", ErrInvalid)
	}
	return nil
}

func (s *Service) checkPending(ctx context.Context, p Proposal) error {
	if p.Status != StatusPending {
		return ErrNotPending
	}
	if p.Effective(s.clk.Now()) == StatusExpired {
		if _, err := s.expire(ctx, []Proposal{p}); err != nil {
			return err
		}
		return ErrExpired
	}
	return nil
}

func proposedBy(p Proposal) map[string]any {
	return map[string]any{"type": string(activity.ActorAgent), "id": p.TokenID, "name": p.AgentName, "via": p.Via}
}

func (s *Service) finish(ctx context.Context, p Proposal, by activity.Actor, status, note string, result map[string]any,
	action string, details map[string]any) (Proposal, error) {
	now := s.clk.Now()
	var rj any
	if result != nil {
		b, err := json.Marshal(result)
		if err != nil {
			return Proposal{}, err
		}
		rj = string(b)
	}
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE proposals SET status = ?, decided_by_user_id = ?, decided_by_name = ?,
			decision_note = ?, decided_at = ?, result = ? WHERE id = ? AND status = 'pending'`,
			status, *by.ID, by.Name, nullStr(note), now.UnixMilli(), rj, p.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			if err == nil {
				err = ErrNotPending
			}
			return err
		}
		tt, tid := entryTarget(p)
		return activity.Record(ctx, tx, now, by, activity.Entry{Action: action, TargetType: tt, TargetID: tid,
			ProjectID: p.ProjectID, Details: details})
	})
	if err != nil {
		if errors.Is(err, ErrNotPending) {
			return Proposal{}, err
		}
		return Proposal{}, fmt.Errorf("decide proposal: %w", err)
	}
	return s.Get(ctx, p.ID)
}

// ExpireDue marks every pending proposal past its expiry as expired, each with a proposal.expire entry by
// the system, and returns how many it marked.
func (s *Service) ExpireDue(ctx context.Context) (int, error) {
	cutoff := s.clk.Now().Add(-TTL).UnixMilli()
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+columns+` FROM proposals
		WHERE status = 'pending' AND created_at <= ? ORDER BY created_at LIMIT 500`, cutoff)
	if err != nil {
		return 0, err
	}
	var due []Proposal
	for rows.Next() {
		p, err := scan(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		due = append(due, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(due) == 0 {
		return 0, err
	}
	return s.expire(ctx, due)
}

var expiryActor = activity.SystemActor("proposals")

func (s *Service) expire(ctx context.Context, ps []Proposal) (int, error) {
	now := s.clk.Now()
	n := 0
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		n = 0
		for _, p := range ps {
			res, err := tx.ExecContext(ctx, `UPDATE proposals SET status = 'expired', decided_at = ?
				WHERE id = ? AND status = 'pending' AND expires_at <= ?`, now.UnixMilli(), p.ID, now.UnixMilli())
			if err != nil {
				return err
			}
			if c, _ := res.RowsAffected(); c != 1 {
				continue
			}
			n++
			tt, tid := entryTarget(p)
			if err := activity.Record(ctx, tx, now, expiryActor, activity.Entry{Action: "proposal.expire",
				TargetType: tt, TargetID: tid, ProjectID: p.ProjectID, Details: map[string]any{
					"proposal_id": p.ID, "proposed_action": p.Action, "proposed_by": proposedBy(p)}}); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}

// Run expires due proposals every interval (one minute if <= 0) until ctx is done.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		if _, err := s.ExpireDue(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("proposals: expiry sweep failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
	}
}

// ---- helpers ------------------------------------------------------------------------------------------

type scanner interface{ Scan(dest ...any) error }

func scan(r scanner) (Proposal, error) {
	var p Proposal
	var targetID, projectID, decidedBy, decidedAt sql.NullInt64
	var payload, decidedName, note, result sql.NullString
	var params string
	var created, expires int64
	if err := r.Scan(&p.ID, &p.TokenID, &p.AgentName, &p.Via, &p.Action, &p.TargetType, &targetID, &projectID,
		&p.OperationID, &p.Method, &params, &payload, &p.Status, &decidedBy, &decidedName, &note, &created, &expires,
		&decidedAt, &result); err != nil {
		return Proposal{}, err
	}
	p.TargetID, p.ProjectID, p.DecidedByUserID = targetID.Int64, projectID.Int64, decidedBy.Int64
	p.DecidedByName, p.DecisionNote = decidedName.String, note.String
	if err := json.Unmarshal([]byte(params), &p.PathParams); err != nil {
		return Proposal{}, fmt.Errorf("proposal %d path params: %w", p.ID, err)
	}
	if payload.Valid {
		p.Payload = json.RawMessage(payload.String)
	}
	if result.Valid {
		p.Result = json.RawMessage(result.String)
	}
	p.CreatedAt, p.ExpiresAt = time.UnixMilli(created), time.UnixMilli(expires)
	if decidedAt.Valid {
		t := time.UnixMilli(decidedAt.Int64)
		p.DecidedAt = &t
	}
	return p, nil
}

func encodeCursor(at, id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(at, 10) + ":" + strconv.FormatInt(id, 10)))
}

func decodeCursor(c string) (int64, int64, error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return 0, 0, ErrCursor
	}
	a, i, ok := strings.Cut(string(b), ":")
	at, err1 := strconv.ParseInt(a, 10, 64)
	id, err2 := strconv.ParseInt(i, 10, 64)
	if !ok || err1 != nil || err2 != nil {
		return 0, 0, ErrCursor
	}
	return at, id, nil
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullRaw(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}
