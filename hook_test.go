package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// A file reached through a link is the file the link points to; one outside the worktree isn't
// the worktree's at all.
func TestRelIn(t *testing.T) {
	d, _ := filepath.EvalSymlinks(t.TempDir())
	top, out := filepath.Join(d, "repo-with-a-long-name"), filepath.Join(d, "o")
	os.MkdirAll(filepath.Join(top, "src"), 0o755)
	os.MkdirAll(filepath.Join(out, "deep", "er"), 0o755)
	os.WriteFile(filepath.Join(top, "src", "a.ts"), nil, 0o644)
	os.WriteFile(filepath.Join(out, "deep", "er", "b.ts"), nil, 0o644)
	os.Symlink("src", filepath.Join(top, "inside"))
	os.Symlink("src/a.ts", filepath.Join(top, "alink.ts"))
	os.Symlink(filepath.Join(out, "deep", "er"), filepath.Join(top, "ext"))
	os.Symlink(filepath.Join(out, "deep", "er", "b.ts"), filepath.Join(top, "outlink.ts"))
	for f, want := range map[string]string{
		"src/a.ts": "src/a.ts", "inside/a.ts": "src/a.ts", "alink.ts": "src/a.ts", "src/new.ts": "src/new.ts",
		"ext/b.ts": "", "outlink.ts": "",
	} {
		got, in := relIn(top, filepath.Join(top, f))
		if got != want || in != (want != "") {
			t.Errorf("%s: got %q %v, want %q", f, got, in, want)
		}
	}
	if _, in := relIn(top, filepath.Join(d, "repo-with-a-long-name-2", "x.ts")); in {
		t.Errorf("a sibling folder with the same start is outside")
	}
}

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
	// Go, Python and Rust name their pieces the same way: methods as Type.method.
	for file, c := range map[string]struct{ text, needle, want string }{
		"x.go": {"package x\n\ntype T struct {\n\tName string\n}\n\nfunc (t *T) Get() string {\n\treturn t.Name\n}\n", "return t.Name", "T.Get"},
		"x.py": {"class C:\n    def m(self):\n        return 1\n\n\ndef f():\n    return 2\n", "return 1", "C.m"},
		"x.rs": {"struct S;\n\nimpl S {\n    fn m(&self) -> i32 {\n        1\n    }\n}\n", "        1", "S.m"},
	} {
		got, _ := piecesAt(pieceSpans(file, c.text), c.text, []string{c.needle})
		if !reflect.DeepEqual(got, []string{c.want}) {
			t.Errorf("%s: got %v, want %v", file, got, c.want)
		}
	}
}
