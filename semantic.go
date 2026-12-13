package main

// "Passes alone, breaks together": two changes that each work, merge cleanly, and break when
// combined. The common shape: one side removes or renames a function, the other side adds a
// new use of the old name. Git can't see it; this checks for it.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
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
		// The arguments to a Go initializer such as regexp.MustCompile
		// belong to the factory, not to the variable it initializes.
		if lg == goLang && strings.HasPrefix(p.key, "var:") && !jsre(`^\w+\s*(?:=\s*)?func\s*\(`).MatchString(code) {
			code = ""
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
	return addedFromPatch(s)
}

func addedFromPatch(s string) []string {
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

// Most files in consecutive versions of a stack have identical contents.
// Share read-only definitions for one landing. The path selects the parser.
type definitionCache struct {
	inputs map[[2]string]shapeInput
	mu     sync.Mutex
	files  map[[2]string]*omap[def]
	bytes  int
}

func (c *definitionCache) lookup(file string, obj rawObj) *omap[def] {
	if c == nil || obj.typ != "blob" {
		return defined(obj.body, obj.typ == "blob", file)
	}
	key := [2]string{file, obj.body}
	c.mu.Lock()
	hit := c.files[key]
	c.mu.Unlock()
	if hit != nil {
		return hit
	}
	defs := defined(obj.body, true, file)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bytes+len(obj.body) <= 16<<20 && len(c.files) < 4096 && c.files[key] == nil {
		if c.files == nil {
			c.files = make(map[[2]string]*omap[def])
		}
		c.files[key] = defs
		c.bytes += len(obj.body)
	}
	return defs
}

// One raw diff lists both blob IDs for every changed path. Many
// prefixes of a batch share the same blobs. Read each only once.
// Leave deletions (possible renames) and unusual entries to Git diff.
type shapeInput struct {
	files []string
	blobs []rawObj
}

func (c *definitionCache) prefetch(pairs [][2]string) {
	c.inputs = nil
	if len(pairs) < 8 {
		return
	}
	var stdin strings.Builder
	for _, p := range pairs {
		stdin.WriteString(p[1] + " " + p[0] + "\n")
	}
	cmd := exec.Command(gitBin(), "diff-tree", "--stdin", "--always", "--raw", "--no-abbrev", "-r", "-z", "--no-renames")
	cmd.Stdin = strings.NewReader(stdin.String())
	defer traced("git diff-tree --raw", itoa(len(pairs)))()
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return
	}
	const limit = 12 << 20
	out, readErr := io.ReadAll(io.LimitReader(pipe, limit))
	pipe.Close()
	if cmd.Wait() != nil || readErr != nil || len(out) == limit {
		return
	}
	records := names(string(out))
	var specs []string
	index := map[string]int{}
	var refs []int
	inputs := make(map[[2]string]shapeInput, len(pairs))
	for _, p := range pairs {
		if len(records) == 0 || records[0] != p[1] {
			return
		}
		records = records[1:]
		var input shapeInput
		for len(records) > 0 && strings.HasPrefix(records[0], ":") {
			if len(records) < 2 {
				return
			}
			fields, file := strings.Fields(records[0]), records[1]
			records = records[2:]
			if len(fields) != 5 {
				return
			}
			if fields[4] != "A" && fields[4] != "M" || strings.ContainsAny(file, "\r\n\t\"\\") {
				return
			}
			if !jsre(codeFile).MatchString(file) && langOf(file) == nil {
				continue
			}
			input.files = append(input.files, file)
			for _, id := range fields[2:4] {
				if !isOid(id) {
					return
				}
				if strings.Trim(id, "0") == "" {
					refs = append(refs, -1)
					continue
				}
				n, ok := index[id]
				if !ok {
					n = len(specs)
					index[id] = n
					specs = append(specs, id)
				}
				refs = append(refs, n)
			}
		}
		inputs[p] = input
	}
	if len(records) != 0 || len(specs) == 0 || len(specs) > 4096 || len(refs) > 100000 {
		return
	}
	budget := 16 << 20
	blobs := smallObjects(specs, "blob", &budget)
	if len(blobs) != len(specs) {
		return
	}
	for _, p := range pairs {
		input := inputs[p]
		input.blobs = make([]rawObj, 2*len(input.files))
		for i := range input.blobs {
			if refs[i] >= 0 {
				input.blobs[i] = blobs[refs[i]]
			}
		}
		refs = refs[len(input.blobs):]
		inputs[p] = input
	}
	c.inputs = inputs
}

