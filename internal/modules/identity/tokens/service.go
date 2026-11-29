package tokens

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
)

// Errors. Every authentication failure matches ErrInvalidToken.
var (
	ErrInvalidToken    = errors.New("tokens: invalid token")
	ErrRevoked         = fmt.Errorf("%w: revoked", ErrInvalidToken)
	ErrExpired         = fmt.Errorf("%w: expired", ErrInvalidToken)
	ErrCreatorDisabled = fmt.Errorf("%w: creator disabled", ErrInvalidToken)
	ErrNotFound        = errors.New("tokens: not found")
	ErrInvalid         = errors.New("tokens: invalid input")
	ErrReauthRequired  = errors.New("tokens: re-authentication required")
	ErrForbidden       = errors.New("tokens: not allowed")
	ErrBudgetExhausted = errors.New("tokens: daily action budget used up")
)

// Defaults and limits.
const (
	ReauthWindow          = 10 * time.Minute // D24
	DefaultCacheTTL       = 30 * time.Second
	DefaultCacheSize      = 10_000
	DefaultAgentRateLimit = 120 // requests per minute
	DefaultAPIRateLimit   = 600
	DefaultAgentBudget    = 200 // state-changing actions per day
	lastUsedResolution    = time.Minute
	publicIDLen           = 8
	secretLen             = 52 // two crypto/rand.Text() values: 260 bits
)

// DB is the database the service needs; *db.DB satisfies it.
type DB interface {
	Write(ctx context.Context, fn func(ctx context.Context, tx bun.Tx) error) error
	Read() bun.IDB
}

// Users tells whether a user may still act. A disabled creator's tokens stop working. Optional: wiring
// passes the identity users service; nil skips the check.
type Users interface {
	UserActive(ctx context.Context, userID int64) (bool, error)
}

// AdminChecker is optionally implemented by Users: whether a user is an active admin now. With it a
// token's admin rights follow its creator (security review 2026-11-29, S1): the admin scope is dropped
// while the creator is not an admin, and Principal.CreatorAdmin is false, so admin-only operations refuse
// the token. Without it (tests) the creator's role is not known and CreatorAdmin is true.
type AdminChecker interface {
	UserIsAdmin(ctx context.Context, userID int64) (bool, error)
}

// Options configure the Service; zero values use the defaults.
type Options struct {
	Clock     clock.Clock
	CacheTTL  time.Duration
	CacheSize int
	Users     Users
	// Day is the time zone a budget day starts in (the organisation's timezone); nil = UTC.
	Day    *time.Location
	Logger *slog.Logger
}

// Token is a row of tokens, without the secret hash.
type Token struct {
	ID                 int64
	Kind               Kind
	Name               string
	Prefix             string
	Scopes             []Scope
	TrustLevel         string
	RateLimitPerMinute int
	DailyActionBudget  *int
	CreatedByUserID    int64
	CreatedByName      string
	CreatedAt          time.Time
	ExpiresAt          *time.Time
	LastUsedAt         *time.Time
	RevokedAt          *time.Time
}

// Creator is the signed-in person creating a token, taken from the session (never the request body).
// ReauthAt is the session's last re-authentication (password + TOTP if enabled).
type Creator struct {
	UserID   int64
	Name     string
	Via      string // ui or cli
	ReauthAt time.Time
}

// CreateInput describes a new token. Zero RateLimitPerMinute, empty TrustLevel and nil
// DailyActionBudget take the defaults (agents: approval, 120/min, 200/day; API: 600/min).
type CreateInput struct {
	Kind               Kind
	Name               string
	Scopes             []Scope
	TrustLevel         string
	RateLimitPerMinute int
	DailyActionBudget  *int
	ExpiresAt          *time.Time
}

// Created is a new token and its plaintext, which is never available again.
type Created struct {
	Token  Token
	Secret string
}

type cached struct {
	p        Principal
	loadedAt time.Time
}

