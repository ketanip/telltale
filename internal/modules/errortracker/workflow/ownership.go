package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/db"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// Ownership rule kinds.
const (
	RulePath = "path"
	RuleURL  = "url"
)

// OwnershipActorName is the activity actor of automatic assignment (system, D18).
const OwnershipActorName = "ownership"

// OwnershipRule assigns new issues of a project whose stack has a file matching Pattern (kind path), or
// whose first event's request URL matches it (kind url), to AssigneeUserID. Patterns use * for any run of
// characters (also across "/") and ? for one character; URLs match case-insensitively, paths exactly.
// Rules are tried in (Position, ID) order; the first match wins.
type OwnershipRule struct {
	ID             int64
	ProjectID      int64
	Kind           string
	Pattern        string
	AssigneeUserID int64
	Position       int
}

// RuleUpdate changes a rule; nil fields stay.
type RuleUpdate struct {
	Pattern        *string
	AssigneeUserID *int64
	Position       *int
}

func ruleActivity(ctx context.Context, tx bun.Tx, now int64, a activity.Actor, action string, r OwnershipRule, extra map[string]any) error {
	d := map[string]any{"kind": r.Kind, "pattern": r.Pattern, "assignee_user_id": r.AssigneeUserID, "position": r.Position}
	for k, v := range extra {
		d[k] = v
	}
	return activity.Record(ctx, tx, time.UnixMilli(now).UTC(), a, activity.Entry{
		Action: action, TargetType: "ownership_rule", TargetID: r.ID, ProjectID: r.ProjectID, Details: d})
}

func validateRule(kind, pattern string, assignee int64) error {
	if kind != RulePath && kind != RuleURL {
		return fmt.Errorf("%w: rule kind must be %s or %s", ErrInvalid, RulePath, RuleURL)
	}
	if n := len(strings.TrimSpace(pattern)); n < 1 || len(pattern) > 512 {
		return fmt.Errorf("%w: pattern must be 1-512 characters", ErrInvalid)
	}
	if assignee <= 0 {
		return fmt.Errorf("%w: a rule needs an assignee", ErrInvalid)
	}
	return nil
}

// AddOwnershipRule adds a rule at the end of the project's list.
func (s *Service) AddOwnershipRule(ctx context.Context, actor activity.Actor, projectID int64, kind, pattern string, assigneeUserID int64) (OwnershipRule, error) {
	var r OwnershipRule
	if err := s.validActor(actor); err != nil {
		return r, err
	}
	pattern = strings.TrimSpace(pattern)
	if err := validateRule(kind, pattern, assigneeUserID); err != nil {
		return r, err
	}
	if err := s.checkUser(ctx, assigneeUserID); err != nil {
		return r, err
	}
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now().UnixMilli()
		var exists int64
		if err := tx.Tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE id = ?`, projectID).Scan(&exists); err != nil {
			return fmt.Errorf("%w: project %d", ErrNotFound, projectID)
		}
		var pos int
		if err := tx.Tx.QueryRowContext(ctx, `SELECT COALESCE(max(position) + 1, 0) FROM ownership_rules WHERE project_id = ?`, projectID).Scan(&pos); err != nil {
			return err
		}
		res, err := tx.Tx.ExecContext(ctx, `INSERT INTO ownership_rules (project_id, kind, pattern, assignee_user_id, position, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, projectID, kind, pattern, assigneeUserID, pos, now, now)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		r = OwnershipRule{ID: id, ProjectID: projectID, Kind: kind, Pattern: pattern, AssigneeUserID: assigneeUserID, Position: pos}
		return ruleActivity(ctx, tx, now, actor, "ownership.create", r, nil)
	})
	return r, err
}

// UpdateOwnershipRule changes a rule.
func (s *Service) UpdateOwnershipRule(ctx context.Context, actor activity.Actor, ruleID int64, u RuleUpdate) (OwnershipRule, error) {
	var r OwnershipRule
	if err := s.validActor(actor); err != nil {
		return r, err
	}
	if u.AssigneeUserID != nil {
		if err := s.checkUser(ctx, *u.AssigneeUserID); err != nil {
			return r, err
		}
	}
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now().UnixMilli()
		old, err := loadRule(ctx, tx.Tx, ruleID)
		if err != nil {
			return err
		}
		r = old
		if u.Pattern != nil {
			r.Pattern = strings.TrimSpace(*u.Pattern)
		}
		if u.AssigneeUserID != nil {
			r.AssigneeUserID = *u.AssigneeUserID
		}
		if u.Position != nil {
			r.Position = *u.Position
		}
		if r.Position < 0 {
			return fmt.Errorf("%w: bad position", ErrInvalid)
		}
		if err := validateRule(r.Kind, r.Pattern, r.AssigneeUserID); err != nil {
			return err
		}
		if _, err := tx.Tx.ExecContext(ctx, `UPDATE ownership_rules SET pattern = ?, assignee_user_id = ?, position = ?, updated_at = ? WHERE id = ?`,
			r.Pattern, r.AssigneeUserID, r.Position, now, ruleID); err != nil {
			return err
		}
		return ruleActivity(ctx, tx, now, actor, "ownership.update", r, map[string]any{"previous_pattern": old.Pattern,
			"previous_assignee_user_id": old.AssigneeUserID})
	})
	return r, err
}

