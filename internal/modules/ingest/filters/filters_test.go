package filters

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

func ev(t testing.TB, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("bad event json: %v", err)
	}
	return m
}

func run(cfg any, event map[string]any, httpUA string) (string, bool) {
	return New().FilterEvent(context.Background(), ingest.FilterInput{
		Key: ingest.KeyInfo{FilterConfig: cfg}, Event: event, UserAgent: httpUA,
	})
}

func TestNoConfigFiltersNothing(t *testing.T) {
	e := ev(t, `{"request":{"url":"http://localhost/"},"release":"x"}`)
	for _, cfg := range []any{nil, FilterConfig{}, &FilterConfig{}, json.RawMessage(`{}`), json.RawMessage(``), "not json", 42} {
		if name, ok := run(cfg, e, "Googlebot"); ok {
			t.Errorf("cfg %#v filtered as %s", cfg, name)
		}
	}
	if _, ok := run(Compile(FilterConfig{Localhost: true}), nil, ""); ok {
		t.Error("nil event filtered")
	}
}

func TestLocalhost(t *testing.T) {
	cfg := FilterConfig{Localhost: true}
	tests := []struct {
		name  string
		event string
		want  bool
	}{
		{"localhost", `{"request":{"url":"http://localhost:3000/x?a=b"}}`, true},
		{"localhost upper", `{"request":{"url":"HTTP://LocalHost/x"}}`, true},
		{"127.0.0.1", `{"request":{"url":"https://127.0.0.1:8080/"}}`, true},
		{"127.5.5.5", `{"request":{"url":"http://127.5.5.5/"}}`, true},
		{"ipv6", `{"request":{"url":"http://[::1]:3000/"}}`, true},
		{"subdomain", `{"request":{"url":"http://app.localhost:5173/"}}`, true},
		{"userinfo", `{"request":{"url":"http://user:pw@localhost/"}}`, true},
		{"no scheme", `{"request":{"url":"localhost:3000/a"}}`, true},
		{"user ip v4", `{"user":{"ip_address":"127.0.0.1"}}`, true},
		{"user ip v6", `{"user":{"ip_address":"::1"}}`, true},
		{"mapped v6", `{"user":{"ip_address":"::ffff:127.0.0.1"}}`, true},
		{"public host", `{"request":{"url":"https://example.com/localhost"}}`, false},
		{"host contains localhost", `{"request":{"url":"https://notlocalhost.example.com/"}}`, false},
		{"userinfo trick", `{"request":{"url":"http://localhost@example.com/"}}`, false},
		{"public ip", `{"user":{"ip_address":"203.0.113.7"}}`, false},
		{"auto ip", `{"user":{"ip_address":"{{auto}}"}}`, false},
		{"private ip is not loopback", `{"request":{"url":"http://192.168.1.5/"}}`, false},
		{"nothing", `{}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			name, ok := run(cfg, ev(t, tc.event), "")
			if ok != tc.want || (ok && name != NameLocalhost) {
				t.Errorf("got (%q, %v), want %v", name, ok, tc.want)
			}
		})
	}
	if _, ok := run(FilterConfig{}, ev(t, `{"request":{"url":"http://localhost/"}}`), ""); ok {
		t.Error("toggle off must not filter")
	}
}

func TestBrowserExtensions(t *testing.T) {
	cfg := FilterConfig{BrowserExtensions: true}
	frame := func(path string) string {
		return `{"exception":{"values":[{"type":"Error","value":"boom","stacktrace":{"frames":[{"filename":"` + path + `"}]}}]}}`
	}
	tests := []struct {
		name  string
		event string
		want  bool
	}{
		{"chrome ext frame", frame("chrome-extension://abcd/content.js"), true},
		{"moz ext frame", frame("moz-extension://1234/inject.js"), true},
		{"safari ext frame", frame("safari-web-extension://x/a.js"), true},
		{"scheme case", frame("Chrome-Extension://abcd/a.js"), true},
		{"abs_path", `{"exception":{"values":[{"value":"x","stacktrace":{"frames":[{"abs_path":"moz-extension://z/a.js"}]}}]}}`, true},
		{"known message", `{"exception":{"values":[{"type":"ReferenceError","value":"Can't find variable: ZiteReader"}]}}`, true},
		{"known message 2", `{"exception":{"values":[{"type":"Error","value":"conduitPage is undefined"}]}}`, true},
		{"message mentions ext url", `{"exception":{"values":[{"value":"Failed to load chrome-extension://abc/x.js"}]}}`, true},
		{"injected script", frame("https://connect.facebook.net/en_US/all.js"), true},
		{"bare list form", `{"exception":[{"value":"x","stacktrace":{"frames":[{"filename":"moz-extension://q/a.js"}]}}]}`, true},
		{"ext frame in the middle only", `{"exception":{"values":[{"value":"x","stacktrace":{"frames":[{"filename":"chrome-extension://a/w.js"},{"filename":"https://app.example.com/app.js"}]}}]}}`, false},
		{"normal app", frame("https://app.example.com/app.js"), false},
		{"no exception", `{"message":"hi"}`, false},
		{"no frames", `{"exception":{"values":[{"type":"Error","value":"plain","stacktrace":{"frames":[]}}]}}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			name, ok := run(cfg, ev(t, tc.event), "")
			if ok != tc.want || (ok && name != NameBrowserExtensions) {
				t.Errorf("got (%q, %v), want %v", name, ok, tc.want)
			}
		})
	}
}

