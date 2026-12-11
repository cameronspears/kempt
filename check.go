package main

import (
	"crypto/sha1"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ---------- checks, run once: in steps, remembered, and the culprit found cheaply ----------
// A project's check (`tsc && node sim.mjs`, or `npm run check` that says the same) is split into
// its steps. kempt remembers every step that passed on an exact tree, so the same code is never
// checked twice (main's own tree is the usual repeat). When a batch fails, kempt hunts the bad
// change using only the step that failed (often a seconds-long type check), and runs the slow
// steps once more only for the batch that will land. Borrowed from merge queues (bors, Trunk:
// split a failed batch in half, cache results) and Bazel (a result is keyed by its exact inputs).

type checkStep struct {
	cmd    string
	npmBin bool // came out of a package.json script: run it with node_modules/.bin on PATH, as npm does
}

// checkSteps: the check's steps, in order. Only a plain `a && b && c` chain is split (anything
// else runs as written), and `npm run x` is opened up into x's own steps when it's that simple.
func checkSteps(check string) []checkStep {
	var out []checkStep
	var walk func(cmd string, npmBin bool, depth int)
	walk = func(cmd string, npmBin bool, depth int) {
		for _, part := range splitAnd(cmd) {
			if s, ok := npmScript(part); ok && depth < 4 {
				walk(s, true, depth+1)
				continue
			}
			out = append(out, checkStep{part, npmBin})
		}
	}
	walk(check, false, 0)
	return out
}

// splitAnd: "a && b" → [a b]; anything with other shell control (; | & ( ) ` or a newline)
// outside quotes stays one piece, so kempt never changes what the check means. So does a chain
// with a part that changes the shell for the parts after it (see changesShell).
func splitAnd(s string) []string {
	parts := splitAndRaw(s)
	for _, p := range parts {
		if len(parts) > 1 && changesShell(p) {
			return []string{strings.TrimSpace(s)}
		}
	}
	return parts
}

var assignRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=(?:"(?:[^"\\]|\\.)*"|'[^']*'|\\.|[^\s"'\\])*(?:\s+|$)`)
})

// changesShell: the step changes the shell it runs in, for the steps after it: `cd sub`, `export
// X=1`, `source venv/bin/activate`, `set -e`, a bare `X=1`. Each step runs in a fresh shell, so
// split off it would change nothing and the next step would run somewhere else, or without it.
func changesShell(part string) bool {
	s := strings.TrimSpace(part)
	for {
		loc := assignRe().FindStringIndex(s)
		if loc == nil {
			break
		}
		s = s[loc[1]:]
	}
	if s == "" {
		return true // only assignments: they last for the rest of the shell
	}
	f := strings.Fields(s)
	if (f[0] == "command" || f[0] == "builtin") && len(f) > 1 {
		f = f[1:] // command cd sub is still a cd
	}
	switch f[0] {
	case "cd", "pushd", "popd", "export", "unset", "source", ".", "set", "alias", "unalias", "umask",
		"ulimit", "shopt", "declare", "typeset", "readonly", "local", "eval", "trap", "exec":
		return true
	}
	return false
}

func splitAndRaw(s string) []string {
	var parts []string
	var q byte
	last := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0:
			if c == '\\' && q == '"' {
				i++
			} else if c == q {
				q = 0
			}
		case c == '\\':
			i++
		case c == '\'' || c == '"':
			q = c
		case c == '&' && i+1 < len(s) && s[i+1] == '&':
			parts = append(parts, strings.TrimSpace(s[last:i]))
			i++
			last = i + 1
		case strings.IndexByte(";|&()`\n", c) >= 0,
			c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'), // a comment: `tsc # && rm -rf dist` runs only tsc
			c == '[' && i+1 < len(s) && s[i+1] == '[':               // [[ -f a && -f b ]] is one test, not two steps
			return []string{strings.TrimSpace(s)}
		}
	}
	parts = append(parts, strings.TrimSpace(s[last:]))
	for _, p := range parts {
		if p == "" {
			return []string{strings.TrimSpace(s)}
		}
	}
	return parts
}

var npmRunRe = sync.OnceValue(func() *regexp.Regexp {
	return jsre(`^(?:npm|pnpm|yarn) (?:run|run-script)(?: -s| --silent)? ([\w:.-]+)$|^npm (?:test|t)(?: -s| --silent)?$`)
})

// npmScript: the script `npm run x` runs, when running it directly does the same thing
// (no pre/post scripts, package.json at the top of the repo).
func npmScript(cmd string) (string, bool) {
	m := match(npmRunRe(), cmd)
	if m == nil {
		return "", false
	}
	name := m[1]
	if name == "" {
		name = "test"
	}
	s, ok := read(filepath.Join(repo().top, "package.json"))
	if !ok {
		return "", false
	}
	v, _ := parseJSON(s)
	o, _ := v.(*Obj)
	if o == nil {
		return "", false
	}
	sc, _ := o.vals["scripts"].(*Obj)
	if sc == nil {
		return "", false
	}
	if _, pre := sc.vals["pre"+name]; pre {
		return "", false
	}
	if _, post := sc.vals["post"+name]; post {
		return "", false
	}
	body, _ := sc.vals[name].(string)
	return body, body != ""
}

func (s checkStep) key() string {
	h := sha1.Sum([]byte(s.cmd + "\x00" + map[bool]string{true: "npm", false: ""}[s.npmBin]))
	return hex.EncodeToString(h[:8])
}

