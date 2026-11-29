package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ketanip/telltale/internal/modules/identity/proposals"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// Approval mode (D16, task 5.6).
//
// An approval-mode agent's change reaches the guard, which hands it to storeProposer: the target is resolved
// (an issue's short id becomes its numeric id, so the replay hits the same issue), and the proposals service
// stores it with a proposal.create entry by the agent (its budget is checked in that transaction). The agent
// gets 202 with the proposal id.
//
// Approving replays the stored operation in-process (dispatch) as the agent, with c.approval set:
//
//   - The token is loaded fresh (tokens.Get): revoked or expired fails the proposal.
//   - The guard runs as for any token request: the operation's scope (403 missing_scope fails it), the
//     D16 decision (Deny, e.g. the agent is now read-only, fails it; Propose is let through because a person
//     approved it, so the replay never re-proposes), then the daily budget (429 keeps it pending).
//   - replayAllowed also refuses an operation other than the stored one and, for admin-only operations,
//     an approver who is not an admin (the approver must hold the rights to make the change themselves).
//   - The handler and its module write the change's activity entry with the agent as actor (via as
//     proposed) and details.approved_by / details.proposal_id from activity.WithDetails.
//
// A 2xx answer marks the proposal approved; 429 or 5xx leaves it pending and answers the approver with that
// problem; any other refusal marks it failed with the code and detail. The proposals service writes the
// approver's proposal.approve entry either way, and proposal.reject on rejection.

const tagProposals = "proposals"

// replayApproval marks a caller replaying an approved proposal.
type replayApproval struct {
	proposalID  int64
	operationID string
	approverID  int64
	approver    string
	admin       bool
}

// replayAllowed applies the replay-only rules in the guard (after the scope check).
func (a *API) replayAllowed(ctx huma.Context, c *caller, ac access) bool {
	if ctx.Operation().OperationID != c.approval.operationID {
		writeProblemCtx(ctx, problem(http.StatusForbidden, "replay_mismatch", "the replay does not match the proposal"))
		return false
	}
	if ac.action == "" {
		writeProblemCtx(ctx, problem(http.StatusForbidden, "replay_mismatch", "the proposed operation changes nothing"))
		return false
	}
	if ac.admin && !c.approval.admin {
		writeProblemCtx(ctx, problem(http.StatusForbidden, "admin_required", "only an admin can approve this change"))
		return false
	}
	return true
}

// storeProposer is the Proposer backed by Deps.Proposals.
type storeProposer struct{ a *API }

func (s storeProposer) Propose(ctx context.Context, p Proposal) (ProposalReceipt, error) {
	a := s.a
	params := make(map[string]string, len(p.PathParams))
	for k, v := range p.PathParams {
		params[k] = v
	}
	in := proposals.NewProposal{Token: p.Token, Via: p.Actor.Via, Action: p.Action, OperationID: p.OperationID,
		Method: p.Method, PathParams: params, Payload: p.Body}
	switch {
	case params["issue"] != "":
		iss, _, err := a.issue(ctx, params["issue"])
		if err != nil {
			return ProposalReceipt{}, err
		}
		params["issue"] = strconv.FormatInt(iss.ID, 10)
		in.TargetType, in.TargetID, in.ProjectID = "issue", iss.ID, iss.ProjectID
	case params["project"] != "":
		pr, err := a.project(ctx, params["project"])
		if err != nil {
			return ProposalReceipt{}, err
		}
		params["project"] = strconv.FormatInt(pr.ID, 10)
		in.TargetType, in.TargetID, in.ProjectID = "project", pr.ID, pr.ID
	default:
		for k, v := range params {
			if id, err := strconv.ParseInt(v, 10, 64); err == nil && strings.HasSuffix(k, "_id") {
				in.TargetType, in.TargetID = strings.TrimSuffix(k, "_id"), id
				break
			}
		}
	}
	if len(in.Payload) > 0 && !json.Valid(in.Payload) {
		return ProposalReceipt{}, problem(http.StatusBadRequest, "invalid_input", "the request body is not JSON")
	}
	prop, err := a.d.Proposals.Create(ctx, in)
	if err != nil {
		return ProposalReceipt{}, a.proposalFail(ctx, err)
	}
	return ProposalReceipt{ID: prop.ID}, nil
}