func TestWebCrawlers(t *testing.T) {
	cfg := FilterConfig{WebCrawlers: true}
	withUA := func(ua string) map[string]any {
		return map[string]any{"request": map[string]any{"headers": map[string]any{"User-Agent": ua}}}
	}
	tests := []struct {
		ua   string
		want bool
	}{
		{"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", true},
		{"Mozilla/5.0 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)", true},
		{"Mozilla/5.0 (compatible; AhrefsBot/7.0; +http://ahrefs.com/robot/)", true},
		{"Mozilla/5.0 (compatible; Yahoo! Slurp; http://help.yahoo.com/help/us/ysearch/slurp)", true},
		{"facebookexternalhit/1.1", true},
		{"Pingdom.com_bot_version_1.4", true},
		{"Mozilla/5.0 (X11; Linux x86_64) Chrome-Lighthouse", true},
		{"Mozilla/5.0 (compatible; YandexBot/3.0)", true},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36", false},
		{"Mozilla/5.0 (Macintosh) AppleWebKit/537.36 HeadlessChrome/159.0.8154.6 Safari/537.36", false},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 Version/17.0 Mobile/15E148 Safari/604.1", false},
		{"curl/8.4.0", false},
		{"", false},
	}
	for _, tc := range tests {
		name, ok := run(cfg, withUA(tc.ua), "")
		if ok != tc.want || (ok && name != NameWebCrawlers) {
			t.Errorf("%q: got (%q, %v), want %v", tc.ua, name, ok, tc.want)
		}
	}
	// header list-of-pairs form, case-insensitive header name
	pairs := ev(t, `{"request":{"headers":[["user-agent","Googlebot/2.1"]]}}`)
	if _, ok := run(cfg, pairs, ""); !ok {
		t.Error("pair-list headers not read")
	}
	// the HTTP request's own User-Agent is not used for crawlers
	if _, ok := run(cfg, ev(t, `{}`), "Googlebot/2.1"); ok {
		t.Error("HTTP UA must not be used by the crawler filter")
	}
}

func TestParseUA(t *testing.T) {
	tests := []struct {
		ua    string
		b     browser
		major int
	}{
		{"Mozilla/4.0 (compatible; MSIE 8.0; Windows NT 6.1; Trident/4.0)", bIE, 8},
		{"Mozilla/5.0 (compatible; MSIE 10.0; Windows NT 6.2; Trident/6.0)", bIE, 10},
		{"Mozilla/5.0 (Windows NT 10.0; WOW64; Trident/7.0; rv:11.0) like Gecko", bIE, 11},
		{"Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/70.0.3538.102 Safari/537.36 Edge/18.19582", bEdge, 18},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 Edg/120.0.0.0", bEdge, 120},
		{"Opera/9.80 (Windows NT 6.1; U; en) Presto/2.10.289 Version/12.02", bOpera, 12},
		{"Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/100.0.0.0 Safari/537.36 OPR/86.0.4363.32", bOpera, 86},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:109.0) Gecko/20100101 Firefox/115.0", bFirefox, 115},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 16_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) FxiOS/110.0 Mobile/15E148 Safari/605.1.15", bFirefox, 110},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 16_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/120.0.6099.119 Mobile/15E148 Safari/604.1", bChrome, 120},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.8154.6 Safari/537.36", bChrome, 159},
		{"Mozilla/5.0 (Linux; U; Android 2.3.6; en-us; Nexus S) AppleWebKit/533.1 (KHTML, like Gecko) Version/4.0 Mobile Safari/533.1", bAndroid, 2},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_8_5) AppleWebKit/536.30.1 (KHTML, like Gecko) Version/6.0.5 Safari/536.30.1", bSafari, 6},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_6_8) AppleWebKit/534.59.10 (KHTML, like Gecko) Version/5.1.9 Safari/534.59.10", bSafari, 5},
	}
	for _, tc := range tests {
		b, v, ok := parseUA(tc.ua)
		if !ok || b != tc.b || v != tc.major {
			t.Errorf("%q: got (%v, %d, %v), want (%v, %d)", tc.ua, b, v, ok, tc.b, tc.major)
		}
	}
	for _, ua := range []string{"", "sentry.python/3.0.1", "curl/8.4.0", "node"} {
		if _, _, ok := parseUA(ua); ok {
			t.Errorf("%q parsed as a browser", ua)
		}
	}
}

