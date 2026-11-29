package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// Remote MCP server (D16, task 5.5) at <prefix>/mcp: the Streamable HTTP transport of the Model Context
// Protocol, in its stateless JSON-response form. A client POSTs one JSON-RPC message (or a batch, for the
// 2025-03-26 revision) and gets application/json back; notifications and responses get 202. There is no
// server-to-client stream (GET answers 405, which the spec allows) and no session id: every request
// carries the token, so any instance can answer it.
//
// It is a small implementation of the parts Telltale needs (initialize, ping, tools, prompts, resources)
// rather than the official Go SDK: the transport here is one handler with no sessions or streams, and the
// tools are generated from the huma operations, which the SDK's typed tool registration does not fit.
//
// Auth: Authorization: Bearer with an agent or API token on every request (no cookies), the same
// Authenticate → Allow (per-token rate limit) chain as the API; each tool call then runs the operation
// in-process with via mcp, through the operation's own scope check, D16 decision and budget.

// MCP protocol revisions this server speaks, newest first.
var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const (
	mcpMaxBody = 1 << 20

	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternalError  = -32603
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// mountAgents registers <prefix>/mcp and <prefix>/llms.txt.
func (a *API) mountAgents(mux *http.ServeMux) {
	// One pattern per method: a method-less "/mcp" would conflict with the UI's "GET /" route.
	for _, m := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		mux.Handle(m+" "+a.prefix+"/mcp", http.HandlerFunc(a.serveMCP))
	}
	mux.Handle("GET "+a.prefix+"/llms.txt", http.HandlerFunc(a.serveLLMs))
}

func (a *API) ipAllowed(r *http.Request) bool {
	if len(a.allowIP) == 0 {
		return true
	}
	ip := a.clientIP(r)
	return ip.IsValid() && slices.ContainsFunc(a.allowIP, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// originAllowed protects against DNS rebinding (MCP spec): a browser-sent Origin must be this server's.
func (a *API) originAllowed(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	ou, err := url.Parse(o)
	bu, err2 := url.Parse(a.d.Config.BaseURL())
	return err == nil && err2 == nil && strings.EqualFold(ou.Scheme, bu.Scheme) && strings.EqualFold(ou.Host, bu.Host)
}

func (a *API) serveMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.ipAllowed(r) {
		writeProblem(w, problem(http.StatusForbidden, "ip_not_allowed", "this address may not use Telltale"))
		return
	}
	if !a.originAllowed(r) {
		writeProblem(w, problem(http.StatusForbidden, "bad_origin", "the Origin is not this server"))
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeProblem(w, problem(http.StatusMethodNotAllowed, "method_not_allowed",
			"this MCP server answers POST only (no server-sent event stream)"))
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && !slices.Contains(mcpVersions, v) {
		writeProblem(w, problem(http.StatusBadRequest, "unsupported_protocol_version",
			"unsupported MCP-Protocol-Version "+v+"; supported: "+strings.Join(mcpVersions, ", ")))
		return
	}
	scheme, tok, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(tok) == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="telltale"`)
		writeProblem(w, problem(http.StatusUnauthorized, "invalid_token", "send Authorization: Bearer <agent or API token>"))
		return
	}
	p, err := a.d.Tokens.Authenticate(r.Context(), strings.TrimSpace(tok))
	if err != nil {
		if !errors.Is(err, tokens.ErrInvalidToken) {
			a.log.Error("mcp: token check failed", "err", err)
			writeProblem(w, problem(http.StatusServiceUnavailable, "unavailable", "try again shortly"))
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="telltale", error="invalid_token"`)
		writeProblem(w, problem(http.StatusUnauthorized, "invalid_token", "invalid, expired or revoked token"))
		return
	}
	if ok, wait := a.d.Tokens.Allow(p); !ok {
		writeProblem(w, problem(http.StatusTooManyRequests, "rate_limited", "token rate limit reached").retryAfter(wait))
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(apiReadTimeout)) // slow bodies (S6)
	raw, err := io.ReadAll(io.LimitReader(r.Body, mcpMaxBody+1))
	if err != nil || len(raw) > mcpMaxBody {
		writeProblem(w, problem(http.StatusRequestEntityTooLarge, "too_large", "MCP messages are limited to 1 MiB"))
		return
	}
	c := &caller{tok: &p, via: activity.ViaMCP}
	raw = bytes.TrimSpace(raw)
	var out any
	if len(raw) > 0 && raw[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(raw, &batch); err != nil || len(batch) == 0 {
			writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"),
				Error: &rpcError{Code: rpcParseError, Message: "invalid JSON-RPC batch"}})
			return
		}
		var resps []rpcResponse
		for _, m := range batch {
			if res := a.handleRPC(r.Context(), c, m); res != nil {
				resps = append(resps, *res)
			}
		}
		if len(resps) > 0 {
			out = resps
		}
	} else if res := a.handleRPC(r.Context(), c, raw); res != nil {
		out = *res
	}
	if out == nil { // only notifications or responses
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeRPC(w, out)
}

