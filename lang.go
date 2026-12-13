package main

// Language profiles: what kempt needs to know about a programming language to cut its files into
// named pieces (functions, methods, types, imports, fields). JavaScript and TypeScript have their
// own hand-tuned splitter (merge.go); every other language is one profile in the table below.
// From a profile come the same pieces, so merging by function, clash warnings and the
// breaks-together check work alike in every language. To add a language: write its profile,
// add its extensions to codeExts, and score it with bench/split.mjs and bench/stuck.mjs.

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// namer: a line that starts a piece -> the piece's key ("" = not this kind of line).
type namer struct {
	re  *regexp.Regexp
	key func(m []string) string
}

func nm(re string, key func(m []string) string) namer { return namer{regexp.MustCompile(re), key} }
func pre(p string) func(m []string) string            { return func(m []string) string { return p + m[1] } }

// holder: a top-level piece whose body is cut into pieces of its own (a class's methods, a
// struct's fields, an import block's imports), recognised by its first line of code.
type holder struct {
	head *regexp.Regexp
	kids []namer
	kid  func(firstCode string) bool // if given, every piece inside must pass, or the holder stays whole
}

type lang struct {
	name     string
	scan     scanOpts
	indented bool           // blocks by indentation (Python), not by brackets
	lead     []string       // line starts that belong to the piece below: comments, attributes, decorators
	notStart *regexp.Regexp // a line that carries on the statement above it (else:, }, ...)
	top      []namer        // keys of top-level pieces
	holders  []holder
	added    []namer        // keys for the pieces of a block both sides added (anywhere in the file)
	repeats  *regexp.Regexp // a lead line that lets a definition repeat its name (Python's @overload)
	defName  *regexp.Regexp
}

// codeExts: every file extension kempt splits by a profile here.
var codeExts = map[string]*lang{".go": goLang, ".py": pyLang, ".pyi": pyLang, ".rs": rustLang}

// langOf: the profile for a file, or nil (JavaScript and TypeScript go through splitCode's own path).
func langOf(file string) *lang { return codeExts[strings.ToLower(filepath.Ext(file))] }

var goKeywords = setOf(strings.Fields("break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var"))

// goField: a line that can be a struct field or an interface method (name type `tag`, an
// embedded type, Name(args) results), not a statement that strayed in.
func goField(l string) bool {
	if goKeywords[strings.TrimFunc(strings.SplitN(l, " ", 2)[0], func(r rune) bool { return r == '*' })] && !strings.HasPrefix(l, "interface") {
		return false
	}
	return goFieldRe.MatchString(l)
}

var goFieldRe = regexp.MustCompile(`^(?:[A-Za-z_]\w*(?:\s*,\s*[A-Za-z_]\w*)*\s+[^=:` + "`" + `]+(?:` + "`[^`]*`" + `)?|\*?[A-Za-z_][\w.]*(?:\[[^\]]*\])?(?:\s+` + "`[^`]*`" + `)?|[A-Za-z_]\w*(?:\[[^\]]*\])?\(.*|~?[\w.*\[\]]+(?:\s*\|\s*~?[\w.*\[\]]+)*)\s*(?://.*)?$`)

func matches(re string) func(string) bool { r := regexp.MustCompile(re); return r.MatchString }