func TestLegacyBrowsers(t *testing.T) {
	const (
		ie8      = "Mozilla/4.0 (compatible; MSIE 8.0; Windows NT 6.1; Trident/4.0)"
		ie11     = "Mozilla/5.0 (Windows NT 10.0; WOW64; Trident/7.0; rv:11.0) like Gecko"
		edge18   = "Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/70.0 Safari/537.36 Edge/18.19582"
		chrome   = "Mozilla/5.0 (Macintosh) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
		chrome30 = "Mozilla/5.0 (Windows NT 6.1) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/30.0.1599.101 Safari/537.36"
		safari5  = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_6_8) AppleWebKit/534.59.10 (KHTML, like Gecko) Version/5.1.9 Safari/534.59.10"
	)
	on := FilterConfig{LegacyBrowsers: true}
	custom := FilterConfig{LegacyBrowsers: true, LegacyBrowserRules: []LegacyBrowserRule{{"Internet Explorer", 11}, {"chrome", 49}}}
	headerUA := func(ua string) map[string]any {
		return map[string]any{"request": map[string]any{"headers": map[string]any{"User-Agent": ua}}}
	}
	tests := []struct {
		name   string
		cfg    FilterConfig
		event  map[string]any
		httpUA string
		want   bool
	}{
		{"default: IE8 header UA", on, headerUA(ie8), "", true},
		{"default: IE11 kept", on, headerUA(ie11), "", false},
		{"default: Edge 18 filtered", on, headerUA(edge18), "", true},
		{"default: modern chrome kept", on, headerUA(chrome), "", false},
		{"default: chrome 30 kept (no default rule)", on, headerUA(chrome30), "", false},
		{"default: Safari 5", on, headerUA(safari5), "", true},
		{"custom: IE11 filtered", custom, headerUA(ie11), "", true},
		{"custom: chrome 30 filtered", custom, headerUA(chrome30), "", true},
		{"custom: chrome 120 kept", custom, headerUA(chrome), "", false},
		{"custom replaces defaults: IE8 still IE<=11", custom, headerUA(ie8), "", true},
		{"custom replaces defaults: Edge 18 kept", custom, headerUA(edge18), "", false},
		{"contexts.browser IE 9", on, ev(t, `{"contexts":{"browser":{"name":"IE","version":"9.0"}}}`), "", true},
		{"contexts.browser Edge 18 (name Edge)", on, ev(t, `{"contexts":{"browser":{"name":"Edge","version":"18.19582"}}}`), "", true},
		{"contexts.browser Chrome", on, ev(t, `{"contexts":{"browser":{"name":"Chrome","version":"120.0.0"}}}`), "", false},
		{"contexts.browser Mobile Safari 5", on, ev(t, `{"contexts":{"browser":{"name":"Mobile Safari","version":"5.1"}}}`), "", true},
		{"contexts.browser wins over header UA", on, func() map[string]any {
			e := headerUA(ie8)
			e["contexts"] = map[string]any{"browser": map[string]any{"name": "Chrome", "version": "120"}}
			return e
		}(), "", false},
		{"Q18: HTTP UA used when event has neither", on, ev(t, `{}`), ie8, true},
		{"Q18: HTTP UA ignored when event has header UA", on, headerUA(chrome), ie8, false},
		{"Q18: HTTP UA ignored when event has contexts.browser", on, ev(t, `{"contexts":{"browser":{"name":"Chrome","version":"120"}}}`), ie8, false},
		{"SDK UA is not a browser", on, ev(t, `{}`), "sentry.python/3.0.1", false},
		{"toggle off", FilterConfig{LegacyBrowserRules: []LegacyBrowserRule{{"ie", 11}}}, headerUA(ie8), "", false},
		{"unknown rule browser ignored, defaults NOT applied when rules non-empty", FilterConfig{LegacyBrowsers: true, LegacyBrowserRules: []LegacyBrowserRule{{"netscape", 9}}}, headerUA(ie8), "", false},
		{"contexts.browser without version falls to no match", on, ev(t, `{"contexts":{"browser":{"name":"IE"}}}`), "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			name, ok := run(tc.cfg, tc.event, tc.httpUA)
			if ok != tc.want || (ok && name != NameLegacyBrowsers) {
				t.Errorf("got (%q, %v), want %v", name, ok, tc.want)
			}
		})
	}
}

