package main

import (
	"strings"
	"testing"
	"time"
)

// handsBack: the merge must stop with a conflict. A wrong clean merge is the worst thing kempt
// can do; stopping is always allowed.
const handsBack = "\x00hands back"

// Merges the bug hunt found wrong, each with its right answer (any of want) or handsBack.
var mergeFixCases = []struct {
	name, file, base, ours, theirs string
	want                           []string
}{
	// 1. both sides adding at one spot
	{"same function added twice", "a.ts", "function a() {}\n",
		"function a() {}\nfunction foo() {\n  return 1\n}\n",
		"function a() {}\nfunction foo() {\n  return 2\n}\n", []string{handsBack}},
	{"shared import added once", "a.ts", "import x from 'x'\n",
		"import x from 'x'\nimport a from 'a'\nimport b from 'b'\n",
		"import x from 'x'\nimport a from 'a'\nimport c from 'c'\n",
		[]string{"import x from 'x'\nimport a from 'a'\nimport b from 'b'\nimport c from 'c'\n", handsBack}},
	{"different functions at one spot still both kept", "a.ts", "function a() {}\n",
		"function a() {}\nfunction foo() {\n  return 1\n}\n",
		"function a() {}\nfunction bar() {\n  return 2\n}\n",
		[]string{"function a() {}\nfunction foo() {\n  return 1\n}\nfunction bar() {\n  return 2\n}\n"}},
	{"add/add of a whole file", "config.ts", "", "export default {\n  a: 1,\n}\n", "export default {\n  b: 2,\n}\n", []string{handsBack}},
	{"add/add of a whole readme", "README.md", "", "# Proj\n\nOne.\n", "# Proj\n\nTwo.\n", []string{handsBack}},
	{"add/add of a whole stylesheet", "a.css", "", ".a { x: 1; }\n", ".b { y: 2; }\n", []string{handsBack}},
	{"same rule added twice", "a.css", ".a { x: 1; }\n", ".a { x: 1; }\n.b { y: 1; }\n", ".a { x: 1; }\n.b { y: 2; }\n", []string{handsBack}},
	{"shared list item added once", "a.md", "# T\n\n- x\n", "# T\n\n- x\n- a\n- b\n", "# T\n\n- x\n- a\n- c\n",
		[]string{"# T\n\n- x\n- a\n- b\n- c\n", handsBack}},
	{"same section added twice", "a.md", "# T\n\ntext\n", "# T\n\ntext\n\n## A\n\none\n", "# T\n\ntext\n\n## A\n\ntwo\n", []string{handsBack}},
	{"two sections sharing a line", "a.md", "# T\n", "# T\n## A\nsame\n", "# T\n## B\nsame\n",
		[]string{"# T\n## A\nsame\n## B\nsame\n", handsBack}},
	{"same method added twice", "a.ts", "class A {\n  a() {}\n}\n", "class A {\n  a() {}\n  foo() {\n    return 1\n  }\n}\n", "class A {\n  a() {}\n  foo() {\n    return 2\n  }\n}\n", []string{handsBack}},

	// 2. one side's deletion swallowing the other side's edits
	{"insertion inside a block the other side deleted", "a.ts", "if (x) {\n  a();\n}\n", "if (x) {\n  a();\n  b = 1;\n}\n", "", []string{handsBack}},
	{"move vs edit", "a.ts",
		"function f() {\n  a();\n  let b = 1;\n}\nfunction g() {\n  1;\n  2;\n  3;\n  4;\n}\n",
		"function f() {\n  let b = 1;\n}\nfunction g() {\n  1;\n  2;\n  3;\n  4;\n}\n",
		"function g() {\n  1;\n  2;\n  3;\n  4;\n}\nfunction f() {\n  a();\n  let b = 1;\n}\n",
		[]string{"function g() {\n  1;\n  2;\n  3;\n  4;\n}\nfunction f() {\n  let b = 1;\n}\n", handsBack}},

	{"move vs delete", "a.ts",
		"import x from 'x'\nimport { a } from 'a'\nimport b from 'b'\n\nconst k = 1\nconst m = 2\n",
		"import x from 'x'\n\nconst k = 1\nconst m = 3\n",
		"import x from 'x'\n\nconst k = 1\nimport { a } from 'a'\nconst m = 2\n",
		[]string{"import x from 'x'\n\nconst k = 1\nconst m = 3\n", handsBack}},
	{"look-alike blocks are not renames", "a.ts",
		"class A {\n  a() {\n    return 1\n  }\n}\n\nconst x = 1\nclass B {\n  b() {\n    return 1\n  }\n}\n\nconst y = 1\n",
		"class A {\n  a() {\n    return 1\n  }\n}\n\nconst y = 1\n",
		"class B {\n  b() {\n    return 1\n  }\n}\n\nconst y = 1\n",
		[]string{"const y = 1\n", handsBack}},
	{"type and value import from one module both kept", "a.ts", "import x from 'x'\n\nfoo()\n",
		"import x from 'x'\nimport type { A } from 'm'\n\nfoo()\n", "import x from 'x'\nimport { b } from 'm'\n\nfoo()\n",
		[]string{"import x from 'x'\nimport type { A } from 'm'\nimport { b } from 'm'\n\nfoo()\n"}},
	{"same function added in two places", "a.ts",
		"function a() {\n  return 1\n}\n\nfunction b() {\n  return 2\n}\n\nfunction c() {\n  return 3\n}\n",
		"function a() {\n  return 1\n}\n\nfunction foo() {\n  return 'x'\n}\n\nfunction b() {\n  return 2\n}\n\nfunction c() {\n  return 30\n}\n",
		"function a() {\n  return 1\n}\n\nfunction b() {\n  return 2\n}\n\nfunction foo() {\n  return 'y'\n}\n\nfunction c() {\n  return 300\n}\n",
		[]string{handsBack}},
	{"jsx in a .js file", "a.js", "function A() {\n  return <p>it's</p>\n}\n",
		"function A() {\n  return <p>it's</p>\n}\nfunction B() {\n  return <p>don't</p>\n}\n",
		"function A() {\n  return <p>it's</p>\n}\nfunction C() {\n  return 1\n}\n",
		[]string{"function A() {\n  return <p>it's</p>\n}\nfunction B() {\n  return <p>don't</p>\n}\nfunction C() {\n  return 1\n}\n", handsBack}},

	// 3. no newline at the end of the file
	{"pieces appended without a final newline", "a.ts", "const a = 1", "const a = 1\nconst b = 2", "const a = 1\nconst c = 3",
		[]string{"const a = 1\nconst b = 2\nconst c = 3", handsBack}},
	{"rules appended without a final newline", "a.css", "a { x: 1; }", "a { x: 1; }\nb { y: 2; }", "a { x: 1; }\nc { z: 3; }",
		[]string{"a { x: 1; }\nb { y: 2; }\nc { z: 3; }", handsBack}},
	{"sections appended without a final newline", "a.md", "# A\nx", "# A\nx\n# B\ny", "# A\nx\n# C\nz",
		[]string{"# A\nx\n# B\ny\n# C\nz", handsBack}},
	{"functions appended without a final newline", "a.ts", "function a() {}\n", "function a() {}\nfunction b() {}", "function a() {}\nfunction c() {}",
		[]string{"function a() {}\nfunction b() {}\nfunction c() {}", handsBack}},

	{"a mid-file section moved last, without a final newline", "a.md", "# A\n\na\n\n# B\n\nb",
		"# A\n\na\n\n# O\n\no\n\n# B2\n\nb", "# A\n\na\n\n# T\n\nt\n\n# B\n\nb",
		[]string{"# A\n\na\n\n# O\n\no\n\n# B2\n\nb\n# T\n\nt", handsBack}},

	// 4. prose keep-both
	{"prose keep-both keeps the missing final newline", "a.md", "x", "x\no", "x\nt", []string{"x\no\nt", handsBack}},
	{"prose side holding a marker-like line", "a.md", "# T\n\nx\n", "# T\n\nx\n=======\n", "# T\n\nx\nmore\n",
		[]string{"# T\n\nx\n=======\nmore\n", handsBack}},

	// 5. JSON written back differently
	{"json number literal", "p.json", "{\n  \"a\": 1.0,\n  \"b\": 2\n}\n", "{\n  \"a\": 1.0,\n  \"b\": 3\n}\n", "{\n  \"a\": 1.0,\n  \"b\": 2,\n  \"c\": 4\n}\n",
		[]string{"{\n  \"a\": 1.0,\n  \"b\": 3,\n  \"c\": 4\n}\n", handsBack}},
	{"json big number", "p.json", "{\n  \"a\": 12345678901234567890,\n  \"b\": 2\n}\n", "{\n  \"a\": 12345678901234567890,\n  \"b\": 3\n}\n", "{\n  \"a\": 12345678901234567890,\n  \"b\": 2,\n  \"c\": 4\n}\n",
		[]string{"{\n  \"a\": 12345678901234567890,\n  \"b\": 3,\n  \"c\": 4\n}\n", handsBack}},
	{"json on one line", "p.json", "{\"a\": 1, \"b\": 2}\n", "{\"a\": 3, \"b\": 2}\n", "{\"a\": 1, \"b\": 4}\n", []string{"{\"a\": 3, \"b\": 4}\n", handsBack}},
	{"json with CRLF", "p.json", "{\r\n  \"a\": 1,\r\n  \"b\": 2\r\n}\r\n", "{\r\n  \"a\": 3,\r\n  \"b\": 2\r\n}\r\n", "{\r\n  \"a\": 1,\r\n  \"b\": 2,\r\n  \"c\": 4\r\n}\r\n",
		[]string{"{\r\n  \"a\": 3,\r\n  \"b\": 2,\r\n  \"c\": 4\r\n}\r\n", handsBack}},
	{"json duplicate keys", "p.json", "{\n  \"a\": 1,\n  \"a\": 2,\n  \"z\": 1\n}\n", "{\n  \"a\": 1,\n  \"a\": 3,\n  \"z\": 1\n}\n", "{\n  \"a\": 1,\n  \"a\": 2,\n  \"z\": 2\n}\n",
		[]string{"{\n  \"a\": 1,\n  \"a\": 3,\n  \"z\": 2\n}\n", handsBack}},
	{"json inline array", "p.json", "{\n  \"a\": [1, 2],\n  \"b\": 2\n}\n", "{\n  \"a\": [1, 2],\n  \"b\": 3\n}\n", "{\n  \"a\": [1, 2],\n  \"b\": 2,\n  \"c\": 4\n}\n",
		[]string{"{\n  \"a\": [1, 2],\n  \"b\": 3,\n  \"c\": 4\n}\n", handsBack}},
	{"json integer-like keys", "p.json", "{\n  \"b\": 1,\n  \"1\": 2\n}\n", "{\n  \"b\": 3,\n  \"1\": 2\n}\n", "{\n  \"b\": 1,\n  \"1\": 2,\n  \"c\": 4\n}\n",
		[]string{"{\n  \"b\": 3,\n  \"1\": 2,\n  \"c\": 4\n}\n", handsBack}},
	{"json reorder by theirs kept", "p.json", "{\n  \"a\": 1,\n  \"b\": 2,\n  \"c\": 3\n}\n", "{\n  \"a\": 1,\n  \"b\": 5,\n  \"c\": 3\n}\n", "{\n  \"c\": 3,\n  \"b\": 2,\n  \"a\": 1\n}\n",
		[]string{"{\n  \"c\": 3,\n  \"b\": 5,\n  \"a\": 1\n}\n", handsBack}},
	{"json still merges setting by setting", "p.json", "{\n  \"a\": 1,\n  \"b\": 2\n}\n", "{\n  \"a\": 3,\n  \"b\": 2\n}\n", "{\n  \"a\": 1,\n  \"b\": 4\n}\n",
		[]string{"{\n  \"a\": 3,\n  \"b\": 4\n}\n"}},

	// 6. a renamed piece paired with the wrong vanished one
	{"css deletion lost to a rename", "a.css", "a { x: 1; }\nb, c { y: 2; }\nd { z: 3; }\n", "c { y: 2; }\nd { z: 3; }\n", "a { x: 1; }\nd { z: 3; }\n", []string{handsBack}},
	{"ts deletion lost to a rename", "a.ts", "function a() {\n  1\n}\nfunction b() {\n  2\n}\nfunction d() {\n  3\n}\n",
		"function c() {\n  2\n}\nfunction d() {\n  3\n}\n", "function a() {\n  1\n}\nfunction d() {\n  3\n}\n", []string{handsBack}},
	{"md deletion lost to a rename", "a.md", "# T\n## A\none\n## B\ntwo\n## D\nfour\n", "# T\n## C\ntwo\n## D\nfour\n", "# T\n## A\none\n## D\nfour\n", []string{handsBack}},
}

