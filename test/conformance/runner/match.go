package runner

import (
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"time"
)

// MatchEnv carries the per-request values matchers refer to.
type MatchEnv struct {
	HeaderEventID string // normalised envelope header event_id ("" if none)
	ClientIP      string // the IP address the runner connected from
	// HeaderEventIDErr explains why HeaderEventID is unknown (e.g. a br body the runner cannot decode).
	HeaderEventIDErr error
}

// Mismatch is one failed check.
type Mismatch struct {
	Path string
	Want string
	Got  string
}

func (m Mismatch) String() string { return fmt.Sprintf("%s: want %s, got %s", m.Path, m.Want, m.Got) }

const absentText = "<absent>"

// MatchField compares one expected record field with the record map (subset semantics: only listed
// fields are checked).
func MatchField(path, name string, want any, rec map[string]any, env MatchEnv) []Mismatch {
	got, present := rec[name]
	got, present = normalizeActual(got, present)
	return matchValue(path, kindOf(name), want, got, present, env)
}

// MatchString compares a header value or detail text.
func MatchString(path string, want any, got string, present bool, env MatchEnv) []Mismatch {
	if !present {
		return matchValue(path, kindScalar, want, nil, false, env)
	}
	return matchValue(path, kindScalar, want, got, true, env)
}

func matchValue(path string, kind fieldKind, want, got any, present bool, env MatchEnv) []Mismatch {
	if s, ok := want.(string); ok && strings.HasPrefix(s, "$") && !strings.HasPrefix(s, "$$") {
		return matchMatcher(path, kind, s, got, present, env)
	}
	if !present {
		return []Mismatch{{path, fmtWant(want), absentText}}
	}
	switch kind {
	case kindTags:
		return matchTags(path, want, got, env)
	case kindList, kindUnorderedList:
		return matchList(path, kind, want, got, env)
	}
	if ok, gotText := scalarEqual(kind, want, got); !ok {
		return []Mismatch{{path, fmtWant(want), gotText}}
	}
	return nil
}

func matchMatcher(path string, kind fieldKind, m string, got any, present bool, env MatchEnv) []Mismatch {
	switch {
	case m == "$any":
		if !present {
			return []Mismatch{{path, "$any (present, not null)", absentText}}
		}
	case m == "$absent":
		if present {
			return []Mismatch{{path, "$absent", fmtGot(got)}}
		}
	case !present:
		return []Mismatch{{path, m, absentText}}
	case strings.HasPrefix(m, "$re:"):
		re, err := compileAnchored(m[4:])
		if err != nil {
			return []Mismatch{{path, m, "bad pattern: " + err.Error()}}
		}
		s, ok := got.(string)
		if !ok || !re.MatchString(s) {
			return []Mismatch{{path, m, fmtGot(got)}}
		}
	case m == "$header_event_id":
		if env.HeaderEventID == "" {
			why := "the request has no envelope header event_id"
			if env.HeaderEventIDErr != nil {
				why = "the runner could not read the envelope header: " + env.HeaderEventIDErr.Error()
			}
			return []Mismatch{{path, "$header_event_id (" + why + ")", fmtGot(got)}}
		}
		s, ok := got.(string)
		if !ok || s != env.HeaderEventID {
			return []Mismatch{{path, fmt.Sprintf("$header_event_id %q", env.HeaderEventID), fmtGot(got)}}
		}
	case m == "$client_ip":
		s, ok := got.(string)
		if !ok || s != env.ClientIP {
			return []Mismatch{{path, fmt.Sprintf("$client_ip %q", env.ClientIP), fmtGot(got)}}
		}
	default:
		return []Mismatch{{path, m, "unknown matcher"}}
	}
	_ = kind
	return nil
}

// scalarEqual compares a non-matcher expected scalar.
func scalarEqual(kind fieldKind, want, got any) (bool, string) {
	gotText := fmtGot(got)
	switch w := want.(type) {
	case string:
		if strings.HasPrefix(w, "$$") {
			w = w[1:]
		}
		if kind == kindTime {
			wt, err := time.Parse(time.RFC3339Nano, w)
			if err != nil {
				return false, gotText
			}
			gt, ok := asTime(got)
			if !ok {
				return false, gotText
			}
			d := wt.Sub(gt)
			return d <= time.Millisecond && d >= -time.Millisecond, gotText
		}
		s, ok := got.(string)
		return ok && s == w, gotText
	case bool:
		b, ok := got.(bool)
		return ok && b == w, gotText
	case nil:
		return got == nil, gotText
	}
	wf, ok := asFloat(want)
	if !ok {
		return false, gotText
	}
	gf, ok := asFloat(got)
	return ok && math.Abs(wf-gf) <= 1e-9*math.Max(1, math.Abs(wf)), gotText
}