func TestErrorMessages(t *testing.T) {
	cfg := func(p ...string) FilterConfig { return FilterConfig{ErrorMessages: p} }
	exc := `{"exception":{"values":[{"type":"TypeError","value":"Cannot read properties of undefined (reading 'x')"}]}}`
	tests := []struct {
		name  string
		cfg   FilterConfig
		event string
		want  bool
	}{
		{"contains", cfg("*cannot read properties*"), exc, true},
		{"contains case-insensitive", cfg("*CANNOT READ*"), exc, true},
		{"prefix on type: value", cfg("typeerror: cannot*"), exc, true},
		{"prefix on value alone", cfg("cannot read*"), exc, true},
		{"suffix", cfg("*(reading 'x')"), exc, true},
		{"no match", cfg("*network*"), exc, false},
		{"partial without wildcard does not match", cfg("cannot read"), exc, false},
		{"question mark", cfg("typeerror: cannot read properties of undefined (reading '?')"), exc, true},
		{"mid wildcard", cfg("typeerror*reading*x*"), exc, true},
		{"all", cfg("*"), exc, true},
		{"message string", cfg("*timeout*"), `{"message":"Request Timeout after 30s"}`, true},
		{"message object", cfg("request *"), `{"message":{"formatted":"Request failed"}}`, true},
		{"logentry", cfg("*failed*"), `{"logentry":{"message":"it failed %s","formatted":"it failed hard"}}`, true},
		{"second exception", cfg("*chained cause*"), `{"exception":{"values":[{"type":"A","value":"first"},{"type":"B","value":"the chained cause"}]}}`, true},
		{"type only", cfg("abortError"), `{"exception":{"values":[{"type":"AbortError"}]}}`, true},
		{"unicode", cfg("*ÜBER*"), `{"message":"ein über Fehler"}`, true},
		{"empty pattern ignored", cfg("", "  "), exc, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			name, ok := run(tc.cfg, ev(t, tc.event), "")
			if ok != tc.want || (ok && name != NameErrorMessages) {
				t.Errorf("got (%q, %v), want %v", name, ok, tc.want)
			}
		})
	}
	exact := cfg("resizeobserver loop limit exceeded")
	if _, ok := run(exact, ev(t, `{"exception":{"values":[{"type":"Error","value":"ResizeObserver loop limit exceeded"}]}}`), ""); !ok {
		t.Error("exact pattern should match the whole value")
	}
}

func TestReleases(t *testing.T) {
	cfg := FilterConfig{Releases: []string{"web-app@1.0.*", "*-canary", "Dev?Build"}}
	tests := []struct {
		release string
		want    bool
	}{
		{"web-app@1.0.3", true}, {"WEB-APP@1.0.0", true}, {"web-app@1.1.0", false},
		{"nightly-canary", true}, {"canary-nightly", false}, {"devXbuild", true}, {"dev-xbuild", false}, {"", false},
	}
	for _, tc := range tests {
		name, ok := run(cfg, map[string]any{"release": tc.release}, "")
		if ok != tc.want || (ok && name != NameReleases) {
			t.Errorf("%q: got (%q, %v), want %v", tc.release, name, ok, tc.want)
		}
	}
	if _, ok := run(cfg, map[string]any{}, ""); ok {
		t.Error("event without release filtered")
	}
}