func TestMergeFixes(t *testing.T) {
	for _, c := range mergeFixCases {
		r, err := merge(c.file, c.base, c.ours, c.theirs)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		ok := false
		for _, w := range c.want {
			if w == handsBack && r.conflict || !r.conflict && r.text == w {
				ok = true
			}
		}
		if !ok {
			t.Errorf("%s: got (%s, conflict %v)\n%q", c.name, r.how, r.conflict, r.text)
		}
	}
}

// TestMergeConflictMarkers: a conflict's markers sit on lines of their own, in the file's line endings.
func TestMergeConflictMarkers(t *testing.T) {
	for _, c := range []struct{ file, base, ours, theirs string }{
		{"a.ts", "function a() {\n  1\n}\nfunction b() {\n  2\n}", "function a() {\n  1\n}\nfunction b() {\n  3\n}", "function a() {\n  1\n}\n"},
		{"a.ts", "a\r\nb\r\nc\r\n", "a\r\nx\r\nc\r\n", "a\r\ny\r\nc\r\n"},
	} {
		r, err := merge(c.file, c.base, c.ours, c.theirs)
		if err != nil || !r.conflict {
			t.Fatalf("want a conflict: %+v %v", r, err)
		}
		for _, l := range splitLines(r.text) {
			for _, m := range []string{"<<<<<<<", "=======", ">>>>>>>"} {
				if i := strings.Index(l, m); i > 0 {
					t.Errorf("marker glued to a line: %q in %q", l, r.text)
				}
			}
			if strings.Contains(c.base, "\r\n") && strings.HasSuffix(l, "\n") && !strings.HasSuffix(l, "\r\n") {
				t.Errorf("LF line in a CRLF file: %q in %q", l, r.text)
			}
		}
	}
}

