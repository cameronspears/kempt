package main

import (
	"math/rand"
	"strings"
	"testing"
)

// diffRef: diff as it was, copying the whole array at every step. The windowed diff must give
// the very same hunks.
func diffRef(a, b []int) []hunk {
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
	v := make([]int32, 2*max+2)
	var trace [][]int32
	found := false
	for d := 0; d <= max && !found; d++ {
		trace = append(trace, append([]int32(nil), v...))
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
	for d := len(trace) - 1; d > 0; d-- {
		vv := trace[d]
		k := x - y
		var pk int
		if k == -d || (k != d && vv[max+k-1] < vv[max+k+1]) {
			pk = k + 1
		} else {
			pk = k - 1
		}
		px := int(vv[max+pk])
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

func TestDiffSameAsBefore(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	gen := func(n, k int) []int {
		out := make([]int, n)
		for i := range out {
			out[i] = r.Intn(k)
		}
		return out
	}
	for i := 0; i < 20000; i++ {
		k := 2 + r.Intn(6)
		a := gen(r.Intn(80), k)
		b := append([]int{}, a...)
		for e := r.Intn(12); e > 0; e-- {
			p := r.Intn(len(b) + 1)
			switch r.Intn(3) {
			case 0:
				b = append(b[:p], append(gen(1+r.Intn(3), k), b[p:]...)...)
			case 1:
				if p < len(b) {
					b = append(b[:p], b[p+1:]...)
				}
			default:
				if p < len(b) {
					b[p] = r.Intn(k)
				}
			}
		}
		if r.Intn(4) == 0 {
			b = gen(r.Intn(80), k)
		}
		x, y := diff(a, b), diffRef(a, b)
		if len(x) != len(y) {
			t.Fatalf("differ on %v %v:\n%v\n%v", a, b, x, y)
		}
		for j := range x {
			if x[j] != y[j] {
				t.Fatalf("differ on %v %v:\n%v\n%v", a, b, x, y)
			}
		}
	}
}

// Both sides exceed the Myers limit. Repeated separators must stay
// between edits, and a disagreement in the middle must still stop.
func TestLargeInterleavedEdits(t *testing.T) {
	var base, ours, theirs, want strings.Builder
	for i := 0; i < 4000; i++ {
		line := itoa(i) + "\n}\n"
		changed := "new " + line
		base.WriteString(line)
		want.WriteString(changed)
		if i%2 == 0 {
			ours.WriteString(changed)
			theirs.WriteString(line)
		} else {
			ours.WriteString(line)
			theirs.WriteString(changed)
		}
	}
	a, b, c := ours.String(), base.String(), theirs.String()
	if r := diff3(a, b, c, defaultLabels, nil); r.conflict || r.text != want.String() {
		t.Fatal("lost independent edits")
	}
	c = strings.Replace(c, "\n2000\n", "\nother 2000\n", 1)
	if !diff3(a, b, c, defaultLabels, nil).conflict {
		t.Fatal("merged competing edits")
	}
}
