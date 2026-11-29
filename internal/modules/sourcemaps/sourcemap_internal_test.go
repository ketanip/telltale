package sourcemaps

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func encodeVLQ(v int) string {
	u := v << 1
	if v < 0 {
		u = (-v << 1) | 1
	}
	var sb strings.Builder
	for {
		d := u & 31
		u >>= 5
		if u > 0 {
			d |= 32
		}
		sb.WriteByte(vlqChars[d])
		if u == 0 {
			return sb.String()
		}
	}
}

// encodeMappings builds a mappings string from absolute segments per generated line.
func encodeMappings(lines [][][]int) string {
	var src, sl, sc, name int
	var out []string
	for _, segs := range lines {
		col := 0
		var parts []string
		for _, s := range segs {
			p := encodeVLQ(s[0] - col)
			col = s[0]
			if len(s) >= 4 {
				p += encodeVLQ(s[1]-src) + encodeVLQ(s[2]-sl) + encodeVLQ(s[3]-sc)
				src, sl, sc = s[1], s[2], s[3]
			}
			if len(s) == 5 {
				p += encodeVLQ(s[4] - name)
				name = s[4]
			}
			parts = append(parts, p)
		}
		out = append(out, strings.Join(parts, ","))
	}
	return strings.Join(out, ";")
}

func TestVLQRoundTrip(t *testing.T) {
	for _, v := range []int{0, 1, -1, 15, 16, -16, 31, 32, 1000, -123456, 1<<30 - 1} {
		got, next, err := decodeVLQ(encodeVLQ(v), 0)
		if err != nil || int(got) != v || next != len(encodeVLQ(v)) {
			t.Errorf("VLQ %d → %d (%v)", v, got, err)
		}
	}
	if _, _, err := decodeVLQ("!", 0); err == nil {
		t.Error("bad character accepted")
	}
	if _, _, err := decodeVLQ("g", 0); err == nil {
		t.Error("truncated VLQ accepted")
	}
}

func TestLookup(t *testing.T) {
	// Generated line 1: "function a(b){throw new Error(b)}" mapped to two original lines.
	src := "function chargeCard(amount) {\n  throw new Error(amount);\n}\n"
	doc, _ := json.Marshal(map[string]any{
		"version": 3, "sources": []string{"cart.ts"}, "sourceRoot": "webpack://app/./src",
		"sourcesContent": []string{src}, "names": []string{"chargeCard", "amount", "Error"},
		"mappings": encodeMappings([][][]int{
			{{0, 0, 0, 0}, {9, 0, 0, 9, 0}, {11, 0, 0, 20, 1}, {14, 0, 1, 2}, {24, 0, 1, 12, 2}},
			{},
			{{4, 0, 2, 0}},
		}),
	})
	sm, err := parseSourceMap(doc)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		line, col int
		want      token
		ok        bool
	}{
		{1, 1, token{Source: "webpack://app/./src/cart.ts", Line: 1, Col: 1}, true},
		{1, 10, token{Source: "webpack://app/./src/cart.ts", Line: 1, Col: 10, Name: "chargeCard"}, true},
		{1, 15, token{Source: "webpack://app/./src/cart.ts", Line: 2, Col: 3}, true},
		{1, 30, token{Source: "webpack://app/./src/cart.ts", Line: 2, Col: 13, Name: "Error"}, true},
		{2, 1, token{}, false}, // empty line
		{3, 2, token{}, false}, // before the first segment of the line
		{3, 9, token{Source: "webpack://app/./src/cart.ts", Line: 3, Col: 1}, true},
		{9, 1, token{}, false},
	}
	for _, c := range cases {
		got, ok := sm.lookup(c.line, c.col)
		got.Src = 0
		if ok != c.ok || got != c.want {
			t.Errorf("lookup(%d,%d) = %+v %v, want %+v %v", c.line, c.col, got, ok, c.want, c.ok)
		}
	}
	lines, ok := sm.sourceLines(0, 0, 3)
	if !ok || len(lines) != 2 || lines[1] != "  throw new Error(amount);" {
		t.Errorf("sourceLines = %q %v", lines, ok)
	}
}

func TestIndexMap(t *testing.T) {
	part := func(name string) map[string]any {
		return map[string]any{"version": 3, "sources": []string{name}, "names": []string{},
			"mappings": encodeMappings([][][]int{{{0, 0, 4, 2}}})}
	}
	doc, _ := json.Marshal(map[string]any{"version": 3, "sections": []any{
		map[string]any{"offset": map[string]int{"line": 0, "column": 0}, "map": part("a.js")},
		map[string]any{"offset": map[string]int{"line": 0, "column": 100}, "map": part("b.js")},
		map[string]any{"offset": map[string]int{"line": 2, "column": 0}, "map": part("c.js")},
	}})
	sm, err := parseSourceMap(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		line, col int
		src       string
	}{{1, 50, "a.js"}, {1, 101, "b.js"}, {3, 1, "c.js"}} {
		got, ok := sm.lookup(c.line, c.col)
		if !ok || got.Source != c.src || got.Line != 5 || got.Col != 3 {
			t.Errorf("lookup(%d,%d) = %+v %v, want %s:5:3", c.line, c.col, got, ok, c.src)
		}
	}
}