var goLang = &lang{
	name: "go",
	scan: scanOpts{line: "//", block: true, backtick: true},
	lead: []string{"//", "/*"},
	top: []namer{
		nm(`^func\s*\(\s*(?:\w+\s+)?\*?\s*(\w+)(?:\[[^\]]*\])?\s*\)\s*(\w+)`, func(m []string) string { return "func:" + m[1] + "." + m[2] }),
		nm(`^func\s+(\w+)`, pre("func:")),
		nm(`^type\s+(\w+)`, pre("type:")),
		nm(`^(?:var|const)\s+(\w+)`, pre("var:")),
		nm(`^(var|const|type|import)\s*\(`, pre("block:")),
		nm(`^import\s+(?:[\w.]+\s+)?("[^"]*")`, pre("import:")),
		nm(`^package\s+(\w+)`, pre("package:")),
	},
	holders: []holder{
		{regexp.MustCompile(`^import\s*\(`), []namer{nm(`^(?:[\w.]+\s+)?("[^"]*")`, pre("import:"))}, matches(`^(?:[\w.]+\s+)?"`)},
		{regexp.MustCompile(`^(?:var|const)\s*\(`), []namer{nm(`^(\w+)`, pre("var:"))}, nil},
		{regexp.MustCompile(`^type\s*\(`), []namer{nm(`^(\w+)`, pre("type:"))}, nil},
		{regexp.MustCompile(`^type\s+\w+(?:\[[^\]]*\])?\s+(?:struct|interface)\s*\{`), []namer{nm(`^\*?([\w.]+)`, pre("m:"))}, goField},
	},
	added: []namer{
		nm(`^func\s*\(\s*(?:\w+\s+)?\*?\s*(\w+)(?:\[[^\]]*\])?\s*\)\s*(\w+)`, func(m []string) string { return "func:" + m[1] + "." + m[2] }),
		nm(`^func\s+(\w+)`, pre("func:")),
		nm(`^type\s+(\w+)`, pre("type:")),
		nm(`^(?:var|const)\s+(\w+)`, pre("var:")),
		nm(`^import\s+(?:[\w.]+\s+)?("[^"]*")`, pre("import:")),
		nm(`^(?:[\w.]+\s+)?("[^"]*")\s*$`, pre("import:")),
		// a field of a struct (name type), not a statement
		nm(`^([A-Za-z_]\w*)\s+[\w*\[\]][\w.*\[\]{}, ]*(?:\s+`+"`[^`]*`"+`)?\s*(?://.*)?$`, func(m []string) string {
			if goKeywords[m[1]] {
				return ""
			}
			return "m:" + m[1]
		}),
	},
	defName: regexp.MustCompile(`^(?:func|type|var|m):(?:\w+\.)?(\w+)`),
}

var pyLang = &lang{
	name:     "python",
	scan:     scanOpts{line: "#", triple: true, backslash: true},
	indented: true,
	lead:     []string{"#", "@"},
	notStart: regexp.MustCompile(`^(?:else|elif|except|finally)\b|^[)\]}]`),
	top: []namer{
		nm(`^(?:async\s+)?def\s+(\w+)`, pre("def:")),
		nm(`^class\s+(\w+)`, pre("class:")),
		nm(`^import\s+([\w.]+)`, pre("import:")),
		nm(`^from\s+([\w.]+)\s+import\b`, pre("import:")),
		nm(`^(\w+)\s*(?::[^=]*)?=[^=]`, pre("var:")),
	},
	holders: []holder{
		{regexp.MustCompile(`^class\s+\w+`), []namer{
			nm(`^(?:async\s+)?def\s+(\w+)`, pre("m:")),
			nm(`^class\s+(\w+)`, pre("m:")),
			nm(`^(\w+)\s*(?::[^=]*)?=[^=]`, pre("m:")),
		}, nil},
	},
	added: []namer{
		nm(`^(?:async\s+)?def\s+(\w+)`, pre("def:")),
		nm(`^class\s+(\w+)`, pre("class:")),
		nm(`^import\s+([\w.]+)`, pre("import:")),
		nm(`^from\s+([\w.]+)\s+import\b`, pre("import:")),
	},
	repeats: regexp.MustCompile(`^\s*@(?:\w+\.)*overload\b`),
	defName: regexp.MustCompile(`^(?:def|class|var|m):(\w+)`),
}

const rustVis = `(?:pub(?:\s*\([^)]*\))?\s+)?(?:default\s+)?(?:const\s+)?(?:async\s+)?(?:unsafe\s+)?(?:extern\s+"[^"]*"\s+)?`