// shapeChanges: what one side removed and what it changed the shape of, between from and to.
func shapeChanges(repo, from, to string, cache *definitionCache) shape {
	s := shape{newOmap[bool](), newOmap[[2]string](), map[string]bool{}, newOmap[string]()}
	sp := jsre(`\s+`)
	flat := func(t string) string { return sp.ReplaceAllString(t, "") }
	var input shapeInput
	var loaded bool
	if cache != nil && repo == "." {
		input, loaded = cache.inputs[[2]string{from, to}]
	}
	var specs []string
	if !loaded {
		input.files = changedFiles(repo, from, to)
		for _, f := range input.files {
			specs = append(specs, from+":"+f, to+":"+f)
		}
		input.blobs = rawObjects(repo, specs)
	}
	files, blobs := input.files, input.blobs
	for i, f := range files {
		b, a := blobs[2*i], blobs[2*i+1]
		if b.typ == "" && a.typ == "" {
			// The batch reader failed. A changed file should exist on at least one side.
			b.body, _ = sgit(repo, "show", from+":"+f)
			a.body, _ = sgit(repo, "show", to+":"+f)
			b.typ, a.typ = "blob", "blob"
		}
		before, after := cache.lookup(f, b), cache.lookup(f, a)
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
	return s
}

// Only look for ambiguous definitions when the other side actually calls the name.
func ambiguousDef(repo, to, name string) bool {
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
	return count > 1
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

type touchedCode struct {
	removed bool
	python  map[string]map[string]string // file -> local name -> source
}

func touchesDefs(repo, a, b string) touchedCode {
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
	touched   = map[string]touchedCode{}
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
	// Diagnostic probes often rebuild a different prefix around the
	// same branch commits. Their original diffs don't change.
	var fresh [][2]string
	touchedMu.Lock()
	for _, p := range pairs {
		if _, ok := touched[repo+"\x00"+p[0]+"\x00"+p[1]]; !ok {
			fresh = append(fresh, p)
		}
	}
	touchedMu.Unlock()
	pairs = fresh
	if len(pairs) == 0 {
		return
	}
	alg := diffAlgorithm(repo)
	k := min(runtime.NumCPU(), (len(pairs)+3)/4) // a process costs about a millisecond: give each a few pairs
	got := make([]touchedCode, len(pairs))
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

func touchesChunk(repo, alg string, pairs [][2]string, got []touchedCode) {
	parts := pairDiffs(repo, alg, pairs)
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

func pairDiffs(repo, alg string, pairs [][2]string, flags ...string) []string {
	var in strings.Builder
	for _, p := range pairs {
		in.WriteString(p[1] + " " + p[0] + "\n")
	}
	args := []string{"-C", repo, "diff-tree", "--stdin", "--always", "-p", "-U0", "--no-color"}
	args = append(args, flags...)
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
	return parts
}

func touchesIn(s string) touchedCode {
	var result touchedCode
	var file string
	var added strings.Builder
	flush := func() {
		if added.Len() != 0 {
			if result.python == nil {
				result.python = map[string]map[string]string{}
			}
			result.python[file] = pythonBindings(added.String())
			added.Reset()
		}
	}
	var minus []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "+++ ") {
			flush()
			file = strings.TrimSuffix(l[4:], "\t")
			if strings.HasPrefix(file, "\"") {
				file, _ = strconv.Unquote(file)
			}
			file = strings.TrimPrefix(file, "b/")
			if langOf(file) != pyLang {
				file = ""
			}
		} else if file != "" && strings.HasPrefix(l, "+") {
			added.WriteString(l[1:])
			added.WriteByte('\n')
		}
		if strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---") {
			minus = append(minus, l)
		}
	}
	flush()
	result.removed = jsre(defRe).MatchString(strings.Join(minus, "\n"))
	return result
}

type fix struct {
	from, to, in string
	calls        bool
}
type problem struct {
	kind, name, detail string
	fix                *fix
	compilerCheckable  bool
}

// A compiler cannot spot swapped arguments of the same type. Only
// consider an extra trailing parameter, including Go's grouped names.
func appendedParam(w [2]string) bool {
	old, current := w[0], w[1]
	if old == "" {
		return current != "" && !strings.ContainsAny(current, ",()")
	}
	if strings.HasPrefix(current, old+", ") {
		return true
	}
	at := strings.LastIndexByte(old, ' ')
	if at < 0 || !strings.HasPrefix(current, old[:at]+", ") {
		return false
	}
	name, typ, ok := strings.Cut(current[at+2:], " ")
	return ok && typ == old[at+1:] && jsre(`^[a-zA-Z_]\w*$`).MatchString(name)
}

// A successful compile also rules out the old call when the last
// parameter disappeared or changed between a value and a slice of it.
// Expand grouped names before comparing the unchanged prefix.
func goCallChange(w [2]string) bool {
	if strings.Contains(w[0]+w[1], "...") {
		return false
	}
	if appendedParam(w) || appendedParam([2]string{w[1], w[0]}) {
		return true
	}
	params := func(sig string) []string {
		args := strings.Split(sig, ",")
		typ := ""
		for i := len(args) - 1; i >= 0; i-- {
			fields := strings.Fields(args[i])
			if len(fields) == 2 {
				typ = fields[1]
			}
			if len(fields) < 1 || len(fields) > 2 || typ == "" {
				return nil
			}
			args[i] = fields[0] + " " + typ
		}
		return args
	}
	a, b := params(w[0]), params(w[1])
	n := len(a) - 1
	if n < 0 || len(a) != len(b) || !slices.Equal(a[:n], b[:n]) {
		return false
	}
	_, x, _ := strings.Cut(a[n], " ")
	_, y, _ := strings.Cut(b[n], " ")
	return "[]"+x == y || "[]"+y == x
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
	return (*definitionCache)(nil).compare(repo, base, mine, main)
}

func (cache *definitionCache) compare(repo, base, mine, main string) []problem {
	var problems []problem
	myChanges, theirChanges := touchesDefs(repo, base, mine), touchesDefs(repo, base, main)
	// Git can combine edits on separate lines even when one import
	// shadows another. Confirm a possible collision in the complete files.
	for file, names := range myChanges.python {
		if conflictingBinding(nil, names, theirChanges.python[file]) == "" {
			continue
		}
		old, _ := sgit(repo, "show", base+":"+file)
		a, okA := sgit(repo, "show", mine+":"+file)
		b, okB := sgit(repo, "show", main+":"+file)
		if okA && okB {
			if name := pythonImportClash(old, a, b); name != "" {
				problems = append(problems, problem{"conflicting import", name, "both changes give " + name + " different meanings in " + file, nil, false})
			}
		}
	}
	if !myChanges.removed && !theirChanges.removed {
		return problems
	}
	theirs, ours := shapeChanges(repo, base, main, cache), shapeChanges(repo, base, mine, cache)
	newUses := func(side shape, tip string) []string {
		if len(side.removed.keys)+len(side.resig.keys)+len(side.renamed.keys) == 0 {
			return nil
		}
		return addedLines(repo, base, tip)
	}
	myNew, theirNew := newUses(theirs, mine), newUses(ours, main)
	bt := func(s string) string { return "`" + s + "`" }
	for _, n := range theirs.removed.keys {
		if uses(myNew, n, false) && !(ours.edited[n] && theirs.renamed.has(n)) {
			if ours.edited[n] {
				problems = append(problems, problem{"edited what main deleted", n, "main deleted " + bt(n) + ", which your branch still has and changed; decide whether it should come back", nil, false})
			} else {
				p := problem{"uses removed name", n, "main removed or renamed " + bt(n) + ", and your new code still uses it", nil, false}
				if theirs.renamed.has(n) {
					p.fix = &fix{n, theirs.renamed.m[n], "mine", false}
				}
				problems = append(problems, p)
			}
		}
	}
	for _, n := range ours.removed.keys {
		if uses(theirNew, n, false) {
			p := problem{"uses removed name", n, "you removed or renamed " + bt(n) + ", and new code on main still uses it", nil, false}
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
			problems = append(problems, problem{"uses removed name", x, "main renamed " + bt(x) + " to " + bt(y) + ", and your new code still calls " + bt(x), &fix{x, y, "mine", true}, false})
		}
	}
	for _, x := range ours.renamed.keys {
		y := ours.renamed.m[x]
		if !named[x] && uses(theirNew, x, true) {
			problems = append(problems, problem{"uses removed name", x, "you renamed " + bt(x) + " to " + bt(y) + ", and new code on main still calls " + bt(x), &fix{x, y, "main", true}, false})
		}
	}
	for _, n := range theirs.resig.keys {
		w := theirs.resig.m[n]
		if uses(myNew, n, true) && !ours.resig.has(n) && !ambiguousDef(repo, main, n) {
			problems = append(problems, problem{"changed signature", n, "main changed " + bt(n+"("+w[0]+")") + " to " + bt(n+"("+w[1]+")") + "; check your new calls to it", nil, goCallChange(w)})
		}
	}
	for _, n := range ours.resig.keys {
		w := ours.resig.m[n]
		if uses(theirNew, n, true) && !theirs.resig.has(n) && !ambiguousDef(repo, mine, n) {
			problems = append(problems, problem{"changed signature", n, "you changed " + bt(n+"("+w[0]+")") + " to " + bt(n+"("+w[1]+")") + "; new code on main calls it", nil, goCallChange(w)})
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
	if len(files) == 0 || !touchesDefs(repo, base, main).removed {
		return ""
	}
	theirs := shapeChanges(repo, base, main, nil)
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

const providerPattern = `^\s*(?:export\s+)?(?:async\s+)?(?:def|func|function|fn|const|let|var|type)\s+([A-Za-z_]\w*)\b`

func definedName(line string, decl *regexp.Regexp) string {
	if len(line) > 0 && (line[0] == '+' || line[0] == ' ') {
		if hit := match(decl, line[1:]); hit != nil {
			return hit[1]
		}
	}
	return ""
}

func namesDefinition(patch string, names map[string]bool) string {
	decl := jsre(providerPattern)
	for _, line := range strings.Split(patch, "\n") {
		if name := definedName(line, decl); names[name] {
			return name
		}
	}
	return ""
}

// A line number can distinguish two edits to the same file. Only
// consider commits in the failed batch, even for a file with a long history.
func diagnosticBranch(on []onEntry, output string) string {
	if len(on) == 0 {
		return ""
	}
	if m := match(jsre(`(?m)^(?:\./)?([\w./-]+):([1-9]\d*):`), output); m != nil && filepath.IsLocal(m[1]) {
		span := on[0].from + ".." + on[len(on)-1].to
		if line, ok := TryGit("blame", "--porcelain", "-L", m[2]+",+1", span, "--", m[1]); ok {
			id, _, _ := strings.Cut(line, " ")
			for _, x := range on {
				if id == x.to && x.from != x.to {
					return str(x.e, "branch")
				}
			}
		}
	}
	// Without a line number, look for one author across all named files.
	paths := map[string]bool{}
	for _, token := range jsre(`[\w./-]+`).FindAllString(output, -1) {
		paths[strings.TrimPrefix(token, "./")] = true
	}
	var in strings.Builder
	for _, x := range on {
		in.WriteString(x.to + " " + x.from + "\n")
	}
	cmd := exec.Command(gitBin(), "diff-tree", "--stdin", "--always", "--name-only", "--no-renames", "-r", "-z")
	cmd.Stdin = strings.NewReader(in.String())
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	i, branch := -1, ""
	for _, file := range names(string(out)) {
		if isOid(file) {
			i++
			if i >= len(on) || file != on[i].to {
				return ""
			}
		} else if i >= 0 && paths[file] {
			owner := str(on[i].e, "branch")
			if branch != "" && branch != owner {
				return ""
			}
			branch = owner
		}
	}
	if i+1 != len(on) {
		return ""
	}
	return branch
}

// A diagnostic suggests a split, never a verdict. Test the rest
// together first so callers keep their providers.
func namedSplit(on []onEntry, entries []*Obj, output string) ([]*Obj, int) {
	half := len(entries) / 2
	if len(entries) < 3 || output == "" {
		return entries, half
	}
	branch := diagnosticBranch(on, output)
	if branch == "" {
		// A stack trace can quote the whole test, including its helpers.
		if msg := match(jsre(`(?m)^\w*Error:[ \t]+(.+)$`), output); msg != nil {
			output = msg[1]
		}
		names := map[string]bool{}
		for _, name := range jsre(`\b[A-Za-z_]\w{2,}\b`).FindAllString(output, -1) {
			names[name] = true
		}
		var pairs [][2]string
		for _, x := range on {
			pairs = append(pairs, [2]string{x.from, x.to})
		}
		parts := pairDiffs(".", "", pairs, "-W")
		if len(parts) != len(on) {
			return entries, half
		}
		// An export error can name the original function, even when
		// another branch introduced the alias. Likewise a broken route
		// can name both the key and the function it points to.
		alias := jsre(`(?m)^\+[ \t]*from .+ import (\w+) as (\w+)\b`)
		key := jsre(`(?m)^\+[ \t]*["']([^"'\n]+)["'][ \t]*:`)
		bindings := jsre(`(?i)\b(?:import|export|alias)\b`).MatchString(output)
		for i, patch := range parts {
			found := false
			if bindings {
				for _, hit := range alias.FindAllStringSubmatch(patch, -1) {
					if names[hit[1]] || names[hit[2]] {
						found = true
						break
					}
				}
			}
			for _, hit := range key.FindAllStringSubmatch(patch, -1) {
				if k, ok := pythonStringKey(hit[1]); ok && len(k) >= 3 && strings.Contains(output, k) {
					found = true
					break
				}
			}
			if found {
				if branch != "" {
					return entries, half
				}
				branch = str(on[i].e, "branch")
			}
		}
		// A check may name a method or property in a shared object.
		// Only additions count. Context can include every sibling.
		member := jsre(`(?m)^\+\s*(?:(?:get|set|async)\s+)?([a-zA-Z_$][\w$]*)\s*(?:\(|:|,)`)
		if branch == "" {
			for i, patch := range parts {
				if namesDefinition(patch, names) != "" {
					if branch != "" {
						return entries, half
					}
					branch = str(on[i].e, "branch")
				}
			}
		}
		if branch == "" {
			for i, patch := range parts {
				for _, hit := range member.FindAllStringSubmatch(patch, -1) {
					if names[hit[1]] {
						if branch != "" {
							return entries, half
						}
						branch = str(on[i].e, "branch")
						break
					}
				}
			}
		}
	}
	for i, e := range entries {
		if str(e, "branch") == branch {
			out := append([]*Obj(nil), entries...)
			copy(out[i:], entries[i+1:])
			out[len(out)-1] = e
			return out, len(out) - 1
		}
	}
	return entries, half
}

type providerStage uint8

const (
	providerQueued providerStage = iota + 1
	providerIntegrated
)

// A queued helper may itself need another helper. Allow a second
// attempt once it reaches main, within the original two-minute budget.
type providerWait struct {
	until time.Time
	tried map[string]providerStage
}

// A caller and its provider can require each other. Waiting for one
// to land first would reject both. Advertise definitions on the leader's
// own entry so only the original callers can resubmit their branches.
type providerOffers struct {
	seen  map[string]bool
	names []string
}

func (o *providerOffers) invite(queue []*Obj, r *repoInfo, h head, m string) bool {
	wanted := map[string]bool{}
	for _, e := range queue {
		if str(e, "status") == "needs" && str(e, "target") == m && alive(int(num(e, "pid"))) {
			for _, name := range strings.Fields(str(e, "needs")) {
				wanted[name] = true
			}
		}
	}
	if len(wanted) == 0 {
		return false
	}
	if o.seen == nil {
		o.seen = map[string]bool{}
	}
	var heads []string
	for _, e := range queue {
		id := str(e, "head")
		if waitingFor(e, m) && isOid(id) && !o.seen[id] {
			o.seen[id] = true
			heads = append(heads, id)
		}
	}
	if len(heads) > 0 {
		diff := queuedDefinitions(heads, tip(r.common, m))
		before := len(o.names)
		decl := jsre(providerPattern)
		for _, line := range strings.Split(diff, "\n") {
			if name := definedName(line, decl); wanted[name] {
				o.names = append(o.names, name)
				delete(wanted, name)
			}
		}
		if len(o.names) > before {
			e := qread(h.branch)
			if !waitingFor(e, m) {
				return false
			}
			qwrite(e.copyWith("offers", strings.Join(o.names, " ")))
			return true
		}
	}
	for _, name := range o.names {
		if wanted[name] {
			return true
		}
	}
	return false
}

func queuedDefinitions(heads []string, start string) string {
	args := append([]string{"log", "--format=", "--no-merges", "-p", "-W", "-U0", "--no-color"}, heads...)
	diff, _ := sgit(".", append(append(args, "^"+start, "--"), codePats...)...)
	return diff
}

func missingCode(output string) bool {
	return jsre(`(?i)\b(requires|undefined|unresolved|not defined|cannot find (?:name|module)|not found)\b`).MatchString(output) || goDependency(output) != ""
}

// Go can see a declaration before the change to its callers, or vice
// versa. An import only affects its own file. Always recompile on retry.
func goDependency(output string) string {
	const location = `(?m)^([^\n]+\.go):\d+:\d+: `
	if hit := jsre(location + `(?:assignment mismatch: \d+ variables? but |(?:too many|not enough) arguments in call to |too (?:few|many) values in struct literal of type )([A-Za-z_]\w*)\b`).FindStringSubmatch(output); hit != nil {
		return hit[2]
	}
	if hit := jsre(location + `"[^"\n]+" imported and not used`).FindStringSubmatch(output); hit != nil {
		return "/" + filepath.Base(hit[1])
	}
	return ""
}

func missingName(output string) string {
	match := jsre(`(?m)\b(?:([A-Za-z_]\w{2,}) is not defined|(?:undefined:|requires|cannot find name)\s+['"]?([A-Za-z_]\w{2,})\b)`).FindStringSubmatch(output)
	if match == nil {
		return ""
	}
	return match[1] + match[2]
}

func goTestFailures(output string) []string {
	// Go prints each package name after its failed tests. Preserve it
	// so a probe cannot substitute another package's same-named test.
	var tests []string
	first := 0
	for _, hit := range jsre(`(?m)^[ \t]*--- FAIL: (Test\w+)\b|^FAIL[ \t]+(\S+)`).FindAllStringSubmatch(output, -1) {
		if hit[1] != "" {
			tests = append(tests, hit[1])
			continue
		}
		for ; first < len(tests); first++ {
			tests[first] = hit[2] + "/" + tests[first]
		}
	}
	if strings.Contains(output, `"Action"`) && strings.Contains(output, `"fail"`) {
		for _, line := range strings.Split(output, "\n") {
			if !strings.Contains(line, `"fail"`) {
				continue
			}
			var event struct{ Action, Package, Test string }
			if json.Unmarshal([]byte(line), &event) == nil && event.Action == "fail" && event.Package != "" && strings.HasPrefix(event.Test, "Test") {
				name, _, _ := strings.Cut(event.Test, "/")
				tests = append(tests, event.Package+"/"+name)
			}
		}
	}
	slices.Sort(tests)
	return slices.Compact(tests)
}

// Follow imports in the proposed Git tree. The checkout may already
// contain another probe. Never fetch a module to diagnose a failure.
type localGoImport func(string) (*types.Package, error)

func (load localGoImport) Import(path string) (*types.Package, error) { return load(path) }

// A diagnosis reads a single immutable tree. Reuse parsed files
// across suites, but give each suite its own type information.
type goSnapshot struct {
	include func(path, body string) bool
	tip     string
	fs      *token.FileSet
	modules map[string]string
	imports map[string]map[string][]*ast.File
}

func loadGoSnapshot(tip string, dirs map[string]bool) goSnapshot {
	var specs []string
	src := goSnapshot{tip: tip, fs: token.NewFileSet(), modules: map[string]string{}, imports: map[string]map[string][]*ast.File{}}
	for dir := range dirs {
		for {
			if _, seen := src.modules[dir]; seen {
				break
			}
			src.modules[dir] = ""
			specs = append(specs, tip+":"+filepath.Join(dir, "go.mod"))
			if dir == "." {
				break
			}
			dir = filepath.Dir(dir)
		}
	}
	visitObjects("", specs, func(i int, o rawObj) {
		if hit := jsre(`(?m)^[ \t]*module[ \t]+"?([^"\s]+)`).FindStringSubmatch(o.body); hit != nil {
			src.modules[filepath.Dir(specs[i][len(tip)+1:])] = hit[1]
		}
	})
	return src
}

func goTestSources(src *goSnapshot, dir string, info *types.Info, wanted map[string]bool) ([]*ast.File, string) {
	tip, fs := src.tip, src.fs
	root := dir
	for root != "." && src.modules[root] == "" {
		root = filepath.Dir(root)
	}
	module := src.modules[root]
	path := module
	if dir != root {
		rel, _ := filepath.Rel(root, dir)
		path += "/" + rel
	}
	if path == "" {
		path = dir
	}
	if !wanted[""] && !wanted[path] {
		return nil, path
	}
	readDir := func(folder string, tests bool) map[string][]*ast.File {
		if !tests && src.imports[folder] != nil {
			return src.imports[folder]
		}
		tree := tip
		if folder != "." {
			tree += ":" + folder
		}
		files := map[string][]*ast.File{}
		list, ok := TryGit("ls-tree", "-z", "--name-only", tree)
		if !ok {
			return files
		}
		var specs []string
		for _, name := range names(list) {
			if strings.HasSuffix(name, ".go") && (tests || !strings.HasSuffix(name, "_test.go")) && !strings.ContainsAny(name, "\r\n") {
				specs = append(specs, tip+":"+filepath.Join(folder, name))
			}
		}
		visitObjects("", specs, func(i int, o rawObj) {
			path := specs[i][len(tip)+1:]
			if src.include != nil && !src.include(path, o.body) {
				return
			}
			f, err := parser.ParseFile(fs, path, o.body, parser.SkipObjectResolution)
			if err == nil {
				files[f.Name.Name] = append(files[f.Name.Name], f)
			}
		})
		if !tests {
			src.imports[folder] = files
		}
		return files
	}
	var sources []*ast.File
	cache := map[string]*types.Package{}
	conf := types.Config{Error: func(error) {}}
	check := func(path string, files []*ast.File) *types.Package {
		cache[path] = nil // an import cycle cannot supply a declaration
		sources = append(sources, files...)
		pkg, _ := conf.Check(path, fs, files, info)
		cache[path] = pkg
		return pkg
	}
	conf.Importer = localGoImport(func(path string) (*types.Package, error) {
		if pkg, seen := cache[path]; seen {
			if pkg != nil {
				return pkg, nil
			}
		} else if module != "" && (path == module || strings.HasPrefix(path, module+"/")) {
			rel := "."
			if path != module {
				rel = strings.TrimPrefix(path, module+"/")
			}
			if filepath.IsLocal(rel) && filepath.Clean(rel) == rel && !strings.ContainsAny(rel, "\r\n") {
				packages := readDir(filepath.Join(root, rel), false)
				if len(packages) == 1 {
					for _, files := range packages {
						return check(path, files), nil
					}
				}
			}
		}
		return nil, fmt.Errorf("unresolved import %q", path)
	})
	packages := readDir(dir, true)
	// External tests import the regular package, even at the module root.
	for name, files := range packages {
		if !strings.HasSuffix(name, "_test") {
			check(path, files)
		}
	}
	for name, files := range packages {
		if strings.HasSuffix(name, "_test") {
			check(path+"_test", files)
		}
	}
	return sources, path
}

// Node's TAP report gives the test file only on failure. Keep that
// location before shortening the log. Never resolve paths outside Git.
func nodeFailures(output string) map[string]string {
	if !strings.Contains(output, "TAP version 13") || !strings.Contains(output, "not ok ") {
		return nil
	}
	failed := map[string]string{}
	name := ""
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "not ok ") || strings.HasPrefix(line, "ok ") {
			name = ""
			if strings.HasPrefix(line, "not ok ") {
				_, name, _ = strings.Cut(line, " - ")
			}
			continue
		}
		if name == "" || !strings.HasPrefix(line, "location: ") {
			continue
		}
		path := strings.Trim(strings.TrimSpace(line[len("location: "):]), "'\"")
		path = jsre(`:\d+:\d+$`).ReplaceAllString(path, "")
		if filepath.IsAbs(path) {
			var err error
			path, err = filepath.Rel(repo().top, path)
			if err != nil {
				continue
			}
		}
		if filepath.IsLocal(path) && jsre(`\.[cm]?js$`).MatchString(path) {
			path = filepath.Clean(path)
			failed[path+" / "+name] = path
		}
		name = ""
	}
	return failed
}

type moduleRef struct{ file, name string }
type moduleEdge struct {
	target   moduleRef
	exported string // a named re-export is needed only by its consumers
}

// Look only at literal local imports. The existing JavaScript scanner
// skips comments, strings and regexes that look like imports.
func localModules(file, text string) []moduleEdge {
	var edges []moduleEdge
	spec := jsre(`^\s*\(?\s*['"](\.{1,2}/[^'"\r\n]+)['"]`)
	start := -1
	lineDepths(text, false, func(a, b int, _ bool) {
		word := text[a:b]
		switch word {
		case "export", "import":
			start = a
		case "require", "from":
		default:
			return
		}
		m := spec.FindStringSubmatch(text[b:])
		if m == nil {
			return
		}
		path := filepath.Join(filepath.Dir(file), m[1])
		if !filepath.IsLocal(path) {
			return
		}
		if word == "require" && filepath.Ext(path) == "" {
			for _, p := range []string{path + ".js", filepath.Join(path, "index.js")} {
				edges = append(edges, moduleEdge{target: moduleRef{file: p}})
			}
		}
		if word == "from" && start >= 0 {
			if named := jsre(`^(import|export)\s*\{([^{}]*)\}\s*$`).FindStringSubmatch(text[start:a]); named != nil {
				var refs []moduleEdge
				for _, binding := range strings.Split(named[2], ",") {
					fields := strings.Fields(binding)
					if len(fields) == 0 {
						continue
					}
					if len(fields) != 1 && !(len(fields) == 3 && fields[1] == "as") {
						refs = nil
						break
					}
					ref := moduleEdge{target: moduleRef{path, fields[0]}}
					if named[1] == "export" {
						ref.exported = fields[len(fields)-1]
					}
					refs = append(refs, ref)
				}
				if len(refs) > 0 {
					edges = append(edges, refs...)
					return
				}
			}
		}
		edges = append(edges, moduleEdge{target: moduleRef{file: path}})
	})
	return edges
}

func linkFailure(held map[string]goFailure, on []onEntry, group map[string][]requiredTest, name, file string, failure checkResult) {
	var changes []J
	for _, x := range on {
		if b := str(x.e, "branch"); len(group[b]) > 0 {
			change := obj("branch", b, "head", str(x.e, "head"))
			var exports []J
			for _, rule := range group[b] {
				if symbol, ok := strings.CutPrefix(rule.Key, "node:export:"); ok {
					exports = append(exports, obj("file", rule.Source, "name", symbol))
				}
			}
			if len(exports) > 0 {
				change.Set("exports", exports)
			}
			changes = append(changes, change)
		}
	}
	link := obj("test", name, "file", file, "changes", changes)
	for _, change := range changes {
		x := change.(*Obj)
		b := str(x, "branch")
		entry := held[b]
		entry.checkResult = failure
		entry.head = str(x, "head")
		entry.needs = append(entry.needs, group[b]...)
		entry.related = append(entry.related, link)
		held[b] = entry
	}
}

// Go and JS share the syntax of this small arithmetic subset. Check
// the whole expression so a comma cannot hide another declaration.
func independentArrow(value string) bool {
	m := jsre(`^\(([A-Za-z_][\w]*(?:\s*,\s*[A-Za-z_]\w*)*)\)\s*=>\s*([\w., ()+*/-]+)$`).FindStringSubmatch(value)
	if m == nil || strings.Contains(m[2], "/*") || strings.Contains(m[2], "//") {
		return false
	}
	args := strings.Fields(strings.ReplaceAll(m[1], ",", " "))
	expr, err := parser.ParseExpr(m[2])
	if err != nil {
		return false
	}
	var safe func(ast.Expr) bool
	safe = func(e ast.Expr) bool {
		switch x := e.(type) {
		case *ast.BasicLit:
			return x.Kind == token.INT || x.Kind == token.FLOAT
		case *ast.Ident:
			return slices.Contains(args, x.Name)
		case *ast.ParenExpr:
			return safe(x.X)
		case *ast.BinaryExpr:
			switch x.Op {
			case token.ADD, token.SUB, token.MUL, token.QUO:
				return safe(x.X) && safe(x.Y)
			}
		case *ast.CallExpr:
			fn, ok := x.Fun.(*ast.SelectorExpr)
			if !ok || x.Ellipsis.IsValid() || slices.Contains(args, "Math") {
				return false
			}
			base, ok := fn.X.(*ast.Ident)
			if !ok || base.Name != "Math" || !slices.Contains([]string{"min", "max", "ceil", "floor", "round", "abs"}, fn.Sel.Name) {
				return false
			}
			for _, arg := range x.Args {
				if !safe(arg) {
					return false
				}
			}
			return true
		}
		return false
	}
	return safe(expr)
}

// Only split modules whose exports cannot reference each other.
// An unfamiliar line makes the entire file a dependency.
func independentExports(body string) map[string]string {
	decl := jsre(`^export\s+const\s+([a-zA-Z_$][\w$]*)\s*=\s*(.+?)\s*;?$`)
	literal := jsre(`^(true|false|null|-?[0-9]+(?:\.[0-9]+)?|"[^"\\]*"|'[^'\\]*')$`)
	values := map[string]string{}
	for _, line := range strings.Split(body, "\n") {
		if line = jsTrim(line); line == "" {
			continue
		}
		m := decl.FindStringSubmatch(line)
		if m == nil || m[1] == "Math" || values[m[1]] != "" || !(literal.MatchString(m[2]) || independentArrow(m[2])) {
			return nil
		}
		values[m[1]] = m[2]
	}
	return values
}

func failedPeers(on []onEntry, bad map[*Obj]checkResult) map[string]goFailure {
	held := failedGoPeers(on, bad)
	if len(on) == 0 {
		return held
	}
	tests := map[string]string{}
	for _, failure := range bad {
		for name, file := range failure.nodeTests {
			tests[name] = file
		}
	}
	if len(tests) == 0 {
		return held
	}
	if held == nil {
		held = map[string]goFailure{}
	}
	var pairs [][2]string
	for _, x := range on {
		pairs = append(pairs, [2]string{x.from, x.to})
	}
	owners := map[string][]*Obj{}
	type edit struct {
		file  string
		owner *Obj
	}
	edits := map[edit]map[string]string{}
	parts := pairDiffs(".", "", pairs, "--no-renames", "--dst-prefix=b/")
	if len(parts) != len(on) {
		return held
	}
	for i, part := range parts {
		for _, patch := range strings.Split(part, "\ndiff --git ") {
			_, body, ok := strings.Cut(patch, "\n+++ ")
			if !ok {
				continue
			}
			header, hunks, _ := strings.Cut(body, "\n")
			file := diffName("+++ "+header, "b/")
			e := on[i].e
			owners[file] = append(owners[file], e)
			var added strings.Builder
			for _, line := range strings.Split(hunks, "\n") {
				if strings.HasPrefix(line, "+") {
					added.WriteString(line[1:])
					added.WriteByte('\n')
				}
			}
			if added.Len() > 0 {
				edits[edit{file, e}] = independentExports(added.String())
			}
		}
	}
	// Read the combined tree a level at a time, including unchanged
	// re-exports. One Git process serves all suites at the same depth.
	tip := on[len(on)-1].to
	imports := map[string][]moduleEdge{}
	exports := map[string]map[string]string{}
	var names, queue []string
	for name, file := range tests {
		names = append(names, name)
		queue = append(queue, file)
	}
	slices.Sort(names)
	for len(queue) > 0 {
		var files, specs []string
		for _, file := range queue {
			if _, seen := imports[file]; seen {
				continue
			}
			imports[file] = nil
			files = append(files, file)
			specs = append(specs, tip+":"+file)
		}
		queue = nil
		visitObjects("", specs, func(i int, o rawObj) {
			if o.typ != "blob" {
				return
			}
			deps := localModules(files[i], o.body)
			imports[files[i]] = deps
			if len(owners[files[i]]) > 0 {
				exports[files[i]] = independentExports(o.body)
			}
			for _, dep := range deps {
				queue = append(queue, dep.target.file)
			}
		})
	}
	for _, name := range names {
		file := tests[name]
		var failure checkResult
		for _, e := range owners[file] {
			if f := bad[e]; f.nodeTests[name] == file {
				failure = f
				break
			}
		}
		if failure.nodeTests == nil {
			continue
		}
		group := map[string][]requiredTest{}
		seen := map[moduleRef]bool{}
		included := map[string]bool{}
		pending := []moduleRef{{file: file}}
		for len(pending) > 0 {
			ref := pending[0]
			pending = pending[1:]
			if seen[ref] {
				continue
			}
			seen[ref] = true
			path := ref.file
			for _, edge := range imports[path] {
				if edge.exported == "" || ref.name == "" || ref.name == edge.exported {
					pending = append(pending, edge.target)
				}
			}
			if included[path] {
				continue
			}
			key := "node:module"
			if exports[path][ref.name] != "" {
				key = "node:export:" + ref.name
			} else {
				included[path] = true
			}
			for _, e := range owners[path] {
				if changed := edits[edit{path, e}]; key != "node:module" && changed != nil && changed[ref.name] == "" {
					continue
				}
				b := str(e, "branch")
				group[b] = append(group[b], requiredTest{Name: name, File: file, Source: path, Key: key, Step: failure.failedStep})
			}
		}
		linkFailure(held, on, group, name, file, failure)
	}
	return held
}

type goFailure struct {
	checkResult
	head    string
	needs   []requiredTest
	related []J
}

// A local closure used only in blank assignments cannot run. Keep
// callbacks that escape, even if the call site is in another package.
func discardedClosures(files []*ast.File, info *types.Info) map[*ast.FuncLit]bool {
	local := map[types.Object]*ast.FuncLit{}
	blank := map[*ast.Ident]bool{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			a, ok := n.(*ast.AssignStmt)
			if !ok || len(a.Lhs) != len(a.Rhs) {
				return true
			}
			for i, l := range a.Lhs {
				id, ok := l.(*ast.Ident)
				if !ok {
					continue
				}
				rhs := ast.Unparen(a.Rhs[i])
				if id.Name == "_" {
					if use, ok := rhs.(*ast.Ident); ok {
						blank[use] = true
					}
				} else if lit, ok := rhs.(*ast.FuncLit); ok && info.Defs[id] != nil {
					local[info.Defs[id]] = lit
				}
			}
			return true
		})
	}
	for id, obj := range info.Uses {
		if !blank[id] {
			delete(local, obj)
		}
	}
	dead := map[*ast.FuncLit]bool{}
	for _, lit := range local {
		dead[lit] = true
	}
	return dead
}

