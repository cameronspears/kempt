package main

// Code-aware three-way merge. Git merges line by line, so two agents touching neighbouring
// lines, or adding things at the same spot, "conflict" even when their work is independent.
// Here a file is split into named pieces (functions, methods, types, sections). Pieces merge
// by name; only two edits to the *same* piece fall back to a line merge.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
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
	// labelled like weft's own conflicts (without labels git would print the temp files' paths)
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
					} else if text[i] == '\n' {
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
				d++
			case c == '}':
				d--
				if d == 0 {
					return
				}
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
				}
				for i < n && text[i] != '>' {
					i++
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
		if onIdent == nil {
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
				if d == '\\' {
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
			depth++
		} else if c == '}' || c == ')' || c == ']' {
			depth--
			if c == '}' && len(stack) > 0 && stack[len(stack)-1] == depth {
				stack = stack[:len(stack)-1]
				if skipTemplate() {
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
	depths := lineDepths(text, jsxFile(file), nil)
	return !(depths[len(depths)-1].depth != 0 && strings.HasSuffix(text, "\n"))
}

// jsxFile: can this file hold JSX? Plain .js files often do (in TypeScript only .tsx can:
// there <T> is a type).
func jsxFile(file string) bool { return jsre(`\.([jt]sx|m?js|cjs)$`).MatchString(file) }

func splitCode(text, file string) []*piece {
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
func sameOrder(x, y []*piece) bool {
	ys, xs := setOf(keysOfList(y)), setOf(keysOfList(x))
	var a, b []string
	for _, p := range x {
		if ys[p.key] {
			a = append(a, p.key)
		}
	}
	for _, p := range y {
		if xs[p.key] {
			b = append(b, p.key)
		}
	}
	for i, k := range a {
		if i >= len(b) || k != b[i] {
			return false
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
func order(b, o, t []*piece) []string {
	if sameOrder(b, o) && !sameOrder(b, t) {
		o, t = t, o
	}
	inB, inT := setOf(keysOfList(b)), setOf(keysOfList(t))
	newIn := func(side []*piece, key string) bool {
		if inB[key] || inT[key] {
			return false
		}
		for _, p := range side {
			if p.key == key {
				return true
			}
		}
		return false
	}
	res := keysOfList(o)
	have := setOf(res)
	for i, p := range t {
		if have[p.key] {
			continue
		}
		pos := -1
		for j := i - 1; j >= 0 && pos < 0; j-- {
			if ix := indexOf(res, t[j].key); ix >= 0 {
				pos = ix + 1
			}
		}
		for j := i + 1; j < len(t) && pos < 0; j++ {
			if ix := indexOf(res, t[j].key); ix >= 0 {
				pos = ix
			}
		}
		if pos < 0 {
			pos = len(res)
		}
		for pos < len(res) && newIn(o, res[pos]) {
			pos++
		}
		if pos == len(res) && len(res) > 0 && res[len(res)-1] == "<end>" {
			pos--
		}
		res = append(res[:pos], append([]string{p.key}, res[pos:]...)...)
		have[p.key] = true
	}
	return res
}

// remapRenames: a piece that vanished from one side while a new one appeared in exactly its
// spot is the same piece renamed. Give it back its old name.
func remapRenames(B, S []*piece) []*piece {
	inB, inS, used := setOf(keysOfList(B)), setOf(keysOfList(S)), map[int]bool{}
	pos := map[string]int{}
	for i, p := range S {
		pos[p.key] = i
	}
	out := make([]*piece, len(S))
	for i, p := range S {
		c := *p
		out[i] = &c
	}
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
		for k := lo + 1; k < hi; k++ {
			if !inB[S[k].key] && !used[k] {
				used[k] = true
				out[k].key = r.key
				break
			}
		}
	}
	return out
}

func mapOf(ps []*piece) map[string]*piece {
	m := map[string]*piece{}
	for _, p := range ps {
		m[p.key] = p // (later duplicates win, as with new Map)
	}
	return m
}

func mergePieces(B, O, T []*piece, prose bool) ([]*piece, int) {
	O, T = remapRenames(B, O), remapRenames(B, T)
	b, o, t := mapOf(B), mapOf(O), mapOf(T)
	conflicts := 0
	var out []*piece
	rend := func(p *piece) (string, bool) {
		if p == nil {
			return "", false
		}
		return p.render(), true
	}
	for _, key := range order(B, O, T) {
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
		if po != nil && pt != nil && po.kids != nil && pt.kids != nil && (pb == nil || pb.kids != nil) {
			var bk []*piece
			bh, btl := "", ""
			if pb != nil {
				bk, bh, btl = pb.kids, pb.head, pb.tail
			}
			inner, ic := mergePieces(bk, po.kids, pt.kids, prose)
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
			out = append(out, &piece{key: key, text: "<<<<<<< ours\n" + ro + "=======\n" + rt + ">>>>>>> theirs (one side deleted this)\n"})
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

// Two edits to the same piece. Prose sections where both sides only added lines keep both.
func mergeTextPr(base, ours, theirs string, prose bool) mergeText {
	m := diff3(ours, base, theirs, defaultLabels, nil)
	if m.conflict && prose {
		shared := false
		block := jsre(`<<<<<<< .*\n([\s\S]*?)=======\n([\s\S]*?)>>>>>>> .*\n`)
		keepBoth := block.ReplaceAllStringFunc(m.text, func(s string) string {
			g := match(block, s)
			o, t := g[1], g[2]
			ol := map[string]bool{}
			for _, l := range strings.Split(o, "\n") {
				if jsTrim(l) != "" {
					ol[l] = true
				}
			}
			for _, l := range strings.Split(t, "\n") {
				if jsTrim(l) != "" && ol[l] {
					shared = true
				}
			}
			return o + t
		})
		if !shared && onlyAdds(base, ours) && onlyAdds(base, theirs) {
			return mergeText{keepBoth, false}
		}
	}
	return m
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

// JSON (package.json, tsconfig, settings): merge setting by setting. The result is written
// out afresh, so only files that writing out afresh gives back byte for byte take this way
// (numbers like 1.0, escapes, one-line or CRLF files, repeated keys go to the line merge).
func mergeJson(base, ours, theirs string) *mergeResult {
	texts := []string{ours, theirs}
	if base == "" {
		base = "{}"
	} else {
		texts = append(texts, base)
	}
	indent := ""
	for _, x := range texts {
		if i := jsonIndent(x); indent == "" {
			indent = i
		} else if i != "" && i != indent {
			return nil // re-indented: not this merge's job
		}
	}
	if indent == "" {
		indent = "  "
	}
	vals := []J{NewObj()} // (the base of two new files: {})
	for _, x := range texts {
		v, ok := parseJSON(x)
		if !ok || stringify(v, indent)+trailingNewline(x) != x {
			return nil
		}
		vals = append(vals, v)
	}
	o, t, b := vals[1], vals[2], vals[len(vals)-1]
	if len(vals) == 3 {
		b = vals[0]
	}
	conflict := false
	same := func(x, y J) bool { return jsonOrUndef(x) == jsonOrUndef(y) }
	keyed := func(o *Obj) []*piece {
		var ps []*piece
		for _, k := range o.Keys() {
			ps = append(ps, &piece{key: k})
		}
		return ps
	}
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
				bb = NewObj()
			}
			// keys in the order of the side that moved some (both moving them differently is a
			// conflict), each side's new keys after their neighbours
			kb, ko, kt := keyed(bb), keyed(oo), keyed(to)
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
	nl := trailingNewline(ours)
	if nl != trailingNewline(theirs) && nl == trailingNewline(base) {
		nl = trailingNewline(theirs)
	}
	return &mergeResult{stringify(r, indent) + nl, false, "json"}
}

// jsonIndent: the indent of a JSON file's first indented line ("" if none is).
func jsonIndent(t string) string {
	if g := match(jsre(`\n([ \t]+)\S`), t); g != nil {
		return g[1]
	}
	return ""
}

func trailingNewline(t string) string {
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
	jsx := jsxFile(file)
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
		d := lineDepths(t, jsx, nil)
		last := d[len(d)-1]
		return last.depth == 0 && !last.inside && !jsre(`^\s*[)\]}.,?:]`).MatchString(t)
	}
	how := "both-added"
	r := diff3(ours, base, theirs, defaultLabels, func(ro, rb, rt []string) []string {
		if len(rb) == 0 {
			if whole(ro) && whole(rt) {
				return append(append([]string{}, ro...), rt...)
			}
			return nil
		}
		if c := combineSeparate(ro, rb, rt); c != nil {
			how = "separate-lines"
			return c
		}
		if kind == "code" {
			if n := combineRenames(ro, rb, rt); n != nil {
				how = "renames"
				return n
			}
		}
		return nil
	})
	if r.conflict {
		return nil
	}
	if (kind == "code" && !codeSplits(r.text, file)) || (kind == "css" && splitCss(r.text) == nil) {
		return nil
	}
	return &mergeResult{r.text, false, how}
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

// mergeAfter: merge, when gitStuck says git's line merge of these exact versions already found
// conflicts (the merge driver tries git first): it runs again only if its result is the answer.
func mergeAfter(file, base, ours, theirs string, gitStuck bool) (mergeResult, error) {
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
	case jsre(codeFile).MatchString(file):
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
	if both := keepBothAdds(ours, base, theirs, kind, file); both != nil {
		return *both, nil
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
	B, O, T := split(base), split(ours), split(theirs)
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
	var sb strings.Builder
	for _, p := range ps {
		sb.WriteString(p.render())
	}
	text := sb.String()
	R := split(text)
	if conflicts == 0 && R != nil && keepsOrder(O, R) && keepsOrder(T, R) {
		return mergeResult{text, false, "pieces"}, nil
	}
	if conflicts > 0 && R != nil {
		return mergeResult{text, true, "pieces"}, nil
	}
	return stuck()
}
