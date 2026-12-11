package main

// kempt debug <what>: the merger's parts, JSON in on stdin and JSON out, for the benchmarks in
// bench/ (they score kempt on thousands of real cases without going through git each time).

import (
	"encoding/json"
	"io"
	"os"
	"time"
)

func debugCmd(args []string) {
	var in struct {
		Path, File, Text, Base, Ours, Theirs, Repo, Mine, Main string
		Jsx                                                    bool
	}
	data, _ := io.ReadAll(os.Stdin)
	must(json.Unmarshal(data, &in))
	what := ""
	if len(args) > 0 {
		what = args[0]
	}
	var res J
	switch what {
	case "merge": // { path, base, ours, theirs } -> { text, conflict, how }
		r, err := merge(in.Path, in.Base, in.Ours, in.Theirs)
		must(err)
		res = obj("text", r.text, "conflict", r.conflict, "how", r.how)
	case "line-merge": // { base, ours, theirs } -> { text, conflict }
		r, err := lineMerge(in.Ours, in.Base, in.Theirs)
		must(err)
		res = obj("text", r.text, "conflict", r.conflict)
	case "diff3": // { base, ours, theirs } -> { text, conflict }
		r := diff3(in.Ours, in.Base, in.Theirs, defaultLabels, nil)
		res = obj("text", r.text, "conflict", r.conflict)
	case "depths": // { text, jsx, file } -> [{ depth, inside }] per line (file: read as its language)
		var a []J
		ds := lineDepths
		if lg := langOf(in.File); lg != nil {
			ds = func(t string, _ bool, _ func(a, b int, s bool)) []depthLine { return lg.depths(t) }
		}
		for _, d := range ds(in.Text, in.Jsx, nil) {
			a = append(a, obj("depth", d.depth, "inside", d.inside))
		}
		res = a
	case "split": // { text, file } -> pieces ({ key, text } or { key, head, kids, tail }), or null
		var conv func(ps []*piece) []J
		conv = func(ps []*piece) []J {
			a := []J{}
			for _, p := range ps {
				if p.kids != nil {
					a = append(a, obj("key", p.key, "head", p.head, "kids", conv(p.kids), "tail", p.tail))
				} else {
					a = append(a, obj("key", p.key, "text", p.text))
				}
			}
			return a
		}
		if ps := splitCode(in.Text, in.File); ps != nil {
			res = conv(ps)
		}
	case "breaks": // { repo, base, mine, main } -> problems
		a := []J{}
		for _, p := range breaksTogether(in.Repo, in.Base, in.Mine, in.Main) {
			a = append(a, p.json())
		}
		res = a
	case "hog": // {} -> never answers: takes memory until kempt's own ceiling stops it (for the safety net)
		var keep [][]byte
		for {
			keep = append(keep, make([]byte, 64<<20)) // counted at once, never touched: no real memory is used
			time.Sleep(5 * time.Millisecond)
		}
	default:
		die("usage: kempt debug merge|line-merge|diff3|depths|split|breaks < input.json")
	}
	os.Stdout.WriteString(stringify(res, "") + "\n")
}