func TestDiscardedHash(t *testing.T) {
	cfg := FilterConfig{DiscardedHashes: []string{"ABC123", "def456"}}
	c := Compile(cfg)
	e := ev(t, `{"message":"x"}`)
	f := New()
	in := ingest.FilterInput{Key: ingest.KeyInfo{FilterConfig: c}, Event: e}
	if _, ok := f.FilterEvent(context.Background(), in); ok {
		t.Error("filtered without a hash")
	}
	if name, ok := f.FilterEvent(WithFingerprintHash(context.Background(), "abc123"), in); !ok || name != NameDiscardedHash {
		t.Errorf("got (%q, %v)", name, ok)
	}
	if _, ok := f.FilterEvent(WithFingerprintHash(context.Background(), "zzz"), in); ok {
		t.Error("unlisted hash filtered")
	}
	for _, v := range []any{c, cfg, &cfg, json.RawMessage(`{"discarded_hashes":["def456"]}`)} {
		if !DiscardsHash(v, "DEF456") && !DiscardsHash(v, "abc123") {
			t.Errorf("DiscardsHash(%T) false", v)
		}
	}
	if DiscardsHash(nil, "abc123") || DiscardsHash(c, "") || DiscardsHash(c, "nope") {
		t.Error("DiscardsHash false positives")
	}
}

func TestOrderAndFirstMatchName(t *testing.T) {
	cfg := FilterConfig{Localhost: true, WebCrawlers: true, Releases: []string{"r1"}}
	e := ev(t, `{"release":"r1","request":{"url":"http://localhost/","headers":{"User-Agent":"Googlebot"}}}`)
	if name, _ := run(cfg, e, ""); name != NameReleases {
		t.Errorf("got %s, want releases first", name)
	}
	delete(e, "release")
	if name, _ := run(cfg, e, ""); name != NameLocalhost {
		t.Errorf("got %s, want localhost", name)
	}
}

func TestConfigForms(t *testing.T) {
	e := ev(t, `{"request":{"url":"http://localhost/"}}`)
	raw := `{"localhost":true}`
	for _, v := range []any{FilterConfig{Localhost: true}, &FilterConfig{Localhost: true}, Compile(FilterConfig{Localhost: true}),
		json.RawMessage(raw), []byte(raw), raw, map[string]any{"localhost": true}} {
		if name, ok := run(v, e, ""); !ok || name != NameLocalhost {
			t.Errorf("%T: got (%q, %v)", v, name, ok)
		}
	}
	// the same raw JSON twice hits the cache and gives the same answer
	f := New()
	in := ingest.FilterInput{Key: ingest.KeyInfo{FilterConfig: json.RawMessage(raw)}, Event: e}
	for i := 0; i < 3; i++ {
		if _, ok := f.FilterEvent(context.Background(), in); !ok {
			t.Fatal("cached config lost")
		}
	}
	// fallback applies only to nil
	fb := New(WithFallback(FilterConfig{Localhost: true}))
	if _, ok := fb.FilterEvent(context.Background(), ingest.FilterInput{Event: e}); !ok {
		t.Error("fallback not applied")
	}
	if _, ok := fb.FilterEvent(context.Background(), ingest.FilterInput{Key: ingest.KeyInfo{FilterConfig: FilterConfig{}}, Event: e}); ok {
		t.Error("explicit empty config must override fallback")
	}
}

