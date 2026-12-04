package main

import (
	"reflect"
	"strings"
	"testing"
)

// With core.autocrlf a checkout has CRLF line ends where git's version has LF: only what
// really changed counts.
func TestChangedPiecesCRLF(t *testing.T) {
	lf := "export function f() {\n  return 1\n}\n\nexport function g() {\n  return 2\n}\n"
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	if got := changedPieces("a.ts", lf, true, crlf(lf), true); len(got) != 0 {
		t.Errorf("unchanged copy with CRLF: got %v", got)
	}
	g3 := strings.Replace(lf, "return 2", "return 3", 1)
	if got := changedPieces("a.ts", lf, true, crlf(g3), true); !reflect.DeepEqual(got, []string{"g"}) {
		t.Errorf("CRLF copy with g changed: got %v", got)
	}
	// a file git itself stores with CRLF is compared as it is
	if got := changedPieces("a.ts", crlf(lf), true, crlf(g3), true); !reflect.DeepEqual(got, []string{"g"}) {
		t.Errorf("CRLF in git too: got %v", got)
	}
	if got := changedPieces("a.ts", crlf(lf), true, lf, true); len(got) == 0 {
		t.Errorf("CRLF in git, LF copy: a real change, got none")
	}
}
