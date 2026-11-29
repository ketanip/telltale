package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/modules/identity/proposals"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// The agent context (D16): one compact view of who the caller is and what it may do, as JSON fields plus the
// same thing as Markdown (for MCP, Restish and the UI's Copy for agent button).

const tagAgent = "agent"

// AgentBudget is an agent token's daily action budget.
type AgentBudget struct {
	Daily    int       `json:"daily" doc:"State-changing actions allowed per day."`
	Used     *int      `json:"used,omitempty" doc:"Used today (absent when not counted)."`
	Left     *int      `json:"left,omitempty" doc:"Left today."`
	ResetsAt time.Time `json:"resets_at" doc:"When the budget day ends."`
}

// AgentProject is a project the caller can see.
type AgentProject struct {
	ID         int64  `json:"id"`
	Slug       string `json:"slug"`
	Name       string `json:"name"`
	Platform   string `json:"platform"`
	Unresolved int64  `json:"unresolved_issues"`
}

// AgentLinks point at the machine-readable descriptions of Telltale.
type AgentLinks struct {
	MCP     string `json:"mcp" doc:"Remote MCP endpoint (streamable HTTP, Bearer token)."`
	LLMsTxt string `json:"llms_txt"`
	OpenAPI string `json:"openapi"`
	UI      string `json:"ui"`
}

// AgentContext is who the caller is, what it may do, and where to find more.
type AgentContext struct {
	Kind               string         `json:"kind" enum:"agent_token,api_token,session"`
	Name               string         `json:"name" doc:"Agent name, or the person's name."`
	TokenPrefix        string         `json:"token_prefix,omitempty"`
	TrustLevel         string         `json:"trust_level,omitempty" enum:"read_only,approval,full"`
	Changes            string         `json:"changes" enum:"allowed,approval,denied" doc:"What happens to a state change other than a comment."`
	Scopes             []string       `json:"scopes"`
	RateLimitPerMinute int            `json:"rate_limit_per_minute,omitempty"`
	Budget             *AgentBudget   `json:"budget,omitempty"`
	PendingProposals   *int           `json:"pending_proposals,omitempty" doc:"Your proposals waiting for a person (agents)."`
	Projects           []AgentProject `json:"projects" doc:"Empty without projects:read or issues:read."`
	Links              AgentLinks     `json:"links"`
	Markdown           string         `json:"markdown" doc:"All of the above as compact Markdown, ready to paste into an agent's context."`
}

type agentContextOut struct{ Body AgentContext }

func (a *API) registerAgentContext() {
	reg(a, op{id: "get-agent-context", method: http.MethodGet, path: "/agent/context", tag: tagAgent,
		acc: access{anyToken: true}, mcp: true,
		summary: "Who am I: trust level, scopes, budget left, projects and where the API and MCP docs are",
		desc:    "For agents (and the UI's Copy for agent). Works with any token or a session."}, a.getAgentContext)
}

func (a *API) getAgentContext(ctx context.Context, _ *struct{}) (*agentContextOut, error) {
	ac, err := a.agentContext(ctx, callerFrom(ctx))
	if err != nil {
		return nil, err
	}
	return &agentContextOut{Body: ac}, nil
}

