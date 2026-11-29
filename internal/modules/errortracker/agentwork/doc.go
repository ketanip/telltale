// Package agentwork is the agent workflow of errortracker (D16, D18; Phase 11, tasks 11.1-11.4 and 11.6):
// claims with a lease, structured notes and their ratings, linked fixes (PRs and commits), agent triggers
// (signed webhooks to an agent endpoint) and the issue exports ("copy for agent" Markdown, JSON, CSV).
// The per-agent activity and budget view (11.5) reads the activity log in ops/activityview.
//
// It lives under errortracker because every feature here hangs off an issue; it imports the errortracker
// domain types (IssueDetail, the issue events) and the workflow service through the small Resolver port.
//
// # Rules every write follows
//
//   - One db.Write per call, with the activity entry written by activity.Record in the same transaction
//     (D18). Issue-scoped actions use target "issue" so they show in the issue timeline; trigger changes
//     use target "agent_trigger". Agent actions are recorded as the agent (actor type agent), always.
//   - The actor comes from the caller (authenticated token or session), never a request body.
//
// # Claims (11.1)
//
// A claim is the issues.claimed_by_type / claimed_by_id / claim_expires_at columns (migration 0004): one
// holder per issue, a person or an agent, for 1 minute to 24 hours (default 30 minutes). Claiming an issue
// someone else holds returns ErrClaimed (HTTP 409) with the holder, unless the lease has expired; the
// holder claiming again renews. Release clears it; ExpireClaims (Run, on a ticker) clears expired leases
// as system actor "claim-expiry" through the partial index issues_claim_expires. The holder's display
// name is read from the newest issue.claim / issue.claim_renew entry of the issue's timeline (written in
// the same transaction as the claim), so the issues table needs no name column.
//
// # Notes (11.2)
//
// Notes have a kind (analysis, root_cause, fix_plan, progress, handoff), a Markdown body, an optional
// confidence (0..1) and up to 20 links. Approval-mode agents write notes without approval (tokens.Decide:
// issue.note*). People rate notes helpful (+1) or not (-1), one rating each; agents cannot rate.
//
// # Fixes (11.3)
//
// A fix is a URL linked to an issue; provider (github, gitlab, other) and kind (pull_request, commit,
// other) come from the URL. resolve_on_merge = now | next_release makes Merged (the CI webhook) resolve
// the issue through the workflow service; the batch writer's regression check reopens it if the error
// comes back. Merged first marks the fix merged (own transaction), then resolves (workflow's transaction):
// calling it again after a failure only retries the resolve.
//
// # Triggers (11.4)
//
// Dispatcher subscribes to errortracker.TopicIssueCreated / TopicIssueRegressed. For each enabled trigger
// of the issue's project with that event (and whose query matches, Matcher) it queues one delivery row
// with the JSON payload (issue, project, trigger, agent context links built from config.BaseURL()). A
// trigger sends at most max_per_hour deliveries per rolling hour; beyond that the row is logged as
// skipped/rate_limited. The worker (Dispatcher.Run) POSTs due rows signed exactly like notification
// webhooks (notifications.SignWebhook, X-Telltale-Signature / -Timestamp / -Delivery / -Event), retries
// 408/429/5xx with backoff (30s, 2m, 10m, 30m, 1h; 6 attempts) and prunes rows older than 30 days. Signing
// secrets are sealed with the Sealer port (the notifications AES-GCM sealer, AAD "agent_trigger:<id>") and
// never returned. Agents may not create or change triggers: a trigger sends issue data to any URL.
//
// # Exports (11.6)
//
// IssueMarkdown renders "copy for agent" text (issue, latest event's exception and stack trace,
// breadcrumbs, tags, notes, fixes, claim); IssueJSON returns the same as a struct; WriteIssueList writes
// search results as CSV or JSON.
package agentwork
