package main

// kempt rename: rename a function, method, class, type or constant everywhere it's used, and
// nothing else. Only real code changes (never strings, comments or JSX text), found by the
// same scanner the merger uses; when it can't be sure, it refuses and says why.

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

type srcFile struct{ path, text string }

// readJsonc: tsconfig allows comments and trailing commas; strip those (outside strings) first.
func readJsonc(path string) J {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	t := string(b)
	var out strings.Builder
	str := false
	for i := 0; i < len(t); {
		c := t[i]
		if str {
			out.WriteByte(c)
			if c == '\\' {
				if i+1 < len(t) {
					out.WriteByte(t[i+1])
				}
				i += 2
				continue
			}
			if c == '"' {
				str = false
			}
			i++
			continue
		}
		if c == '"' {
			str = true
			out.WriteByte(c)
			i++
			continue
		}
		if c == '/' && at(t, i+1) == '/' {
			for i < len(t) && t[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && at(t, i+1) == '*' {
			if e := strings.Index(t[i+2:], "*/"); e < 0 {
				i = len(t)
			} else {
				i = i + 2 + e + 2
			}
			continue
		}
		out.WriteByte(c)
		i++
	}
	v, ok := parseJSON(jsre(`,(\s*[}\]])`).ReplaceAllString(out.String(), "$1"))
	if !ok {
		return nil
	}
	return v
}

type alias struct {
	prefix string
	wild   bool
	to     []string
}

// aliases: tsconfig "paths" (e.g. "@/*": ["./*"]): imports like '@/utils/x' point into the project.
func aliases() []alias {
	j, _ := readJsonc("tsconfig.json").(*Obj)
	o := NewObj()
	if j != nil {
		if co, ok := j.Get("compilerOptions"); ok {
			if c, ok := co.(*Obj); ok {
				o = c
			}
		}
	}
	base := "."
	if bu, ok := o.Get("baseUrl"); ok {
		if s, ok := bu.(string); ok && s != "" {
			base = s
		}
	}
	base = strings.TrimSuffix(jsre(`^\.\/?`).ReplaceAllString(base, ""), "/")
	var out []alias
	paths, _ := o.Get("paths")
	po, _ := paths.(*Obj)
	if po == nil {
		return out
	}
	for _, k := range po.Keys() {
		v, _ := po.Get(k)
		a := alias{prefix: strings.TrimSuffix(k, "*"), wild: strings.HasSuffix(k, "*")}
		if arr, ok := v.([]J); ok {
			for _, x := range arr {
				xs, _ := x.(string)
				parts := []string{}
				for _, p := range []string{base, strings.TrimPrefix(xs, "./")} {
					if p != "" {
						parts = append(parts, p)
					}
				}
				a.to = append(a.to, strings.TrimSuffix(strings.Join(parts, "/"), "*"))
			}
		}
		out = append(out, a)
	}
	return out
}

// around: nearest non-space characters before and after [a, b).
type ctx struct {
	before, after, after2 byte
	at                    int
}

func skipSpaceBack(t string, p int) int {
	for p >= 0 {
		if t[p] < 128 {
			if !isSpaceAt(t, p) {
				return p
			}
			p--
			continue
		}
		r, w := utf8.DecodeLastRuneInString(t[:p+1])
		if !isJSSpace(r) {
			return p
		}
		p -= w
	}
	return p
}
func skipSpaceFwd(t string, q int) int {
	for q < len(t) && isSpaceAt(t, q) {
		_, w := utf8.DecodeRuneInString(t[q:])
		q += w
	}
	return q
}
func around(t string, a, b int) ctx {
	p := skipSpaceBack(t, a-1)
	q := skipSpaceFwd(t, b)
	return ctx{at(t, p), at(t, q), at(t, q+1), q}
}

type span struct {
	key, cls   string
	start, end int
}

// layout: where each top-level piece and class member starts and ends.
func layout(text, file string) (top, members []span, ok bool) {
	ps := splitCode(text, file)
	if ps == nil {
		return nil, nil, false
	}
	pos := 0
	for _, p := range ps {
		if p.kids != nil {
			s := pos
			pos += len(p.head)
			for _, k := range p.kids {
				members = append(members, span{k.key, strings.Replace(p.key, "class:", "", 1), pos, pos + len(k.text)})
				pos += len(k.text)
			}
			pos += len(p.tail)
			top = append(top, span{key: p.key, start: s, end: pos})
		} else {
			top = append(top, span{key: p.key, start: pos, end: pos + len(p.text)})
			pos += len(p.text)
		}
	}
	return top, members, true
}

// opener: the innermost bracket that encloses position i.
func opener(t string, i int) string {
	depth := 0
	imp := jsre(`\b(import|export)\s+(type\s+)?([\w$]+\s*,\s*)?$`)
	for k, stop := i-1, max(0, i-4000); k >= stop; k-- {
		c := t[k]
		if c == ')' || c == ']' || c == '}' {
			depth++
		} else if c == '(' || c == '[' || c == '{' {
			if depth == 0 {
				if c == '{' && at(t, k-1) == '$' {
					return "${"
				}
				if c == '{' && imp.MatchString(t[max(0, k-60):k]) {
					return "import{"
				}
				return string(c)
			}
			depth--
		}
	}
	return ""
}

type use struct {
	file            string
	a, b            int
	jsxSlot, member bool
	call, key       bool
}
type memberDef struct {
	file, cls  string
	start, end int
	isMethod   bool
}
type topDef struct {
	file, kind string
	exported   bool
}
type renamePlan struct {
	refused    string
	what       string
	needsCheck bool
	changes    int
	files      *Obj
	skipped    string
	texts      map[string]string
}

func planRename(files []srcFile, from, to, cls, onlyFile string) renamePlan {
	if !isName(from) || !isName(to) {
		return renamePlan{refused: "both names must be plain identifiers"}
	}
	if from == to {
		return renamePlan{refused: "the names are the same"}
	}
	var found, fieldLike []use
	var memberDefs []memberDef
	var topDefs []topDef
	var clashes []string
	mkey, tkey := jsre(`^m:(?:get |set )?([\w$#]+)`), jsre(`^(?:function\*?|class|var|type|interface|enum|namespace):([\w$]+)$`)
	methodRe := jsre(`(?m)^\s*(?:(?:public|private|protected|static|readonly|async|override|get|set)\s+)*[\w$]+\s*[(<]`)
	commentRe := jsre(`^\s*(\/\/|\*|\/\*|@)`)
	leadRe, expRe := jsre(`^(\s*\/\/.*\n|\s*\/\*[\s\S]*?\*\/\s*)*`), jsre(`^\s*(\/\/.*\n|\s)*export\b`)
	typeCall := jsre(`^<[\w$.,\s[\]|]*>\s*\(`)
	jsxRe := jsre(`\.[jt]sx$`)
	// Read every file that could matter side by side; then go through them in order.
	type scan struct {
		top, members []span
		ok           bool
		uses         []use
	}
	scans := make([]*scan, len(files))
	each(len(files), func(i int) {
		f := files[i]
		if !strings.Contains(f.text, from) && !strings.Contains(f.text, to) {
			return // nothing here can match either name
		}
		sc := &scan{}
		scans[i] = sc
		if sc.top, sc.members, sc.ok = layout(f.text, f.path); !sc.ok {
			return
		}
		text := f.text
		lineDepths(text, jsxRe.MatchString(f.path), func(a, b int, jsxSlot bool) {
			if text[a:b] != from {
				return
			}
			c := around(text, a, b)
			sc.uses = append(sc.uses, use{file: f.path, a: a, b: b, jsxSlot: jsxSlot,
				member: c.before == '.' && at(text, a-2) != '.',
				call:   c.after == '(' || (c.after == '<' && typeCall.MatchString(text[c.at:min(len(text), c.at+60)])),
				key:    (c.after == ':' || (c.after == '?' && c.after2 == ':')) && c.before != 0 && strings.IndexByte("{,;(\n", c.before) >= 0})
		})
	})
	for i, f := range files {
		sc := scans[i]
		if sc == nil {
			continue
		}
		top, members, ok := sc.top, sc.members, sc.ok
		if !ok {
			if strings.Contains(f.text, from) {
				return renamePlan{refused: "can't read " + f.path + " safely"}
			}
			continue
		}
		for _, m := range members {
			name := ""
			if g := match(mkey, m.key); g != nil {
				name = g[1]
			}
			if name == from {
				first := ""
				for _, l := range strings.Split(f.text[m.start:m.end], "\n") {
					if jsTrim(l) != "" && !commentRe.MatchString(l) {
						first = l
						break
					}
				}
				memberDefs = append(memberDefs, memberDef{f.path, m.cls, m.start, m.end, methodRe.MatchString(first)})
			}
			if name == to {
				clashes = append(clashes, m.cls+"."+to+" already exists ("+f.path+")")
			}
		}
		for _, t := range top {
			name := ""
			if g := match(tkey, t.key); g != nil {
				name = g[1]
			}
			if name == from {
				body := leadRe.ReplaceAllString(f.text[t.start:t.end], "") // ^-anchored: only ever the first
				exported := expRe.MatchString(body) || exportedLater(f.text, from)
				topDefs = append(topDefs, topDef{f.path, strings.SplitN(t.key, ":", 2)[0], exported})
			}
			if name == to {
				clashes = append(clashes, to+" already exists in "+f.path)
			}
		}
		for _, u := range sc.uses {
			found = append(found, u)
			if u.key {
				fieldLike = append(fieldLike, u)
			}
		}
	}
	if len(clashes) > 0 {
		return renamePlan{refused: "can't rename to " + to + ": " + clashes[0]}
	}
	textOf := map[string]string{}
	for _, f := range files {
		textOf[f.path] = f.text
	}

	var edits, skipped []use
	what, needsCheck, skippedNote := "", false, ""
	topWanted := onlyFile != "" && hasTopIn(topDefs, onlyFile)
	if len(memberDefs) > 0 && len(topDefs) > 0 && cls == "" && !topWanted {
		return renamePlan{refused: from + " is both a top-level name (in " + topDefs[0].file + ") and a member of " + memberDefs[0].cls + ". Say which, e.g.: kempt rename " + from + " " + to + " --file " + topDefs[0].file + "  or  --in " + memberDefs[0].cls}
	}
	if len(memberDefs) > 0 && !topWanted {
		var classes []string
		seen := map[string]bool{}
		for _, d := range memberDefs {
			if !seen[d.cls] {
				seen[d.cls] = true
				classes = append(classes, d.cls)
			}
		}
		ask := "kempt rename " + from + " " + to + " --in " + classes[0]
		guess := false
		if cls != "" && !seen[cls] {
			return renamePlan{refused: "no class " + cls + " has a member " + from + " (found: " + strings.Join(classes, ", ") + ")"}
		}
		if len(classes) > 1 && cls == "" {
			var methods []string
			ms := map[string]bool{}
			n := 0
			for _, d := range memberDefs {
				if d.isMethod {
					n++
					if !ms[d.cls] {
						ms[d.cls] = true
						methods = append(methods, d.cls)
					}
				}
			}
			if n > 1 {
				return renamePlan{refused: from + " is a method on more than one class (" + strings.Join(methods, ", ") + "). Say which one, e.g.: " + ask + "  (needs a type check, which sorts out whose calls are whose)"}
			}
		}
		var target *memberDef
		pick := func(f func(d *memberDef) bool) *memberDef {
			for i := range memberDefs {
				if f(&memberDefs[i]) {
					return &memberDefs[i]
				}
			}
			return nil
		}
		if cls != "" {
			target = pick(func(d *memberDef) bool { return d.cls == cls && d.isMethod })
			if target == nil {
				target = pick(func(d *memberDef) bool { return d.cls == cls })
			}
		}
		if target == nil {
			target = pick(func(d *memberDef) bool { return d.isMethod })
		}
		if target == nil {
			target = &memberDefs[0]
		}
		others := len(memberDefs) - 1
		for _, u := range fieldLike {
			if !(u.file == target.file && u.a >= target.start && u.a < target.end) {
				others++
			}
		}
		kind := "field"
		if target.isMethod {
			kind = "method"
		}
		what = target.cls + "." + from + " (" + kind + ")"
		if others > 0 && !target.isMethod && cls == "" {
			return renamePlan{refused: from + " is a field of " + target.cls + ", and other objects also have a " + from + ". Say which, e.g.: kempt rename " + from + " " + to + " --in " + target.cls + "  (needs a type check, which sorts out whose uses are whose)"}
		}
		if others > 0 && cls != "" {
			guess = true
		}
		for _, u := range found {
			inDef := u.file == target.file && u.a >= target.start && u.a < target.end
			if inDef && !u.member {
				dup := false
				for _, e := range edits {
					if e.file == u.file && e.a >= target.start && e.a < target.end && !e.member {
						dup = true
						break
					}
				}
				if !dup {
					edits = append(edits, u)
				}
				continue
			}
			if !u.member {
				continue
			}
			if others > 0 && !u.call && !guess {
				skipped = append(skipped, u)
				continue
			}
			if !ownReceiver(textOf[u.file], u.a, target.cls) {
				guess = true // s.write(…) may be this class's write, or a stream's: only a type check can tell
			}
			edits = append(edits, u)
		}
		if guess {
			needsCheck = true
		}
	} else if len(topDefs) == 1 || (onlyFile != "" && hasTopIn(topDefs, onlyFile)) {
		d := topDefs[0]
		if len(topDefs) != 1 {
			for _, x := range topDefs {
				if x.file == onlyFile {
					d = x
					break
				}
			}
		}
		kind := d.kind
		if kind == "var" {
			kind = "constant"
		}
		what = from + " (" + kind + " in " + d.file + ")"
		paths := map[string]bool{}
		for _, f := range files {
			paths[f.path] = true
		}
		al := aliases()
		var resolve func(f, spec string) string
		resolve = func(f, spec string) string {
			if !strings.HasPrefix(spec, ".") {
				for _, a := range al {
					if (a.wild && strings.HasPrefix(spec, a.prefix)) || (!a.wild && spec == a.prefix) {
						for _, t := range a.to {
							rest := ""
							if a.wild {
								rest = spec[len(a.prefix):]
							}
							if hit := resolve("_", "./"+t+rest); hit != "" {
								return hit
							}
						}
					}
				}
				return ""
			}
			dirParts := strings.Split(f, "/")
			parts := append(append([]string{}, dirParts[:len(dirParts)-1]...), strings.Split(spec, "/")...)
			var o2 []string
			for _, x := range parts {
				if x == ".." {
					if len(o2) > 0 {
						o2 = o2[:len(o2)-1]
					}
				} else if x != "." && x != "" {
					o2 = append(o2, x)
				}
			}
			base := strings.Join(o2, "/")
			stem := jsre(`\.[mc]?jsx?$`).ReplaceAllString(base, "")
			cands := []string{base}
			for _, e := range []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts"} {
				cands = append(cands, stem+e, base+"/index"+e)
			}
			for _, c := range cands {
				if paths[c] {
					return c
				}
			}
			return ""
		}
		has, importers := map[string]bool{d.file: true}, map[string]bool{d.file: true}
		spaces := map[string]map[string]bool{}
		addSpace := func(f, n string) bool {
			if spaces[f] == nil {
				spaces[f] = map[string]bool{}
			}
			if spaces[f][n] {
				return false
			}
			spaces[f][n] = true
			return true
		}
		impRe := jsre(`\b(import|export)\s+(type\s+)?([^;]*?)\s+from\s*['"]([^'"]+)['"]`)
		nsRe, starRe := jsre(`\*\s*as\s+([\w$]+)`), jsre(`^\*$`)
		dynRe := jsre(`(?:const|let|var)\s+([\w$]+)\s*=\s*(?:await\s+)?import\(\s*['"]([^'"]+)['"]\s*\)`)
		if d.exported {
			for grew := true; grew; {
				grew = false
				for _, f := range files {
					for _, m := range allMatches(impRe, f.text) {
						target := resolve(f.path, m[4])
						if target == "" || !has[target] {
							continue
						}
						named := namedInBraces(m[3], from)
						ns := match(nsRe, m[3])
						if named && !importers[f.path] {
							importers[f.path] = true
							grew = true
						}
						if m[1] == "export" && (named || starRe.MatchString(jsTrim(m[3]))) && !has[f.path] {
							has[f.path] = true
							grew = true
						}
						if ns != nil && addSpace(f.path, ns[1]) {
							grew = true
						}
					}
					for _, m := range allMatches(dynRe, f.text) {
						target := resolve(f.path, m[2])
						if target == "" || !has[target] {
							continue
						}
						if addSpace(f.path, m[1]) {
							grew = true
						}
					}
				}
			}
		}
		texts := map[string]string{}
		for _, f := range files {
			texts[f.path] = f.text
		}
		// a parameter or local of the same name, or a method called that, isn't this name
		hidden := map[string]map[int]bool{}
		byFile := map[string][]use{}
		for _, u := range found {
			byFile[u.file] = append(byFile[u.file], u)
		}
		scoped := 0
		for f, us := range byFile {
			if importers[f] {
				var n int
				hidden[f], n = shadows(texts[f], jsxRe.MatchString(f), us)
				scoped += n
			}
		}
		if scoped > 0 {
			skippedNote = itoa(scoped) + " uses of " + from + " where a parameter or local of the same name hides it were left alone"
		}
		for _, u := range found {
			if u.key {
				continue
			}
			if !u.member {
				if importers[u.file] && !hidden[u.file][u.a] {
					edits = append(edits, u)
				}
				continue
			}
			t := texts[u.file]
			p := skipSpaceBack(t, u.a-1)
			p--
			p = skipSpaceBack(t, p)
			q := p
			for q >= 0 && isWordB(t[q]) {
				q--
			}
			if q+1 <= p+1 && spaces[u.file][t[q+1:p+1]] {
				edits = append(edits, u)
			}
		}
	} else if len(topDefs) > 1 {
		var fs []string
		for _, d := range topDefs {
			fs = append(fs, d.file)
		}
		return renamePlan{refused: from + " is defined in more than one file (" + strings.Join(fs, ", ") + "). Say which, e.g.: kempt rename " + from + " " + to + " --file " + topDefs[0].file}
	} else {
		return renamePlan{refused: "couldn't find where " + from + " is defined"}
	}

	// apply, from the end of each file backwards; `{ old }` shorthand keeps its key: `{ old: new }`
	out := map[string]string{}
	for _, f := range files {
		out[f.path] = f.text
	}
	byFile := NewObj()
	sorted := append([]use{}, edits...)
	sort.SliceStable(sorted, func(i, j int) bool {
		x, y := sorted[i], sorted[j]
		if x.file != y.file {
			return x.file < y.file
		}
		return y.a < x.a
	})
	for _, e := range sorted {
		t := out[e.file]
		c := around(t, e.a, e.b)
		shorthand := !e.member && !e.jsxSlot && (c.before == '{' || c.before == ',') && (c.after == '}' || c.after == ',') && opener(t, e.a) == "{"
		rep := to
		if shorthand {
			rep = from + ": " + to
		}
		out[e.file] = t[:e.a] + rep + t[e.b:]
		n, _ := byFile.Get(e.file)
		ni, _ := n.(int)
		byFile.Set(e.file, ni+1)
	}
	for _, f := range files {
		if out[f.path] == f.text {
			continue
		}
		if p := identAt(f.text, jsxRe.MatchString(f.path), to); p >= 0 {
			return renamePlan{refused: "can't rename to " + to + ": " + f.path + " already uses that name (line " + itoa(strings.Count(f.text[:p], "\n")+1) + "), and the rename would mix the two up"}
		}
	}
	pl := renamePlan{what: what, needsCheck: needsCheck, changes: len(edits), files: byFile, texts: out}
	if len(skipped) > 0 {
		pl.skipped = itoa(len(skipped)) + " uses of ." + from + " without a call were left alone: they may belong to other objects"
	}
	if skippedNote != "" {
		pl.skipped = skippedNote
	}
	return pl
}

func hasTopIn(ds []topDef, f string) bool {
	for _, d := range ds {
		if d.file == f {
			return true
		}
	}
	return false
}

// namedInBraces: /\{[^}]*(?<![\w$])name(?![\w$])[^}]*\}/ — some { … } (no } inside) that has name as a word.
func namedInBraces(s, name string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '{' {
			continue
		}
		j := strings.IndexByte(s[i+1:], '}')
		if j < 0 {
			return false
		}
		if hasWord(s[i+1:i+1+j], name) {
			return true
		}
	}
	return false
}

