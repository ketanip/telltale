package sourcemaps

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// A small Source Map v3 decoder (ECMA-426): regular maps and index maps (sections with inline maps), the
// Base64 VLQ "mappings", sources, sourcesContent and names. It was written instead of taking
// github.com/go-sourcemap/sourcemap (last release 2024, no go.mod, panics on some malformed input) so the
// parsed size is known exactly (the LRU cache is bounded in bytes) and bad input is an error, never a panic.

// sourceMap is a parsed source map. Immutable after parse except for the lazily built line indexes.
type sourceMap struct {
	sources  []string  // after sourceRoot
	contents []*string // sourcesContent; nil entry = not embedded
	names    []string
	segs     []segment // sorted by (line, col)
	size     int64     // approximate memory held, for the cache

	mu        sync.Mutex
	lineStart map[int][]int // source index → byte offsets of line starts in contents[i]
}

// segment is one decoded mapping. All values are 0-based. src = -1: a segment without a source.
type segment struct {
	line, col            int32
	src, srcLine, srcCol int32
	name                 int32 // -1 = none
}

// token is the result of a lookup.
type token struct {
	Source string // as in the map (after sourceRoot)
	Src    int    // index into sources
	Line   int    // 1-based
	Col    int    // 1-based
	Name   string // "" = none
}

type rawMap struct {
	Version        int          `json:"version"`
	SourceRoot     string       `json:"sourceRoot"`
	Sources        []*string    `json:"sources"`
	SourcesContent []*string    `json:"sourcesContent"`
	Names          []string     `json:"names"`
	Mappings       string       `json:"mappings"`
	Sections       []rawSection `json:"sections"`
}

type rawSection struct {
	Offset struct {
		Line   int `json:"line"`
		Column int `json:"column"`
	} `json:"offset"`
	URL string  `json:"url"`
	Map *rawMap `json:"map"`
}

// Limits against hostile maps.
const (
	maxSegments = 50_000_000
	maxSections = 10_000
)

var errBadMap = errors.New("invalid source map")

// parseSourceMap decodes a source map document. A leading ")]}'" line (XSSI guard) is skipped.
func parseSourceMap(b []byte) (*sourceMap, error) {
	if s := string(b[:min(len(b), 4)]); s == ")]}'" {
		if i := strings.IndexByte(string(b), '\n'); i >= 0 {
			b = b[i+1:]
		} else {
			b = nil
		}
	}
	var rm rawMap
	if err := json.Unmarshal(b, &rm); err != nil {
		return nil, fmt.Errorf("%w: %v", errBadMap, err)
	}
	sm := &sourceMap{lineStart: map[int][]int{}}
	if len(rm.Sections) > 0 {
		if len(rm.Sections) > maxSections {
			return nil, fmt.Errorf("%w: too many sections", errBadMap)
		}
		for i, sec := range rm.Sections {
			if sec.Map == nil {
				return nil, fmt.Errorf("%w: section %d has no inline map (url sections are not supported)", errBadMap, i)
			}
			if len(sec.Map.Sections) > 0 {
				return nil, fmt.Errorf("%w: nested sections", errBadMap)
			}
			if err := sm.add(sec.Map, int32(sec.Offset.Line), int32(sec.Offset.Column)); err != nil {
				return nil, err
			}
		}
		sort.SliceStable(sm.segs, func(i, j int) bool {
			a, c := sm.segs[i], sm.segs[j]
			return a.line < c.line || (a.line == c.line && a.col < c.col)
		})
	} else {
		if rm.Version != 3 && rm.Version != 0 {
			return nil, fmt.Errorf("%w: version %d", errBadMap, rm.Version)
		}
		if err := sm.add(&rm, 0, 0); err != nil {
			return nil, err
		}
	}
	sm.size = int64(len(sm.segs))*24 + 256
	for i, s := range sm.sources {
		sm.size += int64(len(s)) + 16
		if c := sm.contents[i]; c != nil {
			// content plus room for its line index (built on first use; ~1 offset per 40 bytes)
			sm.size += int64(len(*c))*6/5 + 16
		}
	}
	for _, n := range sm.names {
		sm.size += int64(len(n)) + 16
	}
	return sm, nil
}

