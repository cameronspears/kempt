package main

// Code-aware three-way merge. Git merges line by line, so two agents touching neighbouring
// lines, or adding things at the same spot, "conflict" even when their work is independent.
// Here a file is split into named pieces (functions, methods, types, sections). Pieces merge
// by name; only two edits to the *same* piece fall back to a line merge.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// Plain git line merge.
func lineMerge(ours, base, theirs string) (mergeText, error) {
	dir, err := os.MkdirTemp("", "merge-")
	if err != nil {
		return mergeText{}, err
	}
	defer os.RemoveAll(dir)
	var p []string
	for i, n := range []string{"o", "b", "t"} {
		f := filepath.Join(dir, n)
		if err := os.WriteFile(f, []byte([]string{ours, base, theirs}[i]), 0o644); err != nil {
			return mergeText{}, err
		}
		p = append(p, f)
	}
	// labelled like kempt's own conflicts (without labels git would print the temp files' paths)
	done := traced("git merge-file")
	out, err := exec.Command(gitBin(), append([]string{"merge-file", "-p", "-L", "ours", "-L", "base", "-L", "theirs"}, p...)...).Output()
	done()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok && e.ExitCode() > 0 && e.ExitCode() < 128 {
			return mergeText{string(out), true}, nil
		}
		return mergeText{}, err
	}
	return mergeText{string(out), false}, nil
}

// ---------- splitting files into named pieces ----------
// A piece: key + text, or for a class: key + head + kids + tail.
type piece struct {
	key        string
	text       string
	head, tail string
	kids       []*piece
	s, e       int    // line range while cutting
	firstCode  string // while cutting
}

func (p *piece) render() string {
	if p.kids == nil {
		return p.text
	}
	var b strings.Builder
	b.WriteString(p.head)
	for _, k := range p.kids {
		b.WriteString(k.render())
	}
	b.WriteString(p.tail)
	return b.String()
}

type depthLine struct {
	depth  int
	inside bool
}

// Character kinds for the scanner's fast path. kSlow: the full scanner decides.
const (
	kSlow byte = iota
	kWord
	kSpace
	kNewline
	kOpen
	kClose
	kOther
)

var scanKind = func() (t [256]byte) {
	for c := 0; c < 256; c++ {
		b := byte(c)
		switch {
		case isWordB(b):
			t[c] = kWord
		case b == ' ' || b == '\t' || b == '\r':
			t[c] = kSpace
		case b == '\n':
			t[c] = kNewline
		case b == '{' || b == '(' || b == '[':
			t[c] = kOpen
		case b == ')' || b == ']':
			t[c] = kClose
		case strings.IndexByte("/<\"'`!}", b) >= 0:
			t[c] = kSlow
		default:
			t[c] = kOther
		}
	}
	return
}()

const regexAfter = "(,=:[!&|?{};+-*%<>~^" // a '/' after one of these starts a regex, not a division

// lineDepths: a small scanner (no dependencies). It tracks brackets, strings, template
// literals, comments and regexes, and notes the bracket depth at the start of every line.
// onIdent(start, end, jsxSlot), if given, is called for every identifier in code.
func lineDepths(text string, jsx bool, onIdent func(a, b int, jsxSlot bool)) []depthLine {
	return scanCode(text, jsx, onIdent, nil, nil)
}

// scanCode: lineDepths, and onBracket(i), if given, is called for every bracket in code (the
// ${ and } of a template's slots included).
func scanCode(text string, jsx bool, onIdent func(a, b int, jsxSlot bool), onBracket, onMember func(i int)) []depthLine {
	bracket := func(i int) {
		if onBracket != nil {
			onBracket(i)
		}
	}
	out := make([]depthLine, 1, strings.Count(text, "\n")+1)
	depth, i, n := 0, 0, len(text)
	var prev byte // 0 = nothing yet, 'x' = a value
	var stack []int
	skipString := func(q byte) {
		i++
		for i < n {
			d := text[i]
			if d == q {
				break
			}
			if d == '\\' {
				i++
				if at(text, i) == '\n' { // a line continuation: the string goes on below
					out = append(out, depthLine{depth, true})
				}
			} else if d == '\n' {
				i--
				break
			}
			i++
		}
	}
	skipTemplate := func() bool {
		i++
		for i < n {
			c := text[i]
			if c == '\\' {
				if at(text, i+1) == '\n' {
					out = append(out, depthLine{depth, true})
				}
				i += 2
				continue
			}
			if c == '`' {
				return false
			}
			if c == '$' && at(text, i+1) == '{' {
				i++
				return true
			}
			if c == '\n' {
				out = append(out, depthLine{depth, true})
			}
			i++
		}
		return false
	}
	nl := func() { out = append(out, depthLine{depth, true}) }
	ident := func(jsxSlot bool) {
		j := i + 1
		for j < n && isWordB(text[j]) {
			j++
		}
		if onIdent != nil {
			onIdent(i, j, jsxSlot)
		}
		i = j - 1
	}
	startsName := func() bool { return startAt(text, i) && !wordAt(text, i-1) }
	var skipJsx func()
	var jsxStart func() bool
	skipExpr := func() {
		d := 0
		for ; i < n; i++ {
			c := text[i]
			switch {
			case c == '\n':
				nl()
			case c == '"' || c == '\'':
				skipString(c)
			case c == '`':
				for {
					i++
					if !(i < n && text[i] != '`') {
						break
					}
					if text[i] == '\\' {
						i++
					}
					if at(text, i) == '\n' {
						nl()
					}
				}
			case c == '/' && at(text, i+1) == '/':
				for i < n && at(text, i+1) != '\n' {
					i++
				}
			case c == '/' && at(text, i+1) == '*':
				i += 2
				for i < n && !(text[i] == '*' && at(text, i+1) == '/') {
					if text[i] == '\n' {
						nl()
					}
					i++
				}
				i++
			case c == '<' && jsxStart():
				skipJsx()
			case startsName():
				ident(d == 1)
			case c == '{':
				bracket(i)
				d++
			case c == '}':
				bracket(i)
				d--
				if d == 0 {
					return
				}
			case c == '(' || c == ')' || c == '[' || c == ']':
				bracket(i)
			}
		}
	}
	tag := func() bool { // at '<' of an opening tag; true if self-closing
		if startAt(text, i+1) {
			i++
			ident(false)
			for at(text, i+1) == '.' && startAt(text, i+2) {
				i += 2
				ident(false)
			}
		}
		for i++; i < n; i++ {
			c := text[i]
			switch {
			case c == '\n':
				nl()
			case c == '/' && at(text, i+1) == '/':
				for i < n && at(text, i+1) != '\n' {
					i++
				}
			case c == '/' && at(text, i+1) == '*':
				i += 2
				for i < n && !(text[i] == '*' && at(text, i+1) == '/') {
					if text[i] == '\n' {
						nl()
					}
					i++
				}
				i++
			case c == '"' || c == '\'':
				q := c
				for {
					i++
					if !(i < n && text[i] != q) {
						break
					}
					if text[i] == '\n' {
						nl()
					}
				}
			case c == '{':
				skipExpr()
			case c == '/' && at(text, i+1) == '>':
				i++
				return true
			case c == '>':
				return false
			}
		}
		return true
	}
	letterOrGt := func(k int) bool { // /[A-Za-z>]/.test(text[k]); past the end JavaScript tests "undefined"
		if k >= n {
			return true
		}
		c := text[k]
		return c == '>' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
	}
	skipJsx = func() {
		if tag() {
			return
		}
		nest := 1
		for k := i + 1; k < n; k++ {
			i = k
			c := text[i]
			switch {
			case c == '\n':
				nl()
			case c == '{':
				skipExpr()
				k = i
			case c == '<' && at(text, i+1) == '/':
				i += 2
				if startsName() {
					ident(false)
					i++
				}
				for i < n && (isWordB(text[i]) || strings.IndexByte(".:- \t", text[i]) >= 0) {
					i++
				}
				if at(text, i) != '>' {
					i-- // a closer still being typed: what follows is code again
				}
				k = i
				nest--
				if nest == 0 {
					return
				}
			case c == '<' && letterOrGt(i+1):
				if !tag() {
					nest++
				}
				k = i
			}
		}
	}
	jsxTypeArg := jsre(`^<[\w$.]+\s*(,|extends\b)`)
	jsxKw := jsre(`\b(return|default|yield|await)$`)
	jsxStart = func() bool {
		if !jsx || i+1 >= n {
			return false
		}
		c := text[i+1]
		if !(c == '>' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return false
		}
		if jsxTypeArg.MatchString(text[i:min(n, i+40)]) {
			return false
		}
		return prev == 0 || strings.IndexByte("(,=:[!&|?{};>", prev) >= 0 || jsxKw.MatchString(jsTrimEnd(text[max(0, i-8):i]))
	}
	kwBefore := jsre(`\b(return|typeof|case|do|else|in|of|void|yield|await)$`)
	for ; i < n; i++ {
		if onIdent == nil && onBracket == nil && onMember == nil {
			// Fast path for ordinary characters, with the position in a local so it stays in a
			// register (the helpers above share i, which keeps it in memory). Anything that
			// needs them (quotes, comments, regexes, JSX, template closers, !) falls through.
			k, d, p := i, depth, prev
		fast:
			for ; k < n; k++ {
				c := text[k]
				switch scanKind[c] {
				case kWord:
					p = 'x'
				case kSpace:
				case kNewline:
					out = append(out, depthLine{d, false})
				case kOpen:
					d++
					p = c
				case kClose:
					d--
					p = c
				case kOther:
					p = c
				default:
					break fast
				}
			}
			i, depth, prev = k, d, p
			if i >= n {
				break
			}
		}
		c := text[i]
		if c == '\n' {
			out = append(out, depthLine{depth, false})
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' {
			continue
		}
		// Comments leave prev intact, so a key after a comment still
		// starts a member. Ignore the comment opener itself.
		if onMember != nil && (prev == '{' || prev == ',') && c != '/' {
			onMember(i)
		}
		if isStartB(c) && !wordAt(text, i-1) { // most of a file: names
			ident(false)
			prev = 'x'
			continue
		}
		if c == '<' && jsxStart() {
			skipJsx()
			prev = 'x'
			continue
		}
		if c == '/' && at(text, i+1) == '/' {
			if e := strings.IndexByte(text[i:], '\n'); e < 0 {
				i = n
			} else {
				i = i + e - 1
			}
			continue
		}
		if c == '/' && at(text, i+1) == '*' {
			end := n
			if e := strings.Index(text[i+2:], "*/"); e >= 0 {
				end = i + 2 + e
			}
			for k := i + 2; k < end; k++ {
				if text[k] == '\n' {
					out = append(out, depthLine{depth, true})
				}
			}
			i = end + 1
			continue
		}
		if c == '"' || c == '\'' {
			skipString(c)
			prev = 'x'
			continue
		}
		if c == '`' {
			if skipTemplate() {
				bracket(i)
				stack = append(stack, depth)
				depth++
			}
			prev = 'x'
			continue
		}
		if c == '/' && (prev == 0 || strings.IndexByte(regexAfter, prev) >= 0 || (prev == 'x' && kwBefore.MatchString(jsTrimEnd(text[max(0, i-7):i])))) {
			i++
			cls := false
			for i < n && text[i] != '\n' {
				d := text[i]
				if d == '\\' && at(text, i+1) != '\n' {
					i++
				} else if d == '[' {
					cls = true
				} else if d == ']' {
					cls = false
				} else if d == '/' && !cls {
					break
				}
				i++
			}
			if at(text, i) == '\n' {
				i--
			}
			prev = 'x'
			continue
		}
		if c == '{' || c == '(' || c == '[' {
			bracket(i)
			depth++
		} else if c == '}' || c == ')' || c == ']' {
			bracket(i)
			depth--
			if c == '}' && len(stack) > 0 && stack[len(stack)-1] == depth {
				stack = stack[:len(stack)-1]
				if skipTemplate() {
					bracket(i)
					stack = append(stack, depth)
					depth++
				}
			}
		}
		if isWordB(c) || (c == '!' && (prev == 'x' || prev == ')' || prev == ']')) {
			prev = 'x'
		} else {
			prev = c
		}
	}
	return out
}