// proposalFail maps proposals errors, then everything else through fail.
func (a *API) proposalFail(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, proposals.ErrNotFound):
		return problem(http.StatusNotFound, "not_found", "no such proposal")
	case errors.Is(err, proposals.ErrNotPending):
		return problem(http.StatusConflict, "already_decided", "this proposal was already decided")
	case errors.Is(err, proposals.ErrExpired):
		return problem(http.StatusConflict, "expired", "this proposal expired (proposals wait 7 days)")
	case errors.Is(err, proposals.ErrCursor):
		return problem(http.StatusBadRequest, "invalid_cursor", "invalid cursor")
	case errors.Is(err, proposals.ErrInvalid):
		return problem(http.StatusBadRequest, "invalid_input", strings.TrimPrefix(err.Error(), "proposals: "))
	}
	return a.fail(ctx, err)
}

// ---- types ----------------------------------------------------------------------------------------------

// ProposalAgent is the agent that proposed a change.
type ProposalAgent struct {
	TokenID int64  `json:"token_id"`
	Name    string `json:"name"`
	Via     string `json:"via" enum:"api,cli,mcp"`
}

// ProposalDecider is the person who approved or rejected a proposal.
type ProposalDecider struct {
	UserID int64  `json:"user_id"`
	Name   string `json:"name"`
}

// ProposalView is one proposal: a change an approval-mode agent asked for, waiting for a person or decided.
type ProposalView struct {
	ID          int64             `json:"id"`
	Status      string            `json:"status" enum:"pending,approved,rejected,expired,failed"`
	Agent       ProposalAgent     `json:"agent"`
	Action      string            `json:"action" doc:"Activity action of the change, e.g. issue.resolve."`
	OperationID string            `json:"operation_id" doc:"The API operation that runs when it is approved."`
	Method      string            `json:"method"`
	TargetType  string            `json:"target_type" doc:"issue, project, … or proposal when there is no single target."`
	TargetID    int64             `json:"target_id,omitempty"`
	ProjectID   int64             `json:"project_id,omitempty"`
	PathParams  map[string]string `json:"path_params"`
	Payload     json.RawMessage   `json:"payload,omitempty" doc:"The request body the agent sent (JSON)."`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at"`
	DecidedAt   *time.Time        `json:"decided_at,omitempty"`
	DecidedBy   *ProposalDecider  `json:"decided_by,omitempty"`
	Note        string            `json:"note,omitempty" doc:"The decider's note."`
	Result      json.RawMessage   `json:"result,omitempty" doc:"Outcome of the replay: {\"status\":200} or {\"status\":403,\"code\":…,\"detail\":…}."`
}

func (a *API) proposalOut(p proposals.Proposal) ProposalView {
	out := ProposalView{ID: p.ID, Status: p.Effective(a.clk.Now()), Agent: ProposalAgent{TokenID: p.TokenID, Name: p.AgentName, Via: p.Via},
		Action: p.Action, OperationID: p.OperationID, Method: p.Method, TargetType: p.TargetType, TargetID: p.TargetID,
		ProjectID: p.ProjectID, PathParams: p.PathParams, Payload: p.Payload, CreatedAt: p.CreatedAt.UTC(),
		ExpiresAt: p.ExpiresAt.UTC(), DecidedAt: tptr(p.DecidedAt), Note: p.DecisionNote, Result: p.Result}
	if out.PathParams == nil {
		out.PathParams = map[string]string{}
	}
	if p.DecidedByUserID != 0 {
		out.DecidedBy = &ProposalDecider{UserID: p.DecidedByUserID, Name: p.DecidedByName}
	}
	return out
}

type listProposalsIn struct {
	Status string `query:"status" enum:"pending,approved,rejected,expired,failed" doc:"Only proposals in this status; empty = all."`
	Cursor string `query:"cursor" doc:"next_cursor of the previous page."`
	Limit  int    `query:"limit" minimum:"0" maximum:"100" doc:"Page size, default 25."`
}

type proposalsOut struct {
	Body struct {
		Proposals  []ProposalView `json:"proposals"`
		NextCursor string         `json:"next_cursor,omitempty"`
	}
}

type proposalRefIn struct {
	ProposalID int64 `path:"proposal_id" minimum:"1"`
}

type decideIn struct {
	ProposalID int64 `path:"proposal_id" minimum:"1"`
	Body       *struct {
		Note string `json:"note,omitempty" maxLength:"2000" doc:"Optional note shown with the decision."`
	}
}

type proposalOutBody struct{ Body ProposalView }

