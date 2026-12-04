package main

import (
	"reflect"
	"testing"
)

// The hook names every piece an edit touches: each of a MultiEdit's edits, and every place a
// text that isn't unique sits (replace_all edits them all).
func TestPiecesAt(t *testing.T) {
	text := "function f() {\n  return a\n}\n\nfunction g() {\n  return b\n}\n\nclass C {\n  m() {\n    return a\n  }\n}\n"
	sp := pieceSpans("x.ts", text)
	for _, c := range []struct {
		needles []string
		want    []string
		ok      bool
	}{
		{[]string{"return b"}, []string{"g"}, true},
		{[]string{"return a"}, []string{"f", "C.m"}, true},
		{[]string{"return b", "return a"}, []string{"g", "f", "C.m"}, true},
		{[]string{"made by an earlier edit", "return b"}, []string{"g"}, true},
		{[]string{"class C {"}, []string{"C"}, true},
		{[]string{"nowhere"}, []string{}, false},
	} {
		got, ok := piecesAt(sp, text, c.needles)
		if ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v %v, want %v %v", c.needles, got, ok, c.want, c.ok)
		}
	}
}