var topName = []struct {
	re  string
	key func(m []string) string
}{
	{`^(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?(?:async\s+)?(function\*?|class|interface|type|enum|namespace)\s+([\w$]+)`, func(m []string) string { return m[1] + ":" + m[2] }},
	{`^(?:export\s+)?(?:declare\s+)?(?:const|let|var)\s+([\w$]+|\{[^}]*\}|\[[^\]]*\])`, func(m []string) string { return "var:" + m[1] }},
	{`^import\b[\s\S]*?from\s*(['"][^'"]+['"])|^import\s*(['"][^'"]+['"])`, func(m []string) string {
		if m[1] != "" {
			return "import:" + m[1]
		}
		return "import:" + m[2]
	}},
	{`^export\s*(?:type\s*)?\{[\s\S]*?\}\s*from\s*(['"][^'"]+['"])`, func(m []string) string { return "export:" + m[1] }},
}

const memberNameRe = `^(?:@[\w.]+(?:\([^)]*\))?\s+)*(?:(?:public|private|protected|static|readonly|async|override|declare|abstract|accessor)\s+)*(get\s+|set\s+)?\*?\s*(#?[\w$]+|\[[^\]]+\]|'[^']*'|"[^"]*")`

// isCodeStart: a line that can start a piece (not blank, not a comment, not the rest of an
// expression or a closing bracket).
func isCodeStart(l string) bool {
	t := jsTrimStart(l)
	if t == "" {
		return false
	}
	switch t[0] {
	case '*', '}', ')', ']', '.', '?', ':', '+', ',':
		return false
	}
	return !strings.HasPrefix(t, "//") && !strings.HasPrefix(t, "/*") && !strings.HasPrefix(t, "&&") && !strings.HasPrefix(t, "||")
}

// isLead: a line that belongs to the piece below it (blank, comment, decorator).
func isLead(l string) bool {
	t := jsTrimStart(l)
	return t == "" || t[0] == '*' || t[0] == '@' || strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*")
}
func indentOf(l string) int { return len(l) - len(jsTrimStart(l)) }

func cut(lines []string, span func(a, b int) string, depths []depthLine, from, to, depth, indent int, keyOf func(string) (string, bool)) []*piece {
	return cutWith(nil, lines, span, depths, from, to, depth, indent, keyOf)
}

// cutWith: cut, reading lines the way a language profile says (nil: JavaScript).
func cutWith(lg *lang, lines []string, span func(a, b int) string, depths []depthLine, from, to, depth, indent int, keyOf func(string) (string, bool)) []*piece {
	isCodeStart := func(l string) bool { // direct calls on JavaScript's path: they inline
		if lg == nil {
			return isCodeStart(l)
		}
		return lg.codeStart(l)
	}
	isLead := func(l string) bool {
		if lg == nil {
			return isLead(l)
		}
		return lg.isLead(l)
	}
	var starts []int
	for i := from; i < to; i++ {
		d, l := depths[i], lines[i]
		if d.inside || d.depth != depth || !isCodeStart(l) || indentOf(l) != indent {
			continue
		}
		s := i
		for s > from && (len(starts) == 0 || s-1 > starts[len(starts)-1]) && isLead(lines[s-1]) && !depths[s-1].inside {
			s--
		}
		for s < i && jsTrim(lines[s]) == "" {
			s++
		}
		starts = append(starts, s)
	}
	if len(starts) == 0 || starts[0] != from {
		starts = append([]int{from}, starts...)
	}
	seen := map[string]int{}
	var out []*piece
	spaces := jsre(`\s+`)
	for k, s := range starts {
		e := to
		if k+1 < len(starts) {
			e = starts[k+1]
		}
		text := span(s, e)
		firstCode := ""
		for _, l := range lines[s:e] {
			if isCodeStart(l) {
				firstCode = jsTrim(l)
				break
			}
		}
		var key string
		if k == 0 && !isCodeStart(lines[s]) && s == from && firstCode == "" {
			key = "<lead>"
		} else if kk, ok := keyOf(firstCode); ok {
			key = kk
		} else {
			key = "text:" + spaces.ReplaceAllString(firstCode, " ")
		}
		c := seen[key]
		seen[key] = c + 1
		if c > 0 {
			key += "#" + itoa(c)
		}
		out = append(out, &piece{key: key, s: s, e: e, text: text, firstCode: firstCode})
	}
	return out
}

// codeSplits: splitCode(text, file) != nil, without cutting the pieces (it fails only on
// brackets that don't balance).
func codeSplits(text, file string) bool {
	if lg := langOf(file); lg != nil {
		d := lg.depths(text)
		return !(d[len(d)-1].depth != 0 && strings.HasSuffix(text, "\n"))
	}
	depths := lineDepths(text, jsxFile(file), nil)
	return !(depths[len(depths)-1].depth != 0 && strings.HasSuffix(text, "\n"))
}

// jsxFile: can this file hold JSX? Plain .js files often do (in TypeScript only .tsx can:
// there <T> is a type).
func jsxFile(file string) bool { return jsre(`\.([jt]sx|m?js|cjs)$`).MatchString(file) }