type approveOut struct {
	Body struct {
		Proposal ProposalView    `json:"proposal"`
		Applied  bool            `json:"applied" doc:"true = the change happened (status approved); false = it was refused (status failed, see result)."`
		Response json.RawMessage `json:"response,omitempty" doc:"The replayed operation's response body, when it answered JSON."`
	}
}

// ---- operations -----------------------------------------------------------------------------------------

func (a *API) registerProposals() {
	t := tagProposals
	anyCaller := access{anyToken: true}
	reg(a, op{id: "list-proposals", method: http.MethodGet, path: "/proposals", tag: t, acc: anyCaller, mcp: true,
		summary: "List approval proposals (agent changes waiting for a person)",
		desc: "Newest first. People and API tokens see every proposal; an agent token sees only its own. " +
			"Pending proposals expire after 7 days.", errs: []int{http.StatusBadRequest}}, a.listProposals)
	reg(a, op{id: "get-proposal", method: http.MethodGet, path: "/proposals/{proposal_id}", tag: t, acc: anyCaller, mcp: true,
		summary: "Get a proposal", desc: "An agent token can read only its own proposals.",
		errs: []int{http.StatusNotFound}}, a.getProposal)
	reg(a, op{id: "approve-proposal", method: http.MethodPost, path: "/proposals/{proposal_id}/approve", tag: t, acc: sessionOnly(),
		summary: "Approve a proposal: the change runs now as the agent, with you recorded as the approver",
		desc: "The operation is replayed with the agent's current token: if its scope, trust level or the target no longer " +
			"allow it, the proposal becomes failed with the reason. Admin-only changes need an admin. The agent's daily " +
			"budget applies (429 keeps the proposal pending).",
		errs: []int{http.StatusNotFound, http.StatusConflict}}, a.approveProposal)
	reg(a, op{id: "reject-proposal", method: http.MethodPost, path: "/proposals/{proposal_id}/reject", tag: t, acc: sessionOnly(),
		summary: "Reject a proposal", errs: []int{http.StatusNotFound, http.StatusConflict}}, a.rejectProposal)
}

// ownFilter is the token id an agent caller is limited to (0 = everyone's).
func ownFilter(c *caller) int64 {
	if c.tok != nil && c.tok.IsAgent() {
		return c.tok.TokenID
	}
	return 0
}

func (a *API) listProposals(ctx context.Context, in *listProposalsIn) (*proposalsOut, error) {
	list, next, err := a.d.Proposals.List(ctx, proposals.Filter{Status: in.Status, TokenID: ownFilter(callerFrom(ctx)),
		Limit: in.Limit, Cursor: in.Cursor})
	if err != nil {
		return nil, a.proposalFail(ctx, err)
	}
	out := &proposalsOut{}
	out.Body.Proposals = make([]ProposalView, 0, len(list))
	for _, p := range list {
		out.Body.Proposals = append(out.Body.Proposals, a.proposalOut(p))
	}
	out.Body.NextCursor = next
	return out, nil
}

func (a *API) visibleProposal(ctx context.Context, id int64) (proposals.Proposal, error) {
	p, err := a.d.Proposals.Get(ctx, id)
	if err != nil {
		return p, a.proposalFail(ctx, err)
	}
	if own := ownFilter(callerFrom(ctx)); own != 0 && p.TokenID != own {
		return p, a.proposalFail(ctx, proposals.ErrNotFound)
	}
	return p, nil
}

func (a *API) getProposal(ctx context.Context, in *proposalRefIn) (*proposalOutBody, error) {
	p, err := a.visibleProposal(ctx, in.ProposalID)
	if err != nil {
		return nil, err
	}
	return &proposalOutBody{Body: a.proposalOut(p)}, nil
}

func (in *decideIn) note() string {
	if in.Body == nil {
		return ""
	}
	return strings.TrimSpace(in.Body.Note)
}

func (a *API) rejectProposal(ctx context.Context, in *decideIn) (*proposalOutBody, error) {
	c := callerFrom(ctx)
	p, err := a.d.Proposals.Reject(ctx, c.actor(), in.ProposalID, in.note())
	if err != nil {
		return nil, a.proposalFail(ctx, err)
	}
	return &proposalOutBody{Body: a.proposalOut(p)}, nil
}