// Service manages and authenticates tokens.
type Service struct {
	db    DB
	clock clock.Clock
	opts  Options
	log   *slog.Logger
	rl    *limiter

	mu    sync.Mutex
	cache map[[32]byte]cached
	byID  map[int64][32]byte

	luMu     sync.Mutex
	used     map[int64]time.Time // pending last_used_at writes
	written  map[int64]time.Time // last value written (or loaded) per token
	flushing sync.Mutex
}

// New returns a Service on d.
func New(d DB, o Options) *Service {
	if o.Clock == nil {
		o.Clock = clock.System{}
	}
	if o.CacheTTL <= 0 {
		o.CacheTTL = DefaultCacheTTL
	}
	if o.CacheSize <= 0 {
		o.CacheSize = DefaultCacheSize
	}
	if o.Day == nil {
		o.Day = time.UTC
	}
	lg := o.Logger
	if lg == nil {
		lg = slog.Default()
	}
	return &Service{db: d, clock: o.Clock, opts: o, log: lg, rl: newLimiter(),
		cache: map[[32]byte]cached{}, byID: map[int64][32]byte{},
		used: map[int64]time.Time{}, written: map[int64]time.Time{}}
}

// --- create, list, revoke ---------------------------------------------------------------------------

// Create makes a token and returns its plaintext once. The creator must have re-authenticated within
// ReauthWindow (D24). Writes token.create to the activity log in the same transaction.
func (s *Service) Create(ctx context.Context, c Creator, in CreateInput) (Created, error) {
	now := s.clock.Now()
	actor := activity.UserActor(c.UserID, c.Name, c.Via)
	if err := actor.Validate(); err != nil {
		return Created{}, fmt.Errorf("%w: creator: %v", ErrInvalid, err)
	}
	if c.ReauthAt.IsZero() || now.Sub(c.ReauthAt) > ReauthWindow || c.ReauthAt.After(now.Add(time.Minute)) {
		return Created{}, ErrReauthRequired
	}
	row, err := s.validate(in, c, now)
	if err != nil {
		return Created{}, err
	}
	scopesJSON, _ := json.Marshal(row.Scopes)

	var secret string
	var hash [32]byte
	for attempt := 0; ; attempt++ {
		var pub string
		pub, secret = newSecret(in.Kind)
		row.Prefix = in.Kind.prefix() + pub
		hash = sha256.Sum256([]byte(secret))
		err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			res, err := tx.ExecContext(ctx, `INSERT INTO tokens
				(kind, name, prefix, secret_hash, scopes, trust_level, rate_limit_per_minute, daily_action_budget,
				 created_by_user_id, created_by_name, created_at, expires_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				string(row.Kind), row.Name, row.Prefix, hash[:], string(scopesJSON), nullStr(row.TrustLevel),
				row.RateLimitPerMinute, row.DailyActionBudget, row.CreatedByUserID, row.CreatedByName,
				now.UnixMilli(), msPtr(row.ExpiresAt))
			if err != nil {
				return err
			}
			if row.ID, err = res.LastInsertId(); err != nil {
				return err
			}
			details := map[string]any{"kind": string(row.Kind), "name": row.Name, "prefix": row.Prefix, "scopes": row.Scopes}
			if row.TrustLevel != "" {
				details["trust_level"] = row.TrustLevel
				details["daily_action_budget"] = *row.DailyActionBudget
			}
			details["rate_limit_per_minute"] = row.RateLimitPerMinute
			if row.ExpiresAt != nil {
				details["expires_at"] = row.ExpiresAt.UTC().Format(time.RFC3339)
			}
			return activity.Record(ctx, tx, now, actor, activity.Entry{
				Action: "token.create", TargetType: "token", TargetID: row.ID, Details: details})
		})
		// A clash on the 40-bit public id is astronomically rare; retry with a new token.
		if err != nil && attempt < 3 && strings.Contains(err.Error(), "tokens.prefix") {
			continue
		}
		break
	}
	if err != nil {
		return Created{}, fmt.Errorf("create token: %w", err)
	}
	row.CreatedAt = time.UnixMilli(now.UnixMilli())
	return Created{Token: row, Secret: secret}, nil
}

func (s *Service) validate(in CreateInput, c Creator, now time.Time) (Token, error) {
	t := Token{Kind: in.Kind, Name: strings.TrimSpace(in.Name), CreatedByUserID: c.UserID, CreatedByName: c.Name,
		RateLimitPerMinute: in.RateLimitPerMinute, ExpiresAt: in.ExpiresAt}
	if !in.Kind.valid() {
		return t, fmt.Errorf("%w: kind must be api or agent", ErrInvalid)
	}
	if n := len(t.Name); n < 1 || n > 100 {
		return t, fmt.Errorf("%w: name must be 1-100 characters", ErrInvalid)
	}
	scopes, err := normalizeScopes(in.Scopes)
	if err != nil {
		return t, err
	}
	t.Scopes = scopes
	if t.RateLimitPerMinute == 0 {
		t.RateLimitPerMinute = DefaultAPIRateLimit
		if in.Kind == KindAgent {
			t.RateLimitPerMinute = DefaultAgentRateLimit
		}
	}
	if t.RateLimitPerMinute < 1 || t.RateLimitPerMinute > 100_000 {
		return t, fmt.Errorf("%w: rate limit must be 1-100000 per minute", ErrInvalid)
	}
	if t.ExpiresAt != nil && !t.ExpiresAt.After(now) {
		return t, fmt.Errorf("%w: expiry must be in the future", ErrInvalid)
	}
	switch in.Kind {
	case KindAgent:
		t.TrustLevel = in.TrustLevel
		if t.TrustLevel == "" {
			t.TrustLevel = activity.TrustApproval // D16 default
		}
		if t.TrustLevel != activity.TrustReadOnly && t.TrustLevel != activity.TrustApproval && t.TrustLevel != activity.TrustFull {
			return t, fmt.Errorf("%w: trust level must be read_only, approval or full", ErrInvalid)
		}
		if slices.Contains(scopes, ScopeAdmin) {
			return t, fmt.Errorf("%w: agent tokens cannot hold the admin scope", ErrInvalid)
		}
		b := DefaultAgentBudget
		if in.DailyActionBudget != nil {
			b = *in.DailyActionBudget
		}
		if b < 0 || b > 1_000_000 {
			return t, fmt.Errorf("%w: daily budget must be 0-1000000", ErrInvalid)
		}
		t.DailyActionBudget = &b
	case KindAPI:
		if in.TrustLevel != "" || in.DailyActionBudget != nil {
			return t, fmt.Errorf("%w: trust level and daily budget are for agent tokens", ErrInvalid)
		}
	}
	return t, nil
}

const tokenColumns = `id, kind, name, prefix, scopes, trust_level, rate_limit_per_minute, daily_action_budget,
	created_by_user_id, created_by_name, created_at, expires_at, last_used_at, revoked_at`

// List returns tokens newest first; kind "" lists both kinds. Revoked tokens are included only when
// includeRevoked. LastUsedAt includes uses not yet flushed.
func (s *Service) List(ctx context.Context, kind Kind, includeRevoked bool) ([]Token, error) {
	q := `SELECT ` + tokenColumns + ` FROM tokens WHERE 1 = 1`
	var args []any
	if kind != "" {
		q += ` AND kind = ?`
		args = append(args, string(kind))
	}
	if !includeRevoked {
		q += ` AND revoked_at IS NULL`
	}
	q += ` ORDER BY created_at DESC, id DESC`
	rows, err := s.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		s.overlayLastUsed(&t)
		out = append(out, t)
	}
	return out, rows.Err()
}

// Get returns one token by id.
func (s *Service) Get(ctx context.Context, id int64) (Token, error) {
	t, err := scanToken(s.db.Read().QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM tokens WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	if err == nil {
		s.overlayLastUsed(&t)
	}
	return t, err
}

// Revoke revokes token id and writes token.revoke. Only people revoke tokens (actor type user; through
// the UI, CLI or an API token on their behalf). Revoking a revoked token does nothing and returns nil.
// The token stops authenticating at once.
func (s *Service) Revoke(ctx context.Context, actor activity.Actor, id int64) error {
	if actor.Type != activity.ActorUser {
		return fmt.Errorf("%w: only people can revoke tokens", ErrForbidden)
	}
	now := s.clock.Now()
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var kind, name, prefix string
		var revoked sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT kind, name, prefix, revoked_at FROM tokens WHERE id = ?`, id).
			Scan(&kind, &name, &prefix, &revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || revoked.Valid {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tokens SET revoked_at = ? WHERE id = ?`, now.UnixMilli(), id); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "token.revoke", TargetType: "token", TargetID: id,
			Details: map[string]any{"kind": kind, "name": name, "prefix": prefix}})
	})
	s.invalidate(id)
	return err
}

// --- authenticate ----------------------------------------------------------------------------------

// Authenticate resolves a presented token to its Principal: shape check, SHA-256, cache, then one
// unique-index probe. Errors match ErrInvalidToken.
func (s *Service) Authenticate(ctx context.Context, plaintext string) (Principal, error) {
	if !wellFormed(plaintext) {
		return Principal{}, ErrInvalidToken
	}
	now := s.clock.Now()
	hash := sha256.Sum256([]byte(plaintext))

	s.mu.Lock()
	c, ok := s.cache[hash]
	s.mu.Unlock()
	if !ok || now.Sub(c.loadedAt) >= s.opts.CacheTTL || now.Before(c.loadedAt) {
		p, err := s.load(ctx, hash, now)
		if err != nil {
			if errors.Is(err, ErrInvalidToken) {
				s.dropHash(hash)
			}
			return Principal{}, err
		}
		c = cached{p: p, loadedAt: now}
		s.store(hash, c)
	}
	if c.p.ExpiresAt != nil && !now.Before(*c.p.ExpiresAt) {
		s.dropHash(hash)
		return Principal{}, ErrExpired
	}
	s.touch(c.p.TokenID, now)
	return clonePrincipal(c.p), nil
}

func (s *Service) load(ctx context.Context, hash [32]byte, now time.Time) (Principal, error) {
	t, err := scanToken(s.db.Read().QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM tokens WHERE secret_hash = ?`, hash[:]))
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, ErrInvalidToken
	}
	if err != nil {
		return Principal{}, fmt.Errorf("authenticate: %w", err)
	}
	if t.RevokedAt != nil {
		return Principal{}, ErrRevoked
	}
	if t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) {
		return Principal{}, ErrExpired
	}
	p, err := s.PrincipalOf(ctx, t)
	if err != nil {
		return Principal{}, fmt.Errorf("authenticate: %w", err)
	}
	s.luMu.Lock()
	if t.LastUsedAt != nil && t.LastUsedAt.After(s.written[t.ID]) {
		s.written[t.ID] = *t.LastUsedAt
	}
	s.luMu.Unlock()
	return p, nil
}

