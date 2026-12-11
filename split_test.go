package main

import (
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Half-typed JSX closers used to leave lineDepths short of a line, and cut then indexed past
// the end: the hook and kempt status crashed on a file mid-edit.
func TestLineDepthsHalfTypedJsx(t *testing.T) {
	for _, src := range []string{
		"const a = <div></div\nfoo()\n",
		"return <p>a</p\n}\n",
		"<></0\n0\n",
	} {
		checkSplit(t, "a.tsx", src)
	}
	ps := splitCode("const a = <div></div\nfoo()\n", "a.tsx")
	if len(ps) != 2 {
		t.Fatalf("want the declaration and the call as two pieces, got %d", len(ps))
	}
}

// checkSplit: every splitter survives text, and lineDepths has one entry per line.
func checkSplit(t *testing.T, file, text string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s: panic %v on %q", file, r, text)
		}
	}()
	for _, jsx := range []bool{false, true} {
		want := strings.Count(text, "\n") + 1
		if got := len(lineDepths(text, jsx, nil)); got != want {
			t.Fatalf("%s jsx=%v: %d depths for %d lines on %q", file, jsx, got, want, text)
		}
		if got := len(lineDepths(text, jsx, func(a, b int, _ bool) {})); got != want {
			t.Fatalf("%s jsx=%v (idents): %d depths for %d lines on %q", file, jsx, got, want, text)
		}
	}
	splitCode(text, file)
	splitAny(file, text)
	if sp := pieceSpans(file, text); sp != nil {
		end := 0
		for _, x := range sp {
			end = max(end, x.e)
		}
		if end != len(text) {
			t.Fatalf("%s: pieces cover %d of %d bytes of %q", file, end, len(text), text)
		}
	}
	splitNamed(file, text)
	var us []use // rename's scope reading, with every name in the text as a use
	lineDepths(text, true, func(a, b int, _ bool) { us = append(us, use{file: file, a: a, b: b}) })
	shadows(text, true, us)
}

// TestSplitFuzz: random cuts, splices and junk in real sources (this repo's own scripts, plus
// any folder in KEMPT_FUZZ_DIR) must never crash a splitter. Deterministic, a few seconds.
func TestSplitFuzz(t *testing.T) {
	var corpus []string
	add := func(p string) {
		if b, err := os.ReadFile(p); err == nil && len(b) < 200_000 {
			corpus = append(corpus, string(b))
		}
	}
	ms, _ := filepath.Glob("bench/*.mjs")
	for _, p := range ms {
		add(p)
	}
	if d := os.Getenv("KEMPT_FUZZ_DIR"); d != "" {
		filepath.Walk(d, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode().IsRegular() && splittable().MatchString(p) && !strings.Contains(p, "node_modules") {
				add(p)
			}
			return nil
		})
	}
	corpus = append(corpus, fuzzSeeds...)
	budget := 2 * time.Second
	if os.Getenv("KEMPT_FUZZ_DIR") != "" {
		budget = 60 * time.Second
	}
	r := rand.New(rand.NewSource(1))
	files := []string{"a.tsx", "a.ts", "a.jsx", "a.js", "a.css", "a.md", "a.html"}
	junk := []string{"<", ">", "</", "/>", "<>", "</>", "{", "}", "(", ")", "[", "]", "`", "${", "'", "\"", "/", "//", "/*", "*/", "\\", "\n", "\r\n", "<div", "</div", "<script>\n", "</script>\n", "class A {\n", "function f() {\n", "=> ", "return <", "/re/", "\\\n", "#", "@media x {\n"}
	deadline := time.Now().Add(budget)
	for n := 0; time.Now().Before(deadline) || n < 2000; n++ {
		src := corpus[r.Intn(len(corpus))]
		var b strings.Builder
		if r.Intn(4) == 0 && len(src) > 0 { // a whole file with one cut or insertion, as mid-edit
			a := r.Intn(len(src))
			e := min(len(src), a+r.Intn(60))
			b.WriteString(src[:a])
			if r.Intn(2) == 0 {
				b.WriteString(junk[r.Intn(len(junk))])
			}
			b.WriteString(src[e:])
			checkSplit(t, files[r.Intn(len(files))], b.String())
			continue
		}
		for k := 1 + r.Intn(4); k > 0; k-- {
			switch r.Intn(3) {
			case 0: // a slice of a real file
				if len(src) > 0 {
					a := r.Intn(len(src))
					b.WriteString(src[a:min(len(src), a+r.Intn(400))])
				}
			case 1:
				b.WriteString(junk[r.Intn(len(junk))])
			default: // a random byte run
				for j := r.Intn(8); j > 0; j-- {
					b.WriteByte(fuzzBytes[r.Intn(len(fuzzBytes))])
				}
			}
		}
		checkSplit(t, files[r.Intn(len(files))], b.String())
	}
}

const fuzzBytes = " \n\t<>/{}()[]`'\"\\$*=0aZ;:,.!#@\r"

var fuzzSeeds = []string{
	`import { useState } from 'react'

export function App({ items }: { items: string[] }) {
  const [n, setN] = useState(0)
  const re = /a\/b[/]c/g
  return (
    <div className="app" onClick={() => setN(n + 1)}>
      {items.map((x) => <Item key={x} name={` + "`${x}-${n}`" + `} />)}
      <>
        <p>{n > 1 ? 'many' : "one"}</p>
      </>
    </div>
  )
}

class Store<T extends object> {
  private items: T[] = []
  get size() { return this.items.length }
  add(x: T) { this.items.push(x) }
}
`,
	"a {\n  color: red;\n}\n@media (x) {\n  b { c: d }\n}\n",
	"# T\n\ntext\n\n## U\n\nmore\n",
	"<html>\n<script>\nfunction f() {\n  return 1\n}\n</script>\n<style>\na { b: c }\n</style>\n</html>\n",
}