func matchTags(path string, want, got any, env MatchEnv) []Mismatch {
	wm, ok := want.(map[string]any)
	if !ok {
		return []Mismatch{{path, fmtWant(want), "bad expectation"}}
	}
	gm, ok := got.(map[string]any)
	if !ok {
		return []Mismatch{{path, fmtWant(want), fmtGot(got)}}
	}
	var out []Mismatch
	for _, k := range sortedKeys(wm) {
		gv, present := gm[k]
		gv, present = normalizeActual(gv, present)
		out = append(out, matchValue(path+"."+k, kindScalar, wm[k], gv, present, env)...)
	}
	return out
}

func matchList(path string, kind fieldKind, want, got any, env MatchEnv) []Mismatch {
	wl, ok := want.([]any)
	if !ok {
		return []Mismatch{{path, fmtWant(want), "bad expectation"}}
	}
	gl, ok := got.([]any)
	if !ok {
		return []Mismatch{{path, fmtWant(want), fmtGot(got)}}
	}
	if len(wl) != len(gl) {
		return []Mismatch{{path, fmt.Sprintf("%d entries %s", len(wl), fmtWant(want)),
			fmt.Sprintf("%d entries %s", len(gl), fmtGot(got))}}
	}
	if kind == kindUnorderedList {
		if !matchUnordered(wl, gl, make([]bool, len(gl)), env) {
			return []Mismatch{{path + " (any order)", fmtWant(want), fmtGot(got)}}
		}
		return nil
	}
	var out []Mismatch
	for i := range wl {
		out = append(out, matchEntry(fmt.Sprintf("%s[%d]", path, i), wl[i], gl[i], env)...)
	}
	return out
}

func matchEntry(path string, want, got any, env MatchEnv) []Mismatch {
	wm, isMap := want.(map[string]any)
	if !isMap {
		return matchValue(path, kindScalar, want, got, got != nil, env)
	}
	gm, ok := got.(map[string]any)
	if !ok {
		return []Mismatch{{path, fmtWant(want), fmtGot(got)}}
	}
	var out []Mismatch
	for _, k := range sortedKeys(wm) {
		gv, present := gm[k]
		gv, present = normalizeActual(gv, present)
		out = append(out, matchValue(path+"."+k, kindScalar, wm[k], gv, present, env)...)
	}
	return out
}

// matchUnordered finds a one-to-one assignment of expected to actual entries (lists are tiny).
func matchUnordered(want, got []any, used []bool, env MatchEnv) bool {
	if len(want) == 0 {
		return true
	}
	for j := range got {
		if used[j] || len(matchEntry("", want[0], got[j], env)) > 0 {
			continue
		}
		used[j] = true
		if matchUnordered(want[1:], got, used, env) {
			return true
		}
		used[j] = false
	}
	return false
}

// normalizeActual turns the record value into plain JSON-like Go values: nil pointers and nil
// slices/maps are absent, pointers are dereferenced, typed maps and slices become map[string]any / []any.
func normalizeActual(v any, present bool) (any, bool) {
	if !present || v == nil {
		return nil, false
	}
	if _, ok := v.(time.Time); ok {
		return v, true
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Map:
		if rv.IsNil() {
			return nil, false
		}
		out := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			if gv, ok := normalizeActual(iter.Value().Interface(), true); ok {
				out[fmt.Sprint(iter.Key().Interface())] = gv
			} else {
				out[fmt.Sprint(iter.Key().Interface())] = nil
			}
		}
		return out, true
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return nil, false
		}
		out := make([]any, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out[i], _ = normalizeActual(rv.Index(i).Interface(), true)
		}
		return out, true
	case reflect.String:
		return rv.String(), true
	case reflect.Bool:
		return rv.Bool(), true
	}
	return rv.Interface(), true
}

func asFloat(v any) (float64, bool) {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(rv.Uint()), true
	case reflect.Float32, reflect.Float64:
		return rv.Float(), true
	}
	return 0, false
}

func asTime(v any) (time.Time, bool) {
	switch t := v.(type) {
	case time.Time:
		return t, true
	case string:
		p, err := time.Parse(time.RFC3339Nano, t)
		return p, err == nil
	}
	if f, ok := asFloat(v); ok {
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(frac*1e9)).UTC(), true
	}
	return time.Time{}, false
}

func fmtWant(v any) string { return fmtValue(v) }

func fmtGot(v any) string {
	if v == nil {
		return absentText
	}
	return fmtValue(v)
}

func fmtValue(v any) string {
	switch x := v.(type) {
	case string:
		if len(x) > 300 {
			return fmt.Sprintf("%q… (%d bytes)", x[:300], len(x))
		}
		return fmt.Sprintf("%q", x)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	case map[string]any:
		parts := make([]string, 0, len(x))
		for _, k := range sortedKeys(x) {
			parts = append(parts, k+": "+fmtValue(x[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = fmtValue(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case nil:
		return "null"
	}
	return fmt.Sprintf("%v (%T)", v, v)
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
