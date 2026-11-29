package api

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ketanip/telltale/internal/modules/alerts"
	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/retention"
	"github.com/ketanip/telltale/internal/modules/errortracker/search"
	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/modules/monitors"
	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/modules/ops/activityview"
	"github.com/ketanip/telltale/internal/modules/projects"
	"github.com/ketanip/telltale/internal/modules/releases"
)

// Problem is the error body of every failed request: RFC 9457 problem details (huma's default shape) plus a
// machine-readable code, e.g. reauth_required, missing_scope, approval_not_available.
type Problem struct {
	Type   string              `json:"type,omitempty" doc:"A URI reference for the problem type (about:blank)."`
	Title  string              `json:"title" doc:"Short summary of the HTTP status."`
	Status int                 `json:"status" doc:"HTTP status code."`
	Detail string              `json:"detail,omitempty" doc:"What went wrong, safe to show a person."`
	Code   string              `json:"code,omitempty" doc:"Machine-readable error code."`
	Errors []*huma.ErrorDetail `json:"errors,omitempty" doc:"Details of invalid input, one per problem."`

	headers http.Header
}

func (p *Problem) Error() string { return p.Detail }

// GetStatus implements huma.StatusError.
func (p *Problem) GetStatus() int { return p.Status }

// ContentType implements huma.ContentTypeFilter: application/problem+json.
func (p *Problem) ContentType(ct string) string {
	if ct == "application/json" {
		return "application/problem+json"
	}
	return ct
}

// GetHeaders implements huma.HeadersError (Retry-After).
func (p *Problem) GetHeaders() http.Header { return p.headers }

func init() {
	// Every error huma itself writes (validation, unknown body fields, …) uses the same Problem shape. huma is
	// used only by this package, so changing its global constructor is safe.
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		p := &Problem{Status: status, Title: http.StatusText(status), Detail: msg, Code: defaultCode(status)}
		for _, e := range errs {
			if e == nil {
				continue
			}
			if d, ok := e.(huma.ErrorDetailer); ok {
				p.Errors = append(p.Errors, d.ErrorDetail())
			} else {
				p.Errors = append(p.Errors, &huma.ErrorDetail{Message: e.Error()})
			}
		}
		return p
	}
}

func defaultCode(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "invalid_input"
	case http.StatusUnauthorized:
		return "unauthenticated"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusServiceUnavailable:
		return "unavailable"
	}
	if status >= 500 {
		return "internal"
	}
	return ""
}

func problem(status int, code, detail string) *Problem {
	if code == "" {
		code = defaultCode(status)
	}
	return &Problem{Status: status, Title: http.StatusText(status), Detail: detail, Code: code}
}

func (p *Problem) retryAfter(d time.Duration) *Problem {
	if p.headers == nil {
		p.headers = http.Header{}
	}
	p.headers.Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(d.Seconds())))))
	return p
}

