package agentwork

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Lease limits (D16).
const (
	DefaultLease = 30 * time.Minute
	MinLease     = time.Minute
	MaxLease     = 24 * time.Hour
)

// ClaimExpiryActorName is the system actor that clears expired leases.
const ClaimExpiryActorName = "claim-expiry"

const expiryBatch = 500

// Claim is the live lease on an issue.
type Claim struct {
	IssueID    int64
	HolderType activity.ActorType // user | agent (D18: an agent's claim is always shown as agent)
	HolderID   int64              // users.id or tokens.id
	HolderName string
	ExpiresAt  time.Time
}

// Held reports whether the actor is the holder.
func (c Claim) Held(a activity.Actor) bool {
	return a.ID != nil && c.HolderType == a.Type && c.HolderID == *a.ID
}

func leaseOf(d time.Duration) (time.Duration, error) {
	if d == 0 {
		return DefaultLease, nil
	}
	if d < MinLease || d > MaxLease {
		return 0, fmt.Errorf("%w: a lease is 1 minute to 24 hours", ErrInvalid)
	}
	return d, nil
}

// readClaim reads the claim columns and, when held, the holder's name from the issue's timeline.
// expired leases (not yet cleared by the job) are reported as no claim.
func readClaim(ctx context.Context, q bun.IDB, issueID int64, now time.Time) (*Claim, error) {
	var typ sql.NullString
	var id, exp sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT claimed_by_type, claimed_by_id, claim_expires_at FROM issues WHERE id = ?`, issueID).
		Scan(&typ, &id, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: issue %d", ErrNotFound, issueID)
	}
	if err != nil {
		return nil, err
	}
	if !typ.Valid || exp.Int64 <= ms(now) {
		return nil, nil
	}
	c := &Claim{IssueID: issueID, HolderType: activity.ActorType(typ.String), HolderID: id.Int64, ExpiresAt: fromMS(exp.Int64)}
	err = q.QueryRowContext(ctx, `SELECT actor_name FROM activity_log WHERE target_type = 'issue' AND target_id = ?
		AND action IN ('issue.claim', 'issue.claim_renew') AND actor_type = ? AND actor_id = ?
		ORDER BY created_at DESC, id DESC LIMIT 1`, issueID, typ.String, id.Int64).Scan(&c.HolderName)
	if errors.Is(err, sql.ErrNoRows) {
		c.HolderName = fmt.Sprintf("%s %d", typ.String, id.Int64)
		err = nil
	}
	return c, err
}

// GetClaim returns the live claim of an issue, or nil when nobody holds it.
func (s *Service) GetClaim(ctx context.Context, issueID int64) (*Claim, error) {
	return readClaim(ctx, s.db.Read(), issueID, s.clock.Now())
}

// ClaimIssue claims issueID for the actor for lease (0 = DefaultLease). The holder claiming again renews
// the lease (renewed true). Someone else's live lease returns *ClaimedError (errors.Is ErrClaimed).
func (s *Service) ClaimIssue(ctx context.Context, actor activity.Actor, issueID int64, lease time.Duration) (Claim, bool, error) {
	var out Claim
	var renewed bool
	if err := validActor(actor); err != nil {
		return out, false, err
	}
	lease, err := leaseOf(lease)
	if err != nil {
		return out, false, err
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now()
		is, err := loadIssue(ctx, tx, issueID)
		if err != nil {
			return err
		}
		cur, err := readClaim(ctx, tx, issueID, now)
		if err != nil {
			return err
		}
		if cur != nil && !cur.Held(actor) {
			return &ClaimedError{Holder: *cur}
		}
		renewed = cur != nil
		exp := now.Add(lease)
		if _, err := tx.ExecContext(ctx, `UPDATE issues SET claimed_by_type = ?, claimed_by_id = ?, claim_expires_at = ?,
			updated_at = ? WHERE id = ?`, string(actor.Type), *actor.ID, ms(exp), ms(now), issueID); err != nil {
			return err
		}
		out = Claim{IssueID: issueID, HolderType: actor.Type, HolderID: *actor.ID, HolderName: actor.Name, ExpiresAt: exp.UTC()}
		action := "issue.claim"
		if renewed {
			action = "issue.claim_renew"
		}
		return record(ctx, tx, now, actor, action, is, map[string]any{"lease_seconds": int64(lease / time.Second),
			"expires_at": exp.UTC().Format(time.RFC3339)})
	})
	if err != nil {
		return Claim{}, false, err
	}
	return out, renewed, nil
}

// RenewClaim extends the actor's own live lease; ErrForbidden when the actor does not hold the issue.
func (s *Service) RenewClaim(ctx context.Context, actor activity.Actor, issueID int64, lease time.Duration) (Claim, error) {
	cur, err := s.GetClaim(ctx, issueID)
	if err != nil {
		return Claim{}, err
	}
	if cur == nil || !cur.Held(actor) {
		return Claim{}, fmt.Errorf("%w: you do not hold a claim on this issue", ErrForbidden)
	}
	c, _, err := s.ClaimIssue(ctx, actor, issueID, lease)
	return c, err
}

// ReleaseClaim clears the claim. The holder may always release; a person may also release someone else's
// claim (to unblock work), an agent may not. false = there was no live claim.
func (s *Service) ReleaseClaim(ctx context.Context, actor activity.Actor, issueID int64) (bool, error) {
	if err := validActor(actor); err != nil {
		return false, err
	}
	var changed bool
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		changed = false
		now := s.clock.Now()
		is, err := loadIssue(ctx, tx, issueID)
		if err != nil {
			return err
		}
		cur, err := readClaim(ctx, tx, issueID, now)
		if err != nil || cur == nil {
			return err
		}
		forced := !cur.Held(actor)
		if forced && actor.Type != activity.ActorUser {
			return &ClaimedError{Holder: *cur}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE issues SET claimed_by_type = NULL, claimed_by_id = NULL, claim_expires_at = NULL,
			updated_at = ? WHERE id = ?`, ms(now), issueID); err != nil {
			return err
		}
		changed = true
		d := map[string]any{}
		if forced {
			d["forced"] = true
			d["holder"] = map[string]any{"type": string(cur.HolderType), "id": cur.HolderID, "name": cur.HolderName}
		}
		return record(ctx, tx, now, actor, "issue.claim_release", is, d)
	})
	return changed, err
}

