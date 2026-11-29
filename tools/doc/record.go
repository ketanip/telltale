package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// kind describes one family of records (decisions, bugs, ...).
type kind struct {
	Name     string   // CLI name
	Dir      string   // folder under docs/
	Prefix   string   // id prefix letter
	Heading  string   // README title
	Intro    string   // README intro used when the README is created
	Statuses []string // first one is the default for new records
	Fields   []string // kind-specific required front matter fields
	Sections []string // body sections created by `new` (Activity is always added)
	ShowDate bool     // index table has a Date column
}

var kinds = []*kind{
	{Name: "decision", Dir: "decisions", Prefix: "D", Heading: "Decisions",
		Intro:    "One file per decision; never edit an accepted one, add a new one that supersedes it.",
		Statuses: []string{"proposed", "accepted", "superseded", "rejected"},
		Fields:   []string{"supersedes"}, Sections: []string{"Context", "Decision"}},
	{Name: "bug", Dir: "bugs", Prefix: "B", Heading: "Bugs",
		Intro:    "One file per bug: what users saw, cause, fix, status, evidence.",
		Statuses: []string{"open", "investigating", "fixed", "wontfix"},
		Fields:   []string{"reporter", "severity"}, Sections: []string{"What users saw", "Cause", "Fix", "Evidence"}, ShowDate: true},
	{Name: "knowledge", Dir: "knowledge", Prefix: "K", Heading: "Knowledge",
		Intro:    "Lessons: look here first when stuck; add one after solving something that took more than a few minutes.",
		Statuses: []string{"active", "outdated"},
		Sections: []string{"Problem", "Lesson"}, ShowDate: true},
	{Name: "perf", Dir: "performance", Prefix: "P", Heading: "Performance",
		Intro:    "Speed changes with before and after numbers and how they were measured.",
		Statuses: []string{"proposed", "measured", "shipped", "reverted"},
		Fields:   []string{"before", "after"}, Sections: []string{"Change", "How measured", "Result"}, ShowDate: true},
	{Name: "incident", Dir: "incidents", Prefix: "I", Heading: "Incidents",
		Intro:    "Timeline with times, cause, fix, follow-ups.",
		Statuses: []string{"open", "mitigated", "resolved"},
		Sections: []string{"Summary", "Timeline", "Cause", "Fix", "Follow-ups"}, ShowDate: true},
	{Name: "proposal", Dir: "proposals", Prefix: "X", Heading: "Proposals",
		Intro:    "Tool, rule or process changes: reason and evidence.",
		Statuses: []string{"proposed", "accepted", "rejected", "done"},
		Sections: []string{"Reason", "Evidence", "Proposal"}, ShowDate: true},
}

var severities = []string{"low", "medium", "high", "critical"}

func kindByName(n string) *kind {
	for _, k := range kinds {
		if k.Name == n {
			return k
		}
	}
	return nil
}

func kindByPrefix(p string) *kind {
	for _, k := range kinds {
		if k.Prefix == p {
			return k
		}
	}
	return nil
}

func (k *kind) validStatus(s string) bool { return contains(k.Statuses, s) }

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

