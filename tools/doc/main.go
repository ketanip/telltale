// Command doc manages Telltale's records (decisions, bugs, lessons, ...) under docs/.
//
//	go run ./tools/doc new <kind> --title "..."
//	go run ./tools/doc set <id> <field> <value>
//	go run ./tools/doc status <id> <status>
//	go run ./tools/doc comment <id> "<text>"
//	go run ./tools/doc build | check | find <pattern>
//
// Flags: --json (machine output), --root <dir> (repo root; default: found from the working directory).
// Exit codes: 0 ok, 1 findings or failure, 2 usage error.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	now     = time.Now
	gitUser = func(root string) (string, error) {
		cmd := exec.Command("git", "config", "user.name")
		cmd.Dir = root
		out, err := cmd.Output()
		name := strings.TrimSpace(string(out))
		if err != nil || name == "" {
			return "", fmt.Errorf("git config user.name is not set")
		}
		return strings.Fields(name)[0], nil // first name only: records carry no full names
	}
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

const usage = `usage: go run ./tools/doc [--json] [--root dir] <command>
  new <kind> --title "..." [--supersedes D<n>] [--reporter x] [--severity s] [--before x] [--after x] [--date YYYY-MM-DD]
        kinds: decision bug knowledge perf incident proposal
  set <id> <field> <value>
  status <id> <status>
  comment <id> "<text>"
  build
  check
  find <regexp>`

var valueFlags = []string{"root", "title", "supersedes", "reporter", "severity", "before", "after", "date"}

type opts struct {
	json  bool
	root  string
	flags map[string]string
	pos   []string
}

func parseArgs(args []string) (*opts, error) {
	o := &opts{flags: map[string]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") || a == "--" {
			o.pos = append(o.pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(a[2:], "=")
		if name == "json" {
			o.json = true
			continue
		}
		if !contains(valueFlags, name) {
			return o, usageError{"unknown flag --" + name}
		}
		if !hasVal {
			if i+1 >= len(args) {
				return o, usageError{"flag --" + name + " needs a value"}
			}
			i++
			val = args[i]
		}
		if name == "root" {
			o.root = val
		} else {
			o.flags[name] = val
		}
	}
	return o, nil
}

func findRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if st, err := os.Stat(filepath.Join(dir, "docs")); err == nil && st.IsDir() {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("repo root not found (no docs/ and go.mod above %s); use --root", dir)
		}
		dir = parent
	}
}

func run(args []string, stdout, stderr io.Writer) int {
	o, err := parseArgs(args)
	if err == nil && len(o.pos) == 0 {
		err = usageError{"no command given"}
	}
	var root string
	if err == nil {
		root = o.root
		if root == "" {
			root, err = findRoot()
		}
	}
	var result any
	code := 0
	if err == nil {
		result, code, err = dispatch(o, root, stdout)
	}
	if err != nil {
		if _, ok := err.(usageError); ok {
			fmt.Fprintln(stderr, "error:", err)
			fmt.Fprintln(stderr, usage)
			return 2
		}
		if o != nil && o.json {
			writeJSON(stdout, map[string]any{"ok": false, "error": err.Error()})
		} else {
			fmt.Fprintln(stderr, "error:", err)
		}
		return 1
	}
	if o.json && result != nil {
		writeJSON(stdout, result)
	}
	return code
}

func writeJSON(w io.Writer, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Fprintln(w, string(b))
}

// dispatch runs a command. Text output is printed only when --json is off.
func dispatch(o *opts, root string, stdout io.Writer) (any, int, error) {
	say := func(f string, a ...any) {
		if !o.json {
			fmt.Fprintf(stdout, f+"\n", a...)
		}
	}
	cmd, pos := o.pos[0], o.pos[1:]
	switch cmd {
	case "new":
		if len(pos) != 1 {
			return nil, 0, usageError{"new needs exactly one kind"}
		}
		r, err := cmdNew(root, pos[0], o.flags)
		if err != nil {
			return nil, 0, err
		}
		say("%s", r.Rel)
		return map[string]any{"ok": true, "id": r.FileID, "path": r.Rel}, 0, nil
	case "set", "status", "comment":
		want := map[string]int{"set": 3, "status": 2, "comment": 2}[cmd]
		if len(pos) != want {
			return nil, 0, usageError{fmt.Sprintf("%s needs %d arguments", cmd, want)}
		}
		var r *record
		var err error
		switch cmd {
		case "set":
			r, err = cmdSet(root, pos[0], pos[1], pos[2])
		case "status":
			r, err = cmdSet(root, pos[0], "status", pos[1])
		default:
			r, err = cmdComment(root, pos[0], pos[1])
		}
		if err != nil {
			return nil, 0, err
		}
		say("%s updated", r.Rel)
		return map[string]any{"ok": true, "id": r.FileID, "path": r.Rel}, 0, nil
	case "build":
		if len(pos) != 0 {
			return nil, 0, usageError{"build takes no arguments"}
		}
		changed, err := build(root)
		if err != nil {
			return nil, 0, err
		}
		for _, c := range changed {
			say("updated %s", c)
		}
		if len(changed) == 0 {
			say("indexes up to date")
		}
		return map[string]any{"ok": true, "changed": nonNil(changed)}, 0, nil
	case "check":
		if len(pos) != 0 {
			return nil, 0, usageError{"check takes no arguments"}
		}
		res, err := check(root)
		if err != nil {
			return nil, 0, err
		}
		for _, f := range res {
			say("%s:%d: %s", f.Path, f.Line, f.Problem)
		}
		if len(res) == 0 {
			say("doc check: OK")
			return map[string]any{"ok": true, "findings": []finding{}}, 0, nil
		}
		say("doc check: FAILED (%d problems)", len(res))
		return map[string]any{"ok": false, "findings": res}, 1, nil
	case "find":
		if len(pos) != 1 {
			return nil, 0, usageError{"find needs one pattern"}
		}
		re, err := regexp.Compile(pos[0])
		if err != nil {
			return nil, 0, usageError{"bad pattern: " + err.Error()}
		}
		ms, err := find(root, re)
		if err != nil {
			return nil, 0, err
		}
		for _, m := range ms {
			say("%s:%d: %s", m.Path, m.Line, m.Text)
		}
		code := 0
		if len(ms) == 0 {
			code = 1
		}
		return map[string]any{"ok": len(ms) > 0, "matches": nonNilM(ms)}, code, nil
	default:
		return nil, 0, usageError{"unknown command " + cmd}
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilM(s []match) []match {
	if s == nil {
		return []match{}
	}
	return s
}