// A passing subset can hide a failure by dropping a test supplied by
// another branch. Trace that test through the original combined code,
// including unchanged functions, before releasing the remaining edits.
func failedGoPeers(on []onEntry, bad map[*Obj]checkResult) map[string]goFailure {
	tests := map[string]map[string]checkResult{}
	for e, failure := range bad {
		for _, name := range failure.failedTests {
			if failure.nodeTests[name] != "" {
				continue
			}
			if tests[name] == nil {
				tests[name] = map[string]checkResult{}
			}
			tests[name][str(e, "branch")] = failure
		}
	}
	if len(tests) == 0 || len(on) == 0 {
		return nil
	}
	start, tip := on[0].from, on[len(on)-1].to
	branches := map[string]string{}
	var pairs [][2]string
	for _, x := range on {
		if x.to != x.from {
			branches[x.to] = str(x.e, "branch")
		}
		pairs = append(pairs, [2]string{x.from, x.to})
	}
	// Only inspect packages where a rejected branch changed a test.
	dirs := map[string]bool{}
	for i, patch := range pairDiffs(".", "", pairs, "--no-renames", "--dst-prefix=b/") {
		if i >= len(on) {
			return nil
		}
		if _, rejected := bad[on[i].e]; !rejected {
			continue
		}
		for _, line := range strings.Split(patch, "\n") {
			if path, ok := strings.CutPrefix(strings.TrimSuffix(line, "\t"), "+++ b/"); ok && strings.HasSuffix(path, "_test.go") {
				dirs[filepath.Dir(path)] = true
			}
		}
	}
	if len(dirs) == 0 {
		return nil
	}
	wanted := map[string]bool{}
	for test := range tests {
		wanted[strings.TrimSuffix(test[:strings.LastIndex(test, "/")+1], "/")] = true
	}
	src := loadGoSnapshot(tip, dirs)
	held := map[string]goFailure{}
	fs := src.fs
	owners := map[string]map[int]string{}
	var ordered []string
	for dir := range dirs {
		ordered = append(ordered, dir)
	}
	slices.Sort(ordered)
	for _, dir := range ordered {
		info := types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
		files, pkg := goTestSources(&src, dir, &info, wanted)
		discarded := discardedClosures(files, &info)
		failed := func(name string) map[string]checkResult {
			if f := tests[pkg+"/"+name]; f != nil {
				return f
			}
			return tests[name]
		}
		decls := map[types.Object]ast.Node{}
		var roots []*ast.FuncDecl
		for _, f := range files {
			for _, d := range f.Decls {
				switch v := d.(type) {
				case *ast.FuncDecl:
					decls[info.Defs[v.Name]] = v
					if v.Recv == nil && failed(v.Name.Name) != nil && filepath.Dir(fs.PositionFor(v.Pos(), false).Filename) == dir {
						roots = append(roots, v)
					}
				case *ast.GenDecl:
					for _, spec := range v.Specs {
						switch s := spec.(type) {
						case *ast.ValueSpec:
							for _, id := range s.Names {
								decls[info.Defs[id]] = s
							}
						case *ast.TypeSpec:
							decls[info.Defs[s.Name]] = s
						}
					}
				}
			}
		}
		delete(decls, nil)
		// Read ownership only for files reachable from failed tests.
		authors := func(d ast.Node) map[string]bool {
			pos := fs.PositionFor(d.Pos(), false)
			file := pos.Filename
			if owners[file] == nil {
				owners[file] = map[int]string{}
				raw, _ := TryGit("blame", "--incremental", start+".."+tip, "--", file)
				for _, l := range strings.Split(raw, "\n") {
					id, rest, _ := strings.Cut(l, " ")
					if b := branches[id]; b != "" {
						var old, line, n int
						if count, _ := fmt.Sscanf(rest, "%d %d %d", &old, &line, &n); count == 3 {
							for k := 0; k < n; k++ {
								owners[file][line+k] = b
							}
						}
					}
				}
			}
			result := map[string]bool{}
			for i, end := pos.Line, fs.PositionFor(d.End(), false).Line; i <= end; i++ {
				if b := owners[file][i]; b != "" {
					result[b] = true
				}
			}
			return result
		}
		// A shared helper can participate in several independent failures.
		// Walk once per test and report the original submitted commits.
		for _, root := range roots {
			var failure checkResult
			testAuthors := authors(root)
			for _, x := range on {
				name := str(x.e, "branch")
				if f, ok := failed(root.Name.Name)[name]; ok && testAuthors[name] {
					failure = f
					break
				}
			}
			if len(failure.failedTests) == 0 {
				continue
			}
			seen := map[ast.Node]bool{}
			group := map[string][]requiredTest{}
			file := fs.PositionFor(root.Pos(), false).Filename
			name := pkg + "/" + root.Name.Name
			var follow func(ast.Node)
			follow = func(d ast.Node) {
				if d == nil || seen[d] {
					return
				}
				seen[d] = true
				for b := range authors(d) {
					for _, key := range declarationKeys(d) {
						group[b] = append(group[b], requiredTest{Name: name, File: file, Step: failure.failedStep, JSON: failure.jsonTests, Source: fs.PositionFor(d.Pos(), false).Filename, Key: key})
					}
				}
				ast.Inspect(d, func(n ast.Node) bool {
					if lit, ok := n.(*ast.FuncLit); ok && discarded[lit] {
						return false
					}
					if id, ok := n.(*ast.Ident); ok {
						ref := info.Uses[id]
						if fn, ok := ref.(*types.Func); ok {
							ref = fn.Origin()
						}
						follow(decls[ref])
					}
					return true
				})
			}
			follow(root)
			linkFailure(held, on, group, name, file, failure)
		}
	}

	return held
}

