package main

// "Passes alone, breaks together": two changes that each work, merge cleanly, and break when
// combined. The common shape: one side removes or renames a function, the other side adds a
// new use of the old name. Git can't see it; this checks for it.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

var codePats = []string{"*.ts", "*.tsx", "*.js", "*.jsx", "*.mjs", "*.cjs", "*.go", "*.py", "*.pyi", "*.rs"}

// sgit: git -C repo ...; its raw output, "" for exit code 1 (grep found nothing), ok=false otherwise.
func sgit(repo string, args ...string) (string, bool) {
	raw, code, _, err := runGit("", append([]string{"-C", repo}, args...), nil)
	if err != nil {
		return "", code == 1
	}
	return raw, true
}

type def struct {
	sig    string
	hasSig bool
	body   string
}

type omap[V any] struct {
	keys []string
	m    map[string]V
}

func newOmap[V any]() *omap[V] { return &omap[V]{m: map[string]V{}} }
func (o *omap[V]) set(k string, v V) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}
func (o *omap[V]) del(k string) {
	if _, ok := o.m[k]; !ok {
		return
	}
	delete(o.m, k)
	for i, x := range o.keys {
		if x == k {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			break
		}
	}
}
func (o *omap[V]) has(k string) bool { _, ok := o.m[k]; return ok }

// defined: names a file defines, with a one-line signature for functions/methods.
func defined(text string, ok bool, file string) *omap[def] {
	out := newOmap[def]()
	if !ok {
		return out
	}
	pieces := splitCode(text, file)
	if pieces == nil {
		return out
	}
	keyRe, lg := jsre(`^(?:function\*?|class|var|type|interface|enum|m):(?:get |set )?([\w$#]+)`), langOf(file)
	if lg != nil {
		keyRe = lg.defName
	}
	skipRe, sigRe, sp := jsre(`^\s*(\/\/|\*|\/\*|@)`), jsre(`\(([^)]*)\)`), jsre(`\s+`)
	add := func(p *piece) {
		m := match(keyRe, p.key)
		if m == nil {
			return
		}
		body := p.text
		if p.kids != nil {
			body = p.head
		}
		code := ""
		for _, l := range strings.Split(body, "\n") {
			if jsTrim(l) != "" && !skipRe.MatchString(l) {
				code = l
				break
			}
		}
		d := def{body: body}
		if lg != nil { // the parameters are the brackets after the name (a Go method's receiver comes first)
			if i := wordIndexes(code, m[1]); len(i) > 0 {
				code = code[i[0]:]
			}
		}
		if g := match(sigRe, code); g != nil {
			d.sig, d.hasSig = jsTrim(sp.ReplaceAllString(g[1], " ")), true
		}
		out.set(m[1], d)
	}
	for _, p := range pieces {
		add(p)
		for _, k := range p.kids {
			add(k)
		}
	}
	return out
}

func changedFiles(repo, a, b string) []string {
	s, _ := sgit(repo, "diff", "--name-only", a, b)
	var out []string
	re := jsre(codeFile)
	for _, f := range strings.Split(s, "\n") {
		if re.MatchString(f) || langOf(f) != nil {
			out = append(out, f)
		}
	}
	return out
}
func addedLines(repo, a, b string) []string {
	s, _ := sgit(repo, append([]string{"diff", "-U0", a, b, "--"}, codePats...)...)
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") {
			out = append(out, l[1:])
		}
	}
	return out
}

// jsReplacement: what JavaScript's String.replace puts in for a replacement string ($$ is $).
func jsReplacement(y string) string { return strings.ReplaceAll(y, "$$", "$") }

// replaceWords: every whole-word `x` in t becomes y; with call, only where `x` is followed by
// optional space and ( or < (call) or ( only (callParen).
func replaceNamed(t, x, y string, follow string) string {
	var b strings.Builder
	last := 0
	for i := 0; ; {
		k := strings.Index(t[i:], x)
		if k < 0 || x == "" {
			break
		}
		a := i + k
		e := a + len(x)
		ok := !wordAt(t, a-1)
		if ok {
			if follow == "" {
				ok = !wordAt(t, e)
			} else {
				j := e
				for j < len(t) && isSpaceAt(t, j) {
					_, w := decodeAt(t, j)
					j += w
				}
				ok = j < len(t) && strings.IndexByte(follow, t[j]) >= 0
			}
		}
		if ok {
			b.WriteString(t[last:a])
			b.WriteString(jsReplacement(y))
			last = e
			i = e
		} else {
			i = a + 1
		}
	}
	b.WriteString(t[last:])
	return b.String()
}
func decodeAt(t string, j int) (rune, int) {
	if t[j] < 128 {
		return rune(t[j]), 1
	}
	r := []rune(t[j:min(len(t), j+4)])
	if len(r) == 0 {
		return 0, 1
	}
	return r[0], len(string(r[0]))
}

