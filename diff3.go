package main

// In-process three-way line merge (what `git merge-file` does).

import (
	"strings"
)

type hunk struct{ a0, a1, b0, b1, side int }

// maxDiffD: the most differences diff traces line by line (its memory grows with the square).
const maxDiffD = 3000

// Ignore lines present on only one side. If the remaining sequences
// match exactly, every shortest edit script pairs every shared occurrence,
// even repeated braces or blank lines. Otherwise leave the choice to Myers.
func orderedDiff(a, b []int, offset int) ([]hunk, bool) {
	// Line IDs are dense across the three files, sometimes sparse in
	// this trimmed span. Bound scratch space even for sparse inputs.
	seen := make([]byte, 2*(len(a)+len(b)))
	for side, ids := range [][]int{a, b} {
		for _, id := range ids {
			if uint(id) >= uint(len(seen)) {
				return nil, false
			}
			seen[id] |= 1 << side
		}
	}
	var out []hunk
	for i, j := 0, 0; ; i, j = i+1, j+1 {
		x, y := i, j
		for i < len(a) && seen[a[i]] != 3 {
			i++
		}
		for j < len(b) && seen[b[j]] != 3 {
			j++
		}
		if i != x || j != y {
			out = append(out, hunk{x + offset, i + offset, y + offset, j + offset, 0})
		}
		if i == len(a) || j == len(b) {
			return out, i == len(a) && j == len(b)
		}
		if a[i] != b[j] {
			return nil, false
		}
	}
}

// diff: Myers diff on arrays of numbers. Change hunks [aStart, aEnd, bStart, bEnd).
func diff(a, b []int) []hunk {
	s := 0
	for s < len(a) && s < len(b) && a[s] == b[s] {
		s++
	}
	ea, eb := len(a), len(b)
	for ea > s && eb > s && a[ea-1] == b[eb-1] {
		ea--
		eb--
	}
	A, B := a[s:ea], b[s:eb]
	n, m := len(A), len(B)
	max := n + m
	if n == 0 || m == 0 {
		if n > 0 || m > 0 {
			return []hunk{{s, ea, s, eb, 0}}
		}
		return nil
	}
	// Backtracking needs, for each d, only the diagonals d-1 reached: keep that window, not the
	// whole array (a copy per step was quadratic: gigabytes on a file whose every line changed).
	// Past maxDiffD differences, one hunk covers it all: coarser, so a merge stops sooner, never
	// a wrong one.
	v := make([]int32, 2*max+2)
	var trace [][]int32
	found := false
	for d := 0; d <= max && !found; d++ {
		// Give small edits the cheap path before indexing the whole span.
		if d == 64 {
			if hs, ok := orderedDiff(A, B, s); ok {
				return hs
			}
		}
		if d > maxDiffD {
			return []hunk{{s, ea, s, eb, 0}}
		}
		if d > 0 {
			trace = append(trace, append([]int32(nil), v[max-(d-1):max+d]...))
		}
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[max+k-1] < v[max+k+1]) {
				x = int(v[max+k+1])
			} else {
				x = int(v[max+k-1]) + 1
			}
			y := x - k
			for x < n && y < m && A[x] == B[y] {
				x++
				y++
			}
			v[max+k] = int32(x)
			if x >= n && y >= m {
				found = true
				break
			}
		}
	}
	var hs []hunk
	x, y := n, m
	for d := len(trace); d > 0; d-- {
		w := trace[d-1] // diagonal j is w[j+d-1]
		k := x - y
		var pk int
		if k == -d || (k != d && w[k-1+d-1] < w[k+1+d-1]) {
			pk = k + 1
		} else {
			pk = k - 1
		}
		px := int(w[pk+d-1])
		py := px - pk
		for x > px && y > py {
			x--
			y--
		}
		hs = append(hs, hunk{px, x, py, y, 0})
		x, y = px, py
	}
	var out []hunk
	for i := len(hs) - 1; i >= 0; i-- {
		h := hs[i]
		if l := len(out); l > 0 && out[l-1].a1 == h.a0 && out[l-1].b1 == h.b0 {
			out[l-1].a1, out[l-1].b1 = h.a1, h.b1
		} else {
			out = append(out, h)
		}
	}
	for i := range out {
		out[i].a0 += s
		out[i].a1 += s
		out[i].b0 += s
		out[i].b1 += s
	}
	return out
}