// Only defer independent tips whose owners support resubmission.
// Removing an ancestor could bring its commits back through a child.
func deferCallers(on []onEntry, graph landingGraph, c checkResult) []*Obj {
	name := missingName(c.output)
	if name == "" {
		return nil
	}
	parents := map[string]bool{}
	for _, ps := range graph.parents {
		for _, p := range ps {
			parents[p] = true
		}
	}
	pairs := make([][2]string, len(on))
	for i, x := range on {
		pairs[i] = [2]string{x.from, x.to}
	}
	patches := pairDiffs(".", "", pairs)
	if len(patches) != len(on) {
		return nil
	}
	keep := make([]*Obj, 0, len(on))
	for i, x := range on {
		e := x.e
		if e.vals["canWait"] == true && len(x.orig) == 1 && !parents[str(e, "head")] && callsIn(addedFromPatch(patches[i]))[name] {
			qwrite(e.copyWith("status", "needs", "needs", name,
				"steps", []J{obj("step", "checks", "ok", false, "ran", c.steps, "output", c.output)}))
		} else {
			keep = append(keep, e)
		}
	}
	if len(keep) == len(on) {
		return nil
	}
	return keep
}

func callsIn(lines []string) map[string]bool {
	definition := jsre(providerPattern)
	calls := map[string]bool{}
	call := jsre(`\b([A-Za-z_]\w{2,})\s*\(`)
	for _, l := range lines {
		// The diagnostic may also name the caller itself.
		if loc := definition.FindStringIndex(l); loc != nil {
			l = l[loc[1]:]
		}
		for _, hit := range call.FindAllStringSubmatch(stripStrings(l), -1) {
			calls[hit[1]] = true
		}
	}
	return calls
}