// PrincipalOf builds the Principal of token t as it stands now: ErrCreatorDisabled when its creator was
// deactivated, and, with an AdminChecker, CreatorAdmin from the creator's current role (the admin scope is
// dropped while the creator is not an admin). It does not check revocation or expiry. Authenticate uses
// it; so does the proposal replay, which loads the token by id.
func (s *Service) PrincipalOf(ctx context.Context, t Token) (Principal, error) {
	p := Principal{TokenID: t.ID, Kind: t.Kind, Name: t.Name, Prefix: t.Prefix,
		Scopes: append([]Scope(nil), t.Scopes...), TrustLevel: t.TrustLevel, RateLimitPerMinute: t.RateLimitPerMinute,
		CreatedByUserID: t.CreatedByUserID, CreatedByName: t.CreatedByName, ExpiresAt: t.ExpiresAt, CreatorAdmin: true}
	if t.DailyActionBudget != nil {
		p.DailyActionBudget = *t.DailyActionBudget
	}
	if s.opts.Users == nil {
		return p, nil
	}
	ok, err := s.opts.Users.UserActive(ctx, t.CreatedByUserID)
	if err != nil {
		return Principal{}, err
	}
	if !ok {
		return Principal{}, ErrCreatorDisabled
	}
	if ac, isAC := s.opts.Users.(AdminChecker); isAC {
		admin, err := ac.UserIsAdmin(ctx, t.CreatedByUserID)
		if err != nil {
			return Principal{}, err
		}
		p.CreatorAdmin = admin
		if !admin {
			p.Scopes = slices.DeleteFunc(p.Scopes, func(sc Scope) bool { return sc == ScopeAdmin })
		}
	}
	return p, nil
}