func splitCode(text, file string) []*piece {
	if lg := langOf(file); lg != nil {
		return lg.split(text)
	}
	lines := splitLines(text)
	off := make([]int, len(lines)+1) // where each line starts: a run of lines is a slice of text, no copy
	for i, l := range lines {
		off[i+1] = off[i] + len(l)
	}
	span := func(a, b int) string { return text[off[a]:off[b]] }
	depths := lineDepths(text, jsxFile(file), nil)
	if depths[len(depths)-1].depth != 0 && strings.HasSuffix(text, "\n") {
		return nil // unbalanced: don't be clever
	}
	topKey := func(l string) (string, bool) {
		for _, t := range topName {
			if m := match(jsre(t.re), l); m != nil {
				return t.key(m), true
			}
		}
		return "", false
	}
	isClass := jsre(`^(?:export\s+)?(?:default\s+)?(?:abstract\s+)?class\b`)
	closer := jsre(`^\}`)
	var res []*piece
	for _, p := range cut(lines, span, depths, 0, len(lines), 0, 0, topKey) {
		plain := &piece{key: p.key, text: p.text}
		if !isClass.MatchString(p.firstCode) {
			res = append(res, plain)
			continue
		}
		open := p.s
		for open < p.e && !(open+1 < len(depths) && depths[open+1].depth == 1) {
			open++
		}
		cl := p.e - 1
		for cl > open && !closer.MatchString(lines[cl]) {
			cl--
		}
		if cl <= open+1 {
			res = append(res, plain)
			continue
		}
		body := lines[open+1 : cl]
		first, found := "", false
		for _, l := range body {
			if isCodeStart(l) {
				first, found = l, true
				break
			}
		}
		if !found {
			res = append(res, plain)
			continue
		}
		memberKey := func(l string) (string, bool) {
			m := jsre(memberNameRe).FindStringSubmatchIndex(l) // once: whether group 1 took part comes with it
			if m == nil {
				return "", false
			}
			pre := ""
			if m[2] >= 0 {
				pre = jsTrim(l[m[2]:m[3]]) + " "
			}
			return "m:" + pre + l[m[4]:m[5]], true
		}
		var kids []*piece
		for _, k := range cut(lines, span, depths, open+1, cl, 1, indentOf(first), memberKey) {
			kids = append(kids, &piece{key: k.key, text: k.text})
		}
		if kids == nil {
			kids = []*piece{}
		}
		res = append(res, &piece{key: p.key, head: span(p.s, open+1), kids: kids, tail: span(cl, p.e)})
	}
	return res
}

// Markdown: one piece per heading section; text before the first heading is its own piece.
func splitMarkdown(text string) []*piece {
	var out []*piece
	seen := map[string]int{}
	cur := &piece{key: "<top>"}
	fence := false
	fenceRe, headRe := jsre("^(```|~~~)"), jsre(`^#{1,6} `)
	for _, line := range splitLines(text) {
		if fenceRe.MatchString(line) {
			fence = !fence
		}
		if !fence && headRe.MatchString(line) {
			out = append(out, cur)
			key := jsTrim(line)
			k := seen[key]
			seen[key] = k + 1
			if k > 0 {
				key += "#" + itoa(k)
			}
			cur = &piece{key: key}
		}
		cur.text += line
	}
	return append(out, cur)
}

// CSS: one piece per rule; blocks that hold rules are split again inside. nil if braces don't balance.
func splitCss(text string) []*piece {
	var out []*piece
	seen := map[string]int{}
	n, depth, start, open := len(text), 0, 0, -1
	comment, spaces := jsre(`\/\*[\s\S]*?\*\/`), jsre(`\s+`)
	pieceOf := func(s, e, o int) *piece {
		t := text[s:e]
		h := t
		if o >= 0 {
			h = text[s:o]
		}
		head := jsTrim(spaces.ReplaceAllString(comment.ReplaceAllString(h, ""), " "))
		key := "<end>"
		if head != "" {
			key = "css:" + strings.TrimSuffix(head, ";")
		}
		k := seen[key]
		seen[key] = k + 1
		if k > 0 {
			key += "#" + itoa(k)
		}
		cl := strings.LastIndex(t, "}")
		inner := ""
		if o >= 0 {
			inner = text[o+1 : max(o+1, s+cl)]
		}
		if o >= 0 && strings.Contains(inner, "{") {
			if kids := splitCss(inner); kids != nil {
				return &piece{key: key, head: text[s : o+1], kids: kids, tail: t[cl:]}
			}
		}
		return &piece{key: key, text: t}
	}
	for i := 0; i < n; i++ {
		c := text[i]
		if c == '/' && at(text, i+1) == '*' {
			if e := strings.Index(text[i+2:], "*/"); e < 0 {
				i = n
			} else {
				i = i + 2 + e + 1
			}
			continue
		}
		if c == '"' || c == '\'' {
			i++
			for i < n && text[i] != c && text[i] != '\n' {
				if text[i] == '\\' {
					i++
				}
				i++
			}
			continue
		}
		if c == '{' {
			if depth == 0 {
				open = i
			}
			depth++
		} else if c == '}' {
			depth--
			if depth < 0 {
				return nil
			}
			if depth == 0 {
				e := i + 1
				for e < n && text[e] != '\n' && isSpaceAt(text, e) {
					e++
				}
				if at(text, e) == '\n' {
					e++
				}
				out = append(out, pieceOf(start, e, open))
				start, open, i = e, -1, e-1
			}
		} else if c == ';' && depth == 0 {
			e := i + 1
			if at(text, e) == '\n' {
				e++
			}
			out = append(out, pieceOf(start, e, -1))
			start, i = e, e-1
		}
	}
	if depth != 0 {
		return nil
	}
	return append(out, &piece{key: "<end>", text: text[start:]})
}

// ---------- merging pieces ----------
func keysOfList(ps []*piece) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.key
	}
	return out
}
func setOf(ks []string) map[string]bool {
	m := map[string]bool{}
	for _, k := range ks {
		m[k] = true
	}
	return m
}
func sameOrder(x, y []string) bool {
	if len(x) < 2 || len(y) < 2 {
		return true
	}
	pos := make(map[string]int, len(x))
	for i, k := range x {
		pos[k] = i
	}
	prev := -1
	for _, k := range y {
		if i, ok := pos[k]; ok {
			if i < prev {
				return false
			}
			prev = i
		}
	}
	return true
}
func indexOf(ks []string, k string) int {
	for i, x := range ks {
		if x == k {
			return i
		}
	}
	return -1
}

// order: follow the side that moved things (if only one did); slot the other side's new pieces
// in after their nearest earlier neighbour.
func order(b, o, t []string) []string {
	if sameOrder(b, o) && !sameOrder(b, t) {
		o, t = t, o
	}
	// Collect each run of additions in its final gap. Inserting one key
	// at a time repeatedly searched and copied the same suffix.
	pos := make(map[string]int, len(o))
	for i, k := range o {
		pos[k] = i
	}
	inB, inT := setOf(b), setOf(t)
	gaps := map[int][]string{}
	for start := 0; start < len(t); {
		if _, ok := pos[t[start]]; ok {
			start++
			continue
		}
		end := start + 1
		for end < len(t) {
			if _, ok := pos[t[end]]; ok {
				break
			}
			end++
		}
		at := len(o)
		if start > 0 {
			at = pos[t[start-1]] + 1
		} else if end < len(t) {
			at = pos[t[end]]
		}
		for at < len(o) && !inB[o[at]] && !inT[o[at]] {
			at++
		}
		if at == len(o) && at > 0 && o[at-1] == "<end>" {
			at--
		}
		// A move can put two runs in the same gap. The later run
		// follows its anchor immediately, ahead of the earlier run.
		gaps[at] = append(t[start:end:end], gaps[at]...)
		start = end
	}
	if len(gaps) == 0 {
		return o
	}
	res := make([]string, 0, len(o)+len(t))
	for i, k := range o {
		res = append(res, gaps[i]...)
		res = append(res, k)
	}
	return append(res, gaps[len(o)]...)
}

// remapRenames: a piece that vanished from one side while a new one appeared in exactly its
// spot is the same piece renamed. Give it back its old name. Where a spot lost more than one
// piece, or gained more than one, there's no telling which became which: those vanished pieces
// come back in amb, and the merge stops if the other side changed or deleted any of them.
func remapRenames(B, S []*piece) (out []*piece, amb map[string]bool) {
	inB, inS := setOf(keysOfList(B)), setOf(keysOfList(S))
	pos := map[string]int{}
	for i, p := range S {
		pos[p.key] = i
	}
	out = make([]*piece, len(S))
	for i, p := range S {
		c := *p
		out[i] = &c
	}
	type gap struct{ lo, hi int }
	var gaps []gap
	lost := map[gap][]string{}
	for i, r := range B {
		if inS[r.key] {
			continue
		}
		lo, hi := -1, len(S)
		for j := i - 1; j >= 0; j-- {
			if v, ok := pos[B[j].key]; ok {
				lo = v
				break
			}
		}
		for j := i + 1; j < len(B); j++ {
			if v, ok := pos[B[j].key]; ok {
				hi = v
				break
			}
		}
		g := gap{lo, hi}
		if lost[g] == nil {
			gaps = append(gaps, g)
		}
		lost[g] = append(lost[g], r.key)
	}
	for _, g := range gaps {
		var added []int
		for k := g.lo + 1; k < g.hi; k++ {
			if !inB[S[k].key] {
				added = append(added, k)
			}
		}
		switch {
		case len(added) == 0:
		case len(added) == 1 && len(lost[g]) == 1:
			out[added[0]].key = lost[g][0]
		default:
			if amb == nil {
				amb = map[string]bool{}
			}
			for _, k := range lost[g] {
				amb[k] = true
			}
		}
	}
	return out, amb
}

