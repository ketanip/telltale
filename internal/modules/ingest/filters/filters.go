package filters

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"sync"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

// Compiled is a FilterConfig prepared for matching. It is immutable and safe for concurrent use. Build it
// once per project (Compile) and hand it to ingest as KeyInfo.FilterConfig.
type Compiled struct {
	extensions, localhost, crawlers, legacy bool
	rules                                   [numBrowsers]int // max version per browser, -1 = no rule
	messages, releases                      []glob
	hashes                                  map[string]struct{}
}

// Compile prepares cfg. It never fails: unusable entries (empty or oversized patterns, unknown browsers,
// entries beyond the limits) are skipped; call cfg.Validate before saving to reject them instead.
func Compile(cfg FilterConfig) *Compiled {
	c := &Compiled{
		extensions: cfg.BrowserExtensions,
		localhost:  cfg.Localhost,
		crawlers:   cfg.WebCrawlers,
		legacy:     cfg.LegacyBrowsers,
		messages:   compileGlobs(cfg.ErrorMessages),
		releases:   compileGlobs(cfg.Releases),
	}
	for i := range c.rules {
		c.rules[i] = -1
	}
	rules := cfg.LegacyBrowserRules
	if len(rules) == 0 {
		rules = DefaultLegacyBrowserRules()
	}
	if len(rules) > MaxRules {
		rules = rules[:MaxRules]
	}
	for _, r := range rules {
		if b := normalizeBrowserName(r.Browser); b != bUnknown && r.MaxVersion >= 0 && r.MaxVersion > c.rules[b] {
			c.rules[b] = r.MaxVersion
		}
	}
	hashes := cfg.DiscardedHashes
	if len(hashes) > MaxHashes {
		hashes = hashes[:MaxHashes]
	}
	if len(hashes) > 0 {
		c.hashes = make(map[string]struct{}, len(hashes))
		for _, h := range hashes {
			if h = strings.TrimSpace(h); h != "" {
				c.hashes[strings.ToLower(h)] = struct{}{}
			}
		}
	}
	return c
}

func compileGlobs(list []string) []glob {
	if len(list) > MaxPatterns {
		list = list[:MaxPatterns]
	}
	var out []glob
	for _, p := range list {
		if g, ok := compileGlob(p); ok {
			out = append(out, g)
		}
	}
	return out
}

// DiscardsHash reports whether the grouping hash is on the project's discard list. cfg is the same value as
// KeyInfo.FilterConfig. errortracker calls this before storing an event (spec 9.1).
func DiscardsHash(cfg any, hash string) bool {
	c := resolve(cfg, nil)
	if c == nil || len(c.hashes) == 0 || hash == "" {
		return false
	}
	_, ok := c.hashes[strings.ToLower(hash)]
	return ok
}

type hashKey struct{}

// WithFingerprintHash returns a context carrying the event's grouping hash, so that FilterEvent can report
// "discarded_hash". Use it when the hash is known before the filters run.
func WithFingerprintHash(ctx context.Context, hash string) context.Context {
	return context.WithValue(ctx, hashKey{}, hash)
}

// Option configures New.
type Option func(*filter)

// WithFallback sets the config applied when a key has no FilterConfig (nil). Default: nothing is filtered.
func WithFallback(cfg FilterConfig) Option {
	return func(f *filter) { f.fallback = Compile(cfg) }
}

// New returns the inbound filter. It reads each project's settings from in.Key.FilterConfig (see the package
// doc for the accepted forms) and is safe for concurrent use.
func New(opts ...Option) ingest.InboundFilter {
	f := &filter{}
	for _, o := range opts {
		o(f)
	}
	return f
}

type filter struct {
	fallback *Compiled
	cache    sync.Map // raw JSON string -> *Compiled (nil value allowed via compiledOrNil)
	cached   int64Counter
}

type int64Counter struct {
	mu sync.Mutex
	n  int
}

const maxCachedConfigs = 1024

// resolve turns a KeyInfo.FilterConfig value into a *Compiled (nil = filter nothing).
func resolve(cfg any, f *filter) *Compiled {
	switch v := cfg.(type) {
	case nil:
		if f != nil {
			return f.fallback
		}
		return nil
	case *Compiled:
		return v
	case FilterConfig:
		return Compile(v)
	case *FilterConfig:
		if v == nil {
			return nil
		}
		return Compile(*v)
	case json.RawMessage:
		return f.fromJSON(string(v))
	case []byte:
		return f.fromJSON(string(v))
	case string:
		return f.fromJSON(v)
	case map[string]any:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		return f.fromJSON(string(b))
	}
	return nil
}

type compiledBox struct{ c *Compiled }

func (f *filter) fromJSON(raw string) *Compiled {
	if f == nil { // DiscardsHash path: no cache
		cfg, err := ParseConfig([]byte(raw))
		if err != nil {
			return nil
		}
		return Compile(cfg)
	}
	if v, ok := f.cache.Load(raw); ok {
		return v.(compiledBox).c
	}
	var c *Compiled
	if cfg, err := ParseConfig([]byte(raw)); err == nil {
		c = Compile(cfg)
	}
	f.cached.mu.Lock()
	if f.cached.n >= maxCachedConfigs { // crude bound: start over
		f.cache.Range(func(k, _ any) bool { f.cache.Delete(k); return true })
		f.cached.n = 0
	}
	f.cached.n++
	f.cached.mu.Unlock()
	f.cache.Store(raw, compiledBox{c})
	return c
}