func (s checkStep) run() (string, bool) {
	var env []string
	if s.npmBin {
		env = append(os.Environ(), "PATH="+filepath.Join(repo().top, "node_modules", ".bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	return runCmdEnv(s.cmd, env)
}

// The passes kempt remembers: "<tree> <step key>" per line, shared by every worktree of the repo.
type passBook struct {
	file string
	seen map[string]bool
}

func openPasses() *passBook {
	b := &passBook{file: filepath.Join(repo().common, "kempt-checks"), seen: map[string]bool{}}
	if s, ok := read(b.file); ok {
		for _, l := range lines(s) {
			b.seen[l] = true
		}
	}
	return b
}
func (b *passBook) has(tree string, s checkStep) bool { return b.seen[tree+" "+s.key()] }
func (b *passBook) add(tree string, s checkStep) {
	l := tree + " " + s.key()
	if b.seen[l] {
		return
	}
	b.seen[l] = true
	if len(b.seen) > 5000 { // keep the newest few thousand
		s, _ := read(b.file)
		ls := lines(s)
		ls = ls[max(0, len(ls)-2000):] // (the file may have been cut short meanwhile)
		_ = os.WriteFile(b.file, []byte(strings.Join(ls, "\n")+"\n"), 0o644)
		b.seen = map[string]bool{}
		for _, k := range ls {
			b.seen[k] = true
		}
		b.seen[l] = true
	}
	if f, err := os.OpenFile(b.file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.WriteString(l + "\n")
		f.Close()
	}
}

// checker runs a project's checks on whatever is checked out, against the main commit it was
// built on: a step that already failed on main passes if it adds no new errors.
type checker struct {
	check     string
	steps     []checkStep
	passes    *passBook
	baselines map[string]string // "<main commit> <step key>" → that step's output there ("" = passed)
	head      func() string
	ran       bool // a step has run in this folder, and may have changed files in it
	auto      bool // no kempt.check: the check is package.json's, read from the code being checked
}

// discard: a checkout made with -f once a step has run, dropping what the checks changed.
func (c *checker) discard(args ...string) []string {
	if c.ran {
		return append([]string{args[0], "-f"}, args[1:]...)
	}
	return args
}

type checkResult struct {
	ok     bool
	failed int    // the step that failed
	output string // its output
	steps  []J    // what ran, and how long it took
}

func newChecker(check string, head func() string) *checker {
	c := &checker{check: check, passes: openPasses(), baselines: map[string]string{}, head: head, auto: check == ""}
	c.readSteps()
	return c
}

// readSteps: the check's steps as the code checked out now has them. A check from package.json,
// or an npm script it calls, is read from the code being checked: read once from the leader's
// own folder before stacking, a batch that changed scripts.check was checked with the old one.
func (c *checker) readSteps() {
	if c.auto {
		c.check = autoCheck()
	}
	c.steps = nil
	if c.check != "" {
		c.steps = checkSteps(c.check)
	}
}

// runUpTo runs steps 0..last (all of them if last < 0), stopping at the first that fails.
func (c *checker) runUpTo(start string, last int) checkResult {
	res := checkResult{ok: true, failed: -1}
	c.readSteps()
	if len(c.steps) == 0 {
		return res
	}
	tree := Git("rev-parse", "HEAD^{tree}")
	// A remembered pass is skipped only after the last step that must run: the steps before it
	// may build what it runs on. Skipping `npm run build` (passed on this code before) and then
	// running `node dist/test.js` tested whatever build another tree had left in the folder.
	mustRun := -1
	for i, s := range c.steps {
		if (last < 0 || i <= last) && !c.passes.has(tree, s) {
			mustRun = i
		}
	}
	for i, s := range c.steps {
		if last >= 0 && i > last {
			break
		}
		if i > mustRun && c.passes.has(tree, s) {
			res.steps = append(res.steps, obj("step", s.cmd, "ok", true, "skipped", "already passed on this exact code"))
			continue
		}
		t := time.Now()
		c.ran = true
		o, ok := s.run()
		secs := float64(time.Since(t).Milliseconds()/100) / 10
		if !ok && c.addsNothing(start, s, o) {
			// Good enough against this main, but it failed: remembered as a pass, the same code
			// would skip the step later, on a main that passes it.
			res.steps = append(res.steps, obj("step", s.cmd, "ok", true, "seconds", secs, "note", "fails on main too, and adds no new errors"))
			continue
		}
		if !ok {
			res.ok, res.failed, res.output = false, i, jsTail(o, 3000)
			res.steps = append(res.steps, obj("step", s.cmd, "ok", false, "seconds", secs))
			return res
		}
		c.passes.add(tree, s)
		res.steps = append(res.steps, obj("step", s.cmd, "ok", true, "seconds", secs))
	}
	return res
}

// addsNothing: the step fails, but it failed on main too and this adds no new errors.
func (c *checker) addsNothing(start string, s checkStep, o string) bool {
	k := start + " " + s.key()
	bl, has := c.baselines[k]
	if !has {
		startTree := Git("rev-parse", start+"^{tree}")
		if !c.passes.has(startTree, s) {
			here := c.head()
			Git(c.discard("checkout", "-q", "--detach", start)...)
			b, ok := s.run()
			if ok {
				c.passes.add(startTree, s)
				b = ""
			}
			bl = b
			Git(c.discard("checkout", "-q", "--detach", here)...)
		}
		c.baselines[k] = bl
	}
	if bl == "" {
		return false
	}
	fresh, ok := newErrors(bl, o)
	return ok && len(fresh) == 0
}
