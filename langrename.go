package main

// kempt rename for the languages with a profile (Go, Python, Rust). Every use of the name in code
// is renamed (never in strings or comments), from the one place it is defined. What decides
// safety:
//   - one definition: the name must be defined once (or once on the type --in names), or kempt
//     can't tell whose uses are whose, and asks.
//   - the new name must be free: defined nowhere, used nowhere in the files that change.
//   - x.name where x is another package (Go) is someone else's name: left alone.
//   - Python has no compiler to catch a wrong guess, so a method or field is renamed only when
//     every .name in the project goes through self, cls or its own class.
// Go and Rust renames are then checked by the compiler (kempt.check, or go vet / cargo check).

import (
	"path"
	"regexp"
	"sort"
	"strings"
)

type langDef struct {
	file, kind, cls string // cls: the type it belongs to ("" at the top level)
}

// planRenameLang: the rename, if any profile file defines from (found=false: none does, so the
// JavaScript and TypeScript files are asked instead).
func planRenameLang(files []srcFile, from, to, cls, onlyFile string) (pl renamePlan, found bool) {
	var defs, clash []langDef
	for _, f := range files {
		lg := langOf(f.path)
		if lg == nil || !(strings.Contains(f.text, from) || strings.Contains(f.text, to)) {
			continue
		}
		ps := lg.split(f.text)
		if ps == nil {
			if strings.Contains(f.text, from) {
				return renamePlan{refused: "can't read " + f.path + " safely"}, true
			}
			continue
		}
		add := func(key, parent string) {
			m := match(lg.defName, key)
			if m == nil {
				return
			}
			kind, owner := key[:strings.IndexByte(key, ':')], parent
			if dot := strings.IndexByte(key, '.'); dot > 0 && kind == "func" { // a Go method: func:T.Name
				owner = key[len(kind)+1 : dot]
				kind = "method"
			}
			if kind == "m" {
				kind = "member"
				if lg == goLang && strings.Contains(parent, "\x00interface") {
					kind = "interface method"
				}
			}
			owner = strings.TrimSuffix(strings.TrimSuffix(owner, "\x00interface"), "\x00struct")
			d := langDef{f.path, kind, owner}
			if m[1] == from {
				defs = append(defs, d)
			}
			if m[1] == to {
				clash = append(clash, d)
			}
		}
		for _, p := range ps {
			add(p.key, "")
			if p.kids != nil {
				owner := short(p.key)
				if lg == goLang { // type:T holds T's fields, or its methods if it's an interface
					owner = strings.TrimPrefix(p.key, "type:") + "\x00struct"
					if goInterface.MatchString(p.head) {
						owner = strings.TrimSuffix(owner, "\x00struct") + "\x00interface"
					}
				}
				for _, k := range p.kids {
					add(k.key, owner)
				}
			}
		}
	}
	if len(defs) == 0 {
		return renamePlan{}, false
	}
	if !isName(from) || !isName(to) || strings.Contains(from+to, "$") {
		return renamePlan{refused: "both names must be plain identifiers"}, true
	}
	if from == to {
		return renamePlan{refused: "the names are the same"}, true
	}
	if onlyFile != "" || cls != "" {
		var keep []langDef
		for _, d := range defs {
			if (onlyFile == "" || d.file == onlyFile) && (cls == "" || d.cls == cls) {
				keep = append(keep, d)
			}
		}
		if len(keep) == 0 {
			return renamePlan{refused: "no definition of " + from + " matches --in/--file (found: " + describeDefs(defs) + ")"}, true
		}
		defs = keep
	}
	together := false // Go: an interface's method and the methods that implement it go together
	if len(defs) > 1 && cls == "" && langOf(defs[0].file) == goLang {
		iface, all := false, true
		for _, d := range defs {
			iface = iface || d.kind == "interface method"
			all = all && (d.kind == "interface method" || d.kind == "method")
		}
		together = iface && all
	}
	if len(defs) > 1 && !together {
		hint := "--file " + defs[0].file
		if defs[0].cls != "" {
			hint = "--in " + defs[0].cls
		}
		return renamePlan{refused: from + " is defined in more than one place (" + describeDefs(defs) + "), and kempt can't tell whose uses are whose. Say which, e.g.: kempt rename " + from + " " + to + " " + hint}, true
	}
	d := defs[0]
	if d.kind == "mod" {
		return renamePlan{refused: from + " is a module: renaming it means renaming its file too, which kempt rename doesn't do"}, true
	}
	if len(clash) > 0 {
		return renamePlan{refused: "can't rename to " + to + ": it is already defined (" + describeDefs(clash) + ")"}, true
	}
	lg := langOf(d.file)
	defPkg := path.Base(path.Dir("/" + d.file)) // a Go package is its folder
	if lg == pyLang {                           // a Python module is its file
		defPkg = strings.TrimSuffix(strings.TrimSuffix(path.Base(d.file), ".pyi"), ".py")
	}
	if lg == goLang {
		for _, f := range files {
			if f.path == d.file {
				if m := goPackage.FindStringSubmatch(f.text); m != nil {
					defPkg = m[1]
				}
			}
		}
	}
	member := d.cls != ""
	what := from + " (" + d.kind + " in " + d.file + ")"
	if member {
		what = d.cls + "." + from + " (" + d.kind + ")"
	}
	if together {
		var owners []string
		for _, x := range defs {
			owners = append(owners, x.cls)
		}
		what = from + " (interface method, with its implementations: " + strings.Join(owners, ", ") + ")"
	}
	if lg == pyLang {
		if why := pyUnsafe(files, from, defPkg, member); why != "" {
			return renamePlan{refused: why + ", which kempt can't rename safely without a type check; rename it by hand"}, true
		}
	}
	out, byFile := map[string]string{}, NewObj()
	changes, leftAlone := 0, 0
	for _, f := range files {
		if langOf(f.path) != lg || !strings.Contains(f.text, from) {
			continue
		}
		text := f.text
		imports := map[string]bool{} // Go: names of the packages this file imports
		if lg == goLang {
			for _, m := range goImport.FindAllStringSubmatch(text, -1) {
				if m[1] != "" {
					imports[strings.TrimSpace(m[1])] = true
				} else {
					imports[path.Base(m[2])] = true
				}
			}
		}
		var at []int
		var inEx []int // where the old name sits inside an Example function's name
		var toUsed bool
		foreign := false
		// Go: a top-level name lives in its package (its folder); elsewhere only pkg.Name reaches it.
		// Python: in its module (its file); elsewhere only module.name, or a name imported from it.
		outside := lg == goLang && !member && path.Dir(f.path) != path.Dir(d.file)
		if lg == pyLang && !member && f.path != d.file {
			outside = true
			for _, m := range pyFrom.FindAllStringSubmatch(text, -1) {
				if (m[1] == defPkg || strings.HasSuffix(m[1], "."+defPkg)) && hasWord(m[2], from) {
					outside = false // from <module> import <name>
				}
			}
		}
		scanLang(text, &lg.scan, func(a, b int) {
			w := text[a:b]
			if lg == goLang && strings.HasPrefix(w, "Example") && strings.HasSuffix(f.path, "_test.go") {
				// go vet holds ExampleX, ExampleT_M and ExampleX_suffix to the names they show
				exs := []string{"Example" + from}
				if d.cls != "" {
					exs = append(exs, "Example"+d.cls+"_"+from)
				}
				for _, ex := range exs {
					if w == ex || strings.HasPrefix(w, ex+"_") {
						inEx = append(inEx, a+len(ex)-len(from))
						break
					}
				}
			}
			switch w {
			case to:
				toUsed = true
			case from:
				p := skipSpaceBack(text, a-1)
				dotted := p > 0 && text[p] == '.' && text[p-1] != '.'
				if outside && !dotted {
					return // a name of its own in another package
				}
				if dotted {
					q := skipSpaceBack(text, p-1) // the word before the dot
					e := q + 1
					for q >= 0 && isWordB(text[q]) {
						q--
					}
					before := text[q+1 : e]
					switch {
					case !member && before != defPkg: // a top-level name is reached as pkg.name, or not with a dot at all
						return
					case lg == goLang && imports[before] && before != defPkg:
						return // another package's name
					case lg == pyLang && member && before != "self" && before != "cls" && before != d.cls:
						foreign = true // someone else's .name, maybe: Python can't check it
						return
					}
				}
				at = append(at, a)
			}
		}, nil)
		if foreign {
			return renamePlan{refused: from + " is a member of " + d.cls + ", and the project also uses ." + from + " on other objects (in " + f.path + "); Python has no type check to tell them apart, so rename it by hand"}, true
		}
		if len(at)+len(inEx) == 0 {
			continue
		}
		if toUsed {
			return renamePlan{refused: "can't rename to " + to + ": " + f.path + " already uses that name"}, true
		}
		leftAlone += len(wordIndexes(text, from)) - len(at)
		at = append(at, inEx...)
		sort.Sort(sort.Reverse(sort.IntSlice(at)))
		for _, a := range at {
			text = text[:a] + to + text[a+len(from):]
		}
		out[f.path] = text
		byFile.Set(f.path, len(at))
		changes += len(at)
	}
	pl = renamePlan{what: what, changes: changes, files: byFile, texts: out}
	if leftAlone > 0 {
		pl.skipped = itoa(leftAlone) + " mentions of " + from + " in strings, comments or other packages were left alone"
	}
	return pl, true
}