var rustItems = []namer{
	nm(`^`+rustVis+`fn\s+(\w+)`, pre("fn:")),
	nm(`^`+rustVis+`(struct|enum|union|trait|type|mod)\s+(\w+)`, func(m []string) string { return m[1] + ":" + m[2] }),
	nm(`^`+rustVis+`(?:const|static)\s+(?:mut\s+)?(\w+)`, pre("var:")),
	nm(`^macro_rules!\s*(\w+)`, pre("macro:")),
	nm(`^`+rustVis+`impl\b\s*(.*?)\s*(?:\{|where\b|$)`, func(m []string) string { return "impl:" + rustImpl(m[1]) }),
	nm(`^`+rustVis+`use\s+([^;]+)`, func(m []string) string { return "use:" + strings.Join(strings.Fields(m[1]), "") }),
	nm(`^extern\s+crate\s+(\w+)`, pre("use:")),
}

// rustImpl: an impl's name as people say it: "Display for P", from "<'a> fmt::Display for P<'a>".
func rustImpl(s string) string {
	for {
		t := rustGenerics.ReplaceAllString(s, "")
		if t == s {
			break
		}
		s = t
	}
	return strings.Join(strings.Fields(rustPath.ReplaceAllString(s, "")), " ")
}

var rustGenerics, rustPath = regexp.MustCompile(`<[^<>]*>`), regexp.MustCompile(`\b\w+::`)

// rustVariant: a line that can start an enum variant (Name, Name(..), Name { .. }, Name = 1).
func rustVariant(l string) bool {
	m := rustVariantRe.FindStringSubmatch(l)
	return m != nil && !rustKeywords[m[1]]
}

var (
	rustVariantRe = regexp.MustCompile(`^([A-Za-z_]\w*)\s*(?:[({=,]|$|//)`)
	rustKeywords  = setOf(strings.Fields("as break const continue crate else enum extern fn for if impl in let loop match mod move mut pub ref return self static struct super trait type unsafe use where while async await dyn"))
)

var rustLang = &lang{
	name: "rust",
	scan: scanOpts{line: "//", block: true, nested: true, rust: true},
	lead: []string{"//", "/*", "#["},
	top:  rustItems,
	holders: []holder{
		{regexp.MustCompile(`^` + rustVis + `(?:impl|trait|mod)\b`), []namer{
			nm(`^`+rustVis+`fn\s+(\w+)`, pre("m:")),
			nm(`^`+rustVis+`(?:const|static|type)\s+(\w+)`, pre("m:")),
		}, nil},
		{regexp.MustCompile(`^` + rustVis + `(?:struct|union)\s+\w+[^;(]*\{\s*$`), []namer{nm(`^(?:pub(?:\s*\([^)]*\))?\s+)?(\w+)\s*:`, pre("m:"))}, matches(`^(?:pub(?:\s*\([^)]*\))?\s+)?\w+\s*:[^:]`)},
		{regexp.MustCompile(`^` + rustVis + `enum\s+\w+[^;]*\{\s*$`), []namer{nm(`^(\w+)`, pre("m:"))}, rustVariant},
	},
	added: append(append([]namer{}, rustItems...),
		nm(`^(?:pub(?:\s*\([^)]*\))?\s+)?(\w+)\s*:\s*[^:]`, pre("m:"))),
	defName: regexp.MustCompile(`^(?:fn|struct|enum|union|trait|type|mod|var|macro|m):(\w+)`),
}

// ---------- reading a file: brackets, strings and comments ----------

type scanOpts struct {
	literal   func(a, b int)
	line      string // line comment
	block     bool   // /* */ comments
	nested    bool   // block comments nest (Rust)
	backtick  bool   // `raw strings` that span lines (Go)
	triple    bool   // ''' and """ strings that span lines; ' and " are both strings (Python)
	backslash bool   // a \ at the end of a line carries the statement on (Python)
	rust      bool   // "strings" span lines, r#"raw"#, 'c' chars beside 'lifetimes
}