// splitLines: lines that keep their '\n' (JavaScript's text.split(/(?<=\n)/)).
func splitLines(t string) []string {
	out := make([]string, 0, strings.Count(t, "\n")+1)
	s := 0
	for {
		e := strings.IndexByte(t[s:], '\n')
		if e < 0 {
			break
		}
		out = append(out, t[s:s+e+1])
		s += e + 1
	}
	if s < len(t) || len(out) == 0 {
		out = append(out, t[s:])
	}
	return out
}
func diffLines(t string) []string { // diff3's version: nothing at all for empty text
	if t == "" {
		return []string{}
	}
	return splitLines(t)
}

type ider struct{ m map[string]int }

func (d *ider) id(l string) int {
	if v, ok := d.m[l]; ok {
		return v
	}
	v := len(d.m)
	d.m[l] = v
	return v
}
func (d *ider) ids(ls []string) []int {
	out := make([]int, len(ls))
	for i, l := range ls {
		out[i] = d.id(l)
	}
	return out
}

type resolveFn func(ro, rb, rt []string) []string // nil = can't resolve

type mergeText struct {
	text     string
	conflict bool
}

// diff3: lines the three versions share at the start and at the end can't be part of any
// change, so they are set aside before the lines are split and numbered (on a 10,000-line file
// with two small edits, that was nearly all the work). The end set aside never reaches into
// what either side shares with the base at the start, where diff's own trimming decides where
// an ambiguous insertion goes: the answer is the same as diff3Full's on the whole texts.
func diff3(ours, base, theirs string, labels [2]string, resolve resolveFn) mergeText {
	return diff3Slide(ours, base, theirs, labels, resolve, nil)
}

// diff3Slide: diff3, where whole (if given) says whether a block of added lines stands on its
// own. A line diff may place an added block a line or two off (it adds "},\n{" where the
// author added "{\n},"): such a block slides, within the lines around it that repeat, to the
// nearest place where it is whole (git's indent heuristic does the same for its diffs).
func diff3Slide(ours, base, theirs string, labels [2]string, resolve resolveFn, whole func([]string) bool) mergeText {
	head := lineStart(commonPrefix(commonPrefix(ours, base), theirs))
	pairO, pairT := lineStart(commonPrefix(base, ours)), lineStart(commonPrefix(base, theirs))
	tail := len(commonSuffix(commonSuffix(ours, base), theirs))
	// the tail leaves each pair's shared start whole, in every text, and starts a line in all three
	tail = min(tail, len(base)-max(pairO, pairT), len(ours)-pairO, len(theirs)-pairT)
	startsLine := func(t string) bool { return tail == len(t) || t[len(t)-tail-1] == '\n' }
	for tail > 0 && !(startsLine(base) && startsLine(ours) && startsLine(theirs)) {
		tail--
	}
	if whole != nil { // leave room to slide
		for k := 0; k < 64 && head > 0; k++ {
			head = lineStart(base[:head-1])
		}
		for k := 0; k < 64 && tail > 0; k++ {
			e := strings.IndexByte(base[len(base)-tail:], '\n')
			if e < 0 || e+1 >= tail {
				tail = 0
				break
			}
			tail -= e + 1
		}
	}
	if head == 0 && tail == 0 {
		return diff3Full(ours, base, theirs, labels, resolve, whole)
	}
	head = min(head, len(base)-tail, len(ours)-tail, len(theirs)-tail)
	head = lineStart(base[:head])
	m := diff3Full(ours[head:len(ours)-tail], base[head:len(base)-tail], theirs[head:len(theirs)-tail], labels, resolve, whole)
	return mergeText{base[:head] + m.text + base[len(base)-tail:], m.conflict}
}

