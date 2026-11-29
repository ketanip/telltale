package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setup(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldNow, oldUser := now, gitUser
	now = func() time.Time { return time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC) }
	gitUser = func(string) (string, error) { return "Test User", nil }
	t.Cleanup(func() { now, gitUser = oldNow, oldUser })
	return root
}

func doc(t *testing.T, root string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(append([]string{"--root", root}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func mustOK(t *testing.T, root string, args ...string) string {
	t.Helper()
	code, out, errs := doc(t, root, args...)
	if code != 0 {
		t.Fatalf("doc %v: exit %d\nstdout: %s\nstderr: %s", args, code, out, errs)
	}
	return out
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// legacyDecision matches the hand-written records in the real repo (note the unquoted colon in the title).
const legacyDecision = `---
id: D1
title: Name: Telltale
date: 2026-11-29
status: accepted
supersedes: none
---

# D1: Name: Telltale

## Context

Why.

## Decision

What.

## Activity

- 2026-11-29 · accepted in the scoping discussion
`

func TestNewThenCheckPasses(t *testing.T) {
	for _, k := range kinds {
		t.Run(k.Name, func(t *testing.T) {
			root := setup(t)
			out := mustOK(t, root, "new", k.Name, "--title", "A: title | with pipe")
			if want := "docs/" + k.Dir + "/" + k.Prefix + "1.md"; strings.TrimSpace(out) != want {
				t.Fatalf("new printed %q, want %q", out, want)
			}
			mustOK(t, root, "new", k.Name, "--title", "Second")
			body := read(t, root, "docs/"+k.Dir+"/"+k.Prefix+"2.md")
			if !strings.Contains(body, "- 2026-11-29 · created by Test User") || !strings.Contains(body, "## Activity") {
				t.Fatalf("bad body:\n%s", body)
			}
			if code, out, _ := doc(t, root, "check"); code != 0 {
				t.Fatalf("check failed: %s", out)
			}
			idx := read(t, root, "docs/"+k.Dir+"/README.md")
			if !strings.Contains(idx, startMarker) || !strings.Contains(idx, k.Prefix+"2.md") {
				t.Fatalf("index missing rows:\n%s", idx)
			}
		})
	}
}

func TestLegacyDecisionAccepted(t *testing.T) {
	root := setup(t)
	write(t, root, "docs/decisions/D1.md", legacyDecision)
	write(t, root, "docs/decisions/README.md", "# Decisions\n\nHand-written intro.\n\n| ID | Decision | Status |\n| --- | --- | --- |\n| old | row | x |\n\nTrailing text.\n")
	mustOK(t, root, "build")
	idx := read(t, root, "docs/decisions/README.md")
	for _, want := range []string{"Hand-written intro.", "Trailing text.", "| [D1](D1.md) | Name: Telltale | accepted |", startMarker, endMarker} {
		if !strings.Contains(idx, want) {
			t.Errorf("index lacks %q:\n%s", want, idx)
		}
	}
	if strings.Contains(idx, "| old |") {
		t.Errorf("old table not replaced:\n%s", idx)
	}
	if code, out, _ := doc(t, root, "check"); code != 0 {
		t.Fatalf("check: %s", out)
	}
}

func TestCheckFailures(t *testing.T) {
	bad := func(mut func(string) string) func(*testing.T, string) {
		return func(t *testing.T, root string) {
			p := "docs/decisions/D1.md"
			write(t, root, p, mut(read(t, root, p)))
		}
	}
	rep := func(old, new string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, old) {
				panic("fixture lacks " + old)
			}
			return strings.Replace(s, old, new, 1)
		}
	}
	tests := []struct {
		name   string
		mutate func(*testing.T, string)
		want   string
	}{
		{"edited accepted decision", bad(rep("What.", "Something else.")), "accepted decision was edited"},
		{"edited accepted title", bad(rep("title: Name: Telltale", "title: Other")), "accepted decision was edited"},
		{"stale index", func(t *testing.T, root string) {
			write(t, root, "docs/decisions/README.md", strings.Replace(read(t, root, "docs/decisions/README.md"), "| accepted |", "| proposed |", 1))
		}, "index is stale"},
		{"index not built after new record", func(t *testing.T, root string) {
			write(t, root, "docs/bugs/B1.md", "---\nid: B1\ntitle: t\ndate: 2026-11-29\nstatus: open\nreporter: a\nseverity: low\n---\n\n## Activity\n\n- x\n")
		}, "docs/bugs/README.md:1: file is missing"},
		{"broken link", func(t *testing.T, root string) {
			write(t, root, "docs/guides/g.md", "See [nothing](nope.md) and [ok](g.md) and [web](https://x.test/a) and `[code](nope2.md)`.\n")
		}, "docs/guides/g.md:1: broken link: nope.md"},
		{"id mismatch", bad(rep("id: D1", "id: D9")), `id "D9" does not match filename`},
		{"bad status", bad(rep("status: accepted", "status: done")), `unknown status "done"`},
		{"bad date", bad(rep("date: 2026-11-29", "date: 29/11/2026")), "is not YYYY-MM-DD"},
		{"missing field", bad(rep("supersedes: none\n", "")), `missing front matter field "supersedes"`},
		{"supersedes missing record", bad(rep("supersedes: none", "supersedes: D40")), "supersedes D40, which does not exist"},
		{"no activity", bad(rep("## Activity", "## Log")), "missing ## Activity"},
		{"no front matter", bad(func(s string) string { return strings.TrimPrefix(s, "---\n") }), "missing front matter"},
		{"superseded without successor", bad(rep("status: accepted", "status: superseded")), "no decision supersedes D1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := setup(t)
			write(t, root, "docs/decisions/D1.md", legacyDecision)
			mustOK(t, root, "build")
			if code, out, _ := doc(t, root, "check"); code != 0 {
				t.Fatalf("baseline check failed: %s", out)
			}
			tc.mutate(t, root)
			code, out, _ := doc(t, root, "check")
			if code != 1 {
				t.Fatalf("exit %d, want 1\n%s", code, out)
			}
			if !strings.Contains(out, tc.want) || !strings.Contains(out, "doc check: FAILED") {
				t.Fatalf("output lacks %q:\n%s", tc.want, out)
			}
		})
	}
}

func TestBuildIdempotent(t *testing.T) {
	root := setup(t)
	write(t, root, "docs/decisions/D1.md", legacyDecision)
	for i := 0; i < 3; i++ {
		mustOK(t, root, "new", "decision", "--title", "More")
	}
	mustOK(t, root, "new", "bug", "--title", "Crash", "--severity", "high")
	mustOK(t, root, "build")
	snap := map[string]string{}
	for _, rel := range []string{"docs/decisions/README.md", "docs/bugs/README.md", sealedFile} {
		snap[rel] = read(t, root, rel)
	}
	out := mustOK(t, root, "build")
	if !strings.Contains(out, "up to date") {
		t.Fatalf("second build changed things: %s", out)
	}
	for rel, want := range snap {
		if got := read(t, root, rel); got != want {
			t.Errorf("%s changed on second build", rel)
		}
	}
}

func TestNumericOrderAndNextID(t *testing.T) {
	root := setup(t)
	for i := 0; i < 11; i++ {
		mustOK(t, root, "new", "knowledge", "--title", "L")
	}
	idx := read(t, root, "docs/knowledge/README.md")
	if strings.Index(idx, "K2.md") > strings.Index(idx, "K10.md") || !strings.Contains(idx, "K11.md") {
		t.Fatalf("not sorted numerically:\n%s", idx)
	}
}

func TestSetStatusComment(t *testing.T) {
	root := setup(t)
	mustOK(t, root, "new", "bug", "--title", "Crash", "--reporter", "QA")
	mustOK(t, root, "set", "B1", "severity", "critical")
	mustOK(t, root, "status", "B1", "fixed")
	mustOK(t, root, "comment", "B1", "root cause: a\nmultiline note")
	mustOK(t, root, "set", "B1", "title", "Crash on save")
	b := read(t, root, "docs/bugs/B1.md")
	for _, want := range []string{"severity: critical", "status: fixed", "title: Crash on save", "# B1: Crash on save",
		"· Test User: status open → fixed", "· Test User: root cause: a multiline note"} {
		if !strings.Contains(b, want) {
			t.Errorf("missing %q in\n%s", want, b)
		}
	}
	if !strings.Contains(read(t, root, "docs/bugs/README.md"), "| fixed |") {
		t.Error("index not refreshed")
	}
	if code, out, _ := doc(t, root, "check"); code != 0 {
		t.Fatalf("check: %s", out)
	}
	for _, args := range [][]string{{"status", "B1", "bogus"}, {"set", "B1", "severity", "huge"}, {"set", "B1", "nofield", "x"}, {"set", "B1", "id", "B2"}} {
		if code, _, _ := doc(t, root, args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	if code, _, _ := doc(t, root, "status", "B9", "fixed"); code != 1 {
		t.Errorf("unknown record: want exit 1, got %d", code)
	}
}

func TestAcceptedDecisionProtected(t *testing.T) {
	root := setup(t)
	mustOK(t, root, "new", "decision", "--title", "Use X")
	mustOK(t, root, "set", "D1", "title", "Use X, really") // still proposed: editable
	mustOK(t, root, "status", "D1", "accepted")
	if !strings.Contains(read(t, root, sealedFile), `"D1"`) {
		t.Fatal("accepting did not seal")
	}
	mustOK(t, root, "comment", "D1", "still fine to comment")
	if code, out, _ := doc(t, root); code != 2 {
		t.Fatalf("no command: %d %s", code, out)
	}
	for _, args := range [][]string{{"set", "D1", "title", "Changed"}, {"status", "D1", "proposed"}, {"set", "D1", "supersedes", "none"}, {"status", "D1", "superseded"}} {
		if code, _, errs := doc(t, root, args...); code != 1 {
			t.Errorf("%v: exit %d, want refusal (1): %s", args, code, errs)
		}
	}
	if code, out, _ := doc(t, root, "check"); code != 0 {
		t.Fatalf("check after refusals: %s", out)
	}
	mustOK(t, root, "new", "decision", "--title", "Use Y instead", "--supersedes", "D1")
	mustOK(t, root, "status", "D1", "superseded")
	mustOK(t, root, "status", "D2", "accepted")
	if code, out, _ := doc(t, root, "check"); code != 0 {
		t.Fatalf("check after supersede: %s", out)
	}
	if code, _, _ := doc(t, root, "new", "decision", "--title", "x", "--supersedes", "D77"); code != 1 {
		t.Errorf("supersedes unknown id should fail, got %d", code)
	}
}

func TestFindAndJSON(t *testing.T) {
	root := setup(t)
	write(t, root, "docs/decisions/D1.md", legacyDecision)
	out := mustOK(t, root, "find", "Telltale")
	if !strings.Contains(out, "docs/decisions/D1.md:3: title: Name: Telltale") {
		t.Fatalf("find output:\n%s", out)
	}
	if code, _, _ := doc(t, root, "find", "zzzz-nothing"); code != 1 {
		t.Error("no match should exit 1")
	}
	if code, _, _ := doc(t, root, "find", "("); code != 2 {
		t.Error("bad regexp should exit 2")
	}
	var got struct {
		OK       bool      `json:"ok"`
		Findings []finding `json:"findings"`
	}
	code, js, _ := doc(t, root, "--json", "check")
	if code != 1 {
		t.Fatalf("check on unbuilt tree should fail, got %d", code)
	}
	if err := json.Unmarshal([]byte(js), &got); err != nil || got.OK || len(got.Findings) == 0 {
		t.Fatalf("bad json %v: %s", err, js)
	}
	if code, _, _ := doc(t, root, "bogus"); code != 2 {
		t.Error("unknown command should exit 2")
	}
	if code, _, _ := doc(t, root, "new", "decision"); code != 2 {
		t.Error("new without title should exit 2")
	}
	if code, _, _ := doc(t, root, "new", "nonsense", "--title", "x"); code != 2 {
		t.Error("unknown kind should exit 2")
	}
	if code, _, _ := doc(t, root, "--wat", "check"); code != 2 {
		t.Error("unknown flag should exit 2")
	}
}
