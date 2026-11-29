package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

func today() string { return now().Format("2006-01-02") }

func checkSupersedes(root, v string) error {
	if v == "none" || v == "" {
		return nil
	}
	refs := decisionID.FindAllString(v, -1)
	if len(refs) == 0 {
		return usageError{fmt.Sprintf("supersedes must be \"none\" or start with a decision id like D5, got %q", v)}
	}
	for _, ref := range refs {
		if _, err := os.Stat(filepath.Join(root, "docs", "decisions", ref+".md")); err != nil {
			return fmt.Errorf("supersedes %s, which does not exist", ref)
		}
	}
	return nil
}

func cmdNew(root, kindName string, flags map[string]string) (*record, error) {
	k := kindByName(kindName)
	if k == nil {
		names := []string{}
		for _, x := range kinds {
			names = append(names, x.Name)
		}
		return nil, usageError{fmt.Sprintf("unknown kind %q (one of: %s)", kindName, strings.Join(names, ", "))}
	}
	title := strings.TrimSpace(flags["title"])
	if title == "" || strings.ContainsAny(title, "\r\n") {
		return nil, usageError{"new needs --title \"...\" on a single line"}
	}
	date := flags["date"]
	if date == "" {
		date = today()
	}
	if !validDate(date) {
		return nil, usageError{"--date must be YYYY-MM-DD"}
	}
	user, err := gitUser(root)
	if err != nil {
		return nil, err
	}
	vals := map[string]string{"supersedes": "none", "reporter": "unknown", "severity": "medium", "before": "tbd", "after": "tbd"}
	for f := range vals {
		if v, ok := flags[f]; ok {
			vals[f] = v
		}
	}
	if !contains(severities, vals["severity"]) {
		return nil, usageError{"--severity must be one of " + strings.Join(severities, ", ")}
	}
	if err := checkSupersedes(root, vals["supersedes"]); err != nil {
		return nil, err
	}
	recs, err := loadRecords(root, k)
	if err != nil {
		return nil, err
	}
	next := 1
	for _, r := range recs {
		if n := idNum(r.FileID); n >= next {
			next = n + 1
		}
	}
	id := fmt.Sprintf("%s%d", k.Prefix, next)
	var b strings.Builder
	fmt.Fprintf(&b, "---\nid: %s\ntitle: %s\ndate: %s\nstatus: %s\n", id, yamlValue(title), date, k.Statuses[0])
	for _, f := range k.Fields {
		fmt.Fprintf(&b, "%s: %s\n", f, yamlValue(vals[f]))
	}
	fmt.Fprintf(&b, "---\n\n# %s: %s\n\n", id, title)
	for _, s := range k.Sections {
		fmt.Fprintf(&b, "## %s\n\nTODO\n\n", s)
	}
	fmt.Fprintf(&b, "## Activity\n\n- %s · created by %s\n", date, user)
	dir := filepath.Join(root, "docs", k.Dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, id+".md")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	_, werr := f.WriteString(b.String())
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return nil, werr
	}
	if _, err := build(root); err != nil {
		return nil, err
	}
	return parseRecord(root, k, path), nil
}

func cmdSet(root, id, field, value string) (*record, error) {
	r, err := findRecord(root, id)
	if err != nil {
		return nil, err
	}
	k := r.Kind
	old := r.FM[field]
	switch {
	case field == "id":
		return nil, usageError{"the id cannot be changed"}
	case field == "status":
		if !k.validStatus(value) {
			return nil, usageError{fmt.Sprintf("unknown status %q (allowed: %s)", value, strings.Join(k.Statuses, ", "))}
		}
	case field == "title":
		if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n") {
			return nil, usageError{"title must be one non-empty line"}
		}
	case field == "date":
		if !validDate(value) {
			return nil, usageError{"date must be YYYY-MM-DD"}
		}
	case field == "severity" && k.Name == "bug":
		if !contains(severities, value) {
			return nil, usageError{"severity must be one of " + strings.Join(severities, ", ")}
		}
	case contains(k.Fields, field):
		if field == "supersedes" {
			if err := checkSupersedes(root, value); err != nil {
				return nil, err
			}
		}
	default:
		return nil, usageError{fmt.Sprintf("unknown field %q for %s (title, date, status%s)", field, k.Name, joinPrefixed(k.Fields))}
	}
	if k.Name == "decision" && (r.FM["status"] == "accepted" || r.FM["status"] == "superseded") {
		if !(field == "status" && value == "superseded" && r.FM["status"] == "accepted") {
			return nil, fmt.Errorf("%s is %s and cannot be edited; add a new decision that supersedes it (comments are still allowed)", id, r.FM["status"])
		}
	}
	if k.Name == "decision" && field == "status" && value == "superseded" {
		decs, _ := loadRecords(root, k)
		if !supersededBy(decs, id) {
			return nil, fmt.Errorf("no decision supersedes %s yet; create one with: new decision --title ... --supersedes %s", id, id)
		}
	}
	user, err := gitUser(root)
	if err != nil {
		return nil, err
	}
	r.setField(field, value)
	if field == "title" {
		for i, l := range r.Lines {
			if strings.HasPrefix(l, "# "+id+":") {
				r.Lines[i] = "# " + id + ": " + value
				break
			}
		}
	}
	r.appendActivity(fmt.Sprintf("%s · %s: %s %s → %s", today(), user, field, orDash(old), value))
	if err := r.save(); err != nil {
		return nil, err
	}
	if _, err := build(root); err != nil {
		return nil, err
	}
	return parseRecord(root, k, r.Path), nil
}

func cmdComment(root, id, text string) (*record, error) {
	if strings.TrimSpace(text) == "" {
		return nil, usageError{"comment text is empty"}
	}
	r, err := findRecord(root, id)
	if err != nil {
		return nil, err
	}
	user, err := gitUser(root)
	if err != nil {
		return nil, err
	}
	r.appendActivity(fmt.Sprintf("%s · %s: %s", today(), user, text))
	return r, r.save()
}

func orDash(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func joinPrefixed(f []string) string {
	s := ""
	for _, x := range f {
		s += ", " + x
	}
	return s
}

type match struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

func find(root string, re *regexp.Regexp) ([]match, error) {
	var out []match
	for _, k := range kinds {
		dir := filepath.Join(root, "docs", k.Dir)
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				return nil, err
			}
			for i, line := range strings.Split(string(data), "\n") {
				if re.MatchString(line) {
					out = append(out, match{"docs/" + k.Dir + "/" + e.Name(), i + 1, line})
				}
			}
		}
	}
	return out, nil
}