// FilterEvent implements ingest.InboundFilter.
func (f *filter) FilterEvent(ctx context.Context, in ingest.FilterInput) (string, bool) {
	c := resolve(in.Key.FilterConfig, f)
	if c == nil {
		return "", false
	}
	return c.Match(ctx, in)
}

// Match returns the name of the first filter that matches, in the order releases, localhost,
// browser_extensions, web_crawlers, legacy_browsers, error_messages, discarded_hash.
func (c *Compiled) Match(ctx context.Context, in ingest.FilterInput) (string, bool) {
	ev := in.Event
	if ev == nil {
		return "", false
	}
	if len(c.releases) > 0 {
		if rel, _ := ev["release"].(string); rel != "" {
			for _, g := range c.releases {
				if g.match(rel) {
					return NameReleases, true
				}
			}
		}
	}
	if c.localhost && isLocalhostEvent(ev) {
		return NameLocalhost, true
	}
	if c.extensions && isExtensionEvent(ev) {
		return NameBrowserExtensions, true
	}
	if c.crawlers && isCrawlerUA(eventUserAgent(ev)) {
		return NameWebCrawlers, true
	}
	if c.legacy && c.isLegacyBrowser(ev, in.UserAgent) {
		return NameLegacyBrowsers, true
	}
	if len(c.messages) > 0 && c.matchesMessage(ev) {
		return NameErrorMessages, true
	}
	if len(c.hashes) > 0 {
		if h, _ := ctx.Value(hashKey{}).(string); h != "" {
			if _, ok := c.hashes[strings.ToLower(h)]; ok {
				return NameDiscardedHash, true
			}
		}
	}
	return "", false
}

// ---------------------------------------------------------------------------------------------------------
// Event field access (payload is map[string]any with []any lists, as decoded by ingest)
// ---------------------------------------------------------------------------------------------------------

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }

// exceptionValues returns the exception values: {"values": [...]} or a bare list.
func exceptionValues(ev map[string]any) []any {
	switch x := ev["exception"].(type) {
	case map[string]any:
		l, _ := x["values"].([]any)
		return l
	case []any:
		return x
	}
	return nil
}

// eventUserAgent is the User-Agent header the SDK captured in request.headers (object or list of pairs).
func eventUserAgent(ev map[string]any) string {
	req := asMap(ev["request"])
	if req == nil {
		return ""
	}
	switch h := req["headers"].(type) {
	case map[string]any:
		if s, ok := h["User-Agent"].(string); ok {
			return s
		}
		for k, v := range h {
			if strings.EqualFold(k, "user-agent") {
				s, _ := v.(string)
				return s
			}
		}
	case []any:
		for _, p := range h {
			if pair, ok := p.([]any); ok && len(pair) == 2 {
				if k, _ := pair[0].(string); strings.EqualFold(k, "user-agent") {
					s, _ := pair[1].(string)
					return s
				}
			}
		}
	}
	return ""
}

// ---------------------------------------------------------------------------------------------------------
// localhost
// ---------------------------------------------------------------------------------------------------------

func isLocalhostEvent(ev map[string]any) bool {
	if req := asMap(ev["request"]); req != nil {
		if u, _ := req["url"].(string); u != "" && isLoopbackHost(urlHost(u)) {
			return true
		}
	}
	if user := asMap(ev["user"]); user != nil {
		if ip, _ := user["ip_address"].(string); ip != "" && isLoopbackHost(ip) {
			return true
		}
	}
	return false
}

// urlHost extracts the host of an absolute URL without allocating: no userinfo, no port, no brackets.
func urlHost(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.IndexAny(u, "/?#\\"); i >= 0 {
		u = u[:i]
	}
	if i := strings.LastIndexByte(u, '@'); i >= 0 {
		u = u[i+1:]
	}
	if strings.HasPrefix(u, "[") {
		if i := strings.IndexByte(u, ']'); i > 0 {
			return u[1:i]
		}
		return u[1:]
	}
	if i := strings.IndexByte(u, ':'); i >= 0 {
		u = u[:i]
	}
	return strings.TrimSuffix(u, ".")
}

func isLoopbackHost(h string) bool {
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	if n := len(h); n > len(".localhost") && strings.EqualFold(h[n-len(".localhost"):], ".localhost") {
		return true
	}
	if c := h[0]; (c >= '0' && c <= '9') || strings.IndexByte(h, ':') >= 0 {
		if a, err := netip.ParseAddr(h); err == nil {
			return a.Unmap().IsLoopback()
		}
	}
	return false
}

// ---------------------------------------------------------------------------------------------------------
// browser extensions
// ---------------------------------------------------------------------------------------------------------

