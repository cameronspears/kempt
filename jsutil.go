package main

// Small pieces of JavaScript behaviour kempt's results depend on, so the Go version gives
// byte-identical answers: what counts as whitespace, how regexes read `\s` and `.`, how
// numbers print, and the key order JSON objects keep.

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// ---------- whitespace ----------
const jsSpaceChars = "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

func isJSSpace(r rune) bool {
	if r < 128 {
		return r == ' ' || r >= '\t' && r <= '\r'
	}
	return strings.ContainsRune(jsSpaceChars, r)
}
func jsTrim(s string) string      { return strings.TrimFunc(s, isJSSpace) }
func jsTrimEnd(s string) string   { return strings.TrimRightFunc(s, isJSSpace) }
func jsTrimStart(s string) string { return strings.TrimLeftFunc(s, isJSSpace) }

// isSpaceAt: is the character at byte i whitespace (JavaScript's \s)?
func isSpaceAt(t string, i int) bool {
	if i < 0 || i >= len(t) {
		return false
	}
	if t[i] < 128 {
		return strings.IndexByte(jsSpaceChars[:6], t[i]) >= 0
	}
	r, _ := utf8.DecodeRuneInString(t[i:])
	return isJSSpace(r)
}

// ---------- characters of names (ASCII, like \w and [A-Za-z_$]) ----------
func isWordB(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}
func isStartB(c byte) bool {
	return c == '_' || c == '$' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}
func wordAt(t string, i int) bool {
	return i >= 0 && i < len(t) && isWordB(t[i])
}
func startAt(t string, i int) bool { return i >= 0 && i < len(t) && isStartB(t[i]) }
func at(t string, i int) byte {
	if i < 0 || i >= len(t) {
		return 0
	}
	return t[i]
}

// ---------- regexes written as in JavaScript ----------
// jsre compiles a JavaScript regex source: \s and \S mean JavaScript's whitespace, and `.`
// skips \r and the Unicode line breaks too, as in JavaScript. (No lookbehind or
// backreferences: those are written out by hand.)
var reCache sync.Map // source -> *regexp.Regexp (files are split side by side)

func jsre(src string) *regexp.Regexp {
	if r, ok := reCache.Load(src); ok {
		return r.(*regexp.Regexp)
	}
	const sp = `\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`
	var b strings.Builder
	inClass := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case c == '\\' && i+1 < len(src):
			n := src[i+1]
			i++
			switch {
			case n == 's' && inClass:
				b.WriteString(sp)
			case n == 's':
				b.WriteString("[" + sp + "]")
			case n == 'S' && !inClass:
				b.WriteString("[^" + sp + "]")
			case n == '/':
				b.WriteByte('/')
			default:
				b.WriteByte('\\')
				b.WriteByte(n)
			}
		case c == '[' && !inClass:
			inClass = true
			b.WriteByte(c)
			if i+1 < len(src) && src[i+1] == '^' {
				b.WriteByte('^')
				i++
			}
			if i+1 < len(src) && src[i+1] == ']' { // a literal ] first in a class
				b.WriteString(`\]`)
				i++
			}
		case c == ']' && inClass:
			inClass = false
			b.WriteByte(c)
		case c == '.' && !inClass:
			b.WriteString(`[^\n\r\x{2028}\x{2029}]`)
		default:
			b.WriteByte(c)
		}
	}
	r := regexp.MustCompile(b.String())
	reCache.Store(src, r)
	return r
}

// match returns JavaScript's String.match (no g flag): the groups, or nil. A group that took
// no part is "" with ok=false in has.
func match(re *regexp.Regexp, s string) []string {
	m := re.FindStringSubmatchIndex(s)
	if m == nil {
		return nil
	}
	out := make([]string, len(m)/2)
	for k := range out {
		if m[2*k] >= 0 {
			out[k] = s[m[2*k]:m[2*k+1]]
		}
	}
	return out
}

// groupSet: did group k take part in the match?
func groupSet(re *regexp.Regexp, s string, k int) bool {
	m := re.FindStringSubmatchIndex(s)
	return m != nil && m[2*k] >= 0
}

// ---------- names as words (JavaScript's (?<![\w$])name(?![\w$])) ----------
// wordIndexes: every start of `name` as a whole word in t.
func wordIndexes(t, name string) []int {
	var out []int
	for i := 0; ; {
		k := strings.Index(t[i:], name)
		if k < 0 || name == "" {
			return out
		}
		a := i + k
		if !wordAt(t, a-1) && !wordAt(t, a+len(name)) {
			out = append(out, a)
		}
		i = a + 1
	}
}
func hasWord(t, name string) bool { return len(wordIndexes(t, name)) > 0 }

