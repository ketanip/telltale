package tokens

import (
	"slices"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Kind is the token kind (tokens.kind).
type Kind string

// Token kinds and their prefixes (D16).
const (
	KindAPI   Kind = "api"
	KindAgent Kind = "agent"

	PrefixAPI   = "tt_api_"
	PrefixAgent = "tt_agent_"
)

func (k Kind) prefix() string {
	if k == KindAgent {
		return PrefixAgent
	}
	return PrefixAPI
}

func (k Kind) valid() bool { return k == KindAPI || k == KindAgent }

// Principal is an authenticated token: what the HTTP, Restish and MCP layers act as.
type Principal struct {
	TokenID            int64
	Kind               Kind
	Name               string // token name; the agent's display name for agent tokens
	Prefix             string // public display prefix, e.g. tt_agent_K3QX7M2A
	Scopes             []Scope
	TrustLevel         string // activity.Trust*; agent tokens only
	RateLimitPerMinute int
	DailyActionBudget  int // agent tokens only
	CreatedByUserID    int64
	CreatedByName      string
	ExpiresAt          *time.Time
	// CreatorAdmin: the creator is an admin now (as of the last cache load). Admin-only operations refuse
	// a token whose creator is not, so a member's token can never do what the member could not (S1).
	CreatorAdmin bool
}

// IsAgent reports whether p is an agent token.
func (p Principal) IsAgent() bool { return p.Kind == KindAgent }

// Has reports whether p's scopes grant s (admin grants all; x:write grants x:read).
func (p Principal) Has(s Scope) bool {
	return slices.ContainsFunc(p.Scopes, func(have Scope) bool { return have.grants(s) })
}

// Actor is the activity actor for a write made with p (D18). Agent tokens act as the agent; API tokens
// act as the user who created them, through via ("api" when via is "" or "ui"). Add TokenDetails to the
// entry's details so API-token actions name the token.
func (p Principal) Actor(via string) activity.Actor {
	if via == "" || via == activity.ViaUI {
		via = activity.ViaAPI
	}
	if p.IsAgent() {
		return activity.AgentActor(p.TokenID, p.Name, via, p.TrustLevel)
	}
	return activity.UserActor(p.CreatedByUserID, p.CreatedByName, via)
}

// TokenDetails returns details (a new map when nil) with details["token"] = {id, name, prefix, kind}.
func (p Principal) TokenDetails(details map[string]any) map[string]any {
	if details == nil {
		details = map[string]any{}
	}
	details["token"] = map[string]any{"id": p.TokenID, "name": p.Name, "prefix": p.Prefix, "kind": string(p.Kind)}
	return details
}

// CanDiscardOrDelete reports whether p may ever discard or delete anything. Agent tokens never may,
// whatever their scopes or trust level (D16).
func (p Principal) CanDiscardOrDelete() bool { return !p.IsAgent() }

// Decision is what to do with a state-changing action requested by a principal.
type Decision int

// Decisions.
const (
	// Allow: perform the action now (scopes are checked separately).
	Allow Decision = iota
	// Propose: record a proposal for a person to approve instead of acting (approval-mode agents).
	Propose
	// Deny: refuse (agents discarding or deleting, read-only agents changing state).
	Deny
)

func (d Decision) String() string {
	switch d {
	case Allow:
		return "allow"
	case Propose:
		return "propose"
	default:
		return "deny"
	}
}

// Decide applies the D16 trust rules to a state-changing action (dotted activity action name, e.g.
// issue.resolve). It does not check scopes or the budget.
func (p Principal) Decide(action string) Decision {
	if !p.IsAgent() {
		return Allow
	}
	if IsDiscardOrDelete(action) {
		return Deny
	}
	switch p.TrustLevel {
	case activity.TrustFull:
		return Allow
	case activity.TrustApproval:
		if IsCommentOrNote(action) {
			return Allow
		}
		return Propose
	default: // read_only, or anything unknown
		return Deny
	}
}

// RequiresApproval reports whether action by p must become a proposal (approval-mode agents; comments and
// notes go straight through).
func (p Principal) RequiresApproval(action string) bool { return p.Decide(action) == Propose }

var destructiveVerbs = []string{"delete", "discard", "purge", "erase", "destroy", "remove"}

// IsDiscardOrDelete reports whether a dotted action discards or deletes something: its last segment
// starts with delete, discard, purge, erase, destroy or remove (issue.discard, project.delete,
// member.remove, event.delete_all).
func IsDiscardOrDelete(action string) bool {
	last := action[strings.LastIndexByte(action, '.')+1:]
	for _, v := range destructiveVerbs {
		if strings.HasPrefix(last, v) {
			return true
		}
	}
	return false
}

// IsCommentOrNote reports whether action writes a comment or an agent note: actions in the comment.* or
// note.* families, or issue.comment* / issue.note*.
func IsCommentOrNote(action string) bool {
	first, rest, _ := strings.Cut(action, ".")
	if first == "comment" || first == "note" {
		return true
	}
	// Claims are coordination, not a change to the issue: approval-mode agents may claim, renew and
	// release without a person approving each one.
	return first == "issue" && (strings.HasPrefix(rest, "comment") || strings.HasPrefix(rest, "note") ||
		strings.HasPrefix(rest, "claim"))
}