// Extension URL schemes seen in stack frames and messages.
var extensionSchemes = [...]string{
	"chrome-extension://", "moz-extension://", "safari-extension://", "safari-web-extension://",
	"ms-browser-extension://",
}

// Error texts known to come from extensions and injected third-party scripts (Sentry's list, lowercase).
var extensionMessages = [...]string{
	"top.globals", "originalcreatenotification", "canvas.contentdocument", "myapp_removeallhighlights",
	"http://tt.epicplay.com", "can't find variable: zitereader", "jigsaw is not defined",
	"combosearch is not defined", "http://loading.retry.widdit.com/", "atomicfindclose", "fb_xd_fragment",
	"bmi_safeaddonload", "ebcallbackmessagereceived", "conduitpage",
}

// Script sources of toolbars and injected widgets (lowercase substrings of a frame's filename/abs_path).
var extensionSources = [...]string{
	"graph.facebook.com", "connect.facebook.net/en_us/all.js", "static.woopra.com/js/woopra.js",
	"webappstoolbarba.texthelp.com", "metrics.itunes.apple.com.edgesuite.net",
}

// isExtensionEvent: an exception value that is a known extension error or mentions an extension URL, or whose
// crash-site (last) frame is served by an extension or a known injected script. Only the crash site counts:
// an extension that wraps fetch() leaves frames in the middle of an application's own stack.
func isExtensionEvent(ev map[string]any) bool {
	for _, v := range exceptionValues(ev) {
		e := asMap(v)
		if e == nil {
			continue
		}
		if val, _ := e["value"].(string); val != "" {
			for _, m := range extensionMessages {
				if foldIndex(val, m) >= 0 {
					return true
				}
			}
			for _, s := range extensionSchemes {
				if foldIndex(val, s) >= 0 {
					return true
				}
			}
		}
		st := asMap(e["stacktrace"])
		if st == nil {
			continue
		}
		frames, _ := st["frames"].([]any)
		if len(frames) == 0 {
			continue
		}
		last := asMap(frames[len(frames)-1])
		for _, k := range [...]string{"abs_path", "filename"} {
			p, _ := last[k].(string)
			if p == "" {
				continue
			}
			for _, s := range extensionSchemes {
				if len(p) >= len(s) && strings.EqualFold(p[:len(s)], s) {
					return true
				}
			}
			for _, s := range extensionSources {
				if foldIndex(p, s) >= 0 {
					return true
				}
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------------------------------------
// legacy browsers
// ---------------------------------------------------------------------------------------------------------

// isLegacyBrowser picks the browser from, in order: contexts.browser (when it names a browser), the
// User-Agent header the SDK captured in request.headers, and only if the event has neither, the HTTP request's
// User-Agent (spec Q18; unverified against Relay, which may skip this last fallback).
func (c *Compiled) isLegacyBrowser(ev map[string]any, httpUA string) bool {
	var (
		b     browser
		major int
		ok    bool
	)
	hasCtx := false
	if ctxs := asMap(ev["contexts"]); ctxs != nil {
		if bc := asMap(ctxs["browser"]); bc != nil {
			if name, _ := bc["name"].(string); name != "" {
				hasCtx = true
				b = normalizeBrowserName(name)
				if ver, _ := bc["version"].(string); ver != "" && b != bUnknown {
					if major = majorVersion(ver); major >= 0 {
						ok = true
					}
				}
			}
		}
	}
	if !hasCtx {
		ua := eventUserAgent(ev)
		if ua == "" {
			ua = httpUA // Q18 fallback
		}
		b, major, ok = parseUA(ua)
	}
	if !ok || b == bUnknown {
		return false
	}
	limit := c.rules[b]
	return limit >= 0 && major <= limit
}

// ---------------------------------------------------------------------------------------------------------
// error messages
// ---------------------------------------------------------------------------------------------------------

func (c *Compiled) anyMessage(s string) bool {
	for _, g := range c.messages {
		if g.match(s) {
			return true
		}
	}
	return false
}

// matchesMessage tries the event message and, for every exception, "type: value" and value alone.
func (c *Compiled) matchesMessage(ev map[string]any) bool {
	switch m := ev["message"].(type) {
	case string:
		if m != "" && c.anyMessage(m) {
			return true
		}
	case map[string]any:
		for _, k := range [...]string{"formatted", "message"} {
			if s, _ := m[k].(string); s != "" && c.anyMessage(s) {
				return true
			}
		}
	}
	if le := asMap(ev["logentry"]); le != nil {
		for _, k := range [...]string{"formatted", "message"} {
			if s, _ := le[k].(string); s != "" && c.anyMessage(s) {
				return true
			}
		}
	}
	for _, v := range exceptionValues(ev) {
		e := asMap(v)
		if e == nil {
			continue
		}
		typ, _ := e["type"].(string)
		val, _ := e["value"].(string)
		if val != "" && c.anyMessage(val) {
			return true
		}
		switch {
		case typ != "" && val != "":
			if c.anyMessage(typ + ": " + val) {
				return true
			}
		case typ != "":
			if c.anyMessage(typ) {
				return true
			}
		}
	}
	return false
}