func TestParseAndValidate(t *testing.T) {
	c, err := ParseConfig([]byte(`{"web_crawlers":true,"error_messages":["*x*"],"legacy_browser_rules":[{"browser":"ie","max_version":9}]}`))
	if err != nil || !c.WebCrawlers || len(c.ErrorMessages) != 1 || c.LegacyBrowserRules[0].MaxVersion != 9 {
		t.Fatalf("ParseConfig: %+v %v", c, err)
	}
	if z, err := ParseConfig(nil); err != nil || z.WebCrawlers {
		t.Errorf("empty: %+v %v", z, err)
	}
	if _, err := ParseConfig([]byte(`{`)); err == nil {
		t.Error("bad json accepted")
	}
	if err := DefaultConfig().Validate(); err != nil {
		t.Errorf("default invalid: %v", err)
	}
	bad := []FilterConfig{
		{ErrorMessages: []string{""}},
		{Releases: []string{string(make([]byte, MaxPatternLength+1))}},
		{LegacyBrowserRules: []LegacyBrowserRule{{"netscape", 4}}},
		{LegacyBrowserRules: []LegacyBrowserRule{{"ie", -1}}},
		{DiscardedHashes: []string{" "}},
		{ErrorMessages: make([]string, MaxPatterns+1)},
	}
	for i, b := range bad {
		if b.Validate() == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
	// JSON round trip
	b, _ := json.Marshal(DefaultConfig())
	back, _ := ParseConfig(b)
	if !back.BrowserExtensions || !back.WebCrawlers || back.Localhost {
		t.Errorf("round trip: %+v", back)
	}
}

func TestGlobInternals(t *testing.T) {
	tests := []struct {
		pat, s string
		want   bool
	}{
		{"abc", "ABC", true}, {"abc", "abcd", false}, {"a*c", "abbbc", true}, {"a*c", "ac", true}, {"a*c", "acx", false},
		{"*a*b*", "xxaxxbxx", true}, {"*a*b*", "xxbxxaxx", false}, {"a?c", "abc", true}, {"a?c", "ac", false},
		{"?", "é", true}, {"**", "", true}, {"*abc", "xxABC", true}, {"abc*", "ABCxx", true}, {"*abc*", "xABCx", true},
		{"a*b*c*d", "a1b2c3d", true}, {"a*b*c*d", "a1b2c3", false},
	}
	for _, tc := range tests {
		g, ok := compileGlob(tc.pat)
		if !ok {
			t.Fatalf("%q: not compiled", tc.pat)
		}
		if got := g.match(tc.s); got != tc.want {
			t.Errorf("%q vs %q: got %v want %v", tc.pat, tc.s, got, tc.want)
		}
	}
}

// --- benchmarks ---

const benchEvent = `{"exception":{"values":[{"type":"TypeError","value":"Cannot read properties of undefined (reading 'items')","stacktrace":{"frames":[{"filename":"https://app.example.com/static/app.js","function":"a","lineno":1},{"filename":"https://app.example.com/static/vendor.js","function":"b","lineno":2},{"filename":"https://app.example.com/static/app.js","function":"c","lineno":3}]}}]},"release":"web-app@2.14.0","request":{"url":"https://app.example.com/checkout?step=2","headers":{"User-Agent":"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"}},"contexts":{"browser":{"name":"Chrome","version":"120.0.0"}},"user":{"id":"u1","ip_address":"203.0.113.7"},"tags":{"a":"b"}}`

func benchConfig() FilterConfig {
	return FilterConfig{
		BrowserExtensions: true, Localhost: true, WebCrawlers: true, LegacyBrowsers: true,
		ErrorMessages:   []string{"*ResizeObserver loop*", "*Script error*", "Non-Error promise rejection*", "*network request failed*", "*Load failed"},
		Releases:        []string{"web-app@1.*", "*-canary", "dev-*"},
		DiscardedHashes: []string{"0123456789abcdef0123456789abcdef"},
	}
}

func BenchmarkAllFiltersNoMatch(b *testing.B) {
	f := New()
	in := ingest.FilterInput{Key: ingest.KeyInfo{FilterConfig: Compile(benchConfig())}, Event: ev(b, benchEvent)}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := f.FilterEvent(ctx, in); ok {
			b.Fatal("filtered")
		}
	}
}

func BenchmarkAllFiltersNoMatchParallel(b *testing.B) {
	f := New()
	in := ingest.FilterInput{Key: ingest.KeyInfo{FilterConfig: Compile(benchConfig())}, Event: ev(b, benchEvent)}
	ctx := context.Background()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			f.FilterEvent(ctx, in)
		}
	})
}

func BenchmarkRawJSONConfigCached(b *testing.B) {
	raw, _ := json.Marshal(benchConfig())
	f := New()
	in := ingest.FilterInput{Key: ingest.KeyInfo{FilterConfig: json.RawMessage(raw)}, Event: ev(b, benchEvent)}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f.FilterEvent(ctx, in)
	}
}

func BenchmarkMessageGlobGeneral(b *testing.B) {
	f := New()
	in := ingest.FilterInput{Key: ingest.KeyInfo{FilterConfig: Compile(FilterConfig{ErrorMessages: []string{"typeerror*reading*?tems*"}})}, Event: ev(b, benchEvent)}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f.FilterEvent(ctx, in)
	}
}

func BenchmarkNoConfig(b *testing.B) {
	f := New()
	in := ingest.FilterInput{Event: ev(b, benchEvent)}
	ctx := context.Background()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		f.FilterEvent(ctx, in)
	}
}