// TestDiffBig: a whole file rewritten (every line's ending changed) must not take seconds or
// gigabytes: past a few thousand differences the diff gives up on detail.
func TestDiffBig(t *testing.T) {
	var b, o, th strings.Builder
	for i := 0; i < 12000; i++ {
		l := "  const v" + itoa(i) + " = " + itoa(i*7) + ";"
		b.WriteString(l + "\n")
		o.WriteString(l + "\r\n")
		if i == 6000 {
			l = "  changed();"
		}
		th.WriteString(l + "\n")
	}
	st := time.Now()
	r, err := merge("a.ts", b.String(), o.String(), th.String())
	if err != nil || !r.conflict {
		t.Fatalf("want a conflict: %v %v", r.conflict, err)
	}
	if d := time.Since(st); d > 3*time.Second {
		t.Fatalf("took %v", d)
	}
}

// TestMergeKeepsNewPieceInPlace: one side changed two neighbouring pieces (so kempt can't tell
// renamed from replaced), the other added a piece between them. The new piece used to land after
// both (configure() running after run()); now it stays put or the merge stops. Found by a bug
// hunt, 7 Dec.
func TestMergeKeepsNewPieceInPlace(t *testing.T) {
	for _, x := range []struct{ name, file, b, o, th, before, after string }{
		{"a statement", "a.ts", "init()\nrun()\ndone()\n", "init({ a: 1 })\nrun({ b: 2 })\ndone()\n", "init()\nconfigure()\nrun()\ndone()\n", "configure", "run("},
		{"a section", "a.md", "# T\n\n## A\n\none\n\n## B\n\ntwo\n\n## C\n\nthree\n",
			"# T\n\n## A2\n\none\n\n## B2\n\ntwo\n\n## C\n\nthree\n",
			"# T\n\n## A\n\none\n\n## New\n\nnew\n\n## B\n\ntwo\n\n## C\n\nthree\n", "## New", "## B2"},
	} {
		r, err := merge(x.file, x.b, x.o, x.th)
		if err != nil {
			t.Fatal(err)
		}
		if !r.conflict && strings.Index(r.text, x.before) > strings.Index(r.text, x.after) {
			t.Errorf("%s: %s moved after %s (%s)\n%s", x.name, x.before, x.after, r.how, r.text)
		}
	}
}