func writeRPC(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// handleRPC answers one message; nil for notifications and client responses.
func (a *API) handleRPC(ctx context.Context, c *caller, raw json.RawMessage) *rpcResponse {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return &rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: rpcParseError, Message: "invalid JSON"}}
	}
	if req.Method == "" { // a response to a server request (we send none) or junk
		if len(req.ID) == 0 {
			return &rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: rpcInvalidRequest, Message: "missing method"}}
		}
		return nil
	}
	if len(req.ID) == 0 || string(req.ID) == "null" { // notification: nothing to answer
		return nil
	}
	resp := &rpcResponse{JSONRPC: "2.0", ID: req.ID}
	if req.JSONRPC != "2.0" {
		resp.Error = &rpcError{Code: rpcInvalidRequest, Message: `jsonrpc must be "2.0"`}
		return resp
	}
	result, rerr := a.rpcMethod(ctx, c, req.Method, req.Params)
	if rerr != nil {
		resp.Error = rerr
	} else {
		resp.Result = result
	}
	return resp
}

func (a *API) rpcMethod(ctx context.Context, c *caller, method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		var in struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(params, &in)
		v := mcpVersions[0]
		if slices.Contains(mcpVersions, in.ProtocolVersion) {
			v = in.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"prompts":   map[string]any{"listChanged": false},
				"resources": map[string]any{"listChanged": false, "subscribe": false},
			},
			"serverInfo":   map[string]any{"name": "telltale", "title": "Telltale", "version": a.d.Version},
			"instructions": a.mcpInstructions(c),
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools, _ := a.mcpTools()
		list := make([]*mcpTool, 0, len(tools))
		for _, t := range tools {
			if t.visibleTo(*c.tok) {
				list = append(list, t)
			}
		}
		return map[string]any{"tools": list}, nil
	case "tools/call":
		var in struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(params, &in); err != nil || in.Name == "" {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "tools/call needs a name and an arguments object"}
		}
		_, byName := a.mcpTools()
		t := byName[in.Name]
		if t == nil {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "unknown tool " + in.Name}
		}
		return a.callTool(ctx, c, t, in.Arguments), nil
	case "prompts/list":
		return map[string]any{"prompts": mcpPromptList()}, nil
	case "prompts/get":
		var in struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		}
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "prompts/get needs a name"}
		}
		res, err := mcpPrompt(in.Name, in.Arguments)
		if err != nil {
			return nil, &rpcError{Code: rpcInvalidParams, Message: err.Error()}
		}
		return res, nil
	case "resources/list":
		return map[string]any{"resources": []map[string]any{
			{"uri": mcpResourceContext, "name": "agent-context", "title": "Who I am in Telltale",
				"description": "This token: trust level, scopes, budget left, projects, links.", "mimeType": "text/markdown"},
			{"uri": mcpResourceLLMs, "name": "llms.txt", "title": "Telltale API for LLM agents",
				"description": "Every API operation with its scope and what agents may do.", "mimeType": "text/plain"},
		}}, nil
	case "resources/templates/list":
		return map[string]any{"resourceTemplates": []any{}}, nil
	case "resources/read":
		var in struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(params, &in)
		switch in.URI {
		case mcpResourceContext:
			ac, err := a.agentContext(ctx, c)
			if err != nil {
				return nil, &rpcError{Code: rpcInternalError, Message: "cannot build the agent context"}
			}
			return resourceText(in.URI, "text/markdown", ac.Markdown), nil
		case mcpResourceLLMs:
			return resourceText(in.URI, "text/plain", string(a.llmsText())), nil
		}
		return nil, &rpcError{Code: -32002, Message: "resource not found", Data: map[string]any{"uri": in.URI}}
	case "logging/setLevel", "completion/complete":
		return map[string]any{}, nil
	}
	return nil, &rpcError{Code: rpcMethodNotFound, Message: "method not found: " + method}
}

const (
	mcpResourceContext = "telltale://agent/context"
	mcpResourceLLMs    = "telltale://llms.txt"
)

