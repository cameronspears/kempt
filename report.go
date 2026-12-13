package main

// kempt report: is kempt helping in real work, not just on benchmarks? Read from the diaries kempt
// already keeps in each repo's shared git dir: kempt-merges.log (every merge git sent to kempt) and
// kempt-lands.log (every `kempt land`, and how it ended). Nothing leaves the machine.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// one line of kempt-lands.log, written by settle when a `kempt land` ends
type landTry struct {
	Version string `json:"version,omitempty"`
	At      int64  `json:"at"`
	Branch  string `json:"branch"`
	Ok      bool   `json:"ok"`
	Step    string `json:"step,omitempty"` // the step that stopped it
	Ms      int64  `json:"ms"`             // from `kempt land` to the answer
}

func logLand(common string, t landTry) {
	t.Version = version
	appendDiary(common, "kempt-lands.log", t)
}

func appendDiary(common, name string, entry any) {
	j, _ := json.Marshal(entry)
	if fh, err := os.OpenFile(filepath.Join(common, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = fh.Write(append(j, '\n'))
		fh.Close()
	}
}

// keepMerge: every merge kempt did more than pass through (finished, or handed back), with the
// three versions it was given, in <git dir>/kempt-merges. The diary says a merge happened; this
// lets it be looked at and run again: is the answer right, and does a newer kempt still give it
// (node bench/replay.mjs)? Nothing leaves the machine. The newest 300 are kept; huge files aren't.
func keepMerge(common, file, base, ours, theirs string, r mergeResult) {
	if len(base)+len(ours)+len(theirs) > 1500000 {
		return
	}
	dir := filepath.Join(common, "kempt-merges")
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	// Written by hand: encoding/json takes about 3 ms over a 10,000-line file's four versions, on
	// every merge, while git waits. The same JSON, read back (UTF-8 kept as it is, not escaped).
	j := make([]byte, 0, len(base)+len(ours)+len(theirs)+len(r.text)+512)
	j = append(j, `{"at":`...)
	j = jsonStr(j, time.Now().UTC().Format(time.RFC3339))
	j = append(j, `,"base":`...)
	j = jsonStr(j, base)
	j = append(j, `,"conflict":`...)
	j = strconv.AppendBool(j, r.conflict)
	for _, kv := range [][2]string{{"file", file}, {"how", r.how}, {"ours", ours}, {"result", r.text}, {"theirs", theirs}} {
		j = append(j, `,"`+kv[0]+`":`...)
		j = jsonStr(j, kv[1])
	}
	j = append(j, '}')
	name := fmt.Sprintf("%013d-%d-%09d.json", time.Now().UnixMilli(), os.Getpid(), time.Now().Nanosecond())
	if os.WriteFile(filepath.Join(dir, name), j, 0o644) != nil {
		return
	}
	if ents, err := os.ReadDir(dir); err == nil && len(ents) > 300 { // names sort oldest first
		for _, e := range ents[:len(ents)-300] {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

type mergeRec struct {
	At       string `json:"at"`
	File     string `json:"file"`
	How      string `json:"how"`
	Conflict bool   `json:"conflict"`
}

// Team runs count invocations, never unique tasks. A repeated queue can
// verify earlier work without starting a single worker.
type teamRun struct {
	At      int64  `json:"at"`
	Version string `json:"version"`
	OK      bool   `json:"ok"`
	Slots   int    `json:"slots"`
	Ms      int64  `json:"ms"`
}

type versionStats struct {
	Tried    int   `json:"landsTried"`
	Landed   int   `json:"landed"`
	P95Ms    int64 `json:"p95LandMs"`
	Teams    int   `json:"teamRuns"`
	Passed   int   `json:"teamPassed"`
	Rechecks int   `json:"verifiedWithoutWorkers"`
	TeamMs   int64 `json:"totalTeamMs"`
}

type repoReport struct {
	Versions map[string]*versionStats `json:"versions,omitempty"`

	Repo     string            `json:"repo"`
	From     string            `json:"from,omitempty"`
	To       string            `json:"to,omitempty"`
	Stuck    int               `json:"gitStuck"`      // merges git couldn't finish alone
	Finished int               `json:"kemptFinished"` // of those, kempt finished
	Left     int               `json:"leftToAgents"`
	ByKind   map[string][2]int `json:"byKind"`  // kind -> [finished, stuck]
	StopsAt  []fileCount       `json:"stopsAt"` // files kempt most often handed back
	Tried    int               `json:"landsTried"`
	Landed   int               `json:"landed"`
	Refused  map[string]int    `json:"notLanded"` // step -> count
	MedianMs int64             `json:"medianLandMs"`
}

type fileCount struct {
	File string `json:"file"`
	N    int    `json:"n"`
}

func reportOf(common string, since time.Time) *repoReport {
	r := &repoReport{Repo: filepath.Base(strings.TrimSuffix(common, string(filepath.Separator)+".git")), ByKind: map[string][2]int{}, Refused: map[string]int{}}
	if filepath.Base(common) != ".git" { // a bare repo or odd layout: name it by its folder
		r.Repo = filepath.Base(common)
	}
	var first, last time.Time
	seen := func(t time.Time) {
		if first.IsZero() || t.Before(first) {
			first = t
		}
		if t.After(last) {
			last = t
		}
	}
	stops := map[string]int{}
	s, _ := read(filepath.Join(common, "kempt-merges.log"))
	for _, l := range lines(s) {
		var m mergeRec
		if json.Unmarshal([]byte(l), &m) != nil {
			continue
		}
		t, err := time.Parse(time.RFC3339, m.At)
		if err != nil || t.Before(since) {
			continue
		}
		if m.How == "line" && !m.Conflict {
			continue // git finished it alone: kempt only passed it through
		}
		seen(t)
		k := kindOf(m.File)
		c := r.ByKind[k]
		r.Stuck++
		c[1]++
		if m.Conflict {
			r.Left++
			stops[m.File]++
		} else {
			r.Finished++
			c[0]++
		}
		r.ByKind[k] = c
	}
	for f, n := range stops {
		r.StopsAt = append(r.StopsAt, fileCount{f, n})
	}
	sort.Slice(r.StopsAt, func(i, j int) bool {
		a, b := r.StopsAt[i], r.StopsAt[j]
		return a.N > b.N || a.N == b.N && a.File < b.File
	})
	if len(r.StopsAt) > 3 {
		r.StopsAt = r.StopsAt[:3]
	}
	stats := func(v string) *versionStats {
		if v == "" {
			v = "unversioned"
		}
		if r.Versions == nil {
			r.Versions = make(map[string]*versionStats)
		}
		if r.Versions[v] == nil {
			r.Versions[v] = &versionStats{}
		}
		return r.Versions[v]
	}
	s, _ = read(filepath.Join(common, "kempt-teams.log"))
	for _, l := range lines(s) {
		var run teamRun
		if json.Unmarshal([]byte(l), &run) != nil || run.At <= 0 || time.UnixMilli(run.At).Before(since) {
			continue
		}
		seen(time.UnixMilli(run.At))
		v := stats(run.Version)
		v.Teams++
		v.TeamMs += run.Ms
		if run.OK {
			v.Passed++
			if run.Slots == 0 {
				v.Rechecks++
			}
		}
	}
	latency := map[*versionStats][]int64{}
	var waits []int64
	s, _ = read(filepath.Join(common, "kempt-lands.log"))
	for _, l := range lines(s) {
		var t landTry
		if json.Unmarshal([]byte(l), &t) != nil || time.UnixMilli(t.At).Before(since) {
			continue
		}
		seen(time.UnixMilli(t.At))
		r.Tried++
		v := stats(t.Version)
		v.Tried++
		if t.Ok {
			v.Landed++
			latency[v] = append(latency[v], t.Ms)
			r.Landed++
			waits = append(waits, t.Ms)
		} else {
			r.Refused[t.Step]++
		}
	}
	for v, samples := range latency {
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		v.P95Ms = samples[len(samples)-1-len(samples)/20]
	}
	if len(waits) > 0 {
		sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
		r.MedianMs = waits[len(waits)/2]
	}
	if !first.IsZero() {
		r.From, r.To = first.Local().Format("2006-01-02"), last.Local().Format("2006-01-02")
	}
	return r
}

func kindOf(file string) string {
	e := strings.ToLower(filepath.Ext(file))
	switch e {
	case ".mjs", ".cjs", ".jsx":
		return ".js"
	case ".mts", ".cts":
		return ".ts"
	case ".htm":
		return ".html"
	case ".scss":
		return ".css"
	case "":
		return "other"
	}
	return e
}

// repos on this machine that have a kempt diary: folders under home, a few levels down
func diaryRepos() []string {
	home, _ := os.UserHomeDir()
	skip := map[string]bool{"Library": true, "node_modules": true, ".Trash": true, ".cache": true, ".npm": true, ".cargo": true, ".rustup": true, "go": true}
	set := map[string]bool{}
	base := strings.Count(home, string(filepath.Separator))
	_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fs.SkipDir
		}
		if !d.IsDir() {
			return nil
		}
		n := d.Name()
		if skip[n] || strings.Count(p, string(filepath.Separator))-base > 5 {
			return fs.SkipDir
		}
		if n == ".git" {
			if exists(filepath.Join(p, "kempt-teams.log")) || exists(filepath.Join(p, "kempt-merges.log")) || exists(filepath.Join(p, "kempt-lands.log")) {
				set[p] = true
			}
			return fs.SkipDir
		}
		if strings.HasPrefix(n, ".") && p != home && n != ".claude" { // agents' worktrees live under .claude
			return fs.SkipDir
		}
		return nil
	})
	var out []string
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func report(args []string) {
	since := time.Time{}
	if d := flagValue(args, "--days"); d != "" {
		n, err := strconv.Atoi(d)
		if err != nil || n < 1 {
			die("--days takes a number of days, like --days 7")
		}
		since = time.Now().AddDate(0, 0, -n)
	}
	var commons []string
	if contains(args, "--all") {
		commons = diaryRepos()
	} else {
		commons = []string{repo().common}
	}
	var rs []*repoReport
	for _, c := range commons {
		if r := reportOf(c, since); r.Stuck+len(r.Versions) > 0 || !contains(args, "--all") {
			rs = append(rs, r)
		}
	}
	if contains(args, "--json") {
		b, _ := json.MarshalIndent(rs, "", " ")
		fmt.Println(string(b))
		return
	}
	if len(rs) == 0 {
		out("No kempt diaries found yet. They fill in as agents merge and land.")
		return
	}
	var all repoReport
	all.Refused = map[string]int{}
	for i, r := range rs {
		if i > 0 {
			fmt.Println()
		}
		fmt.Print(r.text())
		all.Stuck += r.Stuck
		all.Finished += r.Finished
		all.Tried += r.Tried
		all.Landed += r.Landed
	}
	if len(rs) > 1 {
		fmt.Printf("\nAll %d repos: kempt finished %d of %d merges git couldn't (%s)", len(rs), all.Finished, all.Stuck, pct(all.Finished, all.Stuck))
		if all.Tried > 0 {
			fmt.Printf("; %d of %d landings went through", all.Landed, all.Tried)
		}
		fmt.Println(".")
	}
	fmt.Println("\nNot measured: whether a merge kempt finished was quietly wrong. Your checks at landing are the guard for that.")
}

func pct(n, d int) string {
	if d == 0 {
		return "-"
	}
	return strconv.Itoa((100*n+d/2)/d) + "%"
}

func (r *repoReport) text() string {
	var b strings.Builder
	when := "no activity yet"
	if r.From != "" {
		when = r.From
		if r.To != r.From {
			when += " to " + r.To
		}
	}
	fmt.Fprintf(&b, "%s, %s\n", r.Repo, when)
	if r.Stuck == 0 {
		b.WriteString("  Merges: git finished every one on its own.\n")
	} else {
		fmt.Fprintf(&b, "  Merges git couldn't finish: %d. kempt finished %d (%s); %d went back to an agent.\n", r.Stuck, r.Finished, pct(r.Finished, r.Stuck), r.Left)
		var ks []string
		for k := range r.ByKind {
			ks = append(ks, k)
		}
		sort.Slice(ks, func(i, j int) bool {
			return r.ByKind[ks[i]][1] > r.ByKind[ks[j]][1] || r.ByKind[ks[i]][1] == r.ByKind[ks[j]][1] && ks[i] < ks[j]
		})
		var parts []string
		for _, k := range ks {
			c := r.ByKind[k]
			parts = append(parts, fmt.Sprintf("%s %d of %d", k, c[0], c[1]))
		}
		b.WriteString("    by kind: " + strings.Join(parts, " · ") + "\n")
		for i, f := range r.StopsAt {
			if i == 0 {
				b.WriteString("    handed back most:\n")
			}
			fmt.Fprintf(&b, "      %d× %s\n", f.N, f.File)
		}
	}
	if r.Tried == 0 {
		b.WriteString("  Landings: none recorded yet. kempt land records each one from now on.\n")
	} else {
		fmt.Fprintf(&b, "  Landings: %d tried, %d landed", r.Tried, r.Landed)
		if r.Landed > 0 {
			fmt.Fprintf(&b, " (median %.1f s from kempt land to landed)", float64(r.MedianMs)/1000)
		}
		b.WriteString(".\n")
		if n := r.Tried - r.Landed; n > 0 {
			var ks []string
			for k := range r.Refused {
				ks = append(ks, k)
			}
			sort.Slice(ks, func(i, j int) bool {
				return r.Refused[ks[i]] > r.Refused[ks[j]] || r.Refused[ks[i]] == r.Refused[ks[j]] && ks[i] < ks[j]
			})
			var parts []string
			for _, k := range ks {
				parts = append(parts, fmt.Sprintf("%s %d", k, r.Refused[k]))
			}
			fmt.Fprintf(&b, "    not landed, by the step that stopped it: %s\n", strings.Join(parts, " · "))
		}
	}
	var versions []string
	for name := range r.Versions {
		versions = append(versions, name)
	}
	sort.Strings(versions)
	for _, name := range versions {
		v := r.Versions[name]
		fmt.Fprintf(&b, "  %s · %d/%d landed", name, v.Landed, v.Tried)
		if v.Landed > 0 {
			fmt.Fprintf(&b, ", p95 %d ms", v.P95Ms)
		}
		if v.Teams > 0 {
			fmt.Fprintf(&b, " · %d/%d team runs passed, %d verified without workers, %.1f s total", v.Passed, v.Teams, v.Rechecks, float64(v.TeamMs)/1000)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// jsonStr appends s as a JSON string: runs of plain bytes are copied whole.
func jsonStr(b []byte, s string) []byte {
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		b = append(b, s[start:i]...)
		switch c {
		case '"', '\\':
			b = append(b, '\\', c)
		case '\n':
			b = append(b, '\\', 'n')
		case '\t':
			b = append(b, '\\', 't')
		case '\r':
			b = append(b, '\\', 'r')
		default:
			b = append(b, '\\', 'u', '0', '0', "0123456789abcdef"[c>>4], "0123456789abcdef"[c&15])
		}
		start = i + 1
	}
	b = append(b, s[start:]...)
	return append(b, '"')
}
