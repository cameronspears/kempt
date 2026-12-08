package main

import (
	"strings"
	"testing"
)

// A parameter or local of the same name, and an object's method, are not the renamed name.
func TestRenameLeavesShadowsAlone(t *testing.T) {
	files := []srcFile{
		{"lib.ts", `export function load(x: number) {
  return x + 1
}

export function f(load: string) {
  return load.length
}

export function g() {
  const load = 5
  return load + 1
}

export function h(n: number) {
  return load(n)
}

export const api = {
  load() {
    return 1
  },
}

export const k = ({ load }: { load: number }) => load * 2
export const m = (load) => load
export const p = load => load
export function q() {
  for (const load of [1]) console.log(load)
  return load(2)
}
`},
		{"use.ts", `import { load, api } from './lib'

export function r(load: number) {
  return load + 1
}

export const s = load(1) + api.load()

function t() {
  function load() { return 0 }
  return load()
}
`},
	}
	pl := planRename(files, "load", "fetch", "", "")
	if pl.refused != "" {
		t.Fatal(pl.refused)
	}
	want := map[string]string{
		"lib.ts": strings.NewReplacer(
			"function load(x", "function fetch(x",
			"return load(n)", "return fetch(n)",
			"return load(2)", "return fetch(2)",
		).Replace(files[0].text),
		"use.ts": strings.NewReplacer(
			"import { load,", "import { fetch,",
			"= load(1)", "= fetch(1)",
		).Replace(files[1].text),
	}
	for f, w := range want {
		if pl.texts[f] != w {
			t.Errorf("%s:\n%s\nwant:\n%s", f, pl.texts[f], w)
		}
	}
	if !strings.Contains(pl.skipped, "left alone") {
		t.Errorf("the plan should say what it left alone, got %q", pl.skipped)
	}
}

// Without any shadowing, every use still changes and nothing is reported.
func TestRenamePlainUses(t *testing.T) {
	files := []srcFile{
		{"a.ts", "export const load = (n: number) => n\nexport function f(x = load(1)) {\n  return [load, { load }, load(x)]\n}\n"},
		{"b.ts", "import { load } from './a'\nconst o = { go: load, load }\nexport default () => load(o)\n"},
	}
	pl := planRename(files, "load", "fetch", "", "")
	if pl.skipped != "" || pl.refused != "" {
		t.Fatalf("skipped %q refused %q", pl.skipped, pl.refused)
	}
	if got := pl.texts["a.ts"]; got != "export const fetch = (n: number) => n\nexport function f(x = fetch(1)) {\n  return [fetch, { load: fetch }, fetch(x)]\n}\n" {
		t.Errorf("a.ts: %s", got)
	}
	if got := pl.texts["b.ts"]; got != "import { fetch } from './a'\nconst o = { go: fetch, load: fetch }\nexport default () => fetch(o)\n" {
		t.Errorf("b.ts: %s", got)
	}
}

// Look-alikes of a declaration that aren't one: calls, conditions, return types, a regex with a
// lone bracket. Every use here is the name.
func TestRenameNotShadows(t *testing.T) {
	src := `const re = /[(]/
export type State = { n: number }
export const load = (): State => ({ n: 1 })
const is = (x: unknown): x is State => !!x
export function u(c: boolean): State {
  if (load) {
    return c ? load() : { n: 2 }
  }
  return [1].map((n) => load())[0]
}
function v() {
  return (s: State) => s
}
`
	for _, name := range []string{"load", "State"} {
		pl := planRename([]srcFile{{"a.ts", src}}, name, "X", "", "")
		if pl.refused != "" || pl.skipped != "" {
			t.Fatalf("%s: refused %q skipped %q", name, pl.refused, pl.skipped)
		}
		if got, want := pl.texts["a.ts"], strings.ReplaceAll(src, name, "X"); got != want {
			t.Errorf("%s:\n%s", name, got)
		}
	}
}