// A failed check can name a call to code still on its way. Give another
// landing a short chance to supply it. No retry on time alone, unrelated
// commits, a merge conflict, or a check that failed intermittently.
func providerLanded(e *Obj, r *repoInfo, h head, m, start string, wait *providerWait) bool {
	if e == nil || (str(e, "status") != "refused" && str(e, "status") != "needs") || str(e, "head") != h.sha || start == "" {
		return false
	}
	steps, _ := e.vals["steps"].([]J)
	if len(steps) != 1 {
		return false
	}
	step, ok := steps[0].(*Obj)
	if !ok || str(step, "step") != "checks" || str(step, "why") != "" || str(step, "output") == "" {
		return false
	}
	wanted := map[string]bool{}
	if str(e, "status") == "needs" {
		wanted[str(e, "needs")] = true
	} else {
		base, ok := TryGit("merge-base", start, h.sha)
		if !ok {
			return false
		}
		calls := callsIn(addedLines(".", base, h.sha))
		for _, name := range jsre(`\b[A-Za-z_]\w{2,}\b`).FindAllString(str(step, "output"), -1) {
			if calls[name] && wait.tried[name] != providerIntegrated {
				wanted[name] = true
			}
		}
	}
	if len(wanted) == 0 {
		return false
	}
	// A queued implementation is enough to retry with its batch. The
	// combined checks still decide whether the caller can land.
	incoming := map[string]bool{}
	for name := range wanted {
		if wait.tried[name] == 0 {
			incoming[name] = true
		}
	}
	supplies := func(diff string, names map[string]bool, stage providerStage) bool {
		if name := namesDefinition(diff, names); name != "" {
			wait.tried[name] = stage
			return true
		}
		return false
	}
	// A busy queue can take several batches to reach the missing
	// definition. Give it time only for an explicit missing-name error.
	// Stop on inactivity, a changed branch, or the overall deadline.
	missing := missingCode(str(step, "output"))
	// Check the queue on entry and once more before switching to
	// watching main. A provider may arrive during the first check.
	began := time.Now()
	if wait.tried == nil {
		wait.tried = map[string]providerStage{}
		wait.until = began.Add(2 * time.Minute)
	} else if !missing || !began.Before(wait.until) {
		return false
	}
	seen := map[string]bool{h.sha: true}
	deadline := began.Add(2 * time.Second)
	queued := func() bool {
		var heads []string
		for _, entry := range waitingExcept(nil, m) {
			if id := str(entry, "head"); !seen[id] && isOid(id) {
				seen[id] = true
				heads = append(heads, id)
			}
		}
		if len(heads) == 0 {
			return false
		}
		if missing {
			deadline = time.Now().Add(45 * time.Second)
		}
		return len(incoming) > 0 && supplies(queuedDefinitions(heads, start), incoming, providerQueued)
	}
	landed := func(activity bool) bool {
		now := tip(r.common, m)
		if now == "" || now == start {
			return false
		}
		// Include the function header even if only its body changed.
		diff, _ := sgit(".", append([]string{"diff", "-W", "-U0", "--no-color", start, now, "--"}, codePats...)...)
		found := supplies(diff, wanted, providerIntegrated)
		start = now
		if missing && activity {
			deadline = time.Now().Add(45 * time.Second)
		}
		return found
	}
	// Work already on main may supply the helper, but doesn't tell
	// us whether anyone is still submitting changes.
	if landed(false) || queued() {
		return true
	}
	if missing && len(incoming) > 0 && str(e, "status") != "needs" && str(e, "branch") == h.branch && h.branch != "" {
		var names []string
		for name := range incoming {
			names = append(names, name)
		}
		qwrite(e.copyWith("status", "needs", "target", m, "needs", strings.Join(names, " ")))
	}
	offered := func() bool {
		if !missing || len(incoming) == 0 {
			return false
		}
		for _, x := range qall() {
			if !waitingFor(x, m) {
				continue
			}
			for _, name := range strings.Fields(str(x, "offers")) {
				if incoming[name] && alive(int(num(x, "pid"))) {
					wait.tried[name] = providerQueued
					return true
				}
			}
		}
		return false
	}
	for time.Since(began) < 2*time.Second && time.Now().Before(wait.until) {
		time.Sleep(50 * time.Millisecond)
		if landed(true) || offered() {
			return true
		}
	}
	if !time.Now().Before(wait.until) {
		return false
	}
	if queued() {
		return true
	}
	if time.Now().Before(deadline) {
		fmt.Fprintln(os.Stderr, "kempt land: waiting up to two minutes for missing code while other changes land")
	}
	for time.Now().Before(wait.until) && time.Now().Before(deadline) && headOf(r.gitDir, r.common) == h {
		time.Sleep(200 * time.Millisecond)
		if landed(true) || offered() {
			return true
		}
	}
	return false
}