// scanLang: lineDepths for a profile's language. onIdent, if given, gets every name in code;
// onBracket every bracket.
func scanLang(text string, o *scanOpts, onIdent func(a, b int), onBracket func(i int)) []depthLine {
	out := make([]depthLine, 1, strings.Count(text, "\n")+1)
	depth, n := 0, len(text)
	nl := func(inside bool) { out = append(out, depthLine{depth, inside}) }
	// skip to the end of a string opened at i (quote q, len(q) bytes); multi: may span lines
	str := func(i int, q string, multi, esc bool) int {
		for j := i + len(q); j < n; j++ {
			c := text[j]
			if esc && c == '\\' {
				if j+1 < n && text[j+1] == '\n' {
					nl(true)
				}
				j++
				continue
			}
			if c == '\n' {
				if !multi {
					return j - 1 // an unclosed string ends with its line
				}
				nl(true)
				continue
			}
			if c == q[0] && strings.HasPrefix(text[j:], q) {
				if o.literal != nil && len(q) == 1 {
					o.literal(i, j+1)
				}
				return j + len(q) - 1
			}
		}
		return n
	}
	for i := 0; i < n; i++ {
		c := text[i]
		switch {
		case c == '\n':
			nl(false)
		case isStartB(c) && !wordAt(text, i-1):
			j := i + 1
			for j < n && isWordB(text[j]) {
				j++
			}
			if o.rust && j < n && (text[j] == '"' || text[j] == '#') && (text[i:j] == "r" || text[i:j] == "br" || text[i:j] == "cr") {
				k := j // r#"…"#: as many # after the closing quote as before the opening one
				for k < n && text[k] == '#' {
					k++
				}
				if k < n && text[k] == '"' {
					closer := `"` + text[j:k]
					e := strings.Index(text[k+1:], closer)
					end := n
					if e >= 0 {
						end = k + 1 + e + len(closer)
					}
					for c := strings.Count(text[k:min(end, n)], "\n"); c > 0; c-- {
						nl(true)
					}
					i = end - 1
					continue
				}
			}
			if onIdent != nil {
				onIdent(i, j)
			}
			i = j - 1
		case strings.HasPrefix(text[i:], o.line):
			if e := strings.IndexByte(text[i:], '\n'); e < 0 {
				i = n
			} else {
				i += e - 1
			}
		case o.block && c == '/' && at(text, i+1) == '*':
			d := 0
			j := i
			for ; j < n; j++ {
				if text[j] == '/' && at(text, j+1) == '*' && (d == 0 || o.nested) {
					d++
					j++
				} else if text[j] == '*' && at(text, j+1) == '/' {
					d--
					j++
					if d == 0 {
						break
					}
				} else if text[j] == '\n' {
					nl(true)
				}
			}
			i = j
		case c == '"':
			if o.triple && strings.HasPrefix(text[i:], `"""`) {
				i = str(i, `"""`, true, true)
			} else {
				i = str(i, `"`, o.rust, true)
			}
		case c == '\'':
			switch {
			case o.triple && strings.HasPrefix(text[i:], `'''`):
				i = str(i, `'''`, true, true)
			case o.rust:
				// 'x', '\n', '\u{1F600}' or 'ß' is a char; 'a (no closing quote) a lifetime
				if at(text, i+1) == '\\' {
					i = str(i, `'`, false, true)
				} else if r, w := decodeAt(text, i+1); r != '\n' && at(text, i+1+w) == '\'' {
					i += w + 1
				}
			default:
				i = str(i, `'`, false, true)
			}
		case c == '`' && o.backtick:
			i = str(i, "`", true, false)
		case c == '\\' && o.backslash && at(text, i+1) == '\n':
			i++
			nl(true)
		case c == '{' || c == '(' || c == '[':
			if onBracket != nil {
				onBracket(i)
			}
			depth++
		case c == '}' || c == ')' || c == ']':
			if onBracket != nil {
				onBracket(i)
			}
			depth--
		}
	}
	return out
}

