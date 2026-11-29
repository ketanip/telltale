// Package proposals stores approval-mode agent changes until a person decides them (D16, D18; task 5.6).
//
// An agent token with trust level approval that asks the management API for a state change (resolve,
// ignore, assign, ...) does not change anything. The API records the request here (Create: one row in
// proposals plus a proposal.create activity entry by the agent, in one transaction, after the agent's daily
// budget is checked in that transaction) and answers 202 with the proposal id.
//
// A signed-in person then either rejects it (Reject: proposal.reject by the person) or approves it
// (Approve). Approving hands the stored request to an apply callback (the API replays the original
// operation as the agent, through the same guard, so scopes, the trust level, the budget and the
// approver's own rights are checked again at that moment) and records the outcome: status approved when the
// replay succeeded, failed with the reason when it was refused (for example the agent became read-only, the
// token was revoked or the issue was deleted). Either way the person's decision is a proposal.approve entry
// with details.proposed_by naming the agent; the change itself is recorded by the module that made it, with
// the agent as actor and details.approved_by naming the person (activity.WithDetails).
//
// Pending proposals expire after TTL (7 days): Run sweeps them to status expired with a proposal.expire
// entry by the system. Approve also refuses one past its expiry.
//
// The package is in identity because a proposal belongs to an agent token; it imports identity/tokens for
// the Principal and the budget port only.
package proposals