// stripStrings: l.replace(/\/\/.*$/, ”).replace(/(['"`])(?:\\.|(?!\1).)*\1/g, '""'),
// written out by hand (Go's regexes have no backreferences), backtracking as JavaScript does.
func stripStrings(l string) string {
	l = jsre(`\/\/.*$`).ReplaceAllString(l, "")
	term := func(i int) bool {
		return l[i] == '\n' || l[i] == '\r' || strings.HasPrefix(l[i:], "\u2028") || strings.HasPrefix(l[i:], "\u2029")
	}
	var b strings.Builder
	for i := 0; i < len(l); {
		q := l[i]
		if q == '\'' || q == '"' || q == '`' {
			fail := map[int]bool{}
			var rep func(p int) (int, bool)
			rep = func(p int) (int, bool) {
				if fail[p] {
					return 0, false
				}
				if p < len(l) && l[p] == '\\' && p+1 < len(l) && !term(p+1) {
					if e, ok := rep(p + 2); ok {
						return e, true
					}
				}
				if p < len(l) && l[p] != q && !term(p) {
					if e, ok := rep(p + 1); ok {
						return e, true
					}
				}
				if p < len(l) && l[p] == q {
					return p + 1, true
				}
				fail[p] = true
				return 0, false
			}
			if e, ok := rep(i + 1); ok {
				b.WriteString(`""`)
				i = e
				continue
			}
		}
		b.WriteByte(l[i])
		i++
	}
	return b.String()
}

type shape struct {
	removed *omap[bool]
	resig   *omap[[2]string]
	edited  map[string]bool
	renamed *omap[string]
}

// shapeChanges: what one side removed and what it changed the shape of, between from and to.
func shapeChanges(repo, from, to string) shape {
	s := shape{newOmap[bool](), newOmap[[2]string](), map[string]bool{}, newOmap[string]()}
	sp := jsre(`\s+`)
	flat := func(t string) string { return sp.ReplaceAllString(t, "") }
	for _, f := range changedFiles(repo, from, to) {
		bt, bok := sgit(repo, "show", from+":"+f)
		at, aok := sgit(repo, "show", to+":"+f)
		before, after := defined(bt, bok, f), defined(at, aok, f)
		var gone, fresh []string
		for _, n := range before.keys {
			if !after.has(n) {
				gone = append(gone, n)
			}
		}
		for _, n := range after.keys {
			if !before.has(n) {
				fresh = append(fresh, n)
			}
		}
		same := func(x, y string) bool {
			b := before.m[x].body
			want := flat(after.m[y].body)
			return flat(replaceNamed(b, x, y, "")) == want || flat(replaceNamed(b, x, y, "(<")) == want
		}
		for _, x := range gone {
			for _, y := range fresh {
				if same(x, y) {
					s.renamed.set(x, y)
					break
				}
			}
		}
		for _, name := range before.keys {
			d := before.m[name]
			a, ok := after.m[name]
			if !ok {
				s.removed.set(name, true)
				continue
			}
			if a.body != d.body {
				s.edited[name] = true
			}
			if d.hasSig && a.hasSig && d.sig != a.sig {
				s.resig.set(name, [2]string{d.sig, a.sig})
			}
		}
	}
	for _, name := range append([]string{}, s.removed.keys...) {
		if utf16Len(name) < 3 {
			s.removed.del(name)
		}
	}
	if len(s.removed.keys) > 0 {
		args := []string{"grep", "-h", "-o", "-w", "-F"}
		for _, n := range s.removed.keys {
			args = append(args, "-e", n)
		}
		hits, _ := sgit(repo, append(args, to)...)
		for _, h := range strings.Split(hits, "\n") {
			s.removed.del(h[strings.Index(h, ":")+1:])
		}
	}
	for _, name := range append([]string{}, s.resig.keys...) {
		n := strings.Replace(name, "$", "[$]", 1)
		const sp = "[[:space:]]"
		pat := "(function[*]?|class|const|let|var)" + sp + "+" + n + "([^A-Za-z0-9_$]|$)|^" + sp + "+((async|static|get|set)" + sp + "+)*" + n + sp + "*[(<]" +
			"|^func" + sp + "*(\\([^)]*\\))?" + sp + "*" + n + sp + "*[([]|(def|fn)" + sp + "+" + n + sp + "*[(<[]"
		defs, _ := sgit(repo, "grep", "-c", "-E", pat, to, "--", "*.ts", "*.tsx", "*.js", "*.jsx", "*.mjs", "*.go", "*.py", "*.pyi", "*.rs")
		count := 0
		for _, l := range strings.Split(defs, "\n") {
			parts := strings.Split(l, ":")
			if v, err := strconv.Atoi(jsTrim(parts[len(parts)-1])); err == nil {
				count += v
			}
		}
		if count > 1 {
			s.resig.del(name)
		}
	}
	return s
}
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func uses(lines []string, name string, call bool) bool {
	esc := strings.Replace(name, "$", `\$`, 1)
	var re string
	if call {
		re = `(^|[^\w$])` + esc + `\s*\(`
	} else {
		re = `(^|[^\w$])` + esc + `([^\w$]|$)`
	}
	r := jsre(re)
	for _, l := range lines {
		if r.MatchString(stripStrings(l)) {
			return true
		}
	}
	return false
}

