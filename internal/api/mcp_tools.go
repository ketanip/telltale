package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ketanip/telltale/internal/modules/identity/tokens"
)

// MCP tools are generated from the management API operations: one tool per operation that is useful to an
// agent, named after its operationId (resolve-issue → resolve_issue), with an input schema built from the
// operation's path and query parameters and its JSON body, and the operation's summary and description.
// A call dispatches to the same operation (mcp_dispatch.go), so scopes, the D16 trust decision and the
// budget are the API's own.
//
// Selection: the operation must accept tokens; never a discard or delete (D16); and either
//   - a read (GET) in an agent-facing area (issues, events, comments, projects, activity, releases,
//     monitors, proposals, agent), except exports, or
//   - a change listed in mcpWriteOps, or
//   - any operation registered with op.mcp (x-telltale-mcp), so later areas (claims, notes, linked fixes)
//     opt in where they are registered.

var mcpReadTags = []string{tagIssues, tagEvents, tagComments, tagProjects, tagActivity, "releases", "monitors",
	tagProposals, tagAgent}

var mcpWriteOps = []string{
	"resolve-issue", "unresolve-issue", "ignore-issue", "snooze-issue", "assign-issue", "unassign-issue",
	"bulk-resolve-issues", "bulk-unresolve-issues", "bulk-ignore-issues", "bulk-assign-issues",
	"add-comment", "edit-comment", "watch-issue", "unwatch-issue",
}

var mcpSkipOps = []string{"export-activity"}