func (lg *lang) depths(text string) []depthLine { return scanLang(text, &lg.scan, nil, nil) }

// ---------- cutting a file into pieces ----------

func (lg *lang) codeStart(l string) bool {
	t := jsTrimStart(l)
	if t == "" || strings.IndexByte("}])", t[0]) >= 0 {
		return false
	}
	for _, p := range lg.lead {
		if strings.HasPrefix(t, p) {
			return false
		}
	}
	return lg.notStart == nil || !lg.notStart.MatchString(t)
}

func (lg *lang) isLead(l string) bool {
	t := jsTrimStart(l)
	if t == "" {
		return true
	}
	for _, p := range lg.lead {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// cut: cutWith, where a definition marked as one that repeats (an @overload) is keyed as such.
func (lg *lang) cut(lines []string, span func(a, b int) string, depths []depthLine, from, to, depth, indent int, keyOf func(string) (string, bool)) []*piece {
	ps := cutWith(lg, lines, span, depths, from, to, depth, indent, keyOf)
	if lg.repeats != nil {
		for _, p := range ps {
			for _, l := range lines[p.s:p.e] {
				if lg.codeStart(l) {
					break
				}
				if lg.repeats.MatchString(l) && definesName(p.key) {
					p.key = "overload:" + p.key[strings.IndexByte(p.key, ':')+1:]
					break
				}
			}
		}
	}
	return ps
}

func keyBy(ns []namer) func(string) (string, bool) {
	return func(l string) (string, bool) {
		for _, n := range ns {
			if m := match(n.re, l); m != nil {
				if k := n.key(m); k != "" && !strings.HasSuffix(k, ":_") { // _ names nothing: it can repeat
					return k, true
				}
			}
		}
		return "", false
	}
}

// split: the file's pieces, as splitCode makes them for JavaScript; nil if its brackets don't balance.
func (lg *lang) split(text string) []*piece {
	lines := splitLines(text)
	off := make([]int, len(lines)+1)
	for i, l := range lines {
		off[i+1] = off[i] + len(l)
	}
	span := func(a, b int) string { return text[off[a]:off[b]] }
	depths := lg.depths(text)
	if last := depths[len(depths)-1]; last.depth != 0 && strings.HasSuffix(text, "\n") {
		return nil
	}
	var res []*piece
	for _, p := range lg.cut(lines, span, depths, 0, len(lines), 0, 0, keyBy(lg.top)) {
		plain := &piece{key: p.key, text: p.text}
		var h *holder
		for k := range lg.holders {
			if lg.holders[k].head.MatchString(p.firstCode) {
				h = &lg.holders[k]
				break
			}
		}
		if h == nil {
			res = append(res, plain)
			continue
		}
		fc := p.s
		for fc < p.e && !lg.codeStart(lines[fc]) {
			fc++
		}
		var open, cl, kidDepth int // body: lines open+1 .. cl
		if lg.indented {
			open = fc // the header ends where the brackets close: class X(A,\n B):
			for open+1 < p.e && (depths[open+1].depth != 0 || depths[open+1].inside) {
				open++
			}
			cl = p.e
		} else {
			open = fc
			for open < p.e && !(open+1 < len(depths) && depths[open+1].depth == 1) {
				open++
			}
			cl = p.e - 1
			for cl > open && !(len(lines[cl]) > 0 && (lines[cl][0] == '}' || lines[cl][0] == ')')) {
				cl--
			}
			kidDepth = 1
		}
		if open >= p.e || cl <= open+1 {
			res = append(res, plain)
			continue
		}
		first := -1
		for k := open + 1; k < cl; k++ {
			if lg.codeStart(lines[k]) && !depths[k].inside && depths[k].depth == kidDepth {
				first = k
				break
			}
		}
		if first < 0 {
			res = append(res, plain)
			continue
		}
		kids, stray := []*piece{}, false
		for _, k := range lg.cut(lines, span, depths, open+1, cl, kidDepth, indentOf(lines[first]), keyBy(h.kids)) {
			kids = append(kids, &piece{key: k.key, text: k.text})
			stray = stray || h.kid != nil && k.firstCode != "" && !h.kid(k.firstCode)
		}
		if stray {
			res = append(res, plain)
			continue
		}
		res = append(res, &piece{key: p.key, head: span(p.s, open+1), kids: kids, tail: span(cl, p.e)})
	}
	return res
}

// addedPieces: lines both sides added, cut at the indent of their first line of code.
func (lg *lang) addedPieces(ls []string) []*piece {
	text := strings.Join(ls, "")
	off := make([]int, len(ls)+1)
	for i, l := range ls {
		off[i+1] = off[i] + len(l)
	}
	indent := 0
	for _, l := range ls {
		if lg.codeStart(l) {
			indent = indentOf(l)
			break
		}
	}
	return lg.cut(ls, func(a, b int) string { return text[off[a]:off[b]] }, lg.depths(text), 0, len(ls), 0, indent, keyBy(lg.added))
}

// whole: can an added block stand on its own (brackets balanced, not the tail of a statement,
// and in an indented language no line less indented than its first)?
func (lg *lang) whole(t string) bool {
	d := lg.depths(t)
	if last := d[len(d)-1]; last.depth != 0 || last.inside {
		return false
	}
	ls := splitLines(t)
	ind := -1
	for k, l := range ls {
		// brackets that net to zero aren't enough: "},\n{" closes one thing and opens another
		if d[k].depth < 0 || d[k+1].depth < 0 || d[k].depth == 0 && !d[k].inside && strings.IndexByte("}])", at(jsTrimStart(l), 0)) >= 0 {
			return false
		}
		if jsTrim(l) == "" || lg.isLead(l) || d[k].inside || d[k].depth > 0 {
			continue
		}
		if ind < 0 {
			if !lg.codeStart(l) {
				return false
			}
			ind = indentOf(l)
		} else if lg.indented && indentOf(l) < ind {
			return false
		}
	}
	if lg.indented { // a block can't end on a header whose body is missing
		for k := len(ls) - 1; k >= 0; k-- {
			if l := jsTrim(ls[k]); l != "" && !lg.isLead(ls[k]) {
				return !strings.HasSuffix(l, ":")
			}
		}
	}
	return true
}

// lineName: the name a line would give the piece it starts, loosely ("" for none).
func (lg *lang) lineName(l string) string {
	if k, ok := keyBy(lg.added)(l); ok && definesName(k) {
		return k
	}
	return ""
}

// rewriteBoth: did both sides change one and the same line of base, each its own way? Then the
// two disagree, whatever pieces the changed lines now fall into (in Python, a line moved to
// column 0 leaves its function), and only a person can say which is right.
func rewriteBoth(base, ours, theirs string) bool {
	d := &ider{map[string]int{}}
	B := d.ids(diffLines(base))
	O, T := diffLines(ours), diffLines(theirs)
	ho, ht := diff(B, d.ids(O)), diff(B, d.ids(T))
	for _, x := range ho {
		for _, y := range ht {
			if x.a0 < y.a1 && y.a0 < x.a1 && strings.Join(O[x.b0:x.b1], "") != strings.Join(T[y.b0:y.b1], "") {
				return true
			}
		}
	}
	return false
}

// Python binds imports by local name. Two different modules may export
// the same name, and an alias can hide the collision.
func pythonBindings(text string) map[string]string {
	out := map[string]string{}
	lines := splitLines(text)
	depths := pyLang.depths(text)
	top := keyBy(pyLang.top)
	for i, line := range lines {
		if depths[i].inside || depths[i].depth != 0 || indentOf(line) != 0 {
			continue
		}
		key, ok := top(line)
		if !ok {
			continue
		}
		kind, name, _ := strings.Cut(key, ":")
		if kind != "import" {
			out[name] = kind
			continue
		}
		var parts []string
		for j := i; j < len(lines); j++ {
			part, _, _ := strings.Cut(lines[j], "#")
			parts = append(parts, strings.TrimRight(part, " \t\r\n\\"))
			if j+1 >= len(depths) || (!depths[j+1].inside && depths[j+1].depth == 0) {
				break
			}
		}
		from := ""
		list := strings.Join(parts, " ")
		if strings.HasPrefix(line, "from") {
			from = name
			list = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(list[4:]), name))
		}
		list = strings.TrimPrefix(list, "import")
		for _, item := range strings.Split(strings.Trim(list, " ()\t"), ",") {
			fields := strings.Fields(item)
			if len(fields) == 0 {
				continue
			}
			symbol := fields[0]
			local := symbol
			if len(fields) == 3 && fields[1] == "as" {
				local = fields[2]
			} else if from == "" {
				// import a.b and import a.c both bind the same package a.
				local, _, _ = strings.Cut(symbol, ".")
				symbol = local
			}
			out[local] = "import:" + from + ":" + symbol
		}
	}
	return out
}