const defRe = `(?m)^-\s*(export\s+)?(default\s+)?(async\s+)?(function|class|const|let|var|type|interface|enum)\b|^-\s+(static\s+|async\s+|get\s+|set\s+|private\s+|public\s+|protected\s+)*[\w$#]+\s*\(.*\)\s*(:[^=]*)?\{` +
	`|^-\s*(func|def|async\s+def)\s|^-\s*(pub(\([^)]*\))?\s+)?(const\s+|async\s+|unsafe\s+)*(fn|struct|enum|trait|static|mod)\s` + // Go, Python, Rust
	`|^-\t[A-Z]\w*\s` // a Go struct field or interface method others can use

func touchesDefs(repo, a, b string) bool {
	touchedMu.Lock()
	v, ok := touched[repo+"\x00"+a+"\x00"+b]
	touchedMu.Unlock()
	if ok {
		return v
	}
	s, _ := sgit(repo, append([]string{"diff", "-U0", "--no-color", a, b, "--"}, codePats...)...)
	return touchesIn(s)
}

// touchesDefsAll: answer touchesDefs for many pairs of commits at once, in one git process
// (diff-tree --stdin reads "commit parent" lines and answers each in turn; --always gives every
// line its header, even with no diff). Without rename detection a renamed file shows all its old
// lines as removed: a superset of what git diff shows, and touchesDefs only decides whether to
// look closer. With the diff algorithm git diff would use. If anything doesn't add up, it asks
// pair by pair as before.
var (
	touched   = map[string]bool{}
	touchedMu sync.Mutex
	algMu     sync.Mutex
	algOf     = map[string]string{} // diff.algorithm per repo, asked once
)

// The diff algorithm git diff would use here ("" for git's default).
func diffAlgorithm(repo string) string {
	algMu.Lock()
	defer algMu.Unlock()
	a, ok := algOf[repo]
	if !ok {
		s, _ := sgit(repo, "config", "diff.algorithm")
		a = strings.TrimSpace(s)
		algOf[repo] = a
	}
	return a
}

// touchesDefsAll splits the pairs among a few git processes side by side (a 24-pair batch on a
// 10,000-line file is about 80 ms of diffing in one process).
func touchesDefsAll(repo string, pairs [][2]string) {
	if len(pairs) == 0 {
		return
	}
	alg := diffAlgorithm(repo)
	k := min(runtime.NumCPU(), (len(pairs)+3)/4) // a process costs about a millisecond: give each a few pairs
	got := make([]bool, len(pairs))
	each(k, func(c int) {
		lo, hi := c*len(pairs)/k, (c+1)*len(pairs)/k
		touchesChunk(repo, alg, pairs[lo:hi], got[lo:hi])
	})
	touchedMu.Lock()
	for i, p := range pairs {
		touched[repo+"\x00"+p[0]+"\x00"+p[1]] = got[i]
	}
	touchedMu.Unlock()
}