// Check actual candidate trees. A clean line merge (or a prior sync)
// can hide a key just as easily as a merge that called the driver.
func checkDuplicateKeys(repo string, before, after []string, issues [][]problem) {
	var in strings.Builder
	for i, id := range after {
		in.WriteString(id + " " + before[i] + "\n")
	}
	if in.Len() == 0 {
		return
	}
	cmd := exec.Command(gitBin(), "diff-tree", "--stdin", "--always", "--raw", "--no-abbrev", "--no-renames", "-r", "-z", "--diff-filter=AM", "--", "*.py", "*.pyi", "*.json", "*.js", "*.jsx", "*.mjs", "*.cjs", "*.ts", "*.tsx", "*.mts", "*.cts")
	cmd.Dir = repo
	cmd.Stdin = strings.NewReader(in.String())
	done := traced("git diff-tree keys", itoa(len(after)))
	out, err := cmd.Output()
	done()
	must(err)
	type change struct {
		index       int
		file, prior string
	}
	var batch []change
	var ids []string
	parts := names(string(out))
	i := -1
	for len(parts) > 0 {
		header := parts[0]
		parts = parts[1:]
		if isOid(header) {
			i++
			if i >= len(after) || after[i] != header {
				die("kempt could not match the files to their commits")
			}
			continue
		}
		fields := strings.Fields(header)
		if i < 0 || len(parts) == 0 || len(fields) != 5 || !isOid(fields[2]) || !isOid(fields[3]) {
			die("kempt could not read the list of changed files")
		}
		file := parts[0]
		parts = parts[1:]
		if fields[1] != "100644" && fields[1] != "100755" {
			continue
		}
		batch = append(batch, change{i, file, fields[2]})
		ids = append(ids, fields[3])
	}
	if i+1 != len(after) {
		die("kempt could not check every commit")
	}
	if !visitObjects(repo, ids, func(j int, obj rawObj) {
		c := batch[j]
		if obj.typ != "blob" {
			die("kempt could not read " + c.file + " before landing")
		}
		repeats := repeatedKeys(c.file, obj.body)
		if len(repeats) == 0 {
			return
		}
		var prior map[string]int
		if strings.Trim(c.prior, "0") != "" {
			text, ok := sgit(repo, "cat-file", "blob", c.prior)
			if !ok {
				die("kempt could not read the previous version of " + c.file)
			}
			prior = repeatedKeys(c.file, text)
		}
		for key, count := range repeats {
			if count > prior[key] {
				detail := fmt.Sprintf("%s repeats the key %q. One value can hide the other", c.file, key)
				issues[c.index] = append(issues[c.index], problem{"duplicate key", key, detail, nil, false})
			}
		}
	}) {
		die("kempt could not read the files for the duplicate key check")
	}
}

