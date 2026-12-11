package main

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// TestMergeInvariants: random structured edits on both sides of small files. Whatever kempt
// merges must hold every line each side added, no line more often than the sides' edits allow,
// and the file's final newline and line endings; otherwise it must hand the merge back.
func TestMergeInvariants(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	n := 0
	piece := func(kind string, name string) []string {
		switch kind {
		case "css":
			if r.Intn(4) == 0 {
				return []string{"@media (x) {\n", "  ." + name + " { a: 1; }\n", "}\n"}
			}
			return []string{"." + name + " {\n", "  color: " + name + ";\n", "}\n"}
		case "md":
			return []string{"## " + name + "\n", "\n", "Text about " + name + ".\n", "\n"}
		}
		switch r.Intn(5) {
		case 0:
			return []string{"import " + name + " from '" + name + "'\n"}
		case 1:
			return []string{"const " + name + " = 1\n"}
		case 2:
			return []string{"class " + name + " {\n", "  m" + name + "() {\n", "    return 1\n", "  }\n", "}\n", "\n"}
		}
		return []string{"function " + name + "() {\n", "  return '" + name + "'\n", "}\n", "\n"}
	}
	fresh := func(tag string) string {
		n++
		if r.Intn(6) == 0 {
			return "same" + itoa(r.Intn(2)) // both sides may pick one name
		}
		return tag + itoa(n)
	}
	edit := func(kind string, ps [][]string, tag string) [][]string {
		ps = append([][]string{}, ps...)
		for e := 1 + r.Intn(3); e > 0; e-- {
			i := r.Intn(len(ps) + 1)
			switch r.Intn(6) {
			case 0, 1: // a new piece
				ps = append(ps[:i], append([][]string{piece(kind, fresh(tag))}, ps[i:]...)...)
			case 2: // delete a piece
				if i < len(ps) && len(ps) > 1 {
					ps = append(ps[:i], ps[i+1:]...)
				}
			case 3: // move a piece
				if i < len(ps) && len(ps) > 2 {
					p := ps[i]
					ps = append(ps[:i], ps[i+1:]...)
					j := r.Intn(len(ps) + 1)
					ps = append(ps[:j], append([][]string{p}, ps[j:]...)...)
				}
			case 4: // change a line
				if i < len(ps) {
					p := append([]string{}, ps[i]...)
					k := r.Intn(len(p))
					if l := strings.TrimRight(p[k], "\n"); strings.TrimSpace(l) != "" && strings.TrimSpace(l) != "}" {
						p[k] = l + " " + fresh(tag) + "\n"
					}
					ps[i] = p
				}
			case 5: // add or delete a line inside a piece
				if i < len(ps) && len(ps[i]) > 2 {
					p := append([]string{}, ps[i]...)
					k := 1 + r.Intn(len(p)-2)
					if r.Intn(2) == 0 {
						p = append(p[:k], p[k+1:]...)
					} else {
						p = append(p[:k], append([]string{"  " + fresh(tag) + "\n"}, p[k:]...)...)
					}
					ps[i] = p
				}
			}
		}
		return ps
	}
	render := func(ps [][]string, crlf, noEOL bool) string {
		var b strings.Builder
		for _, p := range ps {
			for _, l := range p {
				b.WriteString(l)
			}
		}
		s := b.String()
		if noEOL {
			s = strings.TrimRight(s, "\n")
		}
		if crlf {
			s = strings.ReplaceAll(s, "\n", "\r\n")
		}
		return s
	}
	merged := 0
	for i := 0; i < 1200; i++ {
		kind := []string{"ts", "css", "md"}[i%3]
		var ps [][]string
		if kind == "md" {
			ps = append(ps, []string{"# Title\n", "\n"})
		}
		for k := 1 + r.Intn(5); k > 0; k-- {
			ps = append(ps, piece(kind, fresh("b")))
		}
		crlf, noEOL := r.Intn(8) == 0, r.Intn(5) == 0
		file := "a." + kind
		b := render(ps, crlf, noEOL)
		o, th := render(edit(kind, ps, "o"), crlf, noEOL), render(edit(kind, ps, "t"), crlf, noEOL)
		// git first, as the merge driver runs: what git merges alone, kempt never sees
		res, err := merge(file, b, o, th)
		if err != nil {
			t.Fatal(err)
		}
		if res.conflict || res.how == "line" {
			continue
		}
		merged++
		if bad := mergeBroken(b, o, th, res.text); bad != "" {
			t.Fatalf("%s (%s)\n%s\nbase   %q\nours   %q\ntheirs %q\nresult %q", file, res.how, bad, b, o, th, res.text)
		}
	}
	if merged < 200 {
		t.Fatalf("only %d of 1200 merged: the test no longer tests much", merged)
	}
}

// mergeBroken: what's wrong with result as a merge of base, ours and theirs, by counting lines.
// A line ours added must be there, and a line no side added can't appear more often than the
// two sides' edits together allow.
func mergeBroken(b, o, th, res string) string {
	counts := func(t string) map[string]int {
		m := map[string]int{}
		for _, l := range splitLines(t) {
			m[strings.TrimRight(l, "\r\n")]++
		}
		return m
	}
	B, O, T, R := counts(b), counts(o), counts(th), counts(res)
	var errs []string
	for _, m := range []map[string]int{O, T, R} {
		for l := range m {
			if s := strings.TrimSpace(l); s == "" || s == "}" {
				continue
			}
			dO, dT := O[l]-B[l], T[l]-B[l]
			lo, hi := B[l]+dO+dT, B[l]+dO+dT
			if dO != 0 && dT != 0 && (dO > 0) == (dT > 0) { // both added (or removed) it: once or twice
				one := B[l] + dO
				if abs(dT) > abs(dO) {
					one = B[l] + dT
				}
				lo, hi = min(one, lo), max(one, hi)
			}
			if R[l] < lo || R[l] > hi {
				errs = append(errs, fmt.Sprintf("line %q: base %d ours %d theirs %d result %d", l, B[l], O[l], T[l], R[l]))
			}
		}
	}
	nl := func(s string) bool { return strings.HasSuffix(s, "\n") }
	if b != "" && res != "" && nl(b) == nl(o) && nl(o) == nl(th) && nl(res) != nl(b) {
		errs = append(errs, "final newline changed")
	}
	if crlf := strings.Count(b+o+th, "\r\n"); crlf > 0 && crlf == strings.Count(b+o+th, "\n") && strings.Count(res, "\n") != strings.Count(res, "\r\n") {
		errs = append(errs, "CRLF lines broken")
	}
	return strings.Join(errs, "\n")
}
