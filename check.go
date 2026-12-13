package main

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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

// A retry of an unchanged tree must not pass by leaving its failed
// test behind. Only the landing leader updates this target's records.
type requiredTest struct {
	Name, File, Step string
	Source, Key      string
	JSON             bool
	TestBlob         string `json:",omitempty"`
	Conflict         string `json:",omitempty"`
}
type retryTests struct {
	path     string
	declared map[string][]requiredTest
	pending  map[string][]requiredTest
	matches  map[string][]requiredTest
	proof    map[string]map[string]bool
}

func loadRetryTests(common, target string) *retryTests {
	path := filepath.Join(common, fmt.Sprintf("kempt-tests-%x", sha1.Sum([]byte(target))))
	r := &retryTests{path: path, pending: map[string][]requiredTest{}, proof: map[string]map[string]bool{}}
	data, err := os.ReadFile(path)
	if !os.IsNotExist(err) {
		must(err)
		must(json.Unmarshal(data, &r.pending))
		if r.pending == nil {
			die("kempt: cannot read required tests in " + path)
		}
	}
	return r
}

func (r *retryTests) save() {
	data, err := json.Marshal(r.pending)
	must(err)
	tmp := r.path + "." + itoa(os.Getpid())
	must(os.WriteFile(tmp, data, 0600))
	must(os.Rename(tmp, r.path))
}

type testRival struct {
	head, file, blob, otherBlob string
	peers                       map[string]goFailure
}

// Accept either a list of commits or explicit head/base pairs. Keep
// paths NUL-delimited so spaces and tabs cannot change ownership.
func visitEdits(input string, flags []string, visit func(head, path, status, old, next string)) {
	args := []string{"diff-tree", "--stdin", "--always", "--raw", "--no-abbrev", "--no-renames", "-r", "-z"}
	cmd := exec.Command(gitBin(), append(args, flags...)...)
	cmd.Stdin = strings.NewReader(input)
	raw, err := cmd.Output()
	must(err)
	head := ""
	for fields := names(string(raw)); len(fields) > 0; {
		header := fields[0]
		fields = fields[1:]
		if isOid(header) {
			head = header
			continue
		}
		row := strings.Fields(header)
		if head == "" || len(row) != 5 || len(fields) == 0 || !isOid(row[2]) || !isOid(row[3]) {
			die("kempt: cannot read edits for the failed tests")
		}
		visit(head, fields[0], row[4], row[2], row[3])
		fields = fields[1:]
	}
}

// A branch that bundles code with a test must not displace an
// independently submitted version of that test by arriving first.
// Inspect the net changes only after a real merge conflict.
func (c *checker) competingTests(g landingGraph, on []onEntry, pending []*Obj) map[string][]testRival {
	var pairs strings.Builder
	for _, x := range on {
		fmt.Fprintln(&pairs, str(x.e, "head"), str(x.e, "base"))
	}
	for _, e := range pending {
		head := str(e, "head")
		base := head
		for len(g.parents[base]) == 1 {
			base = g.parents[base][0]
		}
		fmt.Fprintln(&pairs, head, base)
	}
	tests := map[string][]string{}
	mixed := map[string]bool{}
	blobs := map[[2]string]string{}
	testFile := jsre(`(_test\.go$|(^|/)(test|__tests__)/.*\.[cm]?[jt]sx?$|(^|[./-])(test|spec)\.[cm]?[jt]sx?$)`)
	visitEdits(pairs.String(), nil, func(head, path, status, old, next string) {
		if (status == "A" || status == "M") && testFile.MatchString(path) {
			tests[head] = append(tests[head], path)
			blobs[[2]string{head, path}] = next
		} else {
			mixed[head] = true
		}
	})
	bundled := map[string][]string{}
	for _, x := range on {
		id := str(x.e, "head")
		if mixed[id] {
			for _, file := range tests[id] {
				bundled[file] = append(bundled[file], id)
			}
		}
	}
	first := map[string][]testRival{}
	for _, e := range pending {
		id := str(e, "head")
		var disputed []string
		for _, file := range tests[id] {
			if len(bundled[file]) != 0 {
				disputed = append(disputed, file)
			}
		}
		if len(disputed) == 0 {
			continue
		}
		var peers map[string]goFailure
		if mixed[id] {
			failure, failed := c.failsCompetingTests(g.start, id, disputed)
			if !failed {
				continue
			}
			bad := map[*Obj]checkResult{}
			for _, x := range on {
				bad[x.e] = failure
			}
			peers = failedPeers(on, bad)
		}
		for _, file := range disputed {
			for _, owner := range bundled[file] {
				a, b := blobs[[2]string{id, file}], blobs[[2]string{owner, file}]
				if a == b {
					continue
				}
				first[id] = append(first[id], testRival{owner, file, a, b, peers})
			}
		}
	}
	return first
}

