package ingest

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Helpers for working on decoded JSON payloads (map[string]any with json.Number numbers).

const maxJSONDepth = 64

// jsonDepthOK reports whether b nests objects/arrays no deeper than max. It scans bytes, skipping strings.
func jsonDepthOK(b []byte, max int) bool {
	depth := 0
	inStr, esc := false, false
	for _, c := range b {
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{', '[':
			depth++
			if depth > max {
				return false
			}
		case '}', ']':
			depth--
		}
	}
	return true
}

// decodeObject decodes a payload that must be one JSON object. reason is an Invalid* constant on failure.
func decodeObject(b []byte) (map[string]any, string) {
	t := bytes.TrimSpace(b)
	if len(t) == 0 {
		return nil, InvalidEmpty
	}
	if !jsonDepthOK(t, maxJSONDepth) {
		return nil, InvalidTooDeep
	}
	if t[0] != '{' {
		if json.Valid(t) {
			return nil, InvalidNotObject
		}
		return nil, InvalidJSON
	}
	dec := json.NewDecoder(bytes.NewReader(t))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, InvalidJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, InvalidJSON
	}
	return m, ""
}

func getMap(m map[string]any, k string) map[string]any {
	v, _ := m[k].(map[string]any)
	return v
}

func getList(m map[string]any, k string) []any {
	v, _ := m[k].([]any)
	return v
}

// getString returns a string value; numbers and bools are not converted.
func getString(m map[string]any, k string) (string, bool) {
	v, ok := m[k].(string)
	return v, ok
}

// stringify converts a scalar to its string form (strings as is, numbers, bools). ok=false for null,
// objects and lists.
func stringify(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case bool:
		return strconv.FormatBool(x), true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case int64:
		return strconv.FormatInt(x, 10), true
	}
	return "", false
}

// toFloat converts a JSON number.
func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int64:
		return float64(x), true
	}
	return 0, false
}

// toInt converts a JSON number, truncating floats toward zero.
func toInt(v any) (int64, bool) {
	if n, ok := v.(json.Number); ok {
		if i, err := strconv.ParseInt(n.String(), 10, 64); err == nil {
			return i, true
		}
	}
	if i, ok := v.(int64); ok {
		return i, true
	}
	f, ok := toFloat(v)
	if !ok || f > math.MaxInt64 || f < math.MinInt64 {
		return 0, false
	}
	return int64(f), true
}

// truncateRunes cuts s to max characters (runes).
func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	i, n := 0, 0
	for i < len(s) && n < max {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		n++
	}
	return s[:i]
}

// truncateEllipsis cuts s to max characters, the last one being "…".
func truncateEllipsis(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return truncateRunes(s, max-1) + "…"
}

// normalizeUUID accepts 32 hex or the dashed UUID form (any case) and returns lowercase 32 hex.
func normalizeUUID(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) == 36 {
		if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return "", false
		}
		s = s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:]
	}
	if len(s) != 32 {
		return "", false
	}
	for i := 0; i < 32; i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", false
		}
	}
	return s, true
}

// dashedUUID formats 32 hex as the dashed form.
func dashedUUID(hex32 string) string {
	return hex32[:8] + "-" + hex32[8:12] + "-" + hex32[12:16] + "-" + hex32[16:20] + "-" + hex32[20:]
}

// parseTimestamp accepts Unix seconds (int or float, number or numeric string is NOT accepted) or an
// RFC 3339 / ISO 8601 string (no offset = UTC).
func parseTimestamp(v any) (time.Time, bool) {
	switch x := v.(type) {
	case json.Number, float64, int64:
		f, ok := toFloat(x)
		if !ok || f < 0 || f > 253402300799 { // year 9999
			return time.Time{}, false
		}
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(math.Round(frac*1e6))*1e3).UTC(), true
	case string:
		return parseTimeString(x)
	}
	return time.Time{}, false
}

var timeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05.999999999Z0700",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
}

func parseTimeString(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// formatTime is the RFC 3339 form written back into payloads.
func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