func mapOf(ps []*piece) map[string]*piece {
	m := map[string]*piece{}
	for _, p := range ps {
		m[p.key] = p // (later duplicates win, as with new Map)
	}
	return m
}

// mergePieces: the merged pieces and how many conflicts they hold; conflicts < 0 when the
// pieces can't be told apart well enough to merge by name at all.
func mergePieces(B, O, T []*piece, prose bool) ([]*piece, int) {
	O, ambO := remapRenames(B, O)
	T, ambT := remapRenames(B, T)
	b, o, t := mapOf(B), mapOf(O), mapOf(T)
	conflicts := 0
	var out []*piece
	rend := func(p *piece) (string, bool) {
		if p == nil {
			return "", false
		}
		return p.render(), true
	}
	for _, x := range [2]struct {
		amb   map[string]bool
		other map[string]*piece
	}{{ambO, t}, {ambT, o}} {
		for k := range x.amb {
			if pb, po := b[k], x.other[k]; po == nil || po.render() != pb.render() {
				return nil, -1
			}
		}
	}
	// the other side added a piece right beside an ambiguous gap: where it goes is a guess
	inB := setOf(keysOfList(B))
	for _, x := range [2]struct {
		amb  map[string]bool
		side []*piece
	}{{ambO, T}, {ambT, O}} {
		for i, p := range x.side {
			if !x.amb[p.key] {
				continue
			}
			if i > 0 && !inB[x.side[i-1].key] || i+1 < len(x.side) && !inB[x.side[i+1].key] {
				return nil, -1
			}
		}
	}
	for _, key := range order(keysOfList(B), keysOfList(O), keysOfList(T)) {
		pb, po, pt := b[key], o[key], t[key]
		rb, hb := rend(pb)
		ro, ho := rend(po)
		rt, ht := rend(pt)
		eq := func(x string, hx bool, y string, hy bool) bool { return hx == hy && x == y }
		if eq(ro, ho, rt, ht) {
			if po != nil {
				out = append(out, po)
			}
			continue
		}
		if eq(rb, hb, ro, ho) {
			if pt != nil {
				out = append(out, pt)
			}
			continue
		}
		if eq(rb, hb, rt, ht) {
			if po != nil {
				out = append(out, po)
			}
			continue
		}
		if pb == nil && po != nil && pt != nil && !strings.HasPrefix(key, "<") {
			// both added a piece of one name (a function, a rule, a section), each its own way
			conflicts++
			out = append(out, &piece{key: key, text: diff3(ro, "", rt, defaultLabels, nil).text})
			continue
		}
		if po != nil && pt != nil && po.kids != nil && pt.kids != nil && (pb == nil || pb.kids != nil) {
			var bk []*piece
			bh, btl := "", ""
			if pb != nil {
				bk, bh, btl = pb.kids, pb.head, pb.tail
			}
			inner, ic := mergePieces(bk, po.kids, pt.kids, prose)
			if ic < 0 {
				return nil, -1
			}
			head, tail := mergeTextPr(bh, po.head, pt.head, prose), mergeTextPr(btl, po.tail, pt.tail, prose)
			conflicts += ic + b2i(head.conflict) + b2i(tail.conflict)
			if inner == nil {
				inner = []*piece{}
			}
			out = append(out, &piece{key: key, head: head.text, kids: inner, tail: tail.text})
			continue
		}
		if po == nil || pt == nil {
			conflicts++
			eol := textEol(rb, ro, rt)
			out = append(out, &piece{key: key, text: "<<<<<<< ours" + eol + lineEnd(ro, eol) + "=======" + eol + lineEnd(rt, eol) + ">>>>>>> theirs (one side deleted this)" + eol})
			continue
		}
		m := mergeTextPr(rb, ro, rt, prose)
		conflicts += b2i(m.conflict)
		out = append(out, &piece{key: key, text: m.text})
	}
	return out, conflicts
}
func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Two edits to the same piece. Prose sections where both sides only added lines keep both,
// unless the two additions share a line (then they may be one addition, rewritten).
func mergeTextPr(base, ours, theirs string, prose bool) mergeText {
	m := diff3(ours, base, theirs, defaultLabels, nil)
	if !m.conflict || !prose || !onlyAdds(base, ours) || !onlyAdds(base, theirs) {
		return m
	}
	ok := true
	k := diff3(ours, base, theirs, defaultLabels, func(ro, rb, rt []string) []string {
		if !ok || strings.Join(ro, "") == strings.Join(rt, "") {
			return nil
		}
		p, q := sharedProse(ro, rt)
		mo, mt := ro[p:len(ro)-q], rt[p:len(rt)-q]
		if sharesLine(mo, mt) {
			ok = false
			return nil
		}
		return joinLines(eolOf(ro, rt, rb), ro[:p], mo, mt, ro[len(ro)-q:])
	})
	if ok && !k.conflict {
		return k
	}
	return m
}

// sharedEnds: how many lines a and b share at the start, and then at the end.
func sharedEnds(a, b []string) (p, q int) {
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	for q < len(a)-p && q < len(b)-p && a[len(a)-1-q] == b[len(b)-1-q] {
		q++
	}
	return p, q
}

// sharedProse: sharedEnds for Markdown, where a blank line is a separator, not content: each
// addition brings its own, so neither shared run may end at one (it would glue two blocks).
func sharedProse(a, b []string) (p, q int) {
	p, q = sharedEnds(a, b)
	for p > 0 && jsTrim(a[p-1]) == "" {
		p--
	}
	for q > 0 && jsTrim(a[len(a)-q]) == "" {
		q--
	}
	return p, q
}

// sharesLine: do a and b have a non-blank line in common (line endings aside)?
func sharesLine(a, b []string) bool {
	seen := map[string]bool{}
	for _, l := range a {
		if t := jsTrim(l); t != "" {
			seen[strings.TrimRight(l, "\r\n")] = true
		}
	}
	for _, l := range b {
		if jsTrim(l) != "" && seen[strings.TrimRight(l, "\r\n")] {
			return true
		}
	}
	return false
}

// joinLines: the parts one after another. A last line with no newline (the end of a file) gets
// one when something now follows it, instead of being glued to the next line.
func joinLines(eol string, parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		for _, l := range p {
			if n := len(out); n > 0 && !strings.HasSuffix(out[n-1], "\n") {
				out[n-1] += eol
			}
			out = append(out, l)
		}
	}
	return out
}

// textEol: the line ending of the first of these texts that has a line break.
func textEol(texts ...string) string {
	for _, t := range texts {
		if i := strings.IndexByte(t, '\n'); i >= 0 {
			if i > 0 && t[i-1] == '\r' {
				return "\r\n"
			}
			return "\n"
		}
	}
	return "\n"
}

// lineEnd: t ending in a newline.
func lineEnd(t, eol string) string {
	if t == "" || strings.HasSuffix(t, "\n") {
		return t
	}
	return t + eol
}

// onlyAdds: side is base with lines added and none changed or removed: every base line is still
// there, in order. (A set check passed when a rewritten line also appeared elsewhere in the section.)
func onlyAdds(base, side string) bool {
	s := strings.Split(side, "\n")
	i := 0
	for _, l := range strings.Split(base, "\n") {
		for i < len(s) && s[i] != l {
			i++
		}
		if i == len(s) {
			return false
		}
		i++
	}
	return true
}

// ---------- entry point ----------
type mergeResult struct {
	text     string
	conflict bool
	how      string
}

