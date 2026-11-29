package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/ketanip/telltale/internal/modules/identity/tokens"
)

// <prefix>/llms.txt (llmstxt.org): plain text that tells an LLM agent what Telltale is, how to connect
// (MCP, API, tokens, trust levels) and every operation with its scope, built from the registered
// operations. Public like /openapi.json (it describes the API, no data); behind the IP allowlist.

func (a *API) serveLLMs(w http.ResponseWriter, r *http.Request) {
	if !a.ipAllowed(r) {
		writeProblem(w, problem(http.StatusForbidden, "ip_not_allowed", "this address may not use Telltale"))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(a.llmsText())
}

func (a *API) llmsText() []byte {
	a.llmsOnce.Do(func() { a.llms = []byte(a.buildLLMs()) })
	return a.llms
}

func (a *API) buildLLMs() string {
	base := a.d.Config.BaseURL()
	var b strings.Builder
	b.WriteString("# Telltale\n\n")
	b.WriteString("> Telltale is a self-hosted, Sentry®-compatible error tracker: apps send errors with their Sentry® SDKs, " +
		"and people, the CLI and AI agents read and act on the resulting issues through one management API.\n\n")
	fmt.Fprintf(&b, "Server: %s\n\n", base)

	b.WriteString("## Connect an agent\n\n")
	fmt.Fprintf(&b, "- MCP (remote, streamable HTTP): %s/mcp with header `Authorization: Bearer tt_agent_…`. ", base)
	b.WriteString("Tools mirror the API operations below (operation id with - replaced by _), plus prompts " +
		"triage_new_issues, investigate_issue and weekly_summary.\n")
	fmt.Fprintf(&b, "  Claude Code: `claude mcp add --transport http telltale %s/mcp --header \"Authorization: Bearer <agent token>\"`\n", base)
	fmt.Fprintf(&b, "- Who am I (trust level, scopes, budget left, projects): GET %s%s/agent/context\n", base, BasePath)
	fmt.Fprintf(&b, "- OpenAPI 3.1: %s/openapi.json\n\n", base)

	b.WriteString("## Rules for agents\n\n")
	b.WriteString("- Agent tokens (tt_agent_…) act as the named agent; every change is recorded as made by an agent.\n")
	b.WriteString("- Trust levels: read_only (no changes), approval (the default: comments go through, other changes " +
		"become proposals a person approves; the API answers 202 {status: approval_required, proposal_id}), full.\n")
	b.WriteString("- Agents can never discard or delete anything (403 agent_forbidden).\n")
	b.WriteString("- Each token has a rate limit (429 rate_limited, Retry-After) and agents a daily action budget " +
		"(429 budget_exhausted).\n")
	b.WriteString("- Errors are problem JSON with a machine-readable `code`.\n")
	b.WriteString("- Issue search query: free text, is:unresolved|resolved|ignored|regressed|snoozed, level:, " +
		"release:, environment:, first-seen:-24h, last-seen:-7d, times-seen:>10, users:>5, tag:value, ! negates.\n\n")

	b.WriteString("## Operations\n\n")
	b.WriteString("Format: METHOD path — summary [operation id; scope; agents]. Paths are below " + base + ".\n")
	tag := ""
	for _, info := range a.sortedOps() {
		o := info.op
		cred, scope, action, admin := opAccess(o)
		if t := opTag(o); t != tag {
			tag = t
			fmt.Fprintf(&b, "\n### %s\n\n", tag)
		}
		var notes []string
		notes = append(notes, o.OperationID)
		switch cred {
		case "none":
			notes = append(notes, "public")
		case "session":
			notes = append(notes, "session only (people)")
		default:
			if scope != "" {
				notes = append(notes, "scope "+scope)
			} else {
				notes = append(notes, "any token")
			}
		}
		if admin {
			notes = append(notes, "admin")
		}
		switch {
		case action != "" && tokens.IsDiscardOrDelete(action):
			notes = append(notes, "agents: never")
		case action != "" && tokens.IsCommentOrNote(action):
			notes = append(notes, "agents: approval and full")
		case action != "":
			notes = append(notes, "agents: full, or a proposal with approval")
		}
		if cred != "session" && cred != "none" && mcpSelected(o) {
			notes = append(notes, "MCP tool "+mcpToolName(o.OperationID))
		}
		fmt.Fprintf(&b, "- %s %s — %s [%s]\n", o.Method, info.path, o.Summary, strings.Join(notes, "; "))
	}
	return b.String()
}
