package main

import (
	"math/rand"
	"strings"
	"testing"
)

// TestDiff3Trim: trimming the shared head and tail must not change a single merge.
func TestDiff3Trim(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	alpha := []string{"a\n", "b\n", "}\n", "\n", "c\n", "a"}
	gen := func(n int) []string {
		var l []string
		for i := 0; i < n; i++ {
			l = append(l, alpha[r.Intn(len(alpha)-1)])
		}
		return l
	}
	mut := func(b []string) string {
		c := append([]string{}, b...)
		for k := r.Intn(8); k > 0; k-- {
			p := r.Intn(len(c) + 1)
			switch r.Intn(3) {
			case 0:
				c = append(c[:p], append(gen(1+r.Intn(2)), c[p:]...)...)
			case 1:
				if p < len(c) {
					c = append(c[:p], c[p+1:]...)
				}
			case 2:
				if p < len(c) {
					c[p] = alpha[r.Intn(len(alpha)-1)]
				}
			}
		}
		s := strings.Join(c, "")
		if r.Intn(5) == 0 && strings.HasSuffix(s, "\n") {
			s = s[:len(s)-1]
		}
		return s
	}
	res := func(ro, rb, rt []string) []string {
		if len(rb) == 0 {
			return append(append([]string{}, ro...), rt...)
		}
		return nil
	}
	for i := 0; i < 30000; i++ {
		b := gen(r.Intn(40))
		base := strings.Join(b, "")
		o, th := mut(b), mut(b)
		for _, rf := range []resolveFn{nil, res} {
			x, y := diff3(o, base, th, defaultLabels, rf), diff3Full(o, base, th, defaultLabels, rf)
			if x != y {
				t.Fatalf("differ\nbase %q\nours %q\ntheirs %q\ntrim %+v\nfull %+v", base, o, th, x, y)
			}
		}
	}
}