// Compare the submitted tip, not every ancestor. A follow-up commit
// can resolve the dispute. A rebase or unrelated edit cannot.
func (r *retryTests) disputes(g landingGraph, heads []string) map[string]requiredTest {
	blocked := map[string]requiredTest{}
	files := map[string]map[string]requiredTest{}
	for _, rules := range r.pending {
		for _, rule := range rules {
			if rule.Conflict == "" || rule.TestBlob == "" {
				continue
			}
			if files[rule.File] == nil {
				files[rule.File] = map[string]requiredTest{}
			}
			files[rule.File][rule.TestBlob] = rule
		}
	}
	for _, head := range heads {
		for _, rule := range r.pending[g.trees[head]] {
			if rule.Conflict != "" {
				blocked[head] = rule
			}
		}
	}
	if len(files) == 0 {
		return blocked
	}
	var pairs strings.Builder
	for _, head := range heads {
		fmt.Fprintln(&pairs, head, g.start)
	}
	visitEdits(pairs.String(), nil, func(head, path, status, old, next string) {
		if rule, found := files[path][next]; found {
			blocked[head] = rule
		}
	})
	return blocked
}

// Run the rival's tests on the proposed implementation. Give this
// temporary snapshot its own tree so its checks cannot certify a pick.
func (c *checker) failsCompetingTests(start, rival string, files []string) (checkResult, bool) {
	tip := c.head()
	args := []string{"--literal-pathspecs", "diff", "--quiet", tip, rival, "--"}
	if _, same := TryGit(append(args, files...)...); same {
		return checkResult{}, false
	}
	defer func() { Git(c.discard("checkout", "-q", "--detach", tip)...) }()
	Git(append([]string{"--literal-pathspecs", "restore", "--staged", "--source=" + rival, "--"}, files...)...)
	tree := Git("write-tree")
	Git(append([]string{"--literal-pathspecs", "restore", "--staged", "--source=" + tip, "--"}, files...)...)
	probe := Git("commit-tree", tree, "-p", tip, "-m", "Check competing tests")
	Git("checkout", "-q", "--detach", probe)
	result := c.runUpTo(start, -1)
	if result.ok {
		return result, false
	}
	for _, file := range result.nodeTests {
		if slices.Contains(files, file) {
			return result, true
		}
	}
	if len(result.nodeTests) > 0 {
		return result, false
	}
	// An unnamed failure, or a Go failure without a source path,
	// can be unrelated. Check whether it also occurs on the original.
	Git(c.discard("checkout", "-q", "--detach", tip)...)
	own := c.runUpTo(start, result.failed)
	return result, own.ok || own.failed != result.failed || !slices.Equal(result.failedTests, own.failedTests)
}

// Compare only the test files named in the failure. A competing
// implementation that leaves the original test alone can still run.
func protectTests(peers map[string]goFailure, base, tip string, rivals []string) map[string]bool {
	blocked := map[string]bool{}
	checked := map[string]string{}
	for _, peer := range peers {
		for i, rule := range peer.needs {
			if rule.Source != rule.File {
				continue
			}
			if _, ok := checked[rule.File]; !ok {
				specs := []string{base + ":" + rule.File, tip + ":" + rule.File}
				for _, head := range rivals {
					specs = append(specs, head+":"+rule.File)
				}
				ids := blobIds("", specs)
				if len(ids) != len(specs) || !isOid(ids[1]) {
					die("kempt: cannot read the failing test " + rule.File)
				}
				checked[rule.File] = ""
				for j, id := range ids[2:] {
					if id != ids[0] && id != ids[1] {
						blocked[rivals[j]] = true
						checked[rule.File] = ids[1]
					}
				}
			}
			peer.needs[i].TestBlob = checked[rule.File]
		}
	}
	return blocked
}

func (r *retryTests) remember(peers map[string]goFailure, graph landingGraph) {
	changed := false
	for _, p := range peers {
		id := graph.trees[p.head]
		if id == "" {
			continue
		}
		for _, rule := range p.needs {
			if !slices.Contains(r.pending[id], rule) {
				r.pending[id] = append(r.pending[id], rule)
				changed = true
			}
		}
	}
	if changed {
		r.save()
	}
}