// Merge independent JSON settings. Only rebuild values whose original
// formatting the writer can reproduce exactly.
func mergeJson(base, ours, theirs string) *mergeResult {
	if base == "" {
		base = "{}"
	}
	texts := [3]string{base, ours, theirs}
	var vals [3]J
	indent, eol := "", ""
	for ix, x := range texts {
		if !utf8.ValidString(x) {
			return nil
		}
		v, ok := (&jp{s: x, keep: true, unique: true}).all()
		if !ok {
			return nil
		}
		vals[ix] = v
		if i := strings.IndexByte(x, '\n'); i >= 0 {
			ending := "\n"
			if i > 0 && x[i-1] == '\r' {
				ending = "\r\n"
			}
			if eol != "" && eol != ending {
				return nil
			}
			eol = ending
		}
		if i := jsonIndent(x); indent == "" {
			indent = i
		} else if i != "" && i != indent {
			return nil // re-indented: not this merge's job
		}
	}
	render := func(v J) string {
		t := stringify(v, indent)
		if eol == "\r\n" {
			return strings.ReplaceAll(t, "\n", eol)
		}
		return t
	}
	b, o, t := vals[0], vals[1], vals[2]
	nl := trailingNewline(ours)
	if nl != trailingNewline(theirs) && nl == trailingNewline(base) {
		nl = trailingNewline(theirs)
	}
	if joined, ok := joinJSONAdds(base, ours, theirs, b, o, t); ok {
		return &mergeResult{joined + nl, false, "json"}
	}
	for i, x := range texts {
		if render(vals[i])+trailingNewline(x) != x {
			return nil
		}
	}
	conflict := false
	same := func(x, y J) bool { return jsonOrUndef(x) == jsonOrUndef(y) }
	var m func(b, o, t J) J
	m = func(b, o, t J) J {
		if same(o, t) {
			return o
		}
		if same(b, o) {
			return t
		}
		if same(b, t) {
			return o
		}
		oo, okO := o.(*Obj)
		to, okT := t.(*Obj)
		if okO && okT {
			bb, okB := b.(*Obj)
			if !okB {
				// Only new keys have an implicit empty object. Two different
				// replacements for an existing value need a decision.
				if _, missing := b.(undef); !missing {
					conflict = true
					return o
				}
				bb = NewObj()
			}
			// keys in the order of the side that moved some (both moving them differently is a
			// conflict), each side's new keys after their neighbours
			kb, ko, kt := bb.keys, oo.keys, to.keys
			if !sameOrder(kb, ko) && !sameOrder(kb, kt) && !sameOrder(ko, kt) {
				conflict = true
				return o
			}
			res := NewObj()
			for _, k := range order(kb, ko, kt) {
				v := m(getU(bb, k), getU(oo, k), getU(to, k))
				if _, u := v.(undef); !u {
					res.Set(k, v)
				}
			}
			return res
		}
		conflict = true
		return o
	}
	r := m(b, o, t)
	if conflict {
		return nil
	}
	return &mergeResult{render(r) + nl, false, "json"}
}

// If both writers only appended distinct members, keep their original
// bytes, including any inline arrays, escapes and number spellings.
// All three objects have already been checked for duplicate keys.
func joinJSONAdds(base, ours, theirs string, b, o, t J) (string, bool) {
	bb, bok := b.(*Obj)
	oo, ook := o.(*Obj)
	tt, tok := t.(*Obj)
	if !bok || !ook || !tok || len(oo.keys) <= len(bb.keys) || len(tt.keys) <= len(bb.keys) {
		return "", false
	}
	body := func(s string) string {
		s = strings.TrimSuffix(s, trailingNewline(s))
		if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
			return ""
		}
		return strings.TrimRight(s[:len(s)-1], " \r\n\t")
	}
	prefix := body(base)
	left, right := body(ours), body(theirs)
	if prefix == "" || !strings.HasPrefix(left, prefix) || !strings.HasPrefix(right, prefix) {
		return "", false
	}
	rest := right[len(prefix):]
	if len(bb.keys) > 0 {
		if !strings.HasPrefix(left[len(prefix):], ",") || !strings.HasPrefix(rest, ",") {
			return "", false
		}
		rest = rest[1:]
	}
	for _, k := range tt.keys[len(bb.keys):] {
		if _, exists := oo.Get(k); exists {
			return "", false
		}
	}
	return left + "," + rest + strings.TrimSuffix(theirs, trailingNewline(theirs))[len(right):], true
}

// jsonIndent: the indent of a JSON file's first indented line ("" if none is).
func jsonIndent(t string) string {
	if g := match(jsre(`\n([ \t]+)\S`), t); g != nil {
		return g[1]
	}
	return ""
}

func trailingNewline(t string) string {
	if strings.HasSuffix(t, "\r\n") {
		return "\r\n"
	}
	if strings.HasSuffix(t, "\n") {
		return "\n"
	}
	return ""
}

type undef struct{} // a key one side doesn't have

func getU(o *Obj, k string) J {
	if v, ok := o.Get(k); ok {
		return v
	}
	return undef{}
}
func jsonOrUndef(v J) string {
	if _, u := v.(undef); u {
		return "\x00undefined"
	}
	return stringify(v, "")
}

// keepBothAdds: both sides added new, complete blocks at the same spot: keep both, ours first.
func keepBothAdds(ours, base, theirs, kind, file string) *mergeResult {
	jsx, lg := jsxFile(file), langOf(file)
	whole := func(lines []string) bool {
		t := strings.Join(lines, "")
		if jsTrim(t) == "" {
			return false
		}
		if kind == "prose" {
			return true
		}
		if kind == "css" {
			return !jsre(`^\s*}`).MatchString(t) && splitCss(t) != nil
		}
		if kind == "html" {
			return htmlBalanced(t)
		}
		if lg != nil {
			return lg.whole(t)
		}
		d := lineDepths(t, jsx, nil)
		last := d[len(d)-1]
		return last.depth == 0 && !last.inside && !jsre(`^\s*[)\]}.,?:]`).MatchString(t)
	}
	how, renamed := "both-added", false
	var slide func([]string) bool // (JavaScript's diff stays as it was)
	if lg != nil {
		slide = func(ls []string) bool { return whole(ls) }
	}
	r := diff3Slide(ours, base, theirs, defaultLabels, func(ro, rb, rt []string) []string {
		if len(rb) == 0 {
			blank := func(ls []string) bool { return jsTrim(strings.Join(ls, "")) == "" }
			if lg != nil && blank(ro) != blank(rt) && (blank(ro) && whole(rt) || blank(rt) && whole(ro)) {
				return joinLines(eolOf(ro, rt), ro, rt) // a blank line beside new code can't change what it means
			}
			if !whole(ro) || !whole(rt) {
				return nil
			}
			eol := eolOf(ro, rt)
			if kind == "html" {
				// two additions that start alike may be one element added twice: can't tell, stop
				if p, _ := sharedEnds(ro, rt); p > 0 && jsTrim(strings.Join(ro[:p], "")) != "" {
					return nil
				}
				return joinLines(eol, ro, rt)
			}
			// What both added alike goes in once; the rest must be different pieces, by name.
			uo, ut := addedUnits(ro, kind, jsx, lg), addedUnits(rt, kind, jsx, lg)
			p, q := sharedEnds(uo, ut)
			if kind == "prose" { // a heading isn't its section: one both added, with different text, is a clash
				p, q = sharedProse(uo, ut)
				head := jsre(`^#{1,6} `)
				for k := 0; k < p; k++ {
					if head.MatchString(uo[k]) {
						p = k
					}
				}
				for k := len(uo) - q; k < len(uo); k++ {
					if head.MatchString(uo[k]) {
						q = len(uo) - k - 1
					}
				}
			}
			mo, mt := uo[p:len(uo)-q], ut[p:len(ut)-q]
			if len(mo) > 0 && !whole(mo) || len(mt) > 0 && !whole(mt) || sameNames(mo, mt, kind, jsx, lg) {
				return nil
			}
			return joinLines(eol, uo[:p], mo, mt, uo[len(uo)-q:])
		}
		if c := combineSeparate(ro, rb, rt); c != nil {
			how = "separate-lines"
			return c
		}
		if kind == "code" {
			if n := combineRenames(ro, rb, rt); n != nil {
				how, renamed = "renames", true
				return n
			}
		}
		return nil
	}, slide)
	if r.conflict {
		return nil
	}
	if (kind == "code" && !codeSplits(r.text, file)) || (kind == "css" && splitCss(r.text) == nil) {
		return nil
	}
	if lostEdits(base, ours, theirs, r.text, renamed) {
		return nil
	}
	return &mergeResult{r.text, false, how}
}

// addedUnits: an added block of lines cut into its pieces (a function, a rule, an import with
// its comments), each piece's text one unit.
func addedUnits(ls []string, kind string, jsx bool, lg *lang) []string {
	text := strings.Join(ls, "")
	var ps []*piece
	switch kind {
	case "css":
		ps = splitCss(text)
	case "prose":
		ps = proseUnits(ls)
	default:
		if lg != nil {
			ps = lg.addedPieces(ls)
		} else {
			ps = addedPieces(ls, jsx)
		}
	}
	var out []string
	for _, p := range ps {
		if t := p.render(); t != "" {
			out = append(out, t)
		}
	}
	if strings.Join(out, "") != text {
		return []string{text}
	}
	return out
}