// slideAdds: each pure addition that isn't whole moves to the nearest place, among those where
// the same lines would result, at which it is (see diff3Slide).
func slideAdds(hs []hunk, side []string, whole []func([]string) bool) []hunk {
	if len(whole) == 0 || whole[0] == nil {
		return hs
	}
	for i := range hs {
		h := hs[i]
		if h.a0 != h.a1 || h.b0 == h.b1 || whole[0](side[h.b0:h.b1]) {
			continue
		}
		lo, hi := 0, len(side) // stay clear of the hunks around it
		if i > 0 {
			lo = hs[i-1].b1
		}
		if i+1 < len(hs) {
			hi = hs[i+1].b0
		}
		up, down := 0, 0 // how far it can slide: the line leaving one end equals the one joining the other
		for h.b0-up-1 >= lo && side[h.b0-up-1] == side[h.b1-up-1] {
			up++
		}
		for h.b1+down < hi && side[h.b0+down] == side[h.b1+down] {
			down++
		}
		for k := 1; k <= max(up, down); k++ {
			if k <= up && whole[0](side[h.b0-k:h.b1-k]) {
				hs[i] = hunk{h.a0 - k, h.a1 - k, h.b0 - k, h.b1 - k, h.side}
				break
			}
			if k <= down && whole[0](side[h.b0+k:h.b1+k]) {
				hs[i] = hunk{h.a0 + k, h.a1 + k, h.b0 + k, h.b1 + k, h.side}
				break
			}
		}
	}
	return hs
}

// lineStart: s cut back to its last whole line.
func lineStart(s string) int { return strings.LastIndexByte(s, '\n') + 1 }

// commonPrefix and commonSuffix compare big blocks first, then smaller ones (one comparison per
// 8 bytes was most of the time spent on a big file's shared text).
func commonPrefix(a, b string) string {
	n := min(len(a), len(b))
	i := 0
	for step := 4096; step >= 8; step /= 8 {
		for i+step <= n && a[i:i+step] == b[i:i+step] {
			i += step
		}
	}
	for i < n && a[i] == b[i] {
		i++
	}
	return a[:i]
}

func commonSuffix(a, b string) string {
	n := min(len(a), len(b))
	i := 0
	for step := 4096; step >= 8; step /= 8 {
		for i+step <= n && a[len(a)-i-step:len(a)-i] == b[len(b)-i-step:len(b)-i] {
			i += step
		}
	}
	for i < n && a[len(a)-1-i] == b[len(b)-1-i] {
		i++
	}
	return a[len(a)-i:]
}

// Both diffs are sorted. Keep ours first on ties.
func interleaveHunks(left, right []hunk) []hunk {
	hunks := make([]hunk, 0, len(left)+len(right))
	for _, h := range right {
		for len(left) > 0 && (left[0].a0 < h.a0 || left[0].a0 == h.a0 && left[0].a1 <= h.a1) {
			hunks = append(hunks, left[0])
			left = left[1:]
		}
		h.side = 1
		hunks = append(hunks, h)
	}
	hunks = append(hunks, left...)
	return hunks
}

