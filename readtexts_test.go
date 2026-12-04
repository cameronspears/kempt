package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadTextsLeavesOut: paths that aren't readable files are left out, not fatal: missing, a
// path through a file, a link loop, a folder (a link to one named like a source file).
func TestReadTextsLeavesOut(t *testing.T) {
	d := t.TempDir()
	p := func(n string) string { return filepath.Join(d, n) }
	os.WriteFile(p("a.ts"), []byte("let a = 1;\n"), 0o644)
	os.WriteFile(p("lib"), []byte("not a folder"), 0o644)
	os.Symlink("loop.js", p("loop.js"))
	os.Mkdir(p("dir.ts"), 0o755)
	texts, ok := readTexts([]string{p("a.ts"), p("gone.ts"), p("lib/x.ts"), p("loop.js"), p("dir.ts")})
	if !ok[0] || texts[0] != "let a = 1;\n" {
		t.Fatalf("a.ts: %v %q", ok[0], texts[0])
	}
	for i, want := range []bool{true, false, false, false, false} {
		if ok[i] != want {
			t.Errorf("path %d: ok %v, want %v", i, ok[i], want)
		}
	}
}