// ---------- numbers as JavaScript prints them ----------
func jsNum(f float64) string {
	switch {
	case math.IsNaN(f) || math.IsInf(f, 0):
		return "null" // as JSON.stringify writes them
	case f == 0:
		return "0"
	}
	neg := f < 0
	if neg {
		f = -f
	}
	e := strconv.FormatFloat(f, 'e', -1, 64) // d.ddddde±xx, shortest round trip
	mant, exp, _ := strings.Cut(e, "e")
	digits := strings.Replace(mant, ".", "", 1)
	x, _ := strconv.Atoi(exp)
	n := x + 1 // position of the decimal point
	k := len(digits)
	var s string
	switch {
	case k <= n && n <= 21:
		s = digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		s = digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		s = "0." + strings.Repeat("0", -n) + digits
	default:
		sign := "+"
		if n-1 < 0 {
			sign = "-"
		}
		a := n - 1
		if a < 0 {
			a = -a
		}
		if k == 1 {
			s = digits + "e" + sign + strconv.Itoa(a)
		} else {
			s = digits[:1] + "." + digits[1:] + "e" + sign + strconv.Itoa(a)
		}
	}
	if neg {
		return "-" + s
	}
	return s
}

// ---------- JSON with JavaScript's key order ----------
// J is a JSON value: nil, bool, float64, string, []J, or *Obj.
type J = any

// Obj keeps keys the way a JavaScript object does: whole-number keys first, ascending,
// then the rest in the order they were added.
type Obj struct {
	keys []string
	vals map[string]J
}

func NewObj() *Obj { return &Obj{vals: map[string]J{}} }
func isIndexKey(k string) bool {
	if k == "" || len(k) > 10 || (len(k) > 1 && k[0] == '0') {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < '0' || k[i] > '9' {
			return false
		}
	}
	n, _ := strconv.ParseUint(k, 10, 64)
	return n < 4294967295
}
func (o *Obj) Set(k string, v J) *Obj {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
	return o
}
func (o *Obj) Get(k string) (J, bool) { v, ok := o.vals[k]; return v, ok }
func (o *Obj) Keys() []string {
	var idx, rest []string
	for _, k := range o.keys {
		if isIndexKey(k) {
			idx = append(idx, k)
		} else {
			rest = append(rest, k)
		}
	}
	// ascending by number
	for i := 1; i < len(idx); i++ {
		for j := i; j > 0; j-- {
			a, _ := strconv.ParseUint(idx[j-1], 10, 64)
			b, _ := strconv.ParseUint(idx[j], 10, 64)
			if a <= b {
				break
			}
			idx[j-1], idx[j] = idx[j], idx[j-1]
		}
	}
	return append(idx, rest...)
}

// parseJSON reads JSON as JavaScript's JSON.parse does (strictly), keeping key order.
func parseJSON(s string) (J, bool) { return (&jp{s: s}).all() }

// parseJSONKeep reads a file kempt edits in place and writes back (Claude Code's settings): numbers
// stay as their text, and strings that can't be written back the same (a lone "\ud83d") stay as
// they were written. Read as values, 12345678901234567890 came back as 12345678901234567000.
func parseJSONKeep(s string) (J, bool) { return (&jp{s: s, keep: true}).all() }

// rawJSON: a value kept as the exact text it was read from, and written back as it was.
type rawJSON string

func (p *jp) all() (J, bool) {
	p.ws()
	v, ok := p.value()
	if !ok {
		return nil, false
	}
	p.ws()
	return v, p.i == len(p.s)
}

type jp struct {
	repeats map[string]int
	s       string
	i       int
	keep    bool // see parseJSONKeep
	unique  bool // reject duplicate or ambiguous object keys during merges
	lone    bool // the last string read had half a surrogate pair
}