func diff3Full(ours, base, theirs string, labels [2]string, resolve resolveFn, whole ...func([]string) bool) mergeText {
	O, B, T := diffLines(ours), diffLines(base), diffLines(theirs)
	d := &ider{make(map[string]int, len(B))}
	o, b, t := d.ids(O), d.ids(B), d.ids(T)
	left := slideAdds(diff(b, o), O, whole)
	right := slideAdds(diff(b, t), T, whole)
	hunks := interleaveHunks(left, right)
	out := make([]string, 0, len(B))
	conflict := false
	atB := 0
	lines := [2][]string{O, T}
	for i := 0; i < len(hunks); {
		lo, hi, j, who := hunks[i].a0, hunks[i].a1, i+1, 1<<hunks[i].side
		for j < len(hunks) && hunks[j].a0 <= hi {
			if hunks[j].a1 > hi {
				hi = hunks[j].a1
			}
			who |= 1 << hunks[j].side
			j++
		}
		out = append(out, B[atB:max(atB, lo)]...)
		region := func(w int) []string {
			// Called only for a side represented in this region.
			first, last := i, j-1
			for hunks[first].side != w {
				first++
			}
			for hunks[last].side != w {
				last--
			}
			start := hunks[first].b0 - (hunks[first].a0 - lo)
			end := hunks[last].b1 + (hi - hunks[last].a1)
			return lines[w][start:end]
		}
		if who != 3 {
			w := 1
			if who == 1 {
				w = 0
			}
			out = append(out, region(w)...)
		} else {
			ro, rt := region(0), region(1)
			fix := callResolve(resolve, ro, B[lo:hi], rt) // asked even when both sides agree, as the original does
			if strings.Join(ro, "") == strings.Join(rt, "") {
				out = append(out, ro...)
			} else if fix != nil {
				out = append(out, fix...)
			} else {
				p := 0
				for p < len(ro) && p < len(rt) && ro[p] == rt[p] {
					p++
				}
				q := 0
				for q < len(ro)-p && q < len(rt)-p && ro[len(ro)-1-q] == rt[len(rt)-1-q] {
					q++
				}
				eol := eolOf(B, O, T)
				nl := func(s []string) string {
					if len(s) > 0 && !strings.HasSuffix(s[len(s)-1], "\n") {
						return eol
					}
					return ""
				}
				mo, mt := ro[p:len(ro)-q], rt[p:len(rt)-q]
				out = append(out, ro[:p]...)
				out = append(out, nl(ro[:p]), "<<<<<<< "+labels[0]+eol)
				out = append(out, mo...)
				out = append(out, nl(mo), "======="+eol)
				out = append(out, mt...)
				out = append(out, nl(mt), ">>>>>>> "+labels[1]+eol)
				out = append(out, ro[len(ro)-q:]...)
				conflict = true
			}
		}
		atB = hi
		i = j
	}
	if atB < len(B) {
		out = append(out, B[atB:]...)
	}
	return mergeText{strings.Join(out, ""), conflict}
}

// eolOf: the line ending these lines use, from the first that has one (a conflict's markers
// follow the file's).
func eolOf(texts ...[]string) string {
	for _, ls := range texts {
		for _, l := range ls {
			if strings.HasSuffix(l, "\n") {
				if strings.HasSuffix(l, "\r\n") {
					return "\r\n"
				}
				return "\n"
			}
		}
	}
	return "\n"
}

func callResolve(r resolveFn, ro, rb, rt []string) []string {
	if r == nil {
		return nil
	}
	return r(ro, rb, rt)
}

var defaultLabels = [2]string{"ours", "theirs"}

// combineSeparate: inside a conflicting region, if each side changed different base lines
// (touching is fine, overlapping is not, two insertions at one point are ambiguous), apply both.
func combineSeparate(ro, rb, rt []string) []string {
	d := &ider{map[string]int{}}
	b := d.ids(rb)
	all := interleaveHunks(diff(b, d.ids(ro)), diff(b, d.ids(rt)))
	lines := [2][]string{ro, rt}
	out := []string{}
	pos := 0
	for i, h := range all {
		if h.a0 < pos || i > 0 && h.a0 == all[i-1].a0 {
			return nil
		}
		out = append(out, rb[pos:h.a0]...)
		out = append(out, lines[h.side][h.b0:h.b1]...)
		pos = h.a1
	}
	if pos < len(rb) {
		out = append(out, rb[pos:]...)
	}
	return out
}

// combineRenames: two renames on one line, each side only swapping whole names at different
// places. Apply both.
func tokens(l string) []string {
	return jsre(`[A-Za-z_$][\w$]*|\s+|[^\sA-Za-z_$]`).FindAllString(l, -1)
}
func isName(s string) bool { return jsre(`^[A-Za-z_$][\w$]*$`).MatchString(s) }