var (
	goInterface = regexp.MustCompile(`^(?:\s*//[^\n]*\n)*\s*type\s+\w+(?:\[[^\]]*\])?\s+interface\b`)
	pyFrom      = regexp.MustCompile(`(?m)^\s*from\s+([\w.]+)\s+import\s+(\([^)]*\)|[^\n]*)`)
	goPackage   = regexp.MustCompile(`(?m)^package\s+(\w+)`)
	goImport    = regexp.MustCompile(`(?m)^\s*(?:import\s+)?([\w.]+\s+)?"([^"]+)"\s*$`)
)

func describeDefs(ds []langDef) string {
	var s []string
	for _, d := range ds {
		w := d.file
		if d.cls != "" {
			w = d.cls + " in " + d.file
		}
		s = append(s, w)
	}
	return strings.Join(s, ", ")
}

// pyUnsafe: Python shapes where a word-by-word rename gives wrong code and nothing checks it: the
// name as a parameter or keyword argument (callers' run(load=True) would break), inside an
// f-string (a runtime NameError), listed in __all__ (a star import breaks), or the defining
// module imported under another name (mm.load would be missed). "" when none is there.
func pyUnsafe(files []srcFile, from, module string, member bool) string {
	n := regexp.QuoteMeta(from)
	def := regexp.MustCompile(`\b(?:def\s+\w+\s*\(|lambda\b)[^)]*?\b` + n + `\b`)
	all := regexp.MustCompile(`__all__\s*\+?=\s*[\[(][^\])]*['"]` + n + `['"]`)
	alias := regexp.MustCompile(`(?m)^\s*import\s+(?:[\w.]+\.)?` + regexp.QuoteMeta(module) + `\s+as\s+\w+`)
	for _, f := range files {
		if langOf(f.path) != pyLang || !strings.Contains(f.text, from) && !strings.Contains(f.text, module) {
			continue
		}
		switch {
		case !member && def.MatchString(f.text):
			return from + " is also a parameter name (in " + f.path + ")"
		case kwArg(f.text, from):
			return from + " is also a keyword argument (in " + f.path + ")"
		case fStringHas(f.text, from):
			return from + " is used inside an f-string (in " + f.path + ")"
		case !member && all.MatchString(f.text):
			return from + " is listed in __all__ (in " + f.path + ")"
		case !member && alias.MatchString(f.text):
			return "the module " + module + " is imported under another name (in " + f.path + ")"
		}
	}
	return ""
}

// kwArg: name=… inside a call's or a definition's parentheses (not name == …, not a plain assignment).
func kwArg(t, name string) bool {
	for _, i := range wordIndexes(t, name) {
		j := skipSpaceFwd(t, i+len(name))
		if at(t, j) != '=' || at(t, j+1) == '=' {
			continue
		}
		b := skipSpaceBack(t, i-1)
		if c := at(t, b); c == '(' || c == ',' {
			return true
		}
	}
	return false
}

var fStringRe = regexp.MustCompile(`(?i)(?:^|[^\w])(?:rf|fr|f)("""|\'\'\'|"|')`)

// fStringHas: name appears as a word inside the braces of some f-string in t.
func fStringHas(t, name string) bool {
	for _, m := range fStringRe.FindAllStringSubmatchIndex(t, -1) {
		q := t[m[2]:m[3]]
		body := t[m[3]:]
		end := strings.Index(body, q)
		if len(q) == 1 {
			if nl := strings.IndexByte(body, '\n'); nl >= 0 && (end < 0 || nl < end) {
				end = nl
			}
		}
		if end < 0 {
			end = len(body)
		}
		if b := body[:end]; strings.Contains(b, "{") && hasWord(b, name) {
			return true
		}
	}
	return false
}