func (p *jp) ws() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t' || p.s[p.i] == '\n' || p.s[p.i] == '\r') {
		p.i++
	}
}
func (p *jp) value() (J, bool) {
	if p.i >= len(p.s) {
		return nil, false
	}
	switch c := p.s[p.i]; {
	case c == '{':
		p.i++
		o := NewObj()
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == '}' {
			p.i++
			return o, true
		}
		for {
			p.ws()
			k, ok := p.str()
			if p.unique || p.repeats != nil {
				_, exists := o.Get(k)
				if p.unique && (exists || p.lone) {
					return nil, false
				}
				if exists {
					p.repeats[k]++
				}
			}
			if !ok {
				return nil, false
			}
			p.ws()
			if p.i >= len(p.s) || p.s[p.i] != ':' {
				return nil, false
			}
			p.i++
			p.ws()
			v, ok := p.value()
			if !ok {
				return nil, false
			}
			if p.repeats != nil {
				// The landing check only needs keys in this object.
				o.vals[k] = nil
			} else {
				o.Set(k, v)
			}
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
				continue
			}
			if p.i < len(p.s) && p.s[p.i] == '}' {
				p.i++
				return o, true
			}
			return nil, false
		}
	case c == '[':
		p.i++
		a := []J{}
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == ']' {
			p.i++
			return a, true
		}
		for {
			p.ws()
			v, ok := p.value()
			if !ok {
				return nil, false
			}
			if p.repeats == nil {
				a = append(a, v)
			}
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
				continue
			}
			if p.i < len(p.s) && p.s[p.i] == ']' {
				p.i++
				return a, true
			}
			return nil, false
		}
	case c == '"':
		start := p.i
		s, ok := p.str()
		if ok && p.keep && (p.lone || !utf8.ValidString(s)) {
			return rawJSON(p.s[start:p.i]), true
		}
		return s, ok
	case strings.HasPrefix(p.s[p.i:], "true"):
		p.i += 4
		return true, true
	case strings.HasPrefix(p.s[p.i:], "false"):
		p.i += 5
		return false, true
	case strings.HasPrefix(p.s[p.i:], "null"):
		p.i += 4
		return nil, true
	default:
		m := jsre(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?`).FindString(p.s[p.i:])
		if m == "" {
			return nil, false
		}
		p.i += len(m)
		if p.keep {
			return rawJSON(m), true
		}
		f, _ := strconv.ParseFloat(m, 64)
		return f, true
	}
}
func (p *jp) str() (string, bool) {
	if p.i >= len(p.s) || p.s[p.i] != '"' {
		return "", false
	}
	p.i++
	p.lone = false
	start := p.i
	for p.i < len(p.s) && p.s[p.i] >= 0x20 && p.s[p.i] != '\\' {
		if p.s[p.i] == '"' {
			p.i++
			return p.s[start : p.i-1], true
		}
		p.i++
	}
	var b strings.Builder
	b.WriteString(p.s[start:p.i])
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '"':
			p.i++
			return b.String(), true
		case c < 0x20:
			return "", false
		case c == '\\':
			if p.i+1 >= len(p.s) {
				return "", false
			}
			e := p.s[p.i+1]
			p.i += 2
			switch e {
			case '"', '\\', '/':
				b.WriteByte(e)
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'u':
				if p.i+4 > len(p.s) {
					return "", false
				}
				n, err := strconv.ParseUint(p.s[p.i:p.i+4], 16, 32)
				if err != nil {
					return "", false
				}
				p.i += 4
				r := rune(n)
				if r >= 0xd800 && r < 0xdc00 && strings.HasPrefix(p.s[p.i:], `\u`) && p.i+6 <= len(p.s) {
					if m, err := strconv.ParseUint(p.s[p.i+2:p.i+6], 16, 32); err == nil && m >= 0xdc00 && m < 0xe000 {
						r = 0x10000 + (r-0xd800)<<10 + (rune(m) - 0xdc00)
						p.i += 6
					}
				}
				if r >= 0xd800 && r < 0xe000 {
					p.lone = true
				}
				b.WriteRune(r)
			default:
				return "", false
			}
		default:
			b.WriteByte(c)
			p.i++
		}
	}
	return "", false
}

// stringify writes JSON as JavaScript's JSON.stringify(v, null, indent) does.
func stringify(v J, indent string) string {
	var b strings.Builder
	writeJSON(&b, v, indent, "")
	return b.String()
}
func quoteJS(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteString(strconv.FormatInt(int64(r)>>4, 16))
				b.WriteString(strconv.FormatInt(int64(r)&15, 16))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
func writeJSON(b *strings.Builder, v J, indent, cur string) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case float64:
		b.WriteString(jsNum(x))
	case rawJSON:
		b.WriteString(string(x))
	case int:
		b.WriteString(strconv.Itoa(x))
	case string:
		b.WriteString(quoteJS(x))
	case []string:
		a := make([]J, len(x))
		for i, s := range x {
			a[i] = s
		}
		writeJSON(b, a, indent, cur)
	case []J:
		if len(x) == 0 {
			b.WriteString("[]")
			return
		}
		next := cur + indent
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if indent != "" {
				b.WriteString("\n" + next)
			}
			writeJSON(b, e, indent, next)
		}
		if indent != "" {
			b.WriteString("\n" + cur)
		}
		b.WriteByte(']')
	case *Obj:
		keys := x.Keys()
		if len(keys) == 0 {
			b.WriteString("{}")
			return
		}
		next := cur + indent
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			if indent != "" {
				b.WriteString("\n" + next)
			}
			b.WriteString(quoteJS(k))
			b.WriteByte(':')
			if indent != "" {
				b.WriteByte(' ')
			}
			writeJSON(b, x.vals[k], indent, next)
		}
		if indent != "" {
			b.WriteString("\n" + cur)
		}
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
}

// obj builds an ordered object from key, value pairs; a nil-valued Skip drops the key (like
// JavaScript leaving out an undefined property).
type skip struct{}

var Skip = skip{}

func obj(kv ...any) *Obj {
	o := NewObj()
	for i := 0; i+1 < len(kv); i += 2 {
		if _, s := kv[i+1].(skip); s {
			continue
		}
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}