// A replacement for a rejected declaration still needs the test that
// caught it. Distinguish methods of different types in the same file.
func declarationKeys(d ast.Node) []string {
	switch v := d.(type) {
	case *ast.FuncDecl:
		if v.Recv != nil && len(v.Recv.List) > 0 {
			t := v.Recv.List[0].Type
			for {
				switch r := t.(type) {
				case *ast.StarExpr:
					t = r.X
				case *ast.ParenExpr:
					t = r.X
				case *ast.IndexExpr:
					t = r.X
				case *ast.IndexListExpr:
					t = r.X
				case *ast.Ident:
					return []string{r.Name + "." + v.Name.Name}
				default:
					return []string{v.Name.Name}
				}
			}
		}
		return []string{v.Name.Name}
	case *ast.TypeSpec:
		return []string{v.Name.Name}
	case *ast.ValueSpec:
		var names []string
		for _, id := range v.Names {
			if id.Name != "_" {
				names = append(names, id.Name)
			}
		}
		return names
	}
	return nil
}

func declarationKey(fs *token.FileSet, d ast.Node) string {
	var text strings.Builder
	if format.Node(&text, fs, d) != nil {
		return ""
	}
	return fmt.Sprintf("%T:%x", d, sha256.Sum256([]byte(text.String())))
}

func goKeys(body string) map[string]string {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, "", body, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	keys := map[string]string{}
	add := func(kind token.Token, d ast.Node) {
		hash := kind.String() + declarationKey(fs, d)
		for _, name := range declarationKeys(d) {
			keys[name] = hash
		}
	}
	for _, d := range f.Decls {
		switch v := d.(type) {
		case *ast.FuncDecl:
			add(token.FUNC, v)
		case *ast.GenDecl:
			if v.Tok != token.IMPORT {
				for _, spec := range v.Specs {
					add(v.Tok, spec)
				}
			}
		}
	}
	return keys
}

// Compare only the source files changed by incoming commits. Looking at
// the whole snapshot would blame a branch for code already on main.
func (r *retryTests) matchEdits(g landingGraph) {
	r.matches = map[string][]requiredTest{}
	watch := map[string][]requiredTest{}
	for _, rules := range r.pending {
		for _, rule := range rules {
			if rule.Key != "" {
				watch[rule.Source] = append(watch[rule.Source], rule)
			}
		}
	}
	if len(watch) == 0 || len(g.order) == 0 {
		return
	}
	type edit struct{ commit, file, old, new string }
	var changes []edit
	var ids []string
	keys := map[string]map[string]string{}
	js := map[string]bool{}
	visitEdits(strings.Join(g.order, "\n")+"\n", []string{"--root", "-m", "--", "*.go", "*.js", "*.mjs", "*.cjs"}, func(commit, path, status, old, next string) {
		if len(watch[path]) == 0 || status == "D" {
			return
		}
		if !strings.HasSuffix(path, ".go") && !slices.ContainsFunc(watch[path], func(t requiredTest) bool {
			return strings.HasPrefix(t.Key, "node:export:")
		}) {
			r.matches[commit] = append(r.matches[commit], watch[path]...)
			return
		}
		changes = append(changes, edit{commit, path, old, next})
		for _, id := range []string{old, next} {
			if _, ok := keys[id]; !ok && strings.Trim(id, "0") != "" {
				ids = append(ids, id)
				keys[id] = nil
				js[id] = !strings.HasSuffix(path, ".go")
			}
		}
	})
	if !visitObjects("", ids, func(i int, o rawObj) {
		if js[ids[i]] {
			keys[ids[i]] = independentExports(o.body)
		} else {
			keys[ids[i]] = goKeys(o.body)
		}
	}) {
		die("kempt: cannot read code for the failed tests")
	}
	for _, change := range changes {
		for _, rule := range watch[change.file] {
			old, next := keys[change.old], keys[change.new]
			changed := next[rule.Key] != "" && next[rule.Key] != old[rule.Key]
			if name, ok := strings.CutPrefix(rule.Key, "node:export:"); ok {
				changed = old == nil || next == nil || old[name] != next[name]
			}
			if changed || rule.Key == "node:module" {
				r.matches[change.commit] = append(r.matches[change.commit], rule)
			}
		}
	}
}

