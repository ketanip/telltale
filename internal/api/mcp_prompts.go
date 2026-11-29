package api

import (
	"fmt"
	"strings"
)

// MCP prompts (task 5.5): ready-made instructions an MCP client offers its user (in Claude Code they are
// slash commands such as /mcp__telltale__triage_new_issues). Each one tells the agent which tools to use
// and to respect its trust level.

type mcpPromptArg struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

type mcpPromptDef struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Arguments   []mcpPromptArg `json:"arguments"`

	text func(args map[string]string) string
}

var mcpPrompts = []mcpPromptDef{
	{
		Name: "triage_new_issues", Title: "Triage new issues",
		Description: "Look at issues first seen recently, group the related ones, and propose what to do with each.",
		Arguments: []mcpPromptArg{
			{Name: "project", Description: "Project slug or id; empty = every project."},
			{Name: "since", Description: "How far back, e.g. -24h (default) or -7d."},
		},
		text: func(args map[string]string) string {
			since := orDefault(args["since"], "-24h")
			var b strings.Builder
			b.WriteString("Triage the new issues in Telltale.\n\n")
			b.WriteString("1. Call get_agent_context to see your trust level, scopes and daily budget.\n")
			fmt.Fprintf(&b, "2. Call list_issues with query \"is:unresolved first-seen:%s\" and sort \"new\"", since)
			if p := args["project"]; p != "" {
				fmt.Fprintf(&b, " and project %q", p)
			}
			b.WriteString(". Page with next_cursor if there are more.\n")
			b.WriteString("3. For each issue, read get_issue and get_latest_event (stack trace, tags, breadcrumbs) and, when useful, " +
				"list_issue_facets (which releases, browsers, environments).\n")
			b.WriteString("4. Group issues with the same root cause. For each, decide: needs a fix (say where), noise to ignore, " +
				"or already fixed (resolve). Explain your reasoning in one or two sentences.\n")
			b.WriteString("5. Leave a short comment on each issue you triaged (add_comment) with your finding. Only change status " +
				"(resolve_issue, ignore_issue, snooze_issue, assign_issue) when you are confident. If your trust level is approval, " +
				"each change becomes a proposal for a person: list the proposal ids at the end. Never retry a change that answered " +
				"approval_required.\n")
			b.WriteString("6. Finish with a table: issue short id, title, verdict, action taken or proposed.")
			return b.String()
		},
	},
	{
		Name: "investigate_issue", Title: "Investigate an issue",
		Description: "Dig into one issue: what fails, since when, for whom, and the likely root cause and fix.",
		Arguments: []mcpPromptArg{
			{Name: "issue", Description: "Issue id or short id, e.g. WEB-SHOP-142.", Required: true},
		},
		text: func(args map[string]string) string {
			iss := args["issue"]
			var b strings.Builder
			fmt.Fprintf(&b, "Investigate the Telltale issue %s.\n\n", iss)
			fmt.Fprintf(&b, "1. get_issue %s: title, culprit, status, first and last seen, times seen, users affected, first release.\n", iss)
			fmt.Fprintf(&b, "2. get_latest_event and list_issue_events for %s: read the stack trace (in-app frames first), the "+
				"exception value, tags, contexts and breadcrumbs. Compare two or three events to see what varies.\n", iss)
			fmt.Fprintf(&b, "3. list_issue_facets for %s: which releases, environments, browsers or OS versions are affected; "+
				"does it start with one release?\n", iss)
			fmt.Fprintf(&b, "4. list_issue_activity and list_comments for %s: what people and agents already found or did.\n", iss)
			b.WriteString("5. If you have the source code at hand, find the failing code from the top in-app frame.\n")
			b.WriteString("6. Report: what fails, since when, who is affected, the most likely root cause (with your confidence), " +
				"and a suggested fix. Post a short summary as a comment (add_comment). Do not change the issue's status unless asked.")
			return b.String()
		},
	},
	{
		Name: "weekly_summary", Title: "Weekly error summary",
		Description: "Summarise the last 7 days: new issues, regressions, the noisiest issues and what people and agents did.",
		Arguments: []mcpPromptArg{
			{Name: "project", Description: "Project slug or id; empty = every project."},
		},
		text: func(args map[string]string) string {
			scope := ""
			if p := args["project"]; p != "" {
				scope = fmt.Sprintf(" with project %q", p)
			}
			var b strings.Builder
			b.WriteString("Write a weekly summary of errors in Telltale (last 7 days). Read only: change nothing.\n\n")
			fmt.Fprintf(&b, "1. New issues: list_issues%s, query \"first-seen:-7d\", sort \"new\".\n", scope)
			fmt.Fprintf(&b, "2. Regressions: list_issues%s, query \"is:regressed last-seen:-7d\".\n", scope)
			fmt.Fprintf(&b, "3. Noisiest unresolved: list_issues%s, query \"is:unresolved last-seen:-7d\", sort \"freq\", limit 10; "+
				"and sort \"users\" for the most users affected.\n", scope)
			fmt.Fprintf(&b, "4. Status counts: count_issues%s with query \"last-seen:-7d\".\n", scope)
			b.WriteString("5. What happened: list_activity (if your token has activity:read) for resolutions, assignments, " +
				"comments and agent actions this week; list_proposals for agent changes waiting for approval.\n")
			b.WriteString("6. Write a short Markdown report: headline numbers, top 5 issues with one line each, regressions, " +
				"releases involved, and suggested priorities for next week.")
			return b.String()
		},
	},
}

func orDefault(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}

func mcpPromptList() []mcpPromptDef { return mcpPrompts }

func mcpPrompt(name string, args map[string]string) (map[string]any, error) {
	for _, p := range mcpPrompts {
		if p.Name != name {
			continue
		}
		for _, a := range p.Arguments {
			if a.Required && strings.TrimSpace(args[a.Name]) == "" {
				return nil, fmt.Errorf("prompt %s needs the argument %s", name, a.Name)
			}
		}
		return map[string]any{
			"description": p.Description,
			"messages":    []map[string]any{{"role": "user", "content": map[string]any{"type": "text", "text": p.text(args)}}},
		}, nil
	}
	return nil, fmt.Errorf("unknown prompt %s", name)
}