func resourceText(uri, mime, text string) map[string]any {
	return map[string]any{"contents": []map[string]any{{"uri": uri, "mimeType": mime, "text": text}}}
}

func (a *API) mcpInstructions(c *caller) string {
	var b strings.Builder
	b.WriteString("Telltale is a self-hosted, Sentry®-compatible error tracker. Tools mirror its management API " +
		"(" + a.d.Config.BaseURL() + "/openapi.json). Start with list_issues (query language: is:unresolved level:error " +
		"release:1.4.2 \"text\") and get_issue / get_latest_event to investigate.")
	if c.tok.IsAgent() {
		b.WriteString(" You act as the agent \"" + c.tok.Name + "\" (trust level " + c.tok.TrustLevel + "); every change is " +
			"recorded as made by you, an agent.")
		switch c.tok.TrustLevel {
		case activity.TrustApproval:
			b.WriteString(" Changes other than comments become proposals a person must approve: the tool answers " +
				"approval_required with a proposal_id; check it with get_proposal. Do not retry.")
		case activity.TrustReadOnly:
			b.WriteString(" You are read-only: you cannot change anything.")
		}
		b.WriteString(" Agents can never discard or delete. Your changes count against a daily action budget.")
	}
	b.WriteString(" Read get_agent_context first for your scopes, budget and projects.")
	return b.String()
}

// callTool maps the arguments onto the operation, dispatches it as the token with via mcp and turns the
// answer into a tool result. API refusals are tool errors (isError), not protocol errors.
func (a *API) callTool(ctx context.Context, c *caller, t *mcpTool, args map[string]any) map[string]any {
	if args == nil {
		args = map[string]any{}
	}
	params := map[string]string{}
	for _, name := range t.path {
		v, ok := args[name]
		if !ok {
			return toolError("missing argument " + name)
		}
		params[name] = argString(v)
	}
	query := url.Values{}
	for _, q := range t.query {
		v, ok := args[q.name]
		if !ok || v == nil {
			continue
		}
		if arr, isArr := v.([]any); isArr {
			parts := make([]string, 0, len(arr))
			for _, x := range arr {
				parts = append(parts, argString(x))
			}
			query.Set(q.name, strings.Join(parts, ","))
		} else {
			query.Set(q.name, argString(v))
		}
	}
	var body []byte
	switch t.body {
	case "flat":
		fields := map[string]any{}
		for k, v := range args {
			if !slices.Contains(t.path, k) && !slices.ContainsFunc(t.query, func(q mcpQueryParam) bool { return q.name == k }) {
				fields[k] = v
			}
		}
		if len(fields) > 0 || t.bodyRequired {
			body, _ = json.Marshal(fields)
		}
	case "nested":
		if v, ok := args["body"]; ok {
			body, _ = json.Marshal(v)
		} else if t.bodyRequired {
			body = []byte("{}")
		}
	}
	res, err := a.dispatch(ctx, c, t.opID, params, query, body)
	var pr *Problem
	if errors.As(err, &pr) {
		return toolError(pr.Code + ": " + pr.Detail)
	}
	if err != nil {
		a.log.Error("mcp: tool call failed", "tool", t.Name, "err", err)
		return toolError("internal error; the server log has the details")
	}
	switch {
	case res.status == http.StatusAccepted:
		var ar ApprovalRequired
		_ = json.Unmarshal(res.body, &ar)
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": fmt.Sprintf(
				"Approval required: this change became proposal %d. A person must approve it in Telltale before it happens. "+
					"Check it later with get_proposal (proposal_id %d); do not retry the change.", ar.ProposalID, ar.ProposalID)}},
			"structuredContent": map[string]any{"status": "approval_required", "proposal_id": ar.ProposalID},
		}
	case res.status >= 200 && res.status < 400:
		text := strings.TrimSpace(string(res.body))
		if text == "" {
			text = "Done (HTTP " + strconv.Itoa(res.status) + ")."
		}
		out := map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
		var obj map[string]any
		if json.Unmarshal(res.body, &obj) == nil && obj != nil {
			out["structuredContent"] = obj
		}
		return out
	}
	p := res.problem()
	msg := fmt.Sprintf("HTTP %d %s: %s", res.status, p.Code, p.Detail)
	for _, e := range p.Errors {
		if e != nil {
			msg += "; " + e.Location + " " + e.Message
		}
	}
	if ra := res.header.Get("Retry-After"); ra != "" {
		msg += " (retry after " + ra + " s)"
	}
	return toolError(msg)
}

func toolError(msg string) map[string]any {
	return map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": msg}}}
}

func argString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}
