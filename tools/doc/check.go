package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type finding struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Problem string `json:"problem"`
}

var (
	linkRe     = regexp.MustCompile(`\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	inlineCode = regexp.MustCompile("`[^`]*`")
)

func check(root string) ([]finding, error) {
	var res []finding
	add := func(path string, line int, f string, a ...any) {
		res = append(res, finding{path, line, fmt.Sprintf(f, a...)})
	}
	man, err := loadManifest(root)
	if err != nil {
		return nil, err
	}
	seenID := map[string]string{}
	all := map[string]*record{}
	var decisions []*record
	for _, k := range kinds {
		recs, err := loadRecords(root, k)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			all[r.FileID] = r
			if r.Kind.Name == "decision" {
				decisions = append(decisions, r)
			}
		}
	}
	for _, k := range kinds {
		recs, _ := loadRecords(root, k)
		for _, r := range recs {
			if r.ParseErr != "" {
				add(r.Rel, 1, "%s", r.ParseErr)
				continue
			}
			req := append([]string{"id", "title", "date", "status"}, k.Fields...)
			for _, f := range req {
				if _, ok := r.FMLine[f]; !ok {
					add(r.Rel, 1, "missing front matter field %q", f)
				}
			}
			ln := func(f string) int {
				if n, ok := r.FMLine[f]; ok {
					return n
				}
				return 1
			}
			if id, ok := r.FM["id"]; ok {
				if id != r.FileID {
					add(r.Rel, ln("id"), "id %q does not match filename %s.md", id, r.FileID)
				}
				if prev, dup := seenID[id]; dup && prev != r.Rel {
					add(r.Rel, ln("id"), "duplicate id %s (also in %s)", id, prev)
				}
				seenID[id] = r.Rel
			}
			if !strings.HasPrefix(r.FileID, k.Prefix) {
				add(r.Rel, 1, "id prefix does not match kind %s (expected %s<n>)", k.Name, k.Prefix)
			}
			if t, ok := r.FM["title"]; ok && strings.TrimSpace(t) == "" {
				add(r.Rel, ln("title"), "title is empty")
			}
			if d, ok := r.FM["date"]; ok && !validDate(d) {
				add(r.Rel, ln("date"), "date %q is not YYYY-MM-DD", d)
			}
			if s, ok := r.FM["status"]; ok && !k.validStatus(s) {
				add(r.Rel, ln("status"), "unknown status %q (allowed: %s)", s, strings.Join(k.Statuses, ", "))
			}
			if s, ok := r.FM["severity"]; ok && !contains(severities, s) {
				add(r.Rel, ln("severity"), "unknown severity %q (allowed: %s)", s, strings.Join(severities, ", "))
			}
			if r.activityIdx() < 0 {
				add(r.Rel, len(r.Lines), "missing ## Activity section")
			}
			if k.Name == "decision" {
				for _, sec := range k.Sections {
					if !hasHeading(r, "## "+sec) {
						add(r.Rel, 1, "missing ## %s section", sec)
					}
				}
				for _, ref := range decisionID.FindAllString(r.FM["supersedes"], -1) {
					if _, ok := all[ref]; !ok {
						add(r.Rel, ln("supersedes"), "supersedes %s, which does not exist", ref)
					}
					if ref == r.FileID {
						add(r.Rel, ln("supersedes"), "a decision cannot supersede itself")
					}
				}
				if h, ok := man[r.FileID]; ok && h != r.sealHash() {
					add(r.Rel, 1, "accepted decision was edited (title/Context/Decision no longer match the sealed copy); revert it and add a new decision that supersedes it")
				}
				if r.FM["status"] == "superseded" && !supersededBy(decisions, r.FileID) {
					add(r.Rel, ln("status"), "status is superseded but no decision supersedes %s", r.FileID)
				}
			}
		}
	}
	for id := range man {
		if r, ok := all[id]; !ok || r.Kind.Name != "decision" {
			add(sealedFile, 1, "sealed decision %s has no file", id)
		}
	}
	res = append(res, checkLinks(root)...)
	want, err := plan(root)
	if err != nil {
		return nil, err
	}
	rels := make([]string, 0, len(want))
	for rel := range want {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		cur, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err == nil && string(cur) == want[rel] {
			continue
		}
		line := 1
		if err == nil {
			if i := strings.Index(string(cur), startMarker); i >= 0 {
				line = strings.Count(string(cur[:i]), "\n") + 1
			}
		}
		what := "index is stale"
		if err != nil {
			what = "file is missing"
		}
		add(rel, line, "%s; run: go run ./tools/doc build", what)
	}
	return res, nil
}

func hasHeading(r *record, h string) bool {
	for _, l := range r.Lines {
		if strings.TrimRight(l, " \t") == h {
			return true
		}
	}
	return false
}

func supersededBy(decisions []*record, id string) bool {
	for _, d := range decisions {
		if d.FileID == id || d.ParseErr != "" {
			continue
		}
		for _, ref := range decisionID.FindAllString(d.FM["supersedes"], -1) {
			if ref == id {
				return true
			}
		}
	}
	return false
}

// checkLinks verifies relative markdown links in docs/**.md resolve to existing paths.
func checkLinks(root string) []finding {
	var out []finding
	docs := filepath.Join(root, "docs")
	_ = filepath.WalkDir(docs, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		fence := false
		for i, line := range strings.Split(string(data), "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
				fence = !fence
				continue
			}
			if fence {
				continue
			}
			for _, m := range linkRe.FindAllStringSubmatch(inlineCode.ReplaceAllString(line, ""), -1) {
				target := m[1]
				if strings.HasPrefix(target, "#") || strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
					continue
				}
				if j := strings.IndexAny(target, "#?"); j >= 0 {
					target = target[:j]
				}
				if target == "" {
					continue
				}
				var abs string
				if strings.HasPrefix(target, "/") {
					abs = filepath.Join(root, target)
				} else {
					abs = filepath.Join(filepath.Dir(p), filepath.FromSlash(target))
				}
				if _, err := os.Stat(abs); err != nil {
					out = append(out, finding{rel, i + 1, fmt.Sprintf("broken link: %s", m[1])})
				}
			}
		}
		return nil
	})
	return out
}