// Retire only requirements satisfied by commits that actually landed.
func (r *retryTests) landed(recs []landRec, g landingGraph) {
	if len(r.pending) == 0 {
		return
	}
	done := map[requiredTest]bool{}
	for _, rec := range recs {
		for _, id := range rec.Orig {
			for _, rule := range slices.Concat(r.pending[g.trees[id]], r.matches[id]) {
				done[rule] = true
			}
		}
	}
	if len(done) == 0 {
		return
	}
	for id, rules := range r.pending {
		keep := slices.DeleteFunc(rules, func(rule requiredTest) bool { return done[rule] })
		if len(keep) == 0 {
			delete(r.pending, id)
		} else {
			r.pending[id] = keep
		}
	}
	r.save()
}

// A task's acceptance tests apply to its submitted revision only.
func (r *retryTests) includePlans(common string, entries []*Obj) {
	plans, err := activePlans(common, time.Now().UnixMilli())
	must(err)
	for _, p := range plans {
		if p.Test == "" {
			continue
		}
		for _, e := range entries {
			if p.Top == str(e, "top") && p.Branch == str(e, "branch") {
				if r.declared == nil {
					r.declared = map[string][]requiredTest{}
				}
				id := str(e, "head")
				r.declared[id] = append(r.declared[id], requiredTest{Name: p.Test, JSON: true})
			}
		}
	}
}

// A past refusal must not invalidate cached checks for unrelated work.
func (r *retryTests) forGraph(g landingGraph) *retryTests {
	if len(r.pending) > 0 {
		r.matchEdits(g)
		if len(r.matches) > 0 {
			return r
		}
		for _, id := range g.trees {
			if len(r.pending[id]) != 0 {
				return r
			}
		}
	}
	if len(r.declared) > 0 {
		return r
	}
	return nil
}

// Keep the project's arguments, including globs. A shell pipeline or a
// custom reporter cannot safely be rewritten as a direct Node invocation.
func nodeTestArgs(cmd string) (string, bool) {
	m := jsre(`^node[ \t]+--test(?:[ \t]+--test-reporter(?:=|[ \t]+)tap)?((?:[ \t]+[-a-zA-Z0-9_=./*?@]+)*)$`).FindStringSubmatch(cmd)
	if m == nil || strings.Contains(m[1], "--test-reporter") {
		return "", false
	}
	return m[1], true
}

// TAP lists the source of failures but omits it for passes. On retry
// ask Node for file-specific results from the same run. Do not append
// flags to arbitrary shell commands.
func (r *retryTests) nodeEvidence(s checkStep) checkStep {
	args, ok := nodeTestArgs(s.cmd)
	if !ok {
		return s
	}
	for _, list := range r.pending {
		for _, rule := range list {
			if !strings.HasPrefix(rule.Key, "node:") {
				continue
			}
			const reporter = `data:text/javascript,import path from "node:path";export default async function*(events){for await(const {type,data:d} of events){if(type==="test:pass"&&d.file)yield "kempt-node "+JSON.stringify({file:path.relative(process.cwd(),d.file),name:d.name,passed:!(d.skip||d.todo)})+"%5Cn"}}`
			s.cmd = "node --test --test-reporter=tap --test-reporter-destination=stdout --test-reporter=" + shQuote(reporter) + " --test-reporter-destination=stdout" + args
			return s
		}
	}
	return s
}

func (r *retryTests) record(tree, step, output string) {
	if r.proof[tree] == nil {
		r.proof[tree] = map[string]bool{}
	}
	passed := r.proof[tree]
	if step != "" {
		passed[step] = true
	}
	for _, line := range strings.Split(output, "\n") {
		if data, ok := strings.CutPrefix(line, "kempt-node "); ok {
			var event struct {
				File, Name string
				Passed     bool
			}
			if json.Unmarshal([]byte(data), &event) == nil && filepath.IsLocal(event.File) {
				key := "node:" + event.File + " / " + event.Name
				if event.Passed {
					passed[key] = true
				} else {
					passed["skip:"+key] = true
				}
			}
		}
		if !strings.Contains(line, `"Action"`) {
			continue
		}
		var event struct{ Action, Package, Test string }
		if json.Unmarshal([]byte(line), &event) == nil && event.Test != "" {
			key := event.Package + "/" + event.Test
			switch event.Action {
			case "pass":
				passed[key] = true
			case "skip", "fail":
				passed[event.Action+":"+key] = true
			}
		}
	}
}

func testPassed(proof map[string]bool, name string) bool {
	return proof[name] && !proof["skip:"+name] && !proof["fail:"+name]
}