// ExpireClaims clears leases that have run out, writing issue.claim_expire (system "claim-expiry") per
// issue. It returns how many it cleared.
func (s *Service) ExpireClaims(ctx context.Context) (int, error) {
	actor := activity.SystemActor(ClaimExpiryActorName)
	total := 0
	for {
		n := 0
		err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			n = 0
			now := s.clock.Now()
			rows, err := tx.QueryContext(ctx, `SELECT id, project_id, claimed_by_type, claimed_by_id FROM issues
				WHERE claim_expires_at <= ? ORDER BY claim_expires_at LIMIT ?`, ms(now), expiryBatch)
			if err != nil {
				return err
			}
			type row struct {
				is       issueRef
				typ      string
				holderID int64
			}
			var rs []row
			for rows.Next() {
				var r row
				if err := rows.Scan(&r.is.id, &r.is.project, &r.typ, &r.holderID); err != nil {
					_ = rows.Close()
					return err
				}
				rs = append(rs, r)
			}
			if err := rows.Close(); err != nil {
				return err
			}
			for _, r := range rs {
				if _, err := tx.ExecContext(ctx, `UPDATE issues SET claimed_by_type = NULL, claimed_by_id = NULL,
					claim_expires_at = NULL, updated_at = ? WHERE id = ?`, ms(now), r.is.id); err != nil {
					return err
				}
				if err := record(ctx, tx, now, actor, "issue.claim_expire", r.is,
					map[string]any{"holder": map[string]any{"type": r.typ, "id": r.holderID}}); err != nil {
					return err
				}
			}
			n = len(rs)
			return nil
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < expiryBatch {
			return total, nil
		}
	}
}

// Run clears expired leases every interval (0 = one minute) until ctx ends.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := s.ExpireClaims(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("agentwork: claim expiry failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