func allMatches(re interface {
	FindAllStringSubmatchIndex(string, int) [][]int
}, s string) [][]string {
	var out [][]string
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		g := make([]string, len(m)/2)
		for k := range g {
			if m[2*k] >= 0 {
				g[k] = s[m[2*k]:m[2*k+1]]
			}
		}
		out = append(out, g)
	}
	return out
}

// group: one (), [] or {} in a file, with where it closes and the group around it (-1: none).
type group struct{ open, close, parent int }

// bracketGroups: every bracket pair in the code of t, as the merger's scanner sees it (not in
// strings, comments, regexes or JSX text). An unclosed group runs to the end.
func bracketGroups(t string, jsx bool) []group {
	var gs []group
	var stack []int
	scanCode(t, jsx, nil, func(i int) {
		switch t[i] {
		case '(', '[', '{':
			p := -1
			if len(stack) > 0 {
				p = stack[len(stack)-1]
			}
			gs = append(gs, group{i, len(t), p})
			stack = append(stack, len(gs)-1)
		default:
			if len(stack) > 0 {
				gs[stack[len(stack)-1]].close = i
				stack = stack[:len(stack)-1]
			}
		}
	}, nil)
	return gs
}

// shadows: which plain uses of a top-level name, in one file, are not that name. A parameter
// or a local (const, let, var, function, class) of the same name hides it in the scope it's
// declared in, and `name(…) { … }` in an object or class is a method, a member. scoped counts
// the ones a local hides, which the plan leaves alone and says so.
func shadows(t string, jsx bool, us []use) (hidden map[int]bool, scoped int) {
	gs := bracketGroups(t, jsx)
	byOpen, closeOf := map[int]int{}, map[int]int{}
	for k, g := range gs {
		byOpen[g.open] = k
		closeOf[g.close] = k
	}
	inner := func(pos int) int { // the innermost group around pos
		k := sort.Search(len(gs), func(k int) bool { return gs[k].open >= pos }) - 1
		for k >= 0 && !(gs[k].open < pos && pos <= gs[k].close) {
			k = gs[k].parent
		}
		return k
	}
	wordBefore := func(p int) string { // the word ending at p, spaces skipped
		p = skipSpaceBack(t, p)
		q := p
		for q >= 0 && isWordB(t[q]) {
			q--
		}
		return t[q+1 : p+1]
	}
	lineEnd := func(p int) int { // a top-level expression runs to the next unindented line
		for p < len(t) {
			e := strings.IndexByte(t[p:], '\n')
			if e < 0 {
				return len(t)
			}
			p += e + 1
			if p < len(t) && !isSpaceAt(t, p) {
				return p
			}
		}
		return len(t)
	}
	// body: after a parameter list (or a lone parameter) ending at p, where the function ends:
	// its block, or its expression up to the end of the group around it; and whether it's an
	// arrow function.
	body := func(p, outer int) (int, bool, bool) {
		q := skipSpaceFwd(t, p)
		if at(t, q) == ':' { // a return type first
			d := 0
			for q++; q < len(t) && q < p+300; q++ {
				c := t[q]
				if d == 0 && (c == '{' || (c == '=' && at(t, q+1) == '>')) {
					break
				}
				switch c {
				case '(', '[', '<', '{':
					d++
				case ')', ']', '>', '}':
					d--
				case ';':
					return 0, false, false
				}
				if d < 0 {
					return 0, false, false
				}
			}
		}
		arrow := at(t, q) == '=' && at(t, q+1) == '>'
		if arrow {
			q = skipSpaceFwd(t, q+2)
			if at(t, q) != '{' {
				if outer >= 0 {
					return gs[outer].close, true, true
				}
				return lineEnd(q), true, true
			}
		}
		if g, ok := byOpen[q]; ok && t[q] == '{' {
			return gs[g].close, arrow, true
		}
		return 0, false, false
	}
	// scopeOf: what a declaration directly in group g covers: a block, or a for (…) and its body
	scopeOf := func(g int) (int, int, bool) {
		if g < 0 {
			return 0, 0, false // top level: the name itself
		}
		if t[gs[g].open] == '(' {
			if e, _, ok := body(gs[g].close+1, gs[g].parent); ok {
				return gs[g].open, e, true
			}
			// for (…) one statement: to the end of its line
			p := min(len(t), skipSpaceFwd(t, gs[g].close+1)) // (an unclosed group runs to the end)
			e := strings.IndexAny(t[p:], ";\n")
			if e < 0 {
				return gs[g].open, len(t), true
			}
			return gs[g].open, p + e, true
		}
		return gs[g].open, gs[g].close, true
	}
	modifier := map[string]bool{"async": true, "get": true, "set": true, "static": true, "public": true, "private": true, "protected": true, "override": true}
	// methodHead: the word ending at p starts a method in braces (`{ name(…) {`), not a call
	methodHead := func(p int) bool {
		b := skipSpaceBack(t, p-len(wordBefore(p)))
		g := inner(p)
		return g >= 0 && t[gs[g].open] == '{' && (b < 0 || strings.IndexByte("{,;}*", t[b]) >= 0 || modifier[wordBefore(b)])
	}
	params := func(g int) (int, int, bool) { // g as a function's ( … ): the function's scope
		if g < 0 || t[gs[g].open] != '(' {
			return 0, 0, false
		}
		e, arrow, ok := body(gs[g].close+1, gs[g].parent)
		if !ok {
			return 0, 0, false
		}
		// a call's ( … ) has a name or a closing bracket before it; a function's doesn't,
		// unless it's function name(…), catch (…) or a method
		b := skipSpaceBack(t, gs[g].open-1)
		switch w := wordBefore(gs[g].open - 1); {
		case w == "function" || w == "catch":
		case w == "if" || w == "while" || w == "for" || w == "switch" || w == "with":
			return 0, 0, false
		case w == "async" || w == "return" || w == "yield" || w == "await" || w == "case" || w == "of" || w == "in":
			if !arrow {
				return 0, 0, false
			}
		case w != "":
			if wordBefore(skipSpaceBack(t, b-len(w))) != "function" && !(!arrow && methodHead(b)) {
				return 0, 0, false
			}
		case b >= 0 && strings.IndexByte(")]>", t[b]) >= 0:
			if !(t[b] == '>' && arrow) { // <T>(…) => is a generic arrow function
				return 0, 0, false
			}
		default:
			if !arrow { // ( … ) on its own is only a function as (…) =>
				return 0, 0, false
			}
		}
		return gs[g].open, e, true
	}
	// fnScope: the body of the function around group g (var belongs to it, not to a block); -1 at top level
	fnScope := func(g int) int {
		for k := g; k >= 0; k = gs[k].parent {
			if t[gs[k].open] != '{' {
				continue
			}
			b := skipSpaceBack(t, gs[k].open-1)
			if at(t, b) == '>' && at(t, b-1) == '=' {
				return k // (…) => { … }
			}
			if at(t, b) == ')' {
				if pk, ok := closeOf[b]; ok {
					if _, _, isFn := params(pk); isFn {
						return k
					}
				}
			}
		}
		return -1
	}
	decl := map[string]bool{"const": true, "let": true, "var": true, "function": true, "class": true}
	type rng struct{ a, b int }
	var scopes []rng
	hidden = map[int]bool{}
	for _, u := range us {
		if u.member {
			continue
		}
		bp := skipSpaceBack(t, u.a-1)
		before, q := at(t, bp), skipSpaceFwd(t, u.b)
		after := at(t, q)
		g := inner(u.a)
		w := wordBefore(u.a - 1)
		if before == '*' {
			w = wordBefore(bp - 1) // function* name, *name() {}
		}
		switch {
		case decl[w] && (before != '*' || w == "function"):
			if w == "var" {
				g = fnScope(g)
				if g < 0 {
					scopes = append(scopes, rng{0, len(t)}) // a top-level var in a block: the module's own name
					break
				}
			}
			if a, b, ok := scopeOf(g); ok {
				scopes = append(scopes, rng{a, b})
			}
		case after == '=' && at(t, q+1) == '>' && (bp < 0 || strings.IndexByte("=(,[{};?|&!>", before) >= 0 || w == "return" || w == "async"): // name => …
			if e, _, ok := body(u.b, g); ok {
				scopes = append(scopes, rng{u.a, e})
			}
		case g >= 0 && t[gs[g].open] == '(' && (before == '(' || before == ',' || before == '.') && strings.IndexByte(",):=?", after) >= 0:
			if a, b, ok := params(g); ok {
				scopes = append(scopes, rng{a, b})
			}
		case g >= 0 && t[gs[g].open] != '(' && strings.IndexByte("{[,:.", before) >= 0 && strings.IndexByte(",}]=", after) >= 0:
			// in a destructuring pattern, of a declaration or of a parameter list
			o := gs[g].open
			if decl[wordBefore(o-1)] {
				if a, b, ok := scopeOf(gs[g].parent); ok {
					scopes = append(scopes, rng{a, b})
				}
			} else if c := at(t, skipSpaceBack(t, o-1)); c == '(' || c == ',' {
				if a, b, ok := params(gs[g].parent); ok {
					scopes = append(scopes, rng{a, b})
				}
			}
		case after == '(' && g >= 0 && t[gs[g].open] == '{' && (strings.IndexByte("{,;}*", before) >= 0 || modifier[w]):
			// name(…) { … } in braces: a method, a member and not the name
			if k, ok := byOpen[q]; ok {
				if _, _, isBody := body(gs[k].close+1, -1); isBody && at(t, skipSpaceFwd(t, gs[k].close+1)) != '=' {
					hidden[u.a] = true
				} else if !isBody && at(t, skipSpaceFwd(t, gs[k].close+1)) == ':' {
					hidden[u.a] = true // load(): void in a type literal or interface: a signature, a member
				}
			}
		}
	}
	for _, u := range us {
		if u.member || hidden[u.a] {
			continue
		}
		for _, s := range scopes {
			if s.a <= u.a && u.a <= s.b {
				hidden[u.a] = true
				if !u.key {
					scoped++
				}
				break
			}
		}
	}
	return hidden, scoped
}