func (r *retryTests) missing(tip string, proof map[string]bool, ids []string, graph landingGraph) *requiredTest {
	for _, id := range ids {
		for _, test := range slices.Concat(r.pending[graph.trees[id]], r.matches[id], r.declared[id]) {
			// Exact competing submissions are checked at intake. A new
			// revision may include the rejected commit in its history.
			if test.Conflict != "" {
				continue
			}
			if test.TestBlob != "" {
				if blob, ok := TryGit("rev-parse", "--verify", tip+":"+test.File); !ok || blob != test.TestBlob {
					return &test
				}
			}
			if strings.HasPrefix(test.Key, "node:") {
				key := "node:" + test.Name
				if proof[test.Step] && proof[key] && !proof["skip:"+key] {
					continue
				}
				return &test
			}
			if testPassed(proof, test.Name) {
				continue
			}
			if !test.JSON && proof[test.Step] {
				if body, ok := TryGit("show", tip+":"+test.File); ok {
					f, err := parser.ParseFile(token.NewFileSet(), "", body, parser.SkipObjectResolution)
					if err == nil && slices.ContainsFunc(f.Decls, func(d ast.Decl) bool {
						fn, ok := d.(*ast.FuncDecl)
						return ok && fn.Recv == nil && fn.Name.Name == filepath.Base(test.Name)
					}) {
						continue
					}
				}
			}
			return &test
		}
	}
	return nil
}

// checker runs a project's checks on whatever is checked out, against the main commit it was
// built on: a step that already failed on main passes if it adds no new errors.
type checker struct {
	retry       *retryTests
	check       string
	requirePass bool // combining comparisons needs a passing check, even on a broken main
	steps       []checkStep
	passes      *passBook
	failedTrees map[string]bool   // a later pass on an unstable tree must not be cached
	baselines   map[string]string // "<main commit> <step key>" → that step's output there ("" = passed)
	head        func() string
	ran         bool // a step has run in this folder, and may have changed files in it
	auto        bool // no kempt.check: the check is package.json's, read from the code being checked
}

// discard: a checkout made with -f once a step has run, dropping what the checks changed.
func (c *checker) discard(args ...string) []string {
	if c.ran {
		return append([]string{args[0], "-f"}, args[1:]...)
	}
	return args
}

type checkResult struct {
	nodeTests   map[string]string
	failedStep  string
	jsonTests   bool
	ok          bool
	failed      int      // the step that failed
	output      string   // its output
	failedTests []string // read before truncating long test logs
	steps       []J      // what ran, and how long it took
}