// Shapes found by a bug hunt (7 Dec): each once renamed the wrong thing or missed real uses.
func TestRenameHuntCases(t *testing.T) {
	plan := func(from, to string, fs ...string) renamePlan {
		var files []srcFile
		for i := 0; i < len(fs); i += 2 {
			files = append(files, srcFile{fs[i], fs[i+1]})
		}
		return planRename(files, from, to, "", "")
	}
	// a class method of the same name must not take over the top-level function's rename
	if pl := plan("load", "fetchIt", "a.ts", "export function load(n: number) { return n }\n",
		"b.ts", "import { load } from './a'\nexport class Cache {\n  load() { return load(1) }\n}\n"); !strings.Contains(pl.refused, "Say which") {
		t.Errorf("member and top-level: refused %q, changed %v", pl.refused, pl.texts)
	}
	// s.write(…) may be a stream's: a method rename called on other objects needs a type check
	if pl := plan("write", "put", "store.js", "export class Store {\n  write(x) { this.write2 = x }\n}\n",
		"b.js", "s.write(1)\nprocess.stdout.write('hi')\n"); pl.refused != "" || !pl.needsCheck {
		t.Errorf("other receivers: refused %q needsCheck %v", pl.refused, pl.needsCheck)
	}
	if pl := plan("write", "put", "store.js", "export class Store {\n  write(x) { return x }\n  go() { return this.write(1) }\n}\n"); pl.needsCheck {
		t.Errorf("only this.write: needsCheck")
	}
	// the new name already used in a file the rename changes
	if pl := plan("load", "fetch", "a.js", "export function load(u) { return u }\n",
		"b.js", "import { load } from './a'\nload(1)\nfetch('/x')\n"); !strings.Contains(pl.refused, "already uses") {
		t.Errorf("capture: refused %q", pl.refused)
	}
	// var in a block belongs to the whole function
	a := "export function load() { return 1 }\nexport function g() {\n  if (true) { var load = 3 }\n  return load\n}\n"
	if pl := plan("load", "fetchIt", "a.js", a); pl.texts["a.js"] != strings.Replace(a, "function load()", "function fetchIt()", 1) {
		t.Errorf("var in a block:\n%s", pl.texts["a.js"])
	}
	// a method signature in a type literal is a member
	b := "import { load } from './a'\ntype Api = { load(): void }\nload()\n"
	if pl := plan("load", "fetchIt", "a.ts", "export function load() {}\n", "b.ts", b); pl.texts["b.ts"] != strings.NewReplacer("{ load }", "{ fetchIt }", "\nload()", "\nfetchIt()").Replace(b) {
		t.Errorf("type literal:\n%s", pl.texts["b.ts"])
	}
	// exported by a list after the declaration: importers change too
	if pl := plan("load", "fetchIt", "a.js", "function load() {}\nexport { load }\n", "b.js", "import { load } from './a'\nload()\n"); pl.texts["b.js"] != "import { fetchIt } from './a'\nfetchIt()\n" {
		t.Errorf("export list: b.js\n%s", pl.texts["b.js"])
	}
}

// Python shapes a word-by-word rename gets wrong are refused; a plain one still goes through.
func TestRenamePythonUnsafe(t *testing.T) {
	m := "def load(x):\n    return x\n"
	for name, extra := range map[string][2]string{
		"parameter": {"def run(load=False):\n    return load\n", ""},
		"keyword":   {"", "from pkg.m import load\nrun(load=True)\n"},
		"f-string":  {"def show():\n    return f\"v {load(1)}\"\n", ""},
		"__all__":   {"__all__ = [\"load\"]\n", ""},
		"alias":     {"", "import pkg.m as mm\nmm.load(3)\n"},
	} {
		files := []srcFile{{"pkg/m.py", m + extra[0]}, {"a.py", "from pkg.m import load\nload(1)\n" + extra[1]}}
		pl, _ := planRenameLang(files, "load", "fetch", "", "")
		if pl.refused == "" {
			t.Errorf("%s: not refused:\n%v", name, pl.texts)
		}
	}
	pl, _ := planRenameLang([]srcFile{{"pkg/m.py", m}, {"a.py", "from pkg.m import load\nprint(load(1))\n"}}, "load", "fetch", "", "")
	if pl.refused != "" || pl.texts["a.py"] != "from pkg.m import fetch\nprint(fetch(1))\n" {
		t.Errorf("plain: refused %q, %q", pl.refused, pl.texts["a.py"])
	}
}