func (s *Service) store(hash [32]byte, c cached) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cache) >= s.opts.CacheSize {
		// Rare (more live tokens than the cache holds): start over rather than track recency.
		clear(s.cache)
		clear(s.byID)
	}
	s.cache[hash] = c
	s.byID[c.p.TokenID] = hash
}

func (s *Service) dropHash(hash [32]byte) {
	s.mu.Lock()
	if c, ok := s.cache[hash]; ok {
		delete(s.byID, c.p.TokenID)
		delete(s.cache, hash)
	}
	s.mu.Unlock()
}

func (s *Service) invalidate(id int64) {
	s.mu.Lock()
	if h, ok := s.byID[id]; ok {
		delete(s.cache, h)
		delete(s.byID, id)
	}
	s.mu.Unlock()
	s.rl.forget(id)
}

// InvalidateUser drops every cached token created by userID, so disabling a user or changing their role
// (with Options.Users wired) takes effect on the next request instead of after the cache TTL.
func (s *Service) InvalidateUser(userID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for h, c := range s.cache {
		if c.p.CreatedByUserID == userID {
			delete(s.cache, h)
			delete(s.byID, c.p.TokenID)
		}
	}
}

// --- rate limit and budget -------------------------------------------------------------------------

// Allow takes one request from p's per-minute rate limit. When it is used up it returns false and how
// long to wait (for Retry-After).
func (s *Service) Allow(p Principal) (bool, time.Duration) {
	return s.rl.allow(p.TokenID, p.RateLimitPerMinute, s.clock.Now())
}