func (a *API) approveProposal(ctx context.Context, in *decideIn) (*approveOut, error) {
	c := callerFrom(ctx)
	var response json.RawMessage
	var applied bool
	p, err := a.d.Proposals.Approve(ctx, c.actor(), in.ProposalID, in.note(),
		func(ctx context.Context, p proposals.Proposal) (proposals.Outcome, error) {
			out, resp, err := a.replay(ctx, c, p)
			applied, response = out.Applied, resp
			return out, err
		})
	if err != nil {
		return nil, a.proposalFail(ctx, err)
	}
	out := &approveOut{}
	out.Body.Proposal, out.Body.Applied = a.proposalOut(p), applied
	if applied && json.Valid(response) {
		out.Body.Response = response
	}
	return out, nil
}

func failed(status int, code, detail string) proposals.Outcome {
	return proposals.Outcome{Result: map[string]any{"status": status, "code": code, "detail": detail}}
}

// replay runs an approved proposal as its agent (see the top of this file).
func (a *API) replay(ctx context.Context, approver *caller, p proposals.Proposal) (proposals.Outcome, json.RawMessage, error) {
	if approver.sess == nil {
		return proposals.Outcome{}, nil, problem(http.StatusForbidden, "session_required", "only a signed-in person approves proposals")
	}
	t, err := a.d.Tokens.Get(ctx, p.TokenID)
	if errors.Is(err, tokens.ErrNotFound) {
		return failed(http.StatusUnauthorized, "invalid_token", "the agent's token no longer exists"), nil, nil
	}
	if err != nil {
		return proposals.Outcome{}, nil, a.fail(ctx, err)
	}
	now := a.clk.Now()
	switch {
	case t.RevokedAt != nil:
		return failed(http.StatusUnauthorized, "invalid_token", "the agent's token was revoked"), nil, nil
	case t.ExpiresAt != nil && !now.Before(*t.ExpiresAt):
		return failed(http.StatusUnauthorized, "invalid_token", "the agent's token expired"), nil, nil
	case t.Kind != tokens.KindAgent:
		return failed(http.StatusForbidden, "forbidden", "only agent proposals can be approved"), nil, nil
	}
	// The token as it stands now, with the same creator checks as Authenticate (deactivated creator, creator
	// no longer an admin).
	prin, err := a.d.Tokens.PrincipalOf(ctx, t)
	if errors.Is(err, tokens.ErrCreatorDisabled) {
		return failed(http.StatusUnauthorized, "invalid_token", "the agent's creator was deactivated"), nil, nil
	}
	if err != nil {
		return proposals.Outcome{}, nil, a.fail(ctx, err)
	}
	agent := &caller{tok: &prin, via: p.Via, approval: &replayApproval{proposalID: p.ID, operationID: p.OperationID,
		approverID: approver.sess.User.ID, approver: approver.actor().Name, admin: approver.isAdmin()}}
	rctx := activity.WithDetails(ctx, map[string]any{
		"proposal_id": p.ID,
		"approved_by": map[string]any{"type": string(activity.ActorUser), "id": approver.sess.User.ID, "name": approver.actor().Name},
	})
	var body []byte
	if len(p.Payload) > 0 {
		body = p.Payload
	}
	res, err := a.dispatch(rctx, agent, p.OperationID, p.PathParams, nil, body)
	if errors.Is(err, errUnknownOperation) {
		return failed(http.StatusNotFound, "unknown_operation", "this Telltale no longer has the operation "+p.OperationID), nil, nil
	}
	var pr *Problem
	if errors.As(err, &pr) {
		return failed(pr.Status, pr.Code, pr.Detail), nil, nil
	}
	if err != nil {
		return proposals.Outcome{}, nil, a.fail(ctx, err)
	}
	switch {
	case res.status >= 200 && res.status < 300 && res.status != http.StatusAccepted:
		return proposals.Outcome{Applied: true, Result: map[string]any{"status": res.status}}, res.body, nil
	case res.status == http.StatusTooManyRequests || res.status >= 500 || res.status == 499:
		// Temporary (budget used up today, server trouble): the proposal stays pending.
		pp := res.problem()
		if ra := res.header.Get("Retry-After"); ra != "" {
			if pp.headers == nil {
				pp.headers = http.Header{}
			}
			pp.headers.Set("Retry-After", ra)
		}
		return proposals.Outcome{}, nil, pp
	default:
		pp := res.problem()
		return failed(res.status, pp.Code, pp.Detail), nil, nil
	}
}
