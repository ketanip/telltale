package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
)

// In-process dispatch: MCP tool calls (mcp.go) and proposal replays (proposals.go) run an operation by its
// operationId through the full huma pipeline (route, guard, validation, handler) with a caller that is
// already authenticated, so the UI, Restish, MCP and approvals share one permission check. chain sees the
// caller on internalKey and skips the cookie and bearer steps; only this package can put it there.

type internalKey struct{}

// opInfo is one registered operation.
type opInfo struct {
	id     string
	method string
	path   string // OpenAPI path (BasePath + template), without the url's path prefix
	op     *huma.Operation
}

// ops indexes the registered operations by operationId (built once, after Mount registered them).
func (a *API) ops() map[string]*opInfo {
	a.opsOnce.Do(func() {
		a.opIndex = map[string]*opInfo{}
		for path, item := range a.h.OpenAPI().Paths {
			for _, o := range []*huma.Operation{item.Get, item.Put, item.Post, item.Patch, item.Delete} {
				if o != nil && o.OperationID != "" {
					a.opIndex[o.OperationID] = &opInfo{id: o.OperationID, method: o.Method, path: path, op: o}
				}
			}
		}
	})
	return a.opIndex
}

// sortedOps is every operation ordered by tag, then path, then method.
func (a *API) sortedOps() []*opInfo {
	idx := a.ops()
	out := make([]*opInfo, 0, len(idx))
	for _, o := range idx {
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool {
		ti, tj := opTag(out[i].op), opTag(out[j].op)
		if ti != tj {
			return ti < tj
		}
		if out[i].path != out[j].path {
			return out[i].path < out[j].path
		}
		return out[i].method < out[j].method
	})
	return out
}

func opTag(o *huma.Operation) string {
	if len(o.Tags) > 0 {
		return o.Tags[0]
	}
	return ""
}

// opAccess reads the x-telltale-auth and x-telltale-action extensions back.
func opAccess(o *huma.Operation) (credential, scope, action string, admin bool) {
	if m, ok := o.Extensions["x-telltale-auth"].(map[string]any); ok {
		credential, _ = m["credential"].(string)
		scope, _ = m["scope"].(string)
		admin, _ = m["admin_session"].(bool)
	}
	action, _ = o.Extensions["x-telltale-action"].(string)
	return
}

// dispatched is the response of an in-process call.
type dispatched struct {
	status int
	header http.Header
	body   []byte
}

// problem decodes an error response's problem JSON (code and detail).
func (d dispatched) problem() *Problem {
	p := &Problem{Status: d.status, Title: http.StatusText(d.status)}
	_ = json.Unmarshal(d.body, p)
	if p.Code == "" {
		p.Code = defaultCode(d.status)
	}
	p.Status = d.status
	return p
}

var errUnknownOperation = errors.New("api: unknown operation")

const maxDispatchResponse = 4 << 20

// dispatch runs operation id as c with path parameters (raw values), a query and a JSON body (nil = none).
func (a *API) dispatch(ctx context.Context, c *caller, id string, params map[string]string, query url.Values, body []byte) (dispatched, error) {
	info := a.ops()[id]
	if info == nil {
		return dispatched{}, errUnknownOperation
	}
	path := info.path
	for _, p := range info.op.Parameters {
		if p.In != "path" {
			continue
		}
		v, ok := params[p.Name]
		if !ok || v == "" {
			return dispatched{}, problem(http.StatusBadRequest, "invalid_input", "missing path parameter "+p.Name)
		}
		path = strings.Replace(path, "{"+p.Name+"}", url.PathEscape(v), 1)
	}
	u := "http://telltale.internal" + a.prefix + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd *bytes.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	} else {
		rd = bytes.NewReader(nil)
	}
	ic := *c
	ic.w, ic.r = nil, nil
	r, err := http.NewRequestWithContext(context.WithValue(ctx, internalKey{}, &ic), info.method, u, rd)
	if err != nil {
		return dispatched{}, err
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("Accept", "application/json")
	rec := &recorder{h: http.Header{}}
	a.h.Adapter().ServeHTTP(rec, r)
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	return dispatched{status: rec.status, header: rec.h, body: rec.buf.Bytes()}, nil
}

// recorder is a minimal in-memory http.ResponseWriter for dispatch.
type recorder struct {
	h      http.Header
	status int
	buf    bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.h }

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.buf.Len()+len(b) > maxDispatchResponse {
		return 0, errors.New("api: response too large")
	}
	return r.buf.Write(b)
}

// agentState holds the lazily built MCP tool list and llms.txt (mcp_tools.go, llms.go).
type agentState struct {
	opsOnce sync.Once
	opIndex map[string]*opInfo

	toolsOnce  sync.Once
	tools      []*mcpTool
	toolByName map[string]*mcpTool

	llmsOnce sync.Once
	llms     []byte
}