// DeleteOwnershipRule removes a rule.
func (s *Service) DeleteOwnershipRule(ctx context.Context, actor activity.Actor, ruleID int64) error {
	if err := s.validActor(actor); err != nil {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now().UnixMilli()
		r, err := loadRule(ctx, tx.Tx, ruleID)
		if err != nil {
			return err
		}
		if _, err := tx.Tx.ExecContext(ctx, `DELETE FROM ownership_rules WHERE id = ?`, ruleID); err != nil {
			return err
		}
		return ruleActivity(ctx, tx, now, actor, "ownership.delete", r, nil)
	})
}

// ListOwnershipRules returns a project's rules in evaluation order.
func (s *Service) ListOwnershipRules(ctx context.Context, projectID int64) ([]OwnershipRule, error) {
	return listRules(ctx, s.db.Read(), projectID)
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func listRules(ctx context.Context, q queryer, projectID int64) ([]OwnershipRule, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, project_id, kind, pattern, assignee_user_id, position FROM ownership_rules
		WHERE project_id = ? ORDER BY position, id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OwnershipRule
	for rows.Next() {
		var r OwnershipRule
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.Kind, &r.Pattern, &r.AssigneeUserID, &r.Position); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func loadRule(ctx context.Context, tx *sql.Tx, id int64) (OwnershipRule, error) {
	var r OwnershipRule
	err := tx.QueryRowContext(ctx, `SELECT id, project_id, kind, pattern, assignee_user_id, position FROM ownership_rules WHERE id = ?`, id).
		Scan(&r.ID, &r.ProjectID, &r.Kind, &r.Pattern, &r.AssigneeUserID, &r.Position)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("%w: ownership rule %d", ErrNotFound, id)
	}
	return r, err
}

// IssueFacts is what rules match against: stack frame file names and the request URL of an issue's first
// event.
type IssueFacts struct {
	Paths []string
	URL   string
}

// MatchRule returns the first rule (in the given order) that matches the facts.
func MatchRule(rules []OwnershipRule, f IssueFacts) (OwnershipRule, bool) {
	for _, r := range rules {
		switch r.Kind {
		case RulePath:
			for _, p := range f.Paths {
				if globMatch(r.Pattern, p, false) {
					return r, true
				}
			}
		case RuleURL:
			if f.URL != "" && globMatch(r.Pattern, f.URL, true) {
				return r, true
			}
		}
	}
	return OwnershipRule{}, false
}

// globMatch matches s against pattern: * = any run (including empty), ? = one character. The whole string
// must match.
func globMatch(pattern, s string, fold bool) bool {
	if fold {
		pattern, s = strings.ToLower(pattern), strings.ToLower(s)
	}
	p, t := []rune(pattern), []rune(s)
	pi, ti, star, mark := 0, 0, -1, 0
	for ti < len(t) {
		switch {
		case pi < len(p) && (p[pi] == '?' || (p[pi] != '*' && p[pi] == t[ti])):
			pi++
			ti++
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, ti
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			ti = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// factsOf reads the facts of an issue from its metadata and its first event's payload (when still stored).
func factsOf(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, c errortracker.IssueCreated, metadata string) IssueFacts {
	var f IssueFacts
	var md struct {
		Filename string `json:"filename"`
	}
	_ = json.Unmarshal([]byte(metadata), &md)
	if md.Filename != "" {
		f.Paths = append(f.Paths, md.Filename)
	}
	idBytes, err := hexBytes(c.EventID)
	if err != nil {
		return f
	}
	var comp []byte
	if err := q.QueryRowContext(ctx, `SELECT payload FROM events WHERE project_id = ? AND event_id = ?`, c.ProjectID, idBytes).Scan(&comp); err != nil {
		return f
	}
	raw, err := errortracker.DecodePayload(comp)
	if err != nil {
		return f
	}
	var ev struct {
		Request struct {
			URL string `json:"url"`
		} `json:"request"`
		Exception struct {
			Values []struct {
				Stacktrace struct {
					Frames []struct {
						Filename string `json:"filename"`
						AbsPath  string `json:"abs_path"`
					} `json:"frames"`
				} `json:"stacktrace"`
			} `json:"values"`
		} `json:"exception"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return f
	}
	f.URL = ev.Request.URL
	for _, v := range ev.Exception.Values {
		for _, fr := range v.Stacktrace.Frames {
			if fr.Filename != "" {
				f.Paths = append(f.Paths, fr.Filename)
			}
			if fr.AbsPath != "" {
				f.Paths = append(f.Paths, fr.AbsPath)
			}
		}
	}
	return f
}

func hexBytes(h string) ([]byte, error) {
	if len(h) != 32 {
		return nil, errors.New("bad event id")
	}
	out := make([]byte, 16)
	for i := 0; i < 16; i++ {
		var b byte
		for _, c := range []byte(h[i*2 : i*2+2]) {
			b <<= 4
			switch {
			case c >= '0' && c <= '9':
				b |= c - '0'
			case c >= 'a' && c <= 'f':
				b |= c - 'a' + 10
			case c >= 'A' && c <= 'F':
				b |= c - 'A' + 10
			default:
				return nil, errors.New("bad event id")
			}
		}
		out[i] = b
	}
	return out, nil
}

// OwnershipAssigner assigns new issues by the project's ownership rules (D15). It is a post-commit
// subscriber on errortracker.TopicIssueCreated, so the batch writer stays untouched.
type OwnershipAssigner struct {
	db    *db.DB
	clock clock.Clock
	log   *slog.Logger
	users UserChecker
}

// NewOwnershipAssigner returns an assigner. users may be nil.
func NewOwnershipAssigner(d *db.DB, clk clock.Clock, users UserChecker, log *slog.Logger) *OwnershipAssigner {
	if clk == nil {
		clk = clock.System{}
	}
	if log == nil {
		log = slog.Default()
	}
	return &OwnershipAssigner{db: d, clock: clk, log: log, users: users}
}

// Subscribe registers the assigner on the bus; the returned function cancels it.
func (a *OwnershipAssigner) Subscribe(sub eventbus.Subscriber) (cancel func()) {
	return sub.Subscribe(func(ctx context.Context, e eventbus.Event) {
		c, ok := e.(errortracker.IssueCreated)
		if !ok {
			return
		}
		if _, err := a.Assign(ctx, c); err != nil {
			a.log.Error("ownership assign", "issue", c.IssueID, "err", err)
		}
	}, errortracker.TopicIssueCreated)
}

// Assign evaluates the project's rules for a new issue and assigns it to the first match's user, if it
// still has no assignee. It returns the assigned user id (0 = no rule matched or already assigned).
func (a *OwnershipAssigner) Assign(ctx context.Context, c errortracker.IssueCreated) (int64, error) {
	rules, err := listRules(ctx, a.db.Read(), c.ProjectID)
	if err != nil || len(rules) == 0 {
		return 0, err
	}
	var metadata string
	if err := a.db.Read().QueryRowContext(ctx, `SELECT metadata FROM issues WHERE id = ?`, c.IssueID).Scan(&metadata); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil // deleted or merged since
		}
		return 0, err
	}
	rule, ok := MatchRule(rules, factsOf(ctx, a.db.Read(), c, metadata))
	if !ok {
		return 0, nil
	}
	if a.users != nil {
		if exists, err := a.users.UserExists(ctx, rule.AssigneeUserID); err != nil || !exists {
			return 0, err
		}
	}
	var assigned int64
	err = a.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		assigned = 0
		now := a.clock.Now().UnixMilli()
		res, err := tx.Tx.ExecContext(ctx, `UPDATE issues SET assignee_user_id = ?, updated_at = ? WHERE id = ? AND assignee_user_id IS NULL`,
			rule.AssigneeUserID, now, c.IssueID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		assigned = rule.AssigneeUserID
		return activity.Record(ctx, tx, time.UnixMilli(now).UTC(), activity.SystemActor(OwnershipActorName), activity.Entry{
			Action: "issue.assign", TargetType: "issue", TargetID: c.IssueID, ProjectID: c.ProjectID,
			Details: map[string]any{"assignee_user_id": rule.AssigneeUserID, "rule_id": rule.ID, "rule_kind": rule.Kind, "rule_pattern": rule.Pattern}})
	})
	return assigned, err
}