func touchesChunk(repo, alg string, pairs [][2]string, got []bool) {
	var in strings.Builder
	for _, p := range pairs {
		in.WriteString(p[1] + " " + p[0] + "\n")
	}
	args := []string{"-C", repo, "diff-tree", "--stdin", "--always", "-p", "-U0", "--no-color"}
	if alg != "" {
		args = append(args, "--diff-algorithm="+alg)
	}
	cmd := exec.Command(gitBin(), append(append(args, "--"), codePats...)...)
	cmd.Stdin = strings.NewReader(in.String())
	done := traced("git diff-tree --stdin", itoa(len(pairs)))
	out, err := cmd.Output()
	done()
	var parts []string // each pair's diff, in order
	if err == nil {
		var cur *strings.Builder
		for _, l := range strings.SplitAfter(string(out), "\n") {
			if t := strings.TrimSuffix(l, "\n"); (len(t) == 40 || len(t) == 64) && isHex(t) { // a header: diff lines never are bare ids
				parts = append(parts, "")
				cur = &strings.Builder{}
				continue
			}
			if cur != nil {
				cur.WriteString(l)
				parts[len(parts)-1] = cur.String()
			}
		}
	}
	if len(parts) == len(pairs) {
		for i := range pairs {
			got[i] = touchesIn(parts[i])
		}
	} else {
		each(len(pairs), func(i int) {
			s, _ := sgit(repo, append([]string{"diff", "-U0", "--no-color", pairs[i][0], pairs[i][1], "--"}, codePats...)...)
			got[i] = touchesIn(s)
		})
	}
}

func touchesIn(s string) bool {
	var minus []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---") {
			minus = append(minus, l)
		}
	}
	return jsre(defRe).MatchString(strings.Join(minus, "\n"))
}

type fix struct {
	from, to, in string
	calls        bool
}
type problem struct {
	kind, name, detail string
	fix                *fix
}

func (p problem) json() *Obj {
	o := obj("kind", p.kind, "name", p.name, "detail", p.detail)
	if p.fix != nil {
		f := obj("from", p.fix.from, "to", p.fix.to, "in", p.fix.in)
		if p.fix.calls {
			f.Set("calls", true)
		}
		o.Set("fix", f)
	}
	return o
}

// breaksTogether: base is where my branch started, mine my branch tip, main what I'm landing onto.
func breaksTogether(repo, base, mine, main string) []problem {
	var problems []problem
	if !touchesDefs(repo, base, mine) && !touchesDefs(repo, base, main) {
		return problems
	}
	theirs, ours := shapeChanges(repo, base, main), shapeChanges(repo, base, mine)
	myNew, theirNew := addedLines(repo, base, mine), addedLines(repo, base, main)
	bt := func(s string) string { return "`" + s + "`" }
	for _, n := range theirs.removed.keys {
		if uses(myNew, n, false) && !(ours.edited[n] && theirs.renamed.has(n)) {
			if ours.edited[n] {
				problems = append(problems, problem{"edited what main deleted", n, "main deleted " + bt(n) + ", which your branch still has and changed; decide whether it should come back", nil})
			} else {
				p := problem{"uses removed name", n, "main removed or renamed " + bt(n) + ", and your new code still uses it", nil}
				if theirs.renamed.has(n) {
					p.fix = &fix{n, theirs.renamed.m[n], "mine", false}
				}
				problems = append(problems, p)
			}
		}
	}
	for _, n := range ours.removed.keys {
		if uses(theirNew, n, false) {
			p := problem{"uses removed name", n, "you removed or renamed " + bt(n) + ", and new code on main still uses it", nil}
			if ours.renamed.has(n) {
				p.fix = &fix{n, ours.renamed.m[n], "main", false}
			}
			problems = append(problems, p)
		}
	}
	named := map[string]bool{}
	for _, p := range problems {
		named[p.name] = true
	}
	for _, x := range theirs.renamed.keys {
		y := theirs.renamed.m[x]
		if !named[x] && uses(myNew, x, true) {
			problems = append(problems, problem{"uses removed name", x, "main renamed " + bt(x) + " to " + bt(y) + ", and your new code still calls " + bt(x), &fix{x, y, "mine", true}})
		}
	}
	for _, x := range ours.renamed.keys {
		y := ours.renamed.m[x]
		if !named[x] && uses(theirNew, x, true) {
			problems = append(problems, problem{"uses removed name", x, "you renamed " + bt(x) + " to " + bt(y) + ", and new code on main still calls " + bt(x), &fix{x, y, "main", true}})
		}
	}
	for _, n := range theirs.resig.keys {
		w := theirs.resig.m[n]
		if uses(myNew, n, true) && !ours.resig.has(n) {
			problems = append(problems, problem{"changed signature", n, "main changed " + bt(n+"("+w[0]+")") + " to " + bt(n+"("+w[1]+")") + "; check your new calls to it", nil})
		}
	}
	for _, n := range ours.resig.keys {
		w := ours.resig.m[n]
		if uses(theirNew, n, true) && !theirs.resig.has(n) {
			problems = append(problems, problem{"changed signature", n, "you changed " + bt(n+"("+w[0]+")") + " to " + bt(n+"("+w[1]+")") + "; new code on main calls it", nil})
		}
	}
	return problems
}

