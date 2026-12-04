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