func (a *API) agentContext(ctx context.Context, c *caller) (AgentContext, error) {
	base := a.d.Config.BaseURL()
	ac := AgentContext{Scopes: []string{}, Projects: []AgentProject{}, Links: AgentLinks{
		MCP: base + "/mcp", LLMsTxt: base + "/llms.txt", OpenAPI: base + "/openapi.json", UI: base + "/"}}
	seeProjects := true
	switch {
	case c.tok != nil:
		p := *c.tok
		for _, s := range p.Scopes {
			ac.Scopes = append(ac.Scopes, string(s))
		}
		ac.TokenPrefix, ac.RateLimitPerMinute = p.Prefix, p.RateLimitPerMinute
		seeProjects = p.Has(tokens.ScopeProjectsRead) || p.Has(tokens.ScopeIssuesRead)
		if p.IsAgent() {
			ac.Kind, ac.Name, ac.TrustLevel = "agent_token", p.Name, p.TrustLevel
			switch p.Decide("issue.resolve") {
			case tokens.Allow:
				ac.Changes = "allowed"
			case tokens.Propose:
				ac.Changes = "approval"
			default:
				ac.Changes = "denied"
			}
			_, end := a.d.Tokens.DayBounds(a.clk.Now())
			b := &AgentBudget{Daily: p.DailyActionBudget, ResetsAt: end.UTC()}
			if a.d.BudgetUsed != nil {
				used, err := a.d.BudgetUsed(ctx, p)
				if err != nil {
					return ac, a.fail(ctx, err)
				}
				left := max(0, p.DailyActionBudget-used)
				b.Used, b.Left = &used, &left
			}
			ac.Budget = b
			if a.d.Proposals != nil {
				list, _, err := a.d.Proposals.List(ctx, proposals.Filter{Status: proposals.StatusPending, TokenID: p.TokenID, Limit: 100})
				if err != nil {
					return ac, a.proposalFail(ctx, err)
				}
				n := len(list)
				ac.PendingProposals = &n
			}
		} else {
			ac.Kind, ac.Name, ac.Changes = "api_token", p.CreatedByName, "allowed"
		}
	case c.sess != nil:
		ac.Kind, ac.Name, ac.Changes = "session", c.actor().Name, "allowed"
		ac.Scopes = append(ac.Scopes, "(session: the person's own rights)")
	}
	if seeProjects {
		ps, err := a.d.Projects.ListProjects(ctx)
		if err != nil {
			return ac, a.fail(ctx, err)
		}
		withStats, err := a.withStats(ctx, ps...)
		if err != nil {
			return ac, err
		}
		for _, p := range withStats {
			if p.Disabled {
				continue
			}
			ac.Projects = append(ac.Projects, AgentProject{ID: p.ID, Slug: p.Slug, Name: p.Name, Platform: p.Platform, Unresolved: p.Unresolved})
		}
	}
	ac.Markdown = agentMarkdown(ac)
	return ac, nil
}

func agentMarkdown(ac AgentContext) string {
	var b strings.Builder
	b.WriteString("# Telltale agent context\n\n")
	switch ac.Kind {
	case "agent_token":
		fmt.Fprintf(&b, "- You are the agent **%s** (token %s). Everything you change is recorded as done by this agent.\n", ac.Name, ac.TokenPrefix)
		fmt.Fprintf(&b, "- Trust level: **%s**. ", ac.TrustLevel)
		switch ac.TrustLevel {
		case activity.TrustFull:
			b.WriteString("Changes happen at once.\n")
		case activity.TrustApproval:
			b.WriteString("Comments go through; every other change becomes a proposal a person approves (answer: " +
				"approval_required + proposal_id). Do not retry it.\n")
		default:
			b.WriteString("Read only: you cannot change anything.\n")
		}
		b.WriteString("- Agents can never discard or delete anything.\n")
	case "api_token":
		fmt.Fprintf(&b, "- API token %s acting as **%s**.\n", ac.TokenPrefix, ac.Name)
	case "session":
		fmt.Fprintf(&b, "- Signed in as **%s**.\n", ac.Name)
	}
	fmt.Fprintf(&b, "- Scopes: %s\n", strings.Join(ac.Scopes, ", "))
	if ac.RateLimitPerMinute > 0 {
		fmt.Fprintf(&b, "- Rate limit: %d requests per minute.\n", ac.RateLimitPerMinute)
	}
	if bu := ac.Budget; bu != nil {
		if bu.Left != nil {
			fmt.Fprintf(&b, "- Daily action budget: %d left of %d (resets %s).\n", *bu.Left, bu.Daily, bu.ResetsAt.Format(time.RFC3339))
		} else {
			fmt.Fprintf(&b, "- Daily action budget: %d (resets %s).\n", bu.Daily, bu.ResetsAt.Format(time.RFC3339))
		}
	}
	if ac.PendingProposals != nil {
		fmt.Fprintf(&b, "- Your proposals waiting for a person: %d.\n", *ac.PendingProposals)
	}
	if len(ac.Projects) > 0 {
		b.WriteString("\n## Projects\n\n| id | slug | name | platform | unresolved |\n| --- | --- | --- | --- | --- |\n")
		for _, p := range ac.Projects {
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %d |\n", p.ID, p.Slug, mdCell(p.Name), p.Platform, p.Unresolved)
		}
	}
	b.WriteString("\n## Links\n\n")
	fmt.Fprintf(&b, "- MCP (streamable HTTP, Bearer token): %s\n- API for LLMs: %s\n- OpenAPI: %s\n", ac.Links.MCP, ac.Links.LLMsTxt, ac.Links.OpenAPI)
	b.WriteString("\nIssue search: `is:unresolved level:error release:1.4.2 first-seen:-24h \"text\"`.\n")
	return b.String()
}

func mdCell(s string) string { return strings.ReplaceAll(s, "|", "\\|") }