// addedPieces: code lines cut where splitCode would, at the indent of their first line of code
// (an added block may sit inside a class or a function).
func addedPieces(ls []string, jsx bool) []*piece {
	text := strings.Join(ls, "")
	off := make([]int, len(ls)+1)
	for i, l := range ls {
		off[i+1] = off[i] + len(l)
	}
	indent := 0
	for _, l := range ls {
		if isCodeStart(l) {
			indent = indentOf(l)
			break
		}
	}
	// a method: name(...) {, not a call taking a callback, not a statement
	method := jsre(memberNameRe + `\s*(?:<[^>]*>)?\s*\(`)
	key := func(l string) (string, bool) {
		for _, t := range topName {
			if m := match(jsre(t.re), l); m != nil {
				return t.key(m), true
			}
		}
		if m := match(method, l); m != nil && strings.HasSuffix(l, "{") && !strings.Contains(l, "=>") && !strings.Contains(l, "function") &&
			!jsre(`^(if|for|while|switch|catch|with|return|await|typeof|new|super|this)$`).MatchString(m[2]) {
			pre := ""
			if m[1] != "" {
				pre = jsTrim(m[1]) + " "
			}
			return "m:" + pre + m[2], true
		}
		return "", false
	}
	return cut(ls, func(a, b int) string { return text[off[a]:off[b]] }, lineDepths(text, jsx, nil), 0, len(ls), 0, indent, key)
}

// proseUnits: added Markdown cut into headings, list items and paragraphs (code fences whole),
// each with the blank lines after it. Headings are named by their text.
func proseUnits(ls []string) []*piece {
	var out []*piece
	fence, blank := false, false
	head, item := jsre(`^#{1,6} `), jsre(`^\s*([-*+]|\d+[.)])\s`)
	for _, l := range ls {
		t := jsTrim(l)
		starts := !fence && t != "" && (len(out) == 0 || blank || head.MatchString(l) || item.MatchString(l))
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fence = !fence
		}
		if starts || len(out) == 0 {
			key := "text:" + t
			if head.MatchString(l) {
				key = t
			}
			out = append(out, &piece{key: key})
		}
		out[len(out)-1].text += l
		blank = t == ""
	}
	return out
}

// sameNames: do two lists of added units define a piece of the same name (two functions foo,
// two rules for one selector, two sections under one heading)? Kept both, the second would
// shadow or repeat the first: that is a conflict, not two additions.
func sameNames(a, b []string, kind string, jsx bool, lg *lang) bool {
	names := func(us []string) map[string]bool {
		m := map[string]bool{}
		for _, u := range us {
			var ps []*piece
			switch kind {
			case "css":
				ps = splitCss(u)
			case "prose":
				ps = proseUnits(splitLines(u))
			default:
				if lg != nil {
					ps = lg.addedPieces(splitLines(u))
				} else {
					ps = addedPieces(splitLines(u), jsx)
				}
			}
			for _, p := range ps {
				if k := baseKey(p.key); definesName(k) {
					m[k] = true
				}
			}
		}
		return m
	}
	na := names(a)
	for k := range names(b) {
		if na[k] {
			return true
		}
	}
	return false
}

// nameAddedTwice: might both sides have added a definition of one name? A quick look at the
// lines each added, so that addsTwice (which splits all four texts) runs only when one did.
func nameAddedTwice(base, ours, theirs, kind, file string) bool {
	lg := langOf(file)
	added := func(side string) map[string]bool {
		h := lineStart(commonPrefix(base, side))
		t := len(commonSuffix(base[h:], side[h:]))
		at := func(x string) bool { return len(x)-t == h || x[len(x)-t-1] == '\n' }
		for t > 0 && !(at(base) && at(side)) {
			t--
		}
		in := map[string]int{}
		for _, l := range diffLines(base[h : len(base)-t]) {
			in[l]++
		}
		names := map[string]bool{}
		for _, l := range diffLines(side[h : len(side)-t]) {
			if in[l] > 0 {
				in[l]--
				continue
			}
			if k := lineName(jsTrim(l), kind, lg); k != "" {
				names[k] = true
			}
		}
		return names
	}
	o := added(ours)
	if len(o) == 0 {
		return false
	}
	for k := range added(theirs) {
		if o[k] {
			return true
		}
	}
	return false
}

// lineName: the name a line would give the piece it starts, loosely ("" for none): a
// declaration, a member, a rule's selector, a heading.
func lineName(l, kind string, lg *lang) string {
	if lg != nil && kind == "code" {
		return lg.lineName(l)
	}
	switch kind {
	case "prose":
		if jsre(`^#{1,6} `).MatchString(l) {
			return l
		}
		return ""
	case "css":
		if strings.HasSuffix(l, "{") && !strings.HasPrefix(l, "@") {
			return jsre(`\s+`).ReplaceAllString(strings.TrimSuffix(l, "{"), "")
		}
		return ""
	}
	if l == "" {
		return ""
	}
	for _, t := range topName {
		if m := match(jsre(t.re), l); m != nil {
			if k := t.key(m); definesName(k) {
				return k
			}
			return ""
		}
	}
	if m := match(jsre(memberNameRe+`\s*[?!]?\s*[(:=<]`), l); m != nil {
		return "m:" + m[2]
	}
	return ""
}

// definesName: is this piece a definition that shouldn't appear twice? Plain statements,
// at-rules (@media) and imports (a type import and a value import from one module) can.
func definesName(k string) bool {
	for _, p := range []string{"text:", "<", "css:@", "import:", "export:", "overload:"} {
		if strings.HasPrefix(k, p) {
			return false
		}
	}
	return true
}

// baseKey: a piece's key without the #n that tells repeats apart.
func baseKey(k string) string {
	if i := strings.LastIndexByte(k, '#'); i > 0 && i+1 < len(k) && strings.Trim(k[i+1:], "0123456789") == "" {
		return k[:i]
	}
	return k
}

// addsTwice: did both sides add a definition of the same name, so that the merge holds more of
// them than either side did (two functions foo, added in different places)? Plain statements
// and at-rules can repeat; declarations, rules and headings shouldn't.
func addsTwice(B, O, T, R []*piece) bool {
	type name struct{ parent, key string }
	count := func(ps []*piece) map[name]int {
		m := map[name]int{}
		for _, p := range ps {
			k := baseKey(p.key)
			m[name{"", k}]++
			for _, c := range p.kids {
				m[name{k, baseKey(c.key)}]++
			}
		}
		return m
	}
	b, o, t, r := count(B), count(O), count(T), count(R)
	for k, n := range r {
		if !definesName(k.key) {
			continue
		}
		if o[k] > b[k] && t[k] > b[k] && n > max(o[k], t[k]) {
			return true
		}
	}
	return false
}

// renderPieces: the merged file. A piece that ended its file without a newline gets one when
// something now follows it; the file ends with a newline if the sides say it should.
func renderPieces(ps []*piece, base, ours, theirs string, sides ...[]*piece) string {
	eol := textEol(base, ours, theirs)
	atEnd := func(k string) bool { // in every version that has it, the last piece, with no newline
		found := false
		for _, s := range sides {
			last := len(s) - 1
			for last > 0 && s[last].render() == "" { // (a stylesheet's empty <end>)
				last--
			}
			for i, p := range s {
				if p.key == k {
					if i != last || strings.HasSuffix(p.render(), "\n") {
						return false
					}
					found = true
				}
			}
		}
		return found
	}
	var sb strings.Builder
	for i, p := range ps {
		t := p.render()
		sb.WriteString(t)
		if i < len(ps)-1 && t != "" && !strings.HasSuffix(t, "\n") && atEnd(p.key) {
			sb.WriteString(eol)
		}
	}
	text := sb.String()
	nl := func(t string) bool { return strings.HasSuffix(t, "\n") }
	want := nl(ours)
	if nl(ours) != nl(theirs) && nl(ours) == nl(base) {
		want = nl(theirs)
	}
	switch {
	case text == "":
	case want && !nl(text):
		text += eol
	case !want && nl(text):
		text = strings.TrimRight(text, "\r\n") // (a piece from mid-file may end in a blank line)
	}
	return text
}