func TestBadMaps(t *testing.T) {
	for name, doc := range map[string]string{
		"not json":       `{`,
		"bad version":    `{"version":2,"sources":[],"mappings":""}`,
		"source range":   `{"version":3,"sources":[],"mappings":"AACA"}`,
		"bad char":       `{"version":3,"sources":["a"],"mappings":"A!AA"}`,
		"two fields":     `{"version":3,"sources":["a"],"mappings":"AA"}`,
		"url section":    `{"version":3,"sections":[{"offset":{"line":0,"column":0},"url":"x.map"}]}`,
		"name out range": `{"version":3,"sources":["a"],"names":[],"mappings":"AAAAA"}`,
	} {
		if _, err := parseSourceMap([]byte(doc)); !errors.Is(err, errBadMap) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := parseSourceMap([]byte(")]}'\n" + `{"version":3,"sources":["a"],"mappings":"AAAA"}`)); err != nil {
		t.Errorf("XSSI prefix: %v", err)
	}
}

// The real esbuild map of the conformance bundle: the throw in chargeCard.
func TestFixtureMap(t *testing.T) {
	b, err := os.ReadFile("../../../test/conformance/fixtures/browser/_sourcemaps/app.min.js.map")
	if err != nil {
		t.Fatal(err)
	}
	sm, err := parseSourceMap(b)
	if err != nil {
		t.Fatal(err)
	}
	tok, ok := sm.lookup(15, 32007)
	if !ok || tok.Source != "../browser/app-min.js" || tok.Line != 15 {
		t.Fatalf("throw site = %+v %v", tok, ok)
	}
	call, ok := sm.lookup(15, 32054)
	if !ok || call.Line != 18 || call.Name != "chargeCard" {
		t.Fatalf("call site = %+v %v", call, ok)
	}
	if sm.size <= int64(len(sm.segs))*24 {
		t.Errorf("size %d not accounted", sm.size)
	}
}

func TestMapCacheBounded(t *testing.T) {
	c := newMapCache(1000)
	loads := 0
	mk := func(size int64) func() (*sourceMap, error) {
		return func() (*sourceMap, error) { loads++; return &sourceMap{size: size}, nil }
	}
	_, _ = c.get("a", mk(400))
	_, _ = c.get("b", mk(400))
	_, _ = c.get("a", mk(400)) // hit, a is now newest
	_, _ = c.get("c", mk(400)) // evicts b
	if n, used := c.stats(); n != 2 || used != 800 || loads != 3 {
		t.Fatalf("entries %d used %d loads %d", n, used, loads)
	}
	_, _ = c.get("b", mk(400))
	if loads != 4 {
		t.Fatal("b should have been evicted")
	}
	_, _ = c.get("huge", mk(5000)) // larger than the cache: returned, not kept
	if n, _ := c.stats(); n != 2 {
		t.Fatalf("huge entry kept")
	}
}

func TestResolveRef(t *testing.T) {
	for _, c := range [][3]string{
		{"https://cdn.example.test/static/js/app.min.js?v=2", "app.min.js.map", "https://cdn.example.test/static/js/app.min.js.map"},
		{"https://cdn.example.test/static/js/app.min.js", "../maps/app.map", "https://cdn.example.test/static/maps/app.map"},
		{"https://cdn.example.test/static/js/app.min.js", "/m/app.map", "https://cdn.example.test/m/app.map"},
		{"~/static/app.min.js", "app.min.js.map", "~/static/app.min.js.map"},
		{"~/app.min.js.map", "../src/a.ts", "~/src/a.ts"},
		{"x", "webpack://app/a.ts", "webpack://app/a.ts"},
	} {
		if got := resolveRef(c[0], c[1]); got != c[2] {
			t.Errorf("resolveRef(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
	for _, c := range [][2]string{
		{"https://h.test/browser/app-min.js?x=1", "/browser/app-min.js"},
		{"webpack://app/./src/cart.ts", "./src/cart.ts"},
		{"webpack:///./src/cart.ts", "./src/cart.ts"},
		{"app:///dist/server.js", "dist/server.js"},
		{"../src/a.ts", "../src/a.ts"},
	} {
		if got := filenameOf(c[0]); got != c[1] {
			t.Errorf("filenameOf(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}