// writeProblem writes p directly (middleware outside a huma handler).
func writeProblem(w http.ResponseWriter, p *Problem) {
	for k, vs := range p.headers {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}

func writeProblemCtx(ctx huma.Context, p *Problem) {
	for k, vs := range p.headers {
		for _, v := range vs {
			ctx.AppendHeader(k, v)
		}
	}
	ctx.SetHeader("Content-Type", "application/problem+json")
	ctx.SetStatus(p.Status)
	_ = json.NewEncoder(ctx.BodyWriter()).Encode(p)
}

// message strips the "package: " prefix of a module error, leaving the sentence for people.
func message(err error) string {
	s := err.Error()
	for _, pfx := range []string{"identity: ", "tokens: ", "workflow: ", "projects: ", "errortracker: ",
		"retention: ", "activityview: ", "sqlitestore: ", "notifications: ", "alerts: ", "monitors: ", "releases: "} {
		s = strings.ReplaceAll(s, pfx, "")
	}
	return s
}

// fail maps a service error to a Problem. Unknown errors are logged and answered 500 without detail.
func (a *API) fail(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var p *Problem
	if errors.As(err, &p) {
		return p
	}
	if errors.Is(err, context.Canceled) {
		return problem(499, "canceled", "request canceled")
	}
	var locked *identity.LockedError
	if errors.As(err, &locked) {
		return problem(http.StatusTooManyRequests, "locked", message(err)).retryAfter(locked.RetryAfter(a.clk.Now()))
	}
	var qe *search.Error
	if errors.As(err, &qe) {
		pr := problem(http.StatusBadRequest, "invalid_query", qe.Error())
		d := &huma.ErrorDetail{Message: qe.Msg, Location: "query.query"}
		if qe.Pos >= 0 {
			d.Value = qe.Pos
		}
		pr.Errors = []*huma.ErrorDetail{d}
		return pr
	}
	m := message(err)
	switch {
	// 401
	case errors.Is(err, identity.ErrInvalidCredentials):
		return problem(http.StatusUnauthorized, "invalid_credentials", m)
	case errors.Is(err, identity.ErrSessionInvalid):
		return problem(http.StatusUnauthorized, "unauthenticated", m)
	case errors.Is(err, identity.ErrChallengeInvalid):
		return problem(http.StatusUnauthorized, "challenge_invalid", m)
	case errors.Is(err, tokens.ErrInvalidToken):
		return problem(http.StatusUnauthorized, "invalid_token", m)
	// 403
	case errors.Is(err, identity.ErrReauthRequired), errors.Is(err, tokens.ErrReauthRequired):
		return problem(http.StatusForbidden, "reauth_required", m)
	case errors.Is(err, identity.ErrPasswordChangeRequired):
		return problem(http.StatusForbidden, "password_change", m)
	case errors.Is(err, identity.ErrTwoFactorSetupRequired):
		return problem(http.StatusForbidden, "2fa_setup", m)
	case errors.Is(err, identity.ErrTwoFactorRequired):
		return problem(http.StatusForbidden, "two_factor_required", m)
	case errors.Is(err, identity.ErrUserDisabled):
		return problem(http.StatusForbidden, "user_disabled", m)
	case errors.Is(err, workflow.ErrAgentForbidden):
		return problem(http.StatusForbidden, "agent_forbidden", m)
	case errors.Is(err, identity.ErrForbidden), errors.Is(err, tokens.ErrForbidden), errors.Is(err, workflow.ErrForbidden):
		return problem(http.StatusForbidden, "forbidden", m)
	// 404
	case errors.Is(err, identity.ErrNotFound), errors.Is(err, tokens.ErrNotFound), errors.Is(err, workflow.ErrNotFound),
		errors.Is(err, projects.ErrNotFound), errors.Is(err, errortracker.ErrNotFound):
		return problem(http.StatusNotFound, "not_found", m)
	// 409
	case errors.Is(err, identity.ErrUsernameTaken):
		return problem(http.StatusConflict, "username_taken", m)
	case errors.Is(err, identity.ErrEmailTaken):
		return problem(http.StatusConflict, "email_taken", m)
	case errors.Is(err, projects.ErrSlugTaken):
		return problem(http.StatusConflict, "slug_taken", m)
	case errors.Is(err, identity.ErrLastAdmin):
		return problem(http.StatusConflict, "last_admin", m)
	case errors.Is(err, identity.ErrTOTPAlreadyEnabled), errors.Is(err, identity.ErrTOTPNotEnabled),
		errors.Is(err, identity.ErrTOTPSetupNotStarted):
		return problem(http.StatusConflict, "two_factor_state", m)
	case errors.Is(err, workflow.ErrConflict):
		return problem(http.StatusConflict, "conflict", m)
	// notifications, alerts, monitors, releases
	case errors.Is(err, notifications.ErrAgentForbidden), errors.Is(err, alerts.ErrAgentForbidden):
		return problem(http.StatusForbidden, "agent_forbidden", m)
	case errors.Is(err, notifications.ErrNotFound), errors.Is(err, alerts.ErrNotFound), errors.Is(err, monitors.ErrNotFound),
		errors.Is(err, releases.ErrNotFound):
		return problem(http.StatusNotFound, "not_found", m)
	case errors.Is(err, notifications.ErrConflict), errors.Is(err, monitors.ErrConflict):
		return problem(http.StatusConflict, "conflict", m)
	case errors.Is(err, monitors.ErrLimit):
		return problem(http.StatusConflict, "limit_reached", m)
	case errors.Is(err, notifications.ErrInvalid), errors.Is(err, alerts.ErrInvalid), errors.Is(err, monitors.ErrInvalid),
		errors.Is(err, releases.ErrInvalid):
		return problem(http.StatusBadRequest, "invalid_input", m)
	// 429
	case errors.Is(err, tokens.ErrBudgetExhausted):
		return problem(http.StatusTooManyRequests, "budget_exhausted", m)
	// 400
	case errors.Is(err, identity.ErrWeakPassword):
		return problem(http.StatusBadRequest, "weak_password", m)
	case errors.Is(err, identity.ErrInvalidCode):
		return problem(http.StatusBadRequest, "invalid_code", m)
	case errors.Is(err, identity.ErrBadImage):
		return problem(http.StatusBadRequest, "bad_image", m)
	case errors.Is(err, errortracker.ErrInvalidCursor), errors.Is(err, activityview.ErrCursor):
		return problem(http.StatusBadRequest, "invalid_cursor", m)
	case errors.Is(err, identity.ErrInvalid), errors.Is(err, tokens.ErrInvalid), errors.Is(err, workflow.ErrInvalid),
		errors.Is(err, projects.ErrInvalid), errors.Is(err, retention.ErrInvalid), errors.Is(err, activityview.ErrInvalid),
		errors.Is(err, search.ErrInvalidQuery):
		return problem(http.StatusBadRequest, "invalid_input", m)
	}
	a.log.ErrorContext(ctx, "api: request failed", "err", err)
	return problem(http.StatusInternalServerError, "internal", "something went wrong; the server log has the details")
}