// lostEdits: the last check on a merge, by counting lines. Each line must appear as often as
// the base had it plus what each side added or removed (a line both sides added or removed
// alike: once or twice). A line one side deleted and the other moved, a line kept twice or
// dropped, fails it. Lines all four texts share at the start or the end count the same in
// each, so only the middle is counted. Two renames on one line make a line neither side wrote,
// in place of each side's own: after renames only lines kept too often are counted.
func lostEdits(base, ours, theirs, result string, renamed bool) bool {
	texts := []string{base, ours, theirs, result}
	head := texts[0]
	for _, t := range texts[1:] {
		head = commonPrefix(head, t)
	}
	h := lineStart(head)
	tail := len(texts[0]) - h
	for _, t := range texts {
		tail = min(tail, len(t)-h)
	}
	for _, t := range texts[1:] {
		tail = min(tail, len(commonSuffix(texts[0][h:], t[h:])))
	}
	for tail > 0 {
		ok := true
		for _, t := range texts {
			if len(t) > tail && t[len(t)-tail-1] != '\n' {
				ok = false
			}
		}
		if ok {
			break
		}
		tail--
	}
	var c [4]map[string]int
	for i, t := range texts {
		c[i] = map[string]int{}
		for _, l := range diffLines(t[h : len(t)-tail]) {
			c[i][strings.TrimRight(l, "\r\n")]++
		}
	}
	b, o, t, r := c[0], c[1], c[2], c[3]
	for _, m := range c {
		for l := range m {
			if s := jsTrim(l); s == "" || s == "}" || s == "})" {
				continue
			}
			dO, dT := o[l]-b[l], t[l]-b[l]
			lo, hi := b[l]+dO+dT, b[l]+dO+dT
			if dO != 0 && dT != 0 && (dO > 0) == (dT > 0) {
				one := b[l] + dO
				if abs(dT) > abs(dO) {
					one = b[l] + dT
				}
				lo, hi = min(lo, one), max(hi, one)
			}
			if r[l] < lo && !renamed || r[l] > hi {
				return true
			}
		}
	}
	return false
}

// keepsOrder: did the merge keep each side's pieces in that side's order?
func keysOfDeep(ps []*piece) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.key)
		if p.kids != nil {
			for _, k := range p.kids {
				out = append(out, p.key+"/"+k.key)
			}
		}
	}
	return out
}
func keepsOrder(side, result []*piece) bool {
	pos := map[string]int{}
	for i, k := range keysOfDeep(result) {
		pos[k] = i // (later duplicates win)
	}
	last := -1
	for _, k := range keysOfDeep(side) {
		i, ok := pos[k]
		if !ok {
			continue
		}
		if i < last {
			return false
		}
		last = i
	}
	return true
}

// shiftsRepeats: a name used more than once is told apart by its place (`.a`, `.a#1`). If one
// side adds, removes or renames a copy, the later copies' numbers shift.
func shiftsRepeats(B, S []*piece) bool {
	num := jsre(`#\d+$`)
	var counts func(ps []*piece, pre string, m map[string]int) map[string]int
	counts = func(ps []*piece, pre string, m map[string]int) map[string]int {
		for _, p := range ps {
			k := pre + num.ReplaceAllString(p.key, "")
			m[k]++
			if p.kids != nil {
				counts(p.kids, k+"/", m)
			}
		}
		return m
	}
	b, s := counts(B, "", map[string]int{}), counts(S, "", map[string]int{})
	for k, x := range b {
		if y := s[k]; x != y && max(x, y) > 1 {
			return true
		}
	}
	for k, y := range s {
		if x := b[k]; x != y && max(x, y) > 1 {
			return true
		}
	}
	return false
}

var (
	codeFile  = `\.(m?[jt]sx?|cjs)$`
	proseFile = `(?i)\.(md|markdown|txt)$`
	cssFile   = `(?i)\.(css|scss)$`
)

var (
	htmlTag  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`<!--[\s\S]*?-->|<(/?)([a-zA-Z][\w-]*)\b[^>]*?(/?)>`) })
	htmlVoid = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true, "input": true, "link": true, "meta": true, "source": true, "track": true, "wbr": true}
)

// htmlBalanced: is this markup whole: every tag it opens it closes, and nothing it closes was
// opened outside it? (Two agents each adding a whole element at the same spot can keep both.)
func htmlBalanced(t string) bool {
	if strings.Count(t, "<") != strings.Count(t, ">") {
		return false // something half-written
	}
	var open []string
	for _, m := range htmlTag().FindAllStringSubmatch(t, -1) {
		name := strings.ToLower(m[2])
		switch {
		case name == "" || m[3] == "/" || htmlVoid[name]: // comment, <x/>, <br>
		case m[1] == "/":
			if len(open) == 0 || open[len(open)-1] != name {
				return false
			}
			open = open[:len(open)-1]
		default:
			open = append(open, name)
		}
	}
	return len(open) == 0
}

// mergeHtml: a page cut into its markup, inline scripts and inline styles (the way editors
// "inject" one language into another), each stretch merged by the merger for its own language:
// scripts as code, styles as CSS, markup line by line. Only when all three versions have the
// same stretches in the same order; otherwise ok=false and git's answer stands.
func mergeHtml(base, ours, theirs string) (mergeResult, bool) {
	B, O, T := htmlRegions(base), htmlRegions(ours), htmlRegions(theirs)
	if len(B) != len(O) || len(B) != len(T) {
		return mergeResult{}, false
	}
	var sb strings.Builder
	conflict := false
	for i, b := range B {
		o, t := O[i], T[i]
		if o.kind != b.kind || t.kind != b.kind {
			return mergeResult{}, false
		}
		switch {
		case o.text == t.text || t.text == b.text:
			sb.WriteString(o.text)
		case o.text == b.text:
			sb.WriteString(t.text)
		default:
			var r mergeResult
			var err error
			if b.kind == "html" {
				var l mergeText
				l, err = lineMerge(o.text, b.text, t.text)
				r = mergeResult{l.text, l.conflict, "line"}
				if both := keepBothAdds(o.text, b.text, t.text, "html", ""); err == nil && r.conflict && both != nil {
					r = *both
				}
			} else {
				r, err = mergeAfter("inline."+b.kind, b.text, o.text, t.text, false)
			}
			if err != nil {
				return mergeResult{}, false
			}
			conflict = conflict || r.conflict
			sb.WriteString(r.text)
		}
	}
	return mergeResult{sb.String(), conflict, "html"}, true
}

func merge(file, base, ours, theirs string) (mergeResult, error) {
	return mergeAfter(file, base, ours, theirs, false)
}