// mcpTool is one generated tool and how its arguments map onto the operation.
type mcpTool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`

	opID   string
	scope  tokens.Scope
	action string
	path   []string
	query  []mcpQueryParam
	// body: "" none, "flat" (body fields are top-level arguments), "nested" (under the argument body).
	body         string
	bodyRequired bool
}

type mcpQueryParam struct {
	name  string
	array bool
}

func mcpToolName(opID string) string { return strings.ReplaceAll(opID, "-", "_") }

func mcpSelected(o *huma.Operation) bool {
	cred, _, action, _ := opAccess(o)
	if cred != "session_or_token" || slices.Contains(mcpSkipOps, o.OperationID) {
		return false
	}
	if action != "" && tokens.IsDiscardOrDelete(action) {
		return false
	}
	if v, _ := o.Extensions["x-telltale-mcp"].(bool); v {
		return true
	}
	if o.Method == http.MethodGet {
		return slices.Contains(mcpReadTags, opTag(o))
	}
	return slices.Contains(mcpWriteOps, o.OperationID)
}

// mcpTools builds (once) the tool list from the registered operations.
func (a *API) mcpTools() ([]*mcpTool, map[string]*mcpTool) {
	a.toolsOnce.Do(func() {
		a.toolByName = map[string]*mcpTool{}
		reg := a.h.OpenAPI().Components.Schemas
		for _, info := range a.sortedOps() {
			if !mcpSelected(info.op) {
				continue
			}
			t := a.buildTool(info, reg)
			a.tools = append(a.tools, t)
			a.toolByName[t.Name] = t
		}
	})
	return a.tools, a.toolByName
}

func (a *API) buildTool(info *opInfo, reg huma.Registry) *mcpTool {
	o := info.op
	_, scope, action, admin := opAccess(o)
	t := &mcpTool{Name: mcpToolName(o.OperationID), Title: o.Summary, opID: o.OperationID, scope: tokens.Scope(scope), action: action}
	var desc strings.Builder
	desc.WriteString(o.Summary)
	if o.Description != "" {
		desc.WriteString(". ")
		desc.WriteString(o.Description)
	}
	desc.WriteString("\n\nAPI: " + o.Method + " " + info.path + " (" + o.OperationID + ").")
	if scope != "" {
		desc.WriteString(" Needs scope " + scope + ".")
	}
	if action != "" {
		desc.WriteString(" Changes state (activity action " + action + "): an agent with trust level approval gets " +
			"a proposal a person must approve (status approval_required with proposal_id); read_only agents are refused.")
		if admin {
			desc.WriteString(" Admin-only change.")
		}
	}
	t.Description = desc.String()

	props := map[string]any{}
	var required []string
	for _, p := range o.Parameters {
		if p.In != "path" && p.In != "query" {
			continue
		}
		s := resolveSchema(schemaMap(p.Schema), reg, 0)
		if p.Description != "" {
			if _, ok := s["description"]; !ok {
				s["description"] = p.Description
			}
		}
		props[p.Name] = s
		if p.In == "path" {
			t.path = append(t.path, p.Name)
			required = append(required, p.Name)
		} else {
			typ, _ := s["type"].(string)
			t.query = append(t.query, mcpQueryParam{name: p.Name, array: typ == "array"})
			if p.Required {
				required = append(required, p.Name)
			}
		}
	}
	if rb := o.RequestBody; rb != nil {
		if mt := rb.Content["application/json"]; mt != nil && mt.Schema != nil {
			bs := resolveSchema(schemaMap(mt.Schema), reg, 0)
			t.bodyRequired = rb.Required
			bprops, _ := bs["properties"].(map[string]any)
			collide := false
			for k := range bprops {
				if _, ok := props[k]; ok {
					collide = true
				}
			}
			if bs["type"] == "object" && bprops != nil && !collide {
				t.body = "flat"
				for k, v := range bprops {
					props[k] = v
				}
				if req, ok := bs["required"].([]any); ok {
					for _, r := range req {
						if s, ok := r.(string); ok {
							required = append(required, s)
						}
					}
				}
			} else {
				t.body = "nested"
				props["body"] = bs
				if rb.Required {
					required = append(required, "body")
				}
			}
		}
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		slices.Sort(required)
		schema["required"] = slices.Compact(required)
	}
	t.InputSchema = schema
	read := o.Method == http.MethodGet
	t.Annotations = map[string]any{
		"title":           o.Summary,
		"readOnlyHint":    read,
		"destructiveHint": false,
		"idempotentHint":  read || o.Method == http.MethodPut || o.Method == http.MethodDelete,
		"openWorldHint":   false,
	}
	return t
}

// schemaMap turns a huma schema into a plain JSON object.
func schemaMap(s *huma.Schema) map[string]any {
	if s == nil {
		return map[string]any{}
	}
	b, err := json.Marshal(s)
	if err != nil {
		return map[string]any{}
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return map[string]any{}
	}
	return m
}

// resolveSchema inlines $ref (MCP clients expect self-contained schemas) and drops $schema. Deeply nested or
// recursive references stop at depth 8 with an open object.
func resolveSchema(m map[string]any, reg huma.Registry, depth int) map[string]any {
	if depth > 8 {
		return map[string]any{"type": "object"}
	}
	if ref, ok := m["$ref"].(string); ok {
		if s := reg.SchemaFromRef(ref); s != nil {
			r := resolveSchema(schemaMap(s), reg, depth+1)
			for k, v := range m { // siblings of $ref (description) win
				if k != "$ref" {
					r[k] = v
				}
			}
			return r
		}
		delete(m, "$ref")
	}
	delete(m, "$schema")
	for k, v := range m {
		m[k] = resolveValue(v, reg, depth)
	}
	return m
}

func resolveValue(v any, reg huma.Registry, depth int) any {
	switch x := v.(type) {
	case map[string]any:
		return resolveSchema(x, reg, depth+1)
	case []any:
		for i := range x {
			x[i] = resolveValue(x[i], reg, depth)
		}
		return x
	}
	return v
}

// visibleTo reports whether p may use t at all: it holds the scope, and a change is not denied outright.
func (t *mcpTool) visibleTo(p tokens.Principal) bool {
	if t.scope != "" && !p.Has(t.scope) {
		return false
	}
	return t.action == "" || p.Decide(t.action) != tokens.Deny
}