func newChecker(check string, head func() string) *checker {
	c := &checker{check: check, passes: openPasses(), failedTrees: map[string]bool{}, baselines: map[string]string{}, head: head, auto: check == ""}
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

// When callers and a signature land separately, let a configured Go check
// decide on the complete package. Never use a partial check or a baseline
// failure as evidence. An unchecked repo keeps the original warning.
func (c *checker) confirmsGoCalls(base, tip string, issues [][]problem) *checkResult {
	switch c.check {
	case "go test", "go test .", "go test ./...", "go test -run '^$' .", "go test -run '^$' ./...":
	default:
		return nil
	}
	symbols := map[string]bool{}
	for _, ps := range issues {
		for _, p := range ps {
			if !p.compilerCheckable {
				return nil
			}
			symbols[p.name] = true
		}
	}
	if len(symbols) == 0 {
		return nil
	}
	// Restrict the proof to a single package. Other languages, nested
	// modules and ignored source files may be invisible to the compiler.
	files, ok := TryGit("diff", "--name-only", "-z", base, tip)
	if !ok || files == "" {
		return nil
	}
	Git(c.discard("checkout", "-q", "--detach", tip)...)
	// Ask Go which files it will actually compile, including build tags.
	out, err := exec.Command("go", "list", "-f", "{{range .GoFiles}}{{println .}}{{end}}{{range .TestGoFiles}}{{println .}}{{end}}", ".").Output()
	if err != nil {
		return nil
	}
	compiled := lines(string(out))
	for _, f := range names(files) {
		if contains(compiled, f) {
			continue
		}
		// A platform-specific file outside this build is irrelevant
		// only when it cannot define or call any disputed name.
		if filepath.Base(f) != f || !strings.HasSuffix(f, ".go") {
			return nil
		}
		text, ok := TryGit("show", tip+":"+f)
		if !ok {
			return nil
		}
		relevant := false
		scanLang(text, &goLang.scan, func(a, b int) {
			if symbols[text[a:b]] {
				relevant = true
			}
		}, nil)
		if relevant {
			return nil
		}
	}
	tree := Git("rev-parse", tip+"^{tree}")
	step := checkStep{cmd: c.check}
	// Return a real failure to the batch splitter. Dropping callers
	// first can turn one unrelated error into dozens of missing symbols.
	result := c.runUpTo(base, -1)
	if result.ok && (c.failedTrees[tree] || !c.passes.has(tree, step)) {
		return nil
	}
	return &result
}

// runUpTo runs steps 0..last (all of them if last < 0), stopping at the first that fails.
func (c *checker) runUpTo(start string, last int) checkResult {
	res := checkResult{ok: true, failed: -1}
	c.readSteps()
	// A type check can pass when one branch changed timing and the other
	// added a test that assumes the old timing. Let Vitest select affected
	// tests against this exact main, including tests already on main.
	if c.auto && (c.check == "npm run -s typecheck" || c.check == "npm run -s type-check") && isOid(start) {
		if script, ok := npmScript("npm test"); ok && script == "vitest run" {
			c.steps = append(c.steps, checkStep{"vitest run --changed=" + start + " --passWithNoTests --maxWorkers=1", true})
		}
	}
	if len(c.steps) == 0 {
		return res
	}
	tree := Git("rev-parse", "HEAD^{tree}")
	// A remembered pass is skipped only after the last step that must run: the steps before it
	// may build what it runs on. Skipping `npm run build` (passed on this code before) and then
	// running `node dist/test.js` tested whatever build another tree had left in the folder.
	mustRun := -1
	for i, s := range c.steps {
		needProof := c.retry != nil && !c.retry.proof[tree][s.key()]
		if (last < 0 || i <= last) && (needProof || c.failedTrees[tree] || !c.passes.has(tree, s)) {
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
		step := s
		if c.retry != nil {
			step = c.retry.nodeEvidence(s)
		}
		o, ok := step.run()
		secs := float64(time.Since(t).Milliseconds()/100) / 10
		var diagnostics []string
		if !ok && !c.requirePass {
			var unchanged bool
			unchanged, diagnostics = c.addsNothing(start, s, o)
			if unchanged {
				// A mixed command can still prove an individual Go test passed.
				// Keep that evidence separate from a pass for the whole command.
				if c.retry != nil {
					c.retry.record(tree, "", o)
				}
				// Good enough against this main, but it failed: remembered as a pass, the same code
				// would skip the step later, on a main that passes it.
				res.steps = append(res.steps, obj("step", s.cmd, "ok", true, "seconds", secs, "note", "fails on main too, and adds no new errors"))
				continue
			}
		}
		if !ok {
			c.failedTrees[tree] = true
			res.failedStep = s.key()
			res.jsonTests = jsre(`"Action"\s*:\s*"fail"`).MatchString(o)
			res.failedTests = goTestFailures(o)
			if _, supported := nodeTestArgs(s.cmd); supported {
				res.nodeTests = nodeFailures(o)
			}
			for name := range res.nodeTests {
				res.failedTests = append(res.failedTests, name)
			}
			slices.Sort(res.failedTests)
			res.ok, res.failed, res.output = false, i, jsTail(o, 3000)
			if len(res.failedTests) > 0 && len(res.output) < len(o) {
				header := strings.Join(res.failedTests[:min(8, len(res.failedTests))], ", ")
				header = "Failed tests: " + jsTail(header, 700) + "\n"
				res.output = header + jsTail(res.output, 3000-len(header))
			}
			// A worker can inspect the exact failed combination even after
			// other branches land and the leader restores its own files.
			failure := obj("step", s.cmd, "ok", false, "seconds", secs, "tree", tree, "against", start)
			if len(diagnostics) > 0 {
				failure.Set("diagnostics", diagnostics)
				res.output = jsTail(strings.Join(diagnostics, "\n"), 3000)
			}
			res.steps = append(res.steps, failure)
			return res
		}
		if c.retry != nil {
			c.retry.record(tree, s.key(), o)
		}
		if !c.failedTrees[tree] {
			c.passes.add(tree, s)
		}
		res.steps = append(res.steps, obj("step", s.cmd, "ok", true, "seconds", secs))
	}
	return res
}

// addsNothing: the step fails, but it failed on main too and this adds no new errors.
func (c *checker) addsNothing(start string, s checkStep, o string) (bool, []string) {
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
	fresh, ok := newErrors(bl, o)
	return ok && len(fresh) == 0, fresh
}