// DayBounds is the budget day containing t: [start, end) in Options.Day.
func (s *Service) DayBounds(t time.Time) (time.Time, time.Time) {
	l := t.In(s.opts.Day)
	start := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, s.opts.Day)
	return start, start.AddDate(0, 0, 1)
}

// BudgetUsed counts agent tokenID's activity entries today, up to limit (limit <= 0: no cap). q is the
// caller's write transaction (preferred) or the read pool.
func (s *Service) BudgetUsed(ctx context.Context, q bun.IDB, tokenID int64, limit int) (int, error) {
	start, end := s.DayBounds(s.clock.Now())
	if limit <= 0 {
		limit = math.MaxInt32
	}
	var n int
	err := q.QueryRowContext(ctx, budgetQuery, tokenID, start.UnixMilli(), end.UnixMilli(), limit).Scan(&n)
	return n, err
}

// budgetQuery reads at most LIMIT entries of the covering index activity_log_actor.
const budgetQuery = `SELECT count(*) FROM (SELECT 1 FROM activity_log
	WHERE actor_type = 'agent' AND actor_id = ? AND created_at >= ? AND created_at < ? LIMIT ?)`

// CheckBudget returns ErrBudgetExhausted when agent p has used its daily action budget, and how many
// actions remain otherwise. Call it inside the db.Write transaction that records the action (the single
// writer makes check-and-spend atomic). API tokens have no budget: remaining is -1.
func (s *Service) CheckBudget(ctx context.Context, tx bun.IDB, p Principal) (int, error) {
	if !p.IsAgent() {
		return -1, nil
	}
	if p.DailyActionBudget <= 0 {
		return 0, ErrBudgetExhausted
	}
	used, err := s.BudgetUsed(ctx, tx, p.TokenID, p.DailyActionBudget)
	if err != nil {
		return 0, fmt.Errorf("budget: %w", err)
	}
	if used >= p.DailyActionBudget {
		return 0, ErrBudgetExhausted
	}
	return p.DailyActionBudget - used, nil
}

// --- last used -------------------------------------------------------------------------------------

func (s *Service) touch(id int64, now time.Time) {
	s.luMu.Lock()
	if now.Sub(s.written[id]) >= lastUsedResolution {
		if _, pending := s.used[id]; !pending {
			s.used[id] = now
		}
	}
	s.luMu.Unlock()
}