// newFileClash: why moving this folder from base up to main would leave a new file that isn't
// committed yet calling a name main renamed or removed meanwhile, or "". sync and land only ask
// for tracked edits to be committed, so a new file rode along: once committed on top of main,
// its own base already had the rename and the landing check had nothing to compare (7 Dec 2026).
// next: what to run once the file is committed ("land", or "run kempt sync" after a landing).
func newFileClash(repo, base, main, next string) string {
	if base == main {
		return ""
	}
	out, _ := sgit(repo, append([]string{"ls-files", "-z", "--others", "--exclude-standard", "--"}, codePats...)...)
	files := names(out)
	where := map[string]string{} // a file a landing set aside for its checks: read it where it is now
	if r := repoOf(repo); r != nil {
		for f, at := range asideNow(r.gitDir) {
			if matchesCode(f) {
				files = append(files, f)
				where[f] = at
			}
		}
	}
	if len(files) == 0 || !touchesDefs(repo, base, main) {
		return ""
	}
	theirs := shapeChanges(repo, base, main)
	for _, f := range files {
		at := where[f]
		if at == "" {
			at = filepath.Join(repo, f)
		}
		b, err := os.ReadFile(at)
		if err != nil {
			continue
		}
		lines := strings.Split(string(b), "\n")
		for _, n := range theirs.removed.keys {
			if !uses(lines, n, false) {
				continue
			}
			what, then := "removed `"+n+"`", "kempt shows what to fix"
			if theirs.renamed.has(n) {
				what, then = "renamed `"+n+"` to `"+theirs.renamed.m[n]+"`", "kempt carries the rename into it"
			}
			return "your new file " + f + " isn't committed yet and uses `" + n + "`, but main " + what + " since your branch left it. " +
				"Commit it first (git add " + f + " && git commit -m \"...\"), then " + next + ": " + then
		}
	}
	return ""
}

// landedClash: newFileClash for a folder about to follow main once its commits (queued) landed.
// A change landed in the same batch may have renamed what a file not committed yet uses; the
// folder then stays on its commits, and kempt sync (dropping the ones already on main) carries it.
func landedClash(top, queued, mainTip string) string {
	base, ok := sgit(top, "merge-base", queued, mainTip)
	if !ok || strings.TrimSpace(base) == "" {
		return ""
	}
	return newFileClash(top, strings.TrimSpace(base), mainTip, "run kempt sync")
}

// carryRenames: carry exact renames into the other side's new code, in the working tree.
// Returns how many lines changed.
func carryRenames(repo, base, mainTip string, fixes []*fix) int {
	changed := 0
	for _, fx := range fixes {
		rng := []string{mainTip, "HEAD"}
		if fx.in == "main" {
			rng = []string{base, mainTip}
		}
		file := ""
		added := newOmap[map[string]bool]()
		d, _ := sgit(repo, append([]string{"diff", "-U0", "--no-color"}, rng...)...)
		for _, l := range strings.Split(d, "\n") {
			if strings.HasPrefix(l, "+++ ") {
				file = diffName(l, "b/")
				continue
			}
			if file != "" && strings.HasPrefix(l, "+") && hasWord(l, fx.from) {
				if !added.has(file) {
					added.set(file, map[string]bool{})
				}
				added.m[file][l[1:]] = true
			}
		}
		for _, f := range added.keys {
			lines := added.m[f]
			path := repo + "/" + f
			b, err := os.ReadFile(path)
			if err != nil {
				continue // (the check afterwards says what's still wrong)
			}
			text := string(b)
			ls := strings.Split(text, "\n")
			for i, l := range ls {
				if lines[l] {
					changed++
					if fx.calls {
						ls[i] = replaceNamed(l, fx.from, fx.to, "(")
					} else {
						ls[i] = replaceNamed(l, fx.from, fx.to, "")
					}
				}
			}
			if out := strings.Join(ls, "\n"); out != text {
				_ = os.WriteFile(filepath.Clean(path), []byte(out), 0o644)
			}
		}
	}
	return changed
}

// matchesCode: the file is one codePats names.
func matchesCode(f string) bool {
	for _, p := range codePats {
		if ok, _ := filepath.Match(p, filepath.Base(f)); ok {
			return true
		}
	}
	return false
}