func pythonImportClash(base, ours, theirs string) string {
	if !strings.Contains(ours, "import") && !strings.Contains(theirs, "import") {
		return ""
	}
	return conflictingBinding(pythonBindings(base), pythonBindings(ours), pythonBindings(theirs))
}

func conflictingBinding(prior, a, b map[string]string) string {
	for name, x := range a {
		y, ok := b[name]
		if ok && x != y && prior[name] != x && prior[name] != y && (strings.HasPrefix(x, "import:") || strings.HasPrefix(y, "import:")) {
			return name
		}
	}
	return ""
}

// Python's \xNN denotes a Unicode code point, even above ASCII.
func pythonStringKey(s string) (string, bool) {
	if !strings.Contains(s, "\\") {
		return s, true
	}
	var key strings.Builder
	for len(s) > 0 {
		if strings.HasPrefix(s, "\\\n") {
			s = s[2:]
			continue
		}
		var quote byte
		if len(s) > 1 && s[0] == '\\' && (s[1] == '\'' || s[1] == '"') {
			quote = s[1]
		}
		r, _, rest, err := strconv.UnquoteChar(s, quote)
		if err != nil {
			return "", false
		}
		key.WriteRune(r)
		s = rest
	}
	return key.String(), true
}

// A clean line merge can still hide a dictionary entry. Count repeated
// literal keys within each pair of braces, including nested dictionaries.
func repeatedPythonKeys(text string) map[string]int {
	var scopes []map[string]bool
	repeats := map[string]int{}
	scan := pyLang.scan
	scan.literal = func(a, b int) {
		if len(scopes) == 0 || scopes[len(scopes)-1] == nil || !strings.HasPrefix(strings.TrimLeft(text[b:], " \t"), ":") {
			return
		}
		// Only plain string literals, never bytes, f-strings or computed keys.
		before := text[:a]
		raw := strings.HasSuffix(before, "r") || strings.HasSuffix(before, "R")
		if raw || strings.HasSuffix(before, "u") || strings.HasSuffix(before, "U") {
			before = before[:len(before)-1]
		}
		before = strings.TrimRight(before, " \t")
		if before == "" || !strings.ContainsRune("{,\n", rune(before[len(before)-1])) {
			return
		}
		key := text[a+1 : b-1]
		if !raw {
			var ok bool
			if key, ok = pythonStringKey(key); !ok {
				return
			}
		}
		seen := scopes[len(scopes)-1]
		if seen[key] {
			repeats[key]++
		}
		seen[key] = true
	}
	scanLang(text, &scan, nil, func(i int) {
		switch text[i] {
		case '{':
			scopes = append(scopes, map[string]bool{})
		case '(', '[':
			scopes = append(scopes, nil)
		default:
			if len(scopes) > 0 {
				scopes = scopes[:len(scopes)-1]
			}
		}
	})
	return repeats
}