func combineRenames(ro, rb, rt []string) []string {
	if len(rb) == 0 {
		return nil
	}
	shape := func(l string) string {
		var b strings.Builder
		for _, t := range tokens(l) {
			if isName(t) {
				b.WriteString("\u0001")
			} else {
				b.WriteString(t)
			}
		}
		return b.String()
	}
	d := &ider{map[string]int{}}
	sid := func(ls []string) []int {
		out := make([]int, len(ls))
		for i, l := range ls {
			out[i] = d.id(shape(l))
		}
		return out
	}
	type al struct {
		at    []*string
		ins   [][]string
		del   [][2]int // base lines this side deleted, [from, to)
		valid bool
	}
	align := func(side []string) al {
		atv := make([]*string, len(rb))
		ins := make([][]string, len(rb)+1)
		var del [][2]int
		bi, si := 0, 0
		hs := append(diff(sid(rb), sid(side)), hunk{len(rb), len(rb), len(side), len(side), 0})
		for _, h := range hs {
			for bi < h.a0 {
				s := side[si]
				atv[bi] = &s
				bi++
				si++
			}
			if h.a1 > h.a0 && h.b1 > h.b0 {
				return al{}
			}
			if h.a1 > h.a0 {
				del = append(del, [2]int{h.a0, h.a1})
			}
			for ; bi < h.a1; bi++ {
				atv[bi] = nil
			}
			ins[h.a0] = append(ins[h.a0], side[h.b0:h.b1]...)
			si = h.b1
		}
		return al{atv, ins, del, true}
	}
	O, T := align(ro), align(rt)
	if !O.valid || !T.valid {
		return nil
	}
	inB := map[string]bool{}
	for _, l := range rb {
		inB[l] = true
	}
	// A deletion swallows nothing of the other side's: lines added in or next to what one side
	// deleted, or deletions that overlap without being the same, are a real conflict.
	for _, p := range [2][2]al{{O, T}, {T, O}} {
		for _, d := range p[1].del {
			for i := d[0]; i <= d[1]; i++ {
				if len(p[0].ins[i]) > 0 {
					return nil
				}
			}
			for _, e := range p[0].del {
				if e != d && e[0] < d[1] && d[0] < e[1] {
					return nil
				}
			}
		}
	}
	out := []string{}
	line := func(b, o, t string) (string, bool) {
		bt, ot, tt := tokens(b), tokens(o), tokens(t)
		if len(ot) != len(bt) || len(tt) != len(bt) {
			return "", false
		}
		var res strings.Builder
		for k := range bt {
			co, ct := ot[k] != bt[k], tt[k] != bt[k]
			if co && ct && ot[k] != tt[k] {
				return "", false
			}
			switch {
			case co:
				res.WriteString(ot[k])
			case ct:
				res.WriteString(tt[k])
			default:
				res.WriteString(bt[k])
			}
		}
		return res.String(), true
	}
	for i := 0; i <= len(rb); i++ {
		if len(O.ins[i]) > 0 && len(T.ins[i]) > 0 {
			return nil
		}
		out = append(out, O.ins[i]...)
		out = append(out, T.ins[i]...)
		if i == len(rb) {
			break
		}
		o, t := O.at[i], T.at[i]
		if o == nil || t == nil {
			if (o == nil && t != nil && *t != rb[i]) || (t == nil && o != nil && *o != rb[i]) {
				return nil
			}
			continue
		}
		// Lines are paired by shape, so "renaming" a line into another line of the base is a
		// block moved or deleted around look-alikes (class a {, class b {), not a rename.
		if *o != rb[i] && inB[*o] || *t != rb[i] && inB[*t] {
			return nil
		}
		l, ok := line(rb[i], *o, *t)
		if !ok {
			return nil
		}
		out = append(out, l)
	}
	return out
}