var (
	idRe       = regexp.MustCompile(`^([A-Z])(\d+)$`)
	fileRe     = regexp.MustCompile(`^([A-Z]\d+)\.md$`)
	dateRe     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	fmKeyRe    = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*):`)
	decisionID = regexp.MustCompile(`\bD\d+\b`)
)

func validDate(s string) bool {
	if !dateRe.MatchString(s) {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func idNum(id string) int {
	m := idRe.FindStringSubmatch(id)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[2])
	return n
}

// record is one parsed record file.
type record struct {
	Kind     *kind
	Path     string // absolute
	Rel      string // slash path relative to root
	FileID   string // from the filename
	FM       map[string]string
	FMLine   map[string]int // 1-based line of each key
	FMEnd    int            // 0-based index of closing ---
	Lines    []string
	ParseErr string
}

func (r *record) activityIdx() int {
	for i, l := range r.Lines {
		if strings.TrimRight(l, " \t") == "## Activity" {
			return i
		}
	}
	return -1
}

// sealHash covers what an accepted decision must never change: title and everything above Activity.
func (r *record) sealHash() string {
	end := r.activityIdx()
	if end < 0 {
		end = len(r.Lines)
	}
	start := r.FMEnd + 1
	if start > end {
		start = end
	}
	body := strings.TrimSpace(strings.Join(r.Lines[start:end], "\n"))
	return sha("title:" + r.FM["title"] + "\n" + body)
}

func parseRecord(root string, k *kind, path string) *record {
	rel, _ := filepath.Rel(root, path)
	r := &record{Kind: k, Path: path, Rel: filepath.ToSlash(rel),
		FileID: strings.TrimSuffix(filepath.Base(path), ".md"), FMLine: map[string]int{}}
	data, err := os.ReadFile(path)
	if err != nil {
		r.ParseErr = err.Error()
		return r
	}
	r.Lines = strings.Split(string(data), "\n")
	if r.Lines[0] != "---" {
		r.ParseErr = "missing front matter (file must start with ---)"
		return r
	}
	r.FMEnd = -1
	for i := 1; i < len(r.Lines); i++ {
		if r.Lines[i] == "---" {
			r.FMEnd = i
			break
		}
	}
	if r.FMEnd < 0 {
		r.ParseErr = "front matter is not closed with ---"
		return r
	}
	for i := 1; i < r.FMEnd; i++ {
		if m := fmKeyRe.FindStringSubmatch(r.Lines[i]); m != nil {
			r.FMLine[m[1]] = i + 1
		}
	}
	// Lenient "key: value" lines (titles may contain colons, so this is not strict YAML).
	r.FM = map[string]string{}
	for i := 1; i < r.FMEnd; i++ {
		if m := fmKeyRe.FindStringSubmatch(r.Lines[i]); m != nil {
			r.FM[m[1]] = unquote(strings.TrimSpace(r.Lines[i][len(m[0]):]))
		}
	}
	return r
}

// loadRecords reads every record file of a kind, sorted numerically. A missing folder gives none.
func loadRecords(root string, k *kind) ([]*record, error) {
	dir := filepath.Join(root, "docs", k.Dir)
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*record
	for _, e := range ents {
		if e.IsDir() || !fileRe.MatchString(e.Name()) {
			continue
		}
		out = append(out, parseRecord(root, k, filepath.Join(dir, e.Name())))
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := idNum(out[i].FileID), idNum(out[j].FileID)
		if a != b {
			return a < b
		}
		return out[i].FileID < out[j].FileID
	})
	return out, nil
}

func findRecord(root, id string) (*record, error) {
	m := idRe.FindStringSubmatch(id)
	if m == nil {
		return nil, fmt.Errorf("bad id %q (expected e.g. D12)", id)
	}
	k := kindByPrefix(m[1])
	if k == nil {
		return nil, fmt.Errorf("no record kind uses prefix %q", m[1])
	}
	p := filepath.Join(root, "docs", k.Dir, id+".md")
	if _, err := os.Stat(p); err != nil {
		return nil, fmt.Errorf("record %s not found (%s)", id, filepath.ToSlash(filepath.Join("docs", k.Dir, id+".md")))
	}
	r := parseRecord(root, k, p)
	if r.ParseErr != "" {
		return nil, fmt.Errorf("%s: %s", r.Rel, r.ParseErr)
	}
	return r, nil
}

func unquote(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		if u, err := strconv.Unquote(v); err == nil {
			return u
		}
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

// yamlValue renders a value for a front matter line: plain like the existing records, quoted only when needed.
func yamlValue(v string) string {
	if v == "" || strings.ContainsAny(v[:1], "\"'[{&*!|>%@`#-?:, ") || strings.HasSuffix(v, " ") || strings.Contains(v, " #") {
		return strconv.Quote(v)
	}
	return v
}

// setField replaces or adds a front matter line and returns the new lines.
func (r *record) setField(key, val string) {
	line := key + ": " + yamlValue(val)
	if n, ok := r.FMLine[key]; ok {
		r.Lines[n-1] = line
		return
	}
	r.Lines = append(r.Lines[:r.FMEnd], append([]string{line}, r.Lines[r.FMEnd:]...)...)
	r.FMEnd++
}

func (r *record) appendActivity(text string) {
	text = strings.Join(strings.Fields(text), " ")
	for len(r.Lines) > 0 && strings.TrimSpace(r.Lines[len(r.Lines)-1]) == "" {
		r.Lines = r.Lines[:len(r.Lines)-1]
	}
	if r.activityIdx() < 0 {
		r.Lines = append(r.Lines, "", "## Activity", "")
	}
	r.Lines = append(r.Lines, "- "+text, "")
}

func (r *record) save() error {
	return os.WriteFile(r.Path, []byte(strings.Join(r.Lines, "\n")), 0o644)
}