func repeatedKeys(file, text string) map[string]int {
	if !strings.ContainsAny(text, ":,") {
		return nil
	}
	if langOf(file) == pyLang {
		return repeatedPythonKeys(text)
	}
	if !strings.HasSuffix(file, ".json") {
		return repeatedJSKeys(text, jsxFile(file))
	}
	p := jp{s: text, repeats: map[string]int{}}
	if _, ok := p.all(); !ok {
		return nil
	}
	return p.repeats
}

func checkPick(repo, base, mine, main, tip string) []problem {
	issues := [][]problem{breaksTogether(repo, base, mine, main)}
	checkDuplicateKeys(repo, []string{main}, []string{tip}, issues)
	return issues[0]
}

// A later property can silently replace an earlier handler. Only count
// static names in object expressions. Blocks, labels and destructuring
// patterns can contain the same spelling without replacing a value.
func repeatedJSKeys(text string, jsx bool) map[string]int {
	repeats := map[string]int{}
	// A getter and setter can share a name. A data property or method
	// replaces both halves of that pair.
	const (
		read  = 1
		write = 2
	)
	var scopes []map[string]int
	const literal = `(?:0|[1-9]\d*|'[^'\\\r\n]*'|"(?:[^"\\\r\n]|\\.)*")`
	key := jsre(`^(?:(get|set|async)\s+)?\*?\s*([a-zA-Z_$][\w$]*|` + literal + `|\[\s*` + literal + `\s*\])\s*([:,}]|\([^()]*\)\s*\{)`)
	intro := jsre(`(?:\b(?:return|default)|(?:=>|\bObject\.freeze)\s*\()$`)
	scanCode(text, jsx, nil, func(i int) {
		switch text[i] {
		case '{':
			var seen map[string]int
			p := skipSpaceBack(text, i-1)
			parentObject := len(scopes) > 0 && scopes[len(scopes)-1] != nil
			if p >= 0 && (strings.IndexByte("=[?&|", text[p]) >= 0 ||
				(text[p] == ':' && parentObject) || intro.MatchString(text[max(0, p-24):p+1])) {
				seen = map[string]int{}
			}
			scopes = append(scopes, seen)
		case '(', '[':
			scopes = append(scopes, nil)
		default:
			if len(scopes) > 0 {
				scopes = scopes[:len(scopes)-1]
			}
		}
	}, func(i int) {
		if len(scopes) == 0 || scopes[len(scopes)-1] == nil {
			return
		}
		m := key.FindStringSubmatch(text[i:])
		if m == nil {
			return
		}
		name := m[2]
		if name[0] == '[' {
			name = strings.TrimSpace(name[1 : len(name)-1])
		}
		switch name[0] {
		case '"':
			v, ok := parseJSON(name)
			if !ok {
				return
			}
			name = v.(string)
		case '\'':
			name = name[1 : len(name)-1]
		}
		seen := scopes[len(scopes)-1]
		mask := read | write
		switch m[1] {
		case "get":
			mask = read
		case "set":
			mask = write
		}
		if seen[name]&mask != 0 {
			repeats[name]++
		}
		seen[name] |= mask
	})
	return repeats
}
