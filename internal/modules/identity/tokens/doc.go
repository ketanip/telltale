// Package tokens owns API tokens and agent tokens (D16, D24; task 5.2): create (plaintext shown once),
// list, revoke, authenticate, scopes, agent trust rules, per-token rate limits and agent daily budgets.
//
// # Token format and storage
//
// A token is "tt_api_" or "tt_agent_", then an 8-character public id, then 52 secret characters
// (RFC 4648 base32 without padding, 260 random bits from crypto/rand). The public id is the display
// prefix (tokens.prefix, e.g. "tt_agent_K3QX7M2A"); it is random and separate from the secret, so the UI
// shows nothing secret. Only SHA-256 of the whole string is stored (tokens.secret_hash). With 260 bits
// of entropy a fast hash is safe; no password KDF is needed and lookup is one unique-index probe.
// Tokens are revoked, never deleted.
//
// # Authenticate
//
// Authenticate checks the shape, hashes, and looks the hash up in a small in-process cache (TTL 30 s by
// default) before the database. Revoke and InvalidateUser drop cache entries at once. Revoked, expired,
// unknown and malformed tokens all return an error matching ErrInvalidToken. last_used_at is kept in
// memory and written by FlushLastUsed (Run calls it), at most once a minute per token. That write is
// bookkeeping, not an action, so it writes no activity entry.
//
// Tokens never use 2FA (D24). Creating one needs a recent re-authentication of the creating user
// (Creator.ReauthAt within 10 minutes), which only a signed-in session can give, so a token cannot mint
// tokens.
//
// # Attribution (D18)
//
// Principal.Actor(via) gives the activity actor:
//   - agent token: activity.AgentActor(token id, token name, via, trust level). Agent actions are always
//     shown as the agent.
//   - API token: activity.UserActor(created_by_user_id, created_by_name, via) with via "api" when the
//     caller passes "" or "ui" (a token never acts through the UI). Callers add
//     Principal.TokenDetails(details) to the entry, which sets details.token = {id, name, prefix, kind},
//     so the log shows "ketan · api · token deploy-bot".
//
// # Agent rules (D16)
//
// Agent tokens can never discard or delete, whatever their scopes (CanDiscardOrDelete, Decide). A
// read_only agent may not change state; an approval agent's state changes become proposals except
// comments and notes, which go straight through; a full agent acts directly. Agents cannot hold the admin
// scope.
//
// # Budgets
//
// An agent's daily budget counts its activity_log rows for the current day (UTC unless Options.Day is
// set) with the covering index activity_log_actor (actor_type, actor_id, created_at). Every state change
// writes exactly one activity row in the same transaction (rule 8), so that count is the number of
// actions, and a counter table would be a second copy that has to be written on every action and can
// drift from the log. The count is bounded by LIMIT budget, so it reads at most budget index entries. Call
// CheckBudget inside the db.Write transaction that will record the action: the single writer serialises
// it, so two concurrent requests cannot both spend the last unit.
package tokens