// Only a checked landing can opt in. All three files must match byte
// for byte outside comparison operators. Comments and strings count.
func combineGoComparisons(base, ours, theirs string) (string, bool) {
	type comparison struct {
		start, pos, end int
		op              string
	}
	parse := func(src string) []comparison {
		fs := token.NewFileSet()
		f, err := parser.ParseFile(fs, "", src, parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		offset := func(p token.Pos) int { return fs.PositionFor(p, false).Offset }
		var ops []comparison
		ast.Inspect(f, func(n ast.Node) bool {
			if e, ok := n.(*ast.BinaryExpr); ok && e.Op.Precedence() == token.EQL.Precedence() {
				ops = append(ops, comparison{offset(e.Pos()), offset(e.OpPos), offset(e.End()), e.Op.String()})
			}
			return true
		})
		slices.SortFunc(ops, func(a, b comparison) int { return a.pos - b.pos })
		return ops
	}
	b, o, t := parse(base), parse(ours), parse(theirs)
	if len(b) < 2 || len(o) != len(b) || len(t) != len(b) {
		return "", false
	}
	var out strings.Builder
	bi, oi, ti, end := 0, 0, 0, 0
	for i, c := range b {
		keep := base[bi:c.pos]
		if ours[oi:o[i].pos] != keep || theirs[ti:t[i].pos] != keep {
			return "", false
		}
		op := c.op
		if o[i].op != c.op || t[i].op != c.op {
			// Reject nested edits and changes that disagree on one comparison.
			if c.start < end || o[i].op != c.op && t[i].op != c.op && o[i].op != t[i].op {
				return "", false
			}
			end = c.end
			op = o[i].op
			if op == c.op {
				op = t[i].op
			}
		}
		out.WriteString(keep)
		out.WriteString(op)
		bi, oi, ti = c.pos+len(c.op), o[i].pos+len(o[i].op), t[i].pos+len(t[i].op)
	}
	if base[bi:] != ours[oi:] || base[bi:] != theirs[ti:] {
		return "", false
	}
	out.WriteString(base[bi:])
	return out.String(), true
}

func checkedMerge(file, base, ours, theirs string, gitStuck, comparisons bool) (mergeResult, error) {
	r, err := mergeAfter(file, base, ours, theirs, gitStuck)
	if err == nil && r.conflict && comparisons && strings.HasSuffix(file, ".go") {
		if text, ok := combineGoComparisons(base, ours, theirs); ok {
			return mergeResult{text, false, "comparisons"}, nil
		}
	}
	return r, err
}

// One side only extends a Set of space-separated names. Keep the other
// file intact, inserting those names at their original gap. Set iteration
// observes order, so two additions at the same gap still conflict.
func extendNameSet(file, base, ours, theirs string) string {
	if !strings.Contains(base, "new Set(") {
		return ""
	}
	decl := jsre(`(?m)^((?:export )?const \w+ = new Set\(\(?)'((?:\w+(?: \w+)* ' \+\r?\n[ \t]*')*\w+(?: \w+)*)'\)?\.split\(' '\)\);`)
	top := func(src string, at int) bool {
		line := strings.Count(src[:at], "\n")
		return lineDepths(src, jsxFile(file), nil)[line] == (depthLine{})
	}
	for _, m := range decl.FindAllStringSubmatchIndex(base, -1) {
		start, end := m[4], m[5]
		if !strings.HasPrefix(ours, base[:start]) || !strings.HasSuffix(ours, base[end:]) || len(ours) <= len(base) {
			continue
		}
		prefix := base[m[2]:m[3]]
		if strings.Count(base, prefix) != 1 || strings.Count(theirs, prefix) != 1 {
			return ""
		}
		at := strings.Index(theirs, prefix)
		n := decl.FindStringSubmatchIndex(theirs[at:])
		if n == nil || n[0] != 0 || (at > 0 && theirs[at-1] != '\n') || !top(base, m[0]) || !top(theirs, at) {
			return ""
		}
		left, right := at+n[4], at+n[5]
		if base[end:m[1]] != theirs[right:at+n[1]] || strings.HasSuffix(prefix, "((") != strings.HasPrefix(base[end:], "')") {
			return ""
		}
		extra := len(ours) - len(base)
		if !decl.MatchString(ours[m[0] : m[1]+extra]) {
			return ""
		}
		b := strings.Split(base[start:end], " ")
		o := strings.Split(ours[start:end+extra], " ")
		t := strings.Split(theirs[left:right], " ")
		p, q := sharedEnds(b, o)
		u, v := sharedEnds(b, t)
		if p+q != len(b) || u+v != len(b) || u == p || len(t) <= len(b) {
			return ""
		}
		add := o[p : len(o)-q]
		if u < p {
			p += len(t) - len(b)
		}

		words := jsre(`\w+`).FindAllString(theirs[left:right], -1)
		seen := setOf(words)
		if len(seen) != len(words) {
			return ""
		}
		for _, name := range add {
			if seen[name] || !jsre(`^\w+$`).MatchString(name) {
				return ""
			}
			seen[name] = true
		}
		return theirs[:left] + strings.Join(slices.Insert(t, p, add...), " ") + theirs[right:]
	}
	return ""
}

// Static imports and re-exports run in source order. Compare
// the first evaluation of each module, ignoring comments and type imports.
func importOrder(text string, jsx bool) string {
	const gap = `(?:\s|//[^\n]*\n|/\*(?s:.*?)\*/)*`
	spec := jsre("^" + gap + `['"]([^'"\r\n]+)['"]`)
	typeOnly := jsre("^" + gap + `type\b` + gap + `(?:\{|\*|[\w$]+\s+from\b)`)
	reexport := jsre("^" + gap + `[\{*]`)
	dynamic := jsre("^" + gap + `[.(]`)
	var order strings.Builder
	seen := map[string]bool{}
	pending := false
	lineDepths(text, jsx, func(a, b int, _ bool) {
		switch text[a:b] {
		case "import":
			pending = !typeOnly.MatchString(text[b:]) && !dynamic.MatchString(text[b:])
		case "export":
			pending = reexport.MatchString(text[b:])
			return
		case "from":
		default:
			return
		}
		if !pending {
			return
		}
		if m := spec.FindStringSubmatch(text[b:]); m != nil {
			pending = false
			if !seen[m[1]] {
				order.WriteString(m[1] + "\n")
				seen[m[1]] = true
			}
		}
	})
	return order.String()
}

// mergeAfter: merge, when gitStuck says git's line merge of these exact versions already found
// conflicts (the merge driver tries git first): it runs again only if its result is the answer.
func mergeAfter(file, base, ours, theirs string, gitStuck bool) (result mergeResult, err error) {
	var line *mergeText
	stuck := func() (mergeResult, error) { // git's own line merge
		if line == nil {
			l, err := lineMerge(ours, base, theirs)
			if err != nil {
				return mergeResult{}, err
			}
			line = &l
		}
		return mergeResult{line.text, line.conflict, "line"}, nil
	}
	// 1. Git first. If git merges it cleanly, that's the answer.
	if !gitStuck {
		if r, err := stuck(); err != nil || !r.conflict {
			return r, err
		}
	}
	// 2. Git is stuck. Do better only with results we can check.
	if jsre(`(?i)\.html?$`).MatchString(file) {
		if r, ok := mergeHtml(base, ours, theirs); ok {
			return r, nil
		}
		return stuck()
	}
	kind := ""
	switch {
	case jsre(`(?i)\.json$`).MatchString(file):
		kind = "json"
	case jsre(codeFile).MatchString(file) || langOf(file) != nil:
		kind = "code"
	case jsre(cssFile).MatchString(file):
		kind = "css"
	case jsre(proseFile).MatchString(file):
		kind = "prose"
	}
	if kind == "" {
		return stuck()
	}
	if kind == "json" {
		if r := mergeJson(base, ours, theirs); r != nil {
			return *r, nil
		}
		return stuck()
	}
	// Two new files under one name: concatenated they would only look merged.
	if base == "" && ours != "" && theirs != "" {
		return stuck()
	}
	hasModules := func(s string) bool { return strings.Contains(s, "import") || strings.Contains(s, "export") }
	if kind == "code" && langOf(file) == nil && hasModules(ours) && hasModules(theirs) {
		jsx := jsxFile(file)
		a, b := importOrder(ours, jsx), importOrder(theirs, jsx)
		if a != b {
			// If one addition already contains the other, its order is
			// explicit. Check that the source merge actually kept it.
			want := diff3(a, importOrder(base, jsx), b, defaultLabels, func(x, old, y []string) []string {
				p, q := sharedEnds(x, y)
				if len(old) != 0 || p+q < min(len(x), len(y)) {
					return nil
				}
				if len(x) > len(y) {
					return x
				}
				return y
			})
			if want.conflict {
				return stuck()
			}
			defer func() {
				if err == nil && !result.conflict && importOrder(result.text, jsx) != want.text {
					result, err = stuck()
				}
			}()
		}
	}
	if kind == "code" && langOf(file) == nil && strings.Contains(base, ".split(' ')") {
		for _, sides := range [][2]string{{ours, theirs}, {theirs, ours}} {
			if text := extendNameSet(file, base, sides[0], sides[1]); text != "" && codeSplits(text, file) {
				return mergeResult{text, false, "set-additions"}, nil
			}
		}
	}
	split := func(t string) []*piece {
		switch kind {
		case "code":
			return splitCode(t, file)
		case "css":
			return splitCss(t)
		}
		return splitMarkdown(t)
	}
	if langOf(file) == pyLang && pythonImportClash(base, ours, theirs) != "" {
		return stuck()
	}
	both := keepBothAdds(ours, base, theirs, kind, file)
	if both != nil && !nameAddedTwice(base, ours, theirs, kind, file) {
		return *both, nil
	}
	if both == nil && langOf(file) != nil && rewriteBoth(base, ours, theirs) {
		return stuck()
	}
	B, O, T := split(base), split(ours), split(theirs)
	if both != nil {
		// unless both sides added a definition of one name, in different places
		if B == nil || O == nil || T == nil {
			return *both, nil
		}
		if R := split(both.text); R != nil && !addsTwice(B, O, T, R) {
			return *both, nil
		}
	}
	if B == nil || O == nil || T == nil {
		return stuck()
	}
	if kind == "prose" { // a heading both sides removed, while its text lives on in both
		ko, kt := setOf(keysOfList(O)), setOf(keysOfList(T))
		for _, p := range B {
			if p.key == "<top>" || ko[p.key] || kt[p.key] {
				continue
			}
			ls := strings.Split(p.text, "\n")
			body := jsTrim(strings.Join(ls[1:], "\n"))
			if body != "" && strings.Contains(ours, body) && strings.Contains(theirs, body) {
				return stuck()
			}
		}
	}
	if shiftsRepeats(B, O) || shiftsRepeats(B, T) {
		return stuck()
	}
	ps, conflicts := mergePieces(B, O, T, kind == "prose")
	if conflicts < 0 {
		return stuck()
	}
	text := renderPieces(ps, base, ours, theirs, B, O, T)
	R := split(text)
	// The result must split back into the pieces it was made of (none glued to the next, none
	// cut in two), each side's in that side's order, with no name defined twice.
	if conflicts == 0 && R != nil && len(keysOfDeep(R)) == len(keysOfDeep(ps)) && keepsOrder(O, R) && keepsOrder(T, R) && !addsTwice(B, O, T, R) && !lostEdits(base, ours, theirs, text, false) {
		return mergeResult{text, false, "pieces"}, nil
	}
	if conflicts > 0 && R != nil {
		return mergeResult{text, true, "pieces"}, nil
	}
	return stuck()
}