func (s *Service) overlayLastUsed(t *Token) {
	s.luMu.Lock()
	if u, ok := s.used[t.ID]; ok && (t.LastUsedAt == nil || u.After(*t.LastUsedAt)) {
		u := time.UnixMilli(u.UnixMilli())
		t.LastUsedAt = &u
	}
	s.luMu.Unlock()
}

// FlushLastUsed writes pending last_used_at values in one transaction. Each token is written at most
// once per minute.
func (s *Service) FlushLastUsed(ctx context.Context) error {
	s.flushing.Lock()
	defer s.flushing.Unlock()
	s.luMu.Lock()
	batch := s.used
	s.used = map[int64]time.Time{}
	s.luMu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		for id, t := range batch {
			if _, err := tx.ExecContext(ctx, `UPDATE tokens SET last_used_at = ?
				WHERE id = ? AND (last_used_at IS NULL OR last_used_at < ?)`, t.UnixMilli(), id, t.UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
	s.luMu.Lock()
	defer s.luMu.Unlock()
	if err != nil {
		for id, t := range batch { // retry next time
			if _, ok := s.used[id]; !ok {
				s.used[id] = t
			}
		}
		return fmt.Errorf("flush last_used_at: %w", err)
	}
	for id, t := range batch {
		if t.After(s.written[id]) {
			s.written[id] = t
		}
	}
	return nil
}

// Run flushes last_used_at every interval (15 s if <= 0) until ctx is done, then once more.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if err := s.FlushLastUsed(fctx); err != nil {
				s.log.Warn("tokens: final last_used_at flush failed", "err", err)
			}
			cancel()
			return
		case <-tk.C:
			if err := s.FlushLastUsed(ctx); err != nil {
				s.log.Warn("tokens: last_used_at flush failed", "err", err)
			}
		}
	}
}

// --- helpers ---------------------------------------------------------------------------------------

// newSecret returns the public id and the full plaintext token. rand.Text is 26 base32 characters
// (130 bits) from crypto/rand.
func newSecret(k Kind) (pub, secret string) {
	pub = rand.Text()[:publicIDLen]
	return pub, k.prefix() + pub + rand.Text() + rand.Text()
}

const base32Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"

// wellFormed checks prefix, length and alphabet before any hashing or lookup.
func wellFormed(s string) bool {
	var body string
	switch {
	case strings.HasPrefix(s, PrefixAgent):
		body = s[len(PrefixAgent):]
	case strings.HasPrefix(s, PrefixAPI):
		body = s[len(PrefixAPI):]
	default:
		return false
	}
	if len(body) != publicIDLen+secretLen {
		return false
	}
	for i := 0; i < len(body); i++ {
		if strings.IndexByte(base32Alphabet, body[i]) < 0 {
			return false
		}
	}
	return true
}

type scanner interface{ Scan(dest ...any) error }

func scanToken(r scanner) (Token, error) {
	var t Token
	var kind, scopes string
	var trust sql.NullString
	var budget, expires, lastUsed, revoked sql.NullInt64
	var created int64
	if err := r.Scan(&t.ID, &kind, &t.Name, &t.Prefix, &scopes, &trust, &t.RateLimitPerMinute, &budget,
		&t.CreatedByUserID, &t.CreatedByName, &created, &expires, &lastUsed, &revoked); err != nil {
		return Token{}, err
	}
	t.Kind = Kind(kind)
	t.TrustLevel = trust.String
	if err := json.Unmarshal([]byte(scopes), &t.Scopes); err != nil {
		return Token{}, fmt.Errorf("token %d scopes: %w", t.ID, err)
	}
	if budget.Valid {
		b := int(budget.Int64)
		t.DailyActionBudget = &b
	}
	t.CreatedAt = time.UnixMilli(created)
	t.ExpiresAt, t.LastUsedAt, t.RevokedAt = msTime(expires), msTime(lastUsed), msTime(revoked)
	return t, nil
}

func clonePrincipal(p Principal) Principal {
	p.Scopes = append([]Scope(nil), p.Scopes...)
	return p
}

func msTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.UnixMilli(v.Int64)
	return &t
}

func msPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