// add appends one (non-index) map, shifted by the section offset.
func (sm *sourceMap) add(rm *rawMap, lineOff, colOff int32) error {
	srcBase, nameBase := int32(len(sm.sources)), int32(len(sm.names))
	for i, s := range rm.Sources {
		name := ""
		if s != nil {
			name = *s
		}
		sm.sources = append(sm.sources, joinSourceRoot(rm.SourceRoot, name))
		var c *string
		if i < len(rm.SourcesContent) {
			c = rm.SourcesContent[i]
		}
		sm.contents = append(sm.contents, c)
	}
	sm.names = append(sm.names, rm.Names...)
	nSrc, nNames := int32(len(rm.Sources)), int32(len(rm.Names))

	m := rm.Mappings
	var line, col, src, sl, sc, name int32
	sorted := true
	var prev segment
	first := len(sm.segs)
	for pos := 0; pos < len(m); {
		switch m[pos] {
		case ';':
			line++
			col = 0
			pos++
			continue
		case ',':
			pos++
			continue
		}
		var fields [5]int32
		n := 0
		for pos < len(m) && m[pos] != ',' && m[pos] != ';' {
			if n == 5 {
				return fmt.Errorf("%w: segment with more than 5 fields", errBadMap)
			}
			v, next, err := decodeVLQ(m, pos)
			if err != nil {
				return err
			}
			fields[n] = v
			n++
			pos = next
		}
		if n != 1 && n != 4 && n != 5 {
			return fmt.Errorf("%w: segment with %d fields", errBadMap, n)
		}
		col += fields[0]
		seg := segment{line: line + lineOff, col: col, src: -1, name: -1}
		if line == 0 {
			seg.col += colOff
		}
		if n >= 4 {
			src += fields[1]
			sl += fields[2]
			sc += fields[3]
			if src < 0 || src >= nSrc || sl < 0 || sc < 0 {
				return fmt.Errorf("%w: segment out of range", errBadMap)
			}
			seg.src, seg.srcLine, seg.srcCol = src+srcBase, sl, sc
			if n == 5 {
				name += fields[4]
				if name < 0 || name >= nNames {
					return fmt.Errorf("%w: name out of range", errBadMap)
				}
				seg.name = name + nameBase
			}
		}
		if col < 0 {
			return fmt.Errorf("%w: negative column", errBadMap)
		}
		if len(sm.segs)-first > 0 && (seg.line < prev.line || (seg.line == prev.line && seg.col < prev.col)) {
			sorted = false
		}
		prev = seg
		sm.segs = append(sm.segs, seg)
		if len(sm.segs) > maxSegments {
			return fmt.Errorf("%w: too many mappings", errBadMap)
		}
	}
	if !sorted {
		part := sm.segs[first:]
		sort.SliceStable(part, func(i, j int) bool {
			a, c := part[i], part[j]
			return a.line < c.line || (a.line == c.line && a.col < c.col)
		})
	}
	return nil
}

const vlqChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

var vlqTable = func() [256]int8 {
	var t [256]int8
	for i := range t {
		t[i] = -1
	}
	for i := 0; i < len(vlqChars); i++ {
		t[vlqChars[i]] = int8(i)
	}
	return t
}()

// decodeVLQ decodes one Base64 VLQ value at m[pos:].
func decodeVLQ(m string, pos int) (int32, int, error) {
	var result int64
	shift := uint(0)
	for {
		if pos >= len(m) {
			return 0, pos, fmt.Errorf("%w: truncated VLQ", errBadMap)
		}
		d := vlqTable[m[pos]]
		pos++
		if d < 0 {
			return 0, pos, fmt.Errorf("%w: bad VLQ character", errBadMap)
		}
		result |= int64(d&31) << shift
		if d&32 == 0 {
			break
		}
		shift += 5
		if shift > 31 {
			return 0, pos, fmt.Errorf("%w: VLQ overflow", errBadMap)
		}
	}
	neg := result&1 == 1
	result >>= 1
	if result > 1<<31-1 {
		return 0, pos, fmt.Errorf("%w: VLQ overflow", errBadMap)
	}
	if neg {
		result = -result
	}
	return int32(result), pos, nil
}

func joinSourceRoot(root, src string) string {
	if root == "" || hasScheme(src) || strings.HasPrefix(src, "/") {
		return src
	}
	if !strings.HasSuffix(root, "/") {
		root += "/"
	}
	return root + src
}

// lookup finds the mapping for a generated position (line 1-based, col 1-based as JS stack traces report
// them): the last segment on that line at or before the column.
func (sm *sourceMap) lookup(line, col int) (token, bool) {
	l, c := int32(line-1), int32(col-1)
	if l < 0 || c < 0 {
		return token{}, false
	}
	i := sort.Search(len(sm.segs), func(i int) bool {
		s := sm.segs[i]
		return s.line > l || (s.line == l && s.col > c)
	})
	if i == 0 {
		return token{}, false
	}
	s := sm.segs[i-1]
	if s.line != l || s.src < 0 {
		return token{}, false
	}
	t := token{Source: sm.sources[s.src], Src: int(s.src), Line: int(s.srcLine) + 1, Col: int(s.srcCol) + 1}
	if s.name >= 0 {
		t.Name = sm.names[s.name]
	}
	return t, true
}

// sourceLines returns lines [from, to) (1-based, clamped) of source src, or ok false when the map has no
// content for it.
func (sm *sourceMap) sourceLines(src, from, to int) ([]string, bool) {
	if src < 0 || src >= len(sm.contents) || sm.contents[src] == nil {
		return nil, false
	}
	content := *sm.contents[src]
	sm.mu.Lock()
	starts, ok := sm.lineStart[src]
	if !ok {
		starts = []int{0}
		for i := 0; i < len(content); i++ {
			if content[i] == '\n' {
				starts = append(starts, i+1)
			}
		}
		sm.lineStart[src] = starts
	}
	sm.mu.Unlock()
	from, to = max(from, 1), min(to, len(starts)+1)
	out := make([]string, 0, max(to-from, 0))
	for n := from; n < to; n++ {
		start := starts[n-1]
		end := len(content)
		if n < len(starts) {
			end = starts[n] - 1
		}
		out = append(out, strings.TrimRight(content[start:end], "\r"))
	}
	return out, true
}

func hasScheme(s string) bool {
	i := strings.IndexByte(s, ':')
	if i <= 0 {
		return false
	}
	for _, r := range s[:i] {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}