// exportedLater: name is exported by an export list (`export { name }`, `export { name as x }`)
// or `export default name` somewhere in t, not only by `export` before its declaration.
func exportedLater(t, name string) bool {
	for _, m := range exportListRe.FindAllStringSubmatch(t, -1) {
		for _, part := range strings.Split(m[1], ",") {
			if f := strings.Fields(part); len(f) > 0 && f[0] == name {
				return true
			}
		}
	}
	for _, m := range exportDefaultRe.FindAllStringSubmatch(t, -1) {
		if m[1] == name {
			return true
		}
	}
	return false
}

var (
	exportListRe    = regexp.MustCompile(`(?m)^\s*export\s*\{([^}]*)\}\s*(?:;|$)`) // no "from": its own names
	exportDefaultRe = regexp.MustCompile(`(?m)^\s*export\s+default\s+([\w$]+)\s*;?\s*$`)
)

// ownReceiver: the .name at a is called on this, super or the class itself (cls.name), so it's
// surely that class's member.
func ownReceiver(t string, a int, cls string) bool {
	p := skipSpaceBack(t, a-1) // the dot
	p = skipSpaceBack(t, p-1)
	q := p
	for q >= 0 && isWordB(t[q]) {
		q--
	}
	w := t[q+1 : p+1]
	return (w == "this" || w == "super" || w == cls) && (q < 0 || t[q] != '.')
}

// identAt: where name first stands as an identifier of its own in the code of t (not after a
// dot, not in a string or comment), or -1.
func identAt(t string, jsx bool, name string) int {
	pos := -1
	lineDepths(t, jsx, func(a, b int, _ bool) {
		if pos < 0 && t[a:b] == name && !(a > 0 && t[skipSpaceBack(t, a-1)] == '.' && a > 1) {
			pos = a
		}
	})
	return pos
}
