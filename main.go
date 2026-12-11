// kempt: a layer on top of git for many agents working in one repo at once.
// Agents keep using plain git; `setup` makes git's own merges, rebases and pulls use the
// code-aware merger. The other commands answer the questions agents keep asking git.
package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
)

func itoa(n int) string { return strconv.Itoa(n) }

func out(v any) {
	if s, ok := v.(string); ok {
		fmt.Println(s)
		return
	}
	fmt.Println(stringify(v, " "))
}

type exitCode int // panic(exitCode(n)) ends kempt with that code, after output is written

func die(msg string) { fmt.Fprintln(os.Stderr, msg); panic(exitCode(1)) }
func exit(code int)  { panic(exitCode(code)) }

// jsTail: the last n characters as JavaScript counts them (UTF-16 units), like s.slice(-n).
func jsTail(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[len(u)-n:]))
}

var files = []string{"*.ts", "*.tsx", "*.js", "*.jsx", "*.mjs", "*.cjs", "*.go", "*.py", "*.pyi", "*.rs", "*.md", "*.json", "*.css", "*.scss", "*.html", "*.htm"}

func repo() *repoInfo {
	r := repoOf(".")
	if r == nil {
		die("not in a git repo")
	}
	return r
}
func tip(common, name string) string {
	if strings.HasPrefix(name, "origin/") {
		return refSha(common, "refs/remotes/"+name)
	}
	return refSha(common, "refs/heads/"+name)
}
func mainBranch(common string) string {
	if m := findMain(common); m != "" {
		return m
	}
	die("kempt can't tell which branch is main here: there is no main or master branch, and neither git config kempt.main, the remote's default branch nor init.defaultBranch names one that exists. Tell it with: git config kempt.main <branch>")
	return ""
}

// findMain: the branch kempt lands on, or "". main or master first; then, for a repo whose main
// is called trunk or develop, what git config kempt.main, the remote's default branch
// (origin/HEAD) or init.defaultBranch name, if that branch exists.
var (
	mains   = map[string]string{}
	mainsMu sync.Mutex
)

func findMain(common string) string {
	mainsMu.Lock()
	defer mainsMu.Unlock()
	if m, ok := mains[common]; ok {
		return m
	}
	m := ""
	for _, b := range []string{"main", "master"} {
		if tip(common, b) != "" {
			m = b
			break
		}
	}
	if m == "" {
		named, _ := TryGit("--git-dir", common, "config", "kempt.main")
		cands := []string{named}
		if h, ok := TryGit("--git-dir", common, "symbolic-ref", "-q", "refs/remotes/origin/HEAD"); ok {
			cands = append(cands, strings.TrimPrefix(h, "refs/remotes/origin/"))
		}
		def, _ := TryGit("--git-dir", common, "config", "init.defaultBranch")
		for _, b := range append(cands, def) {
			if b != "" && tip(common, b) != "" {
				m = b
				break
			}
		}
	}
	mains[common] = m
	return m
}

// upstream: what to catch up with: local main (where kempt land puts work), unless the remote's main is ahead of it.
func upstream(common string) string {
	m := mainBranch(common)
	o := "origin/" + m
	os_, ms := tip(common, o), tip(common, m)
	if os_ == "" || os_ == ms || isAncestor(common, os_, ms) || !isAncestor(common, ms, os_) {
		return m
	}
	return o
}

// noSharedHistory: what to say when this branch and `onto` have no commit in common (a history
// rewritten on one side). Rebasing or landing across that would replay everything or fail with no
// message; choosing which side is real is the owner's call, so kempt stops and says so.
func noSharedHistory(common, onto string) string {
	msg := "your branch and " + onto + " share no history: one of them was rewritten or replaced, so there is nothing to put your work on top of. kempt changed nothing."
	m := mainBranch(common)
	if o := "origin/" + m; onto == m && tip(common, o) != "" {
		if _, ok := TryGit("merge-base", "HEAD", o); ok {
			msg += " Your branch does share history with " + o + ", so this machine's " + m + " is the odd one out."
		}
		msg += " This needs the owner: ask which is the real " + m + ". If " + o + " is, `git branch -f " + m + " " + o + "` in the main folder fixes it, but that drops anything only on this machine's " + m + ", so don't run it unasked."
	} else {
		msg += " This needs the owner: ask which one is the real history."
	}
	return msg
}

// isAncestor: is commit a already in b's history? Never changes for the same two commits, so
// git is asked once and the answer remembered. (A failed ask, such as a missing commit, isn't.)
func isAncestor(common, a, b string) bool {
	memo, k := openMemo(common), "anc|"+a+"|"+b
	if v, ok := memo.get(k); ok {
		return string(v) == "true"
	}
	_, code, _, _ := runGit("", []string{"merge-base", "--is-ancestor", a, b}, nil)
	if code == 0 || code == 1 {
		memo.set(k, code == 0)
		memo.save()
	}
	return code == 0
}

func self() string {
	p, _ := os.Executable()
	return realPath(p)
}

// ---------- setup: plug the merger into git (this clone only, nothing committed) ----------
func setup() {
	common := Git("rev-parse", "--git-common-dir")
	Git("config", "merge.kempt.name", "code-aware merge for parallel agents")
	Git("config", "merge.kempt.driver", driverCmd(self()))
	attr := filepath.Join(common, "info", "attributes")
	_ = os.MkdirAll(filepath.Dir(attr), 0o755)
	have, _ := read(attr)
	add := ""
	for _, f := range files {
		if !strings.Contains(have, f+" merge=kempt") {
			add += f + " merge=kempt\n"
		}
	}
	if !strings.Contains(have, "*-lock.json merge=text") {
		add += "*-lock.json merge=text\n"
	}
	if add != "" {
		sep := ""
		if have != "" && !strings.HasSuffix(have, "\n") {
			sep = "\n"
		}
		must(os.WriteFile(attr, []byte(have+sep+add), 0o644))
	}
	if _, set := TryGit("config", "rerere.enabled"); !set { // a conflict solved once stays solved (unless you said no)
		Git("config", "rerere.enabled", "true")
	}
	out("ready: git merge, rebase, pull and cherry-pick now merge by function for " + strings.Join(files, " ") + " (all worktrees of this repo)")
}
func must(err error) {
	if err != nil {
		panic(err)
	}
}

// ---------- install / off: every repo on this machine at once, one switch ----------
func home() string { h, _ := os.UserHomeDir(); return h }
func globalAttr() string {
	if x, ok := TryGit("config", "--global", "core.attributesFile"); ok && x != "" {
		if strings.HasPrefix(x, "~") {
			return home() + x[1:]
		}
		return x
	}
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(home(), ".config")
	}
	return filepath.Join(xdg, "git", "attributes")
}

const mark = "# kempt: merge by function (remove with: kempt off)"

// The live copy is frozen: rebuilding kempt never changes what git runs until `kempt install`.
func live() string { return filepath.Join(home(), ".local", "share", "kempt") }

// git runs the driver through sh. Git's own line merge goes first, right in the shell: when it
// works, that is kempt's answer anyway. Otherwise kempt runs: exit 0 = merged, 7 = real conflict
// (written with markers). Anything else (a crash) falls back to git's own merge.
func driverCmd(bin string) string {
	return `g="` + gitBin() + `"; [ -x "$g" ] || g=git; "$g" merge-file -q -p %A %O %B > %A.kempt; c=$?; [ $c -eq 0 ] && mv %A.kempt %A && exit 0; rm -f %A.kempt; ` +
		`"` + bin + `" merge-driver %O %A %B %P $c; s=$?; [ $s -eq 0 ] && exit 0; [ $s -eq 7 ] && exit 1; git merge-file -L ours -L base -L theirs %A %O %B`
}

const agentNote = "<!-- kempt:start -->\n" + `# Git with several agents (kempt)

Several agents may work in this repo at once, each in its own worktree. kempt handles that; keep using plain git for everything else.
- Before starting work in a worktree, and before landing: ` + "`kempt sync`" + `. If it's stuck, it names the function and what each side was doing: keep both intents.
- To put finished work on main: ` + "`kempt land`" + ` (` + "`--push`" + ` to push too, ` + "`--squash -m \"...\"`" + ` to land it as one commit). Don't merge or push to main by hand, and don't squash with ` + "`git reset --soft main`" + `. If ` + "`land`" + ` refuses, fix what it names, commit, and land again.
- ` + "`kempt land`" + ` runs the project's checks once, on everyone's work combined, and says exactly which change failed and why. Quick checks while you work are fine; don't run the slow full checks yourself before landing.
- If a hook says another agent is changing the same function, change something else if you can, keep the edit small, and land soon.
- To rename a function, method, class, type or constant: ` + "`kempt rename <old> <new>`" + `, not by hand. If it refuses, run the command it suggests.
- ` + "`kempt status`" + ` shows where you are and who else is touching what.
<!-- kempt:end -->`

func claudeDir() string { return filepath.Join(home(), ".claude") }

var kemptHookRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`kempt[\\/](src[\\/]cli\.mjs|kempt)"? hook`) })

func isKemptHook(h J) bool {
	o, ok := h.(*Obj)
	if !ok {
		return false
	}
	c, _ := o.Get("command")
	s, ok := c.(string)
	return ok && kemptHookRe().MatchString(s)
}

// dropKemptHooks takes kempt's hook out of a PreToolUse list, and groups left empty.
func dropKemptHooks(pre []J) []J {
	var keep []J
	for _, g := range pre {
		o, isObj := g.(*Obj)
		if isObj {
			if hs, ok := o.vals["hooks"].([]J); ok {
				var left []J
				had := false
				for _, h := range hs {
					if isKemptHook(h) {
						had = true
					} else {
						left = append(left, h)
					}
				}
				if left == nil {
					left = []J{}
				}
				o.Set("hooks", left)
				if len(left) == 0 && had { // (a group that was empty before isn't kempt's to remove)
					continue
				}
			}
		}
		keep = append(keep, g)
	}
	if keep == nil {
		keep = []J{}
	}
	return keep
}
func markedBlock() *regexp.Regexp {
	return regexp.MustCompile(regexp.QuoteMeta(mark) + `[\s\S]*?# kempt end\n?`)
}
func replaceFirstRe(re *regexp.Regexp, s, with string) string {
	if m := re.FindStringIndex(s); m != nil {
		return s[:m[0]] + with + s[m[1]:]
	}
	return s
}

// version is set when a release is built (see .github/workflows/release.yml).
var version = "built from source"

// rollback: go back to the kempt that was installed before the last update (install.sh keeps it
// next to the program as kempt.prev). The two swap places, so running it again undoes it.
func rollback() {
	me := self()
	prev := me + ".prev"
	if !exists(prev) {
		die("there is no earlier kempt to go back to here (" + prev + " is kept by the installer from the next update on)")
	}
	tmp := me + ".swap"
	must(os.Rename(me, tmp))
	must(os.Rename(prev, me))
	must(os.Rename(tmp, prev))
	if o, err := exec.Command(me, "install").CombinedOutput(); err != nil {
		die("the earlier kempt is in place but its install step failed:\n" + string(o))
	}
	// A kempt from before v0.2.11 knows neither `version` nor `rollback`: say so, and how to return.
	v, _ := exec.Command(me, "version").Output()
	if m := regexp.MustCompile(`^kempt \S+\n?$`).FindString(string(v)); m != "" {
		out("kempt is back on " + strings.TrimPrefix(strings.TrimSpace(m), "kempt ") + ". The one you left is kept: kempt rollback again returns to it.")
		return
	}
	out("kempt is back on the one installed before (older than v0.2.11, so it can't say its version or roll forward itself). To return to the newest: curl -fsSL https://raw.githubusercontent.com/cameronspears/kempt/main/install.sh | sh")
}

// readSettings: Claude Code's settings.json, read so that writing it back changes only kempt's
// hook: a leading BOM (some editors on Windows write one) is set aside and kept, and values kempt
// doesn't touch keep their exact text. why says what is wrong if it can't be read as JSON.
func readSettings(sp string) (st *Obj, bom string, why string) {
	s, ok := read(sp)
	if !ok {
		return NewObj(), "", ""
	}
	if strings.HasPrefix(s, "\ufeff") {
		s, bom = s[3:], "\ufeff"
	}
	v, ok := parseJSONKeep(s)
	if o, isObj := v.(*Obj); ok && isObj {
		return o, bom, ""
	}
	return nil, "", "can't read " + sp + " as JSON"
}
func writeSettings(sp string, st *Obj, bom string) error {
	return os.WriteFile(sp, []byte(bom+stringify(st, "  ")+"\n"), 0o644)
}

func install(args []string) {
	sp := filepath.Join(claudeDir(), "settings.json")
	st, bom, why := readSettings(sp)
	if why != "" && !contains(args, "--git-only") { // before anything changes: all of install, or none
		die(why + "; fix it or run: kempt install --git-only. Nothing was changed.")
	}
	l := live()
	must(os.MkdirAll(l, 0o755))
	bin := filepath.Join(l, "kempt")
	src, err := os.ReadFile(self())
	must(err)
	// Swapped in whole: git may be running the old program as a merge driver this instant, and
	// removing it first (as this once did) would fail those merges.
	must(os.WriteFile(bin+".new", src, 0o755))
	must(os.Rename(bin+".new", bin))
	var done []J
	// 1. git: every repo merges through kempt
	Git("config", "--global", "merge.kempt.name", "code-aware merge for parallel agents")
	Git("config", "--global", "merge.kempt.driver", driverCmd(bin))
	if _, set := TryGit("config", "--global", "rerere.enabled"); !set { // a "false" of the user's own stays
		Git("config", "--global", "rerere.enabled", "true")
	}
	f := globalAttr()
	_ = os.MkdirAll(filepath.Dir(f), 0o755)
	lines := []string{mark}
	for _, x := range files {
		lines = append(lines, x+" merge=kempt")
	}
	block := strings.Join(append(lines, "*-lock.json merge=text", "*.lock merge=text", "# kempt end"), "\n") + "\n"
	have := ""
	if s, ok := read(f); ok {
		have = replaceFirstRe(markedBlock(), s, "")
	}
	sep := ""
	if have != "" && !strings.HasSuffix(have, "\n") {
		sep = "\n"
	}
	must(os.WriteFile(f, []byte(have+sep+block), 0o644))
	done = append(done, "git merges by function for "+strings.Join(files, " "))
	if !contains(args, "--git-only") {
		// 2. Claude Code: the pre-edit warning hook (merged into settings, nothing else touched)
		hooks, _ := st.vals["hooks"].(*Obj)
		if hooks == nil {
			hooks = NewObj()
			st.Set("hooks", hooks)
		}
		pre, _ := hooks.vals["PreToolUse"].([]J)
		pre = dropKemptHooks(pre)
		pre = append(pre, obj("matcher", "Edit|Write|MultiEdit|Bash", "hooks", []J{obj("type", "command", "command", `"`+bin+`" hook`, "timeout", 10)}))
		hooks.Set("PreToolUse", pre)
		_ = os.MkdirAll(claudeDir(), 0o755)
		must(writeSettings(sp, st, bom))
		done = append(done, "Claude Code warns an agent before it edits a function another agent is changing, and stops a `git reset --soft main` that would undo others' work")
		// 3. Claude Code: how to use kempt, in the global CLAUDE.md
		mp := filepath.Join(claudeDir(), "CLAUDE.md")
		md, _ := read(mp)
		md = replaceFirstRe(regexp.MustCompile(`<!-- kempt:start -->[\s\S]*?<!-- kempt:end -->\n?`), md, "")
		md = dropOldSection(md)
		md = replaceFirstRe(regexp.MustCompile(`[\t\n\v\f\r ]*$`), md, "\n\n")
		must(os.WriteFile(mp, []byte(md+agentNote+"\n"), 0o644))
		done = append(done, "agents are told how to use kempt (in ~/.claude/CLAUDE.md)")
	}
	out(obj("ok", true, "on", done, "running", l, "undo", "kempt off"))
}

// dropOldSection: an older unmarked "# Git with several agents (kempt)" section, up to the next
// "# " heading or the end.
func dropOldSection(md string) string {
	start := regexp.MustCompile(`(?m)^# Git with several agents \(kempt\)\n`).FindStringIndex(md)
	if start == nil {
		return md
	}
	for p := start[1]; p <= len(md); p++ {
		if p == len(md) || (md[p-1] == '\n' && strings.HasPrefix(md[p:], "# ")) {
			return md[:start[0]] + md[p:]
		}
	}
	return md
}
func contains(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}

func off() {
	for _, k := range []string{"merge.kempt.name", "merge.kempt.driver"} {
		TryGit("config", "--global", "--unset", k)
	}
	f := globalAttr()
	if s, ok := read(f); ok {
		must(os.WriteFile(f, []byte(replaceFirstRe(markedBlock(), s, "")), 0o644))
	}
	sp := filepath.Join(claudeDir(), "settings.json")
	st, bom, why := readSettings(sp)
	if why == "" && exists(sp) {
		if hooks, ok := st.vals["hooks"].(*Obj); ok {
			if pre, ok := hooks.vals["PreToolUse"].([]J); ok {
				pre = dropKemptHooks(pre)
				if len(pre) == 0 {
					hooks.Del("PreToolUse")
				} else {
					hooks.Set("PreToolUse", pre)
				}
			}
		}
		if err := writeSettings(sp, st, bom); err != nil {
			why = "can't write " + sp + " (" + err.Error() + ")"
		}
	}
	mp := filepath.Join(claudeDir(), "CLAUDE.md")
	if s, ok := read(mp); ok {
		must(os.WriteFile(mp, []byte(replaceFirstRe(regexp.MustCompile(`\n*<!-- kempt:start -->[\s\S]*?<!-- kempt:end -->\n?`), s, "\n")), 0o644))
	}
	plain := "git merges like plain git again everywhere (rerere stays on; it only remembers your own fixes)"
	if why != "" {
		// Said plainly: this once reported the hook removed when it was still there.
		out(obj("ok", false, "off", []J{plain, "the kempt notes in ~/.claude/CLAUDE.md are removed"},
			"notDone", "the Claude Code hook is still in "+sp+": "+why+", so kempt left it alone (with kempt off, the hook says nothing)",
			"next", "fix the JSON in "+sp+" (or delete kempt's \"hook\" entry under PreToolUse by hand), then run kempt off again"))
		exit(1)
	}
	out(obj("ok", true, "off", []J{plain, "the Claude Code hook and the kempt notes in ~/.claude/CLAUDE.md are removed"}))
}

// git calls this with: base file, ours file (write result here), theirs file, path.
func mergeDriver(a []string) {
	if len(a) < 4 {
		exit(2)
	}
	rd := func(f string) string { b, err := os.ReadFile(f); must(err); return string(b) }
	// a 5th argument: git merge-file's exit code from the driver's first try (1-127: conflicts)
	gitStuck := false
	if len(a) > 4 {
		c, err := strconv.Atoi(a[4])
		gitStuck = err == nil && c > 0 && c < 128
	}
	base, ours, theirs := rd(a[0]), rd(a[1]), rd(a[2])
	r, err := mergeAfter(a[3], base, ours, theirs, gitStuck)
	must(err)
	must(os.WriteFile(a[1], []byte(r.text), 0o644))
	if g := repoOf("."); g != nil && r.how != "line" {
		keepMerge(g.common, a[3], base, ours, theirs, r)
	}
	// diary: every merge git couldn't do alone, so anything odd can be traced later (kempt report)
	if g := repoOf("."); g != nil {
		line := stringify(obj("at", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), "file", a[3], "how", r.how, "conflict", r.conflict, "branch", headOf(g.gitDir, g.common).branch), "")
		if fh, err := os.OpenFile(filepath.Join(g.common, "kempt-merges.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, _ = fh.WriteString(line + "\n")
			fh.Close()
		}
	}
	if r.conflict {
		exit(7)
	}
	exit(0)
}

// ---------- which functions/sections did a change touch? ----------
var splittable = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\.(m?[jt]sx?|cjs|go|pyi?|rs|md|s?css|html?)$`) })

type named struct {
	keys []string
	m    map[string]string
}

// Agents mostly share one old version of a file: split it once, even when asked side by side.
var (
	piecesMu   sync.Mutex
	piecesSeen = map[string]*namedOnce{}
)

type namedOnce struct {
	sync.Once
	n *named
}

// each runs f(0..n-1) on every core at once.
// A panic on another goroutine would end the process on the spot, past main's recover and its
// tidying up (and exit 2, which an edit hook reads as "block"); so each and background carry it
// back to the goroutine that waits.
func each(n int, f func(i int)) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var first any
	slots := make(chan struct{}, runtime.NumCPU())
	for i := 0; i < n; i++ {
		wg.Add(1)
		slots <- struct{}{}
		go func(i int) {
			defer func() {
				if p := recover(); p != nil {
					mu.Lock()
					if first == nil {
						first = p
					}
					mu.Unlock()
				}
				<-slots
				wg.Done()
			}()
			f(i)
		}(i)
	}
	wg.Wait()
	if first != nil {
		panic(first)
	}
}

// background runs f on its own goroutine; the returned wait blocks until it is done and raises
// any panic f had.
func background(f func()) (wait func()) {
	done := make(chan struct{})
	var p any
	go func() {
		defer func() { p = recover(); close(done) }()
		f()
	}()
	return func() {
		<-done
		if p != nil {
			panic(p)
		}
	}
}

func splitAny(file, text string) []*piece {
	switch {
	case strings.HasSuffix(file, ".md"):
		return mdHeads(text)
	case regexp.MustCompile(`\.s?css$`).MatchString(file):
		return splitCss(text)
	case regexp.MustCompile(`\.html?$`).MatchString(file):
		return splitHtml(text)
	}
	return splitCode(text, file)
}

var (
	htmlOpen  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?i)<(script|style)\b[^>]*>\s*$`) })
	htmlClose = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?i)^\s*</(script|style)>`) })
)

// region: one stretch of a page: markup ("html"), or the inside of an inline <script> ("js") or
// <style> ("css"). A page's regions, joined, are the page.
type region struct{ kind, text string }

func htmlRegions(text string) []region {
	ls := splitLines(text)
	var out []region
	from := 0 // markup runs from line `from`
	markup := func(to int) {
		if to > from {
			out = append(out, region{"html", strings.Join(ls[from:to], "")})
		}
		from = to
	}
	for i := 0; i < len(ls); i++ {
		m := htmlOpen().FindStringSubmatch(ls[i])
		if m == nil {
			continue
		}
		e := i + 1
		for e < len(ls) && !htmlClose().MatchString(ls[e]) {
			e++
		}
		if e == len(ls) {
			continue // never closed: leave it as markup
		}
		markup(i + 1)
		kind := "js"
		if strings.EqualFold(m[1], "style") {
			kind = "css"
		}
		if e > i+1 {
			out = append(out, region{kind, strings.Join(ls[i+1:e], "")})
		}
		from, i = e, e-1
	}
	markup(len(ls))
	return out
}

// splitHtml: a page as its markup plus the functions in its inline scripts and the rules in its
// inline styles, so a change deep in a one-file app still names the function it's in.
func splitHtml(text string) []*piece {
	var out []*piece
	n := 0
	for _, r := range htmlRegions(text) {
		var kids []*piece
		switch r.kind {
		case "html":
			n++
			kids = []*piece{{key: "<markup " + itoa(n) + ">", text: r.text}}
		case "css":
			kids = splitCss(r.text)
		default:
			kids = splitCode(r.text, "inline.js")
		}
		if kids == nil {
			kids = []*piece{{key: "<" + r.kind + " " + itoa(n) + ">", text: r.text}}
		}
		out = append(out, kids...)
	}
	return out
}

// namedPieces: every named piece of a file (functions, methods as Class.method, CSS rules,
// Markdown sections) with its text, or nil if the file can't be split.
func namedPieces(file string, text string, ok bool) *named {
	if !ok || !splittable().MatchString(file) {
		return nil
	}
	k := file + "\x00" + text
	piecesMu.Lock()
	once, hit := piecesSeen[k]
	if !hit {
		once = &namedOnce{}
		piecesSeen[k] = once
	}
	piecesMu.Unlock()
	once.Do(func() { once.n = splitNamed(file, text) })
	return once.n
}

// splitNamed: namedPieces without the memo.
func splitNamed(file, text string) *named {
	ps := splitAny(file, text)
	var n *named
	if ps != nil {
		n = &named{m: map[string]string{}}
		var flat func(list []*piece, pre string)
		flat = func(list []*piece, pre string) {
			for _, p := range list {
				var key, val string
				if p.kids != nil {
					key, val = short(pre+p.key), p.head+p.tail
				} else {
					key, val = short(pre+p.key), p.text
				}
				if _, seen := n.m[key]; !seen {
					n.keys = append(n.keys, key)
				}
				n.m[key] = val
				if p.kids != nil {
					flat(p.kids, short(p.key)+".")
				}
			}
		}
		flat(ps, "")
	}
	return n
}

// shortKinds: the kinds short drops from a key ("func:T.Get" is T.Get).
var shortKinds = setOf(strings.Fields("m var function function* class interface type enum namespace css func def fn struct union trait impl mod macro overload"))

// short: a piece's key as people read it: no kind, a member as Owner.name, a plain statement as
// its first 40 characters in quotes. (String checks, not regexes: it runs for every piece.)
func short(k string) string {
	if i := strings.IndexByte(k, ':'); i > 0 && shortKinds[k[:i]] {
		k = k[i+1:]
	}
	if i := strings.IndexByte(k, '.'); i > 0 && strings.TrimLeft(k[:i], "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_ ") == "" {
		if r := k[i+1:]; strings.HasPrefix(r, "m:") {
			k = k[:i+1] + r[2:]
		} else if strings.HasPrefix(r, "var:") {
			k = k[:i+1] + r[4:]
		}
	}
	if strings.HasPrefix(k, "text:") {
		line, rest := k[5:], ""
		if e := strings.IndexFunc(line, func(r rune) bool { return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' }); e >= 0 {
			line, rest = line[:e], line[e:]
		}
		n := 0
		for i := range line {
			if n == 40 {
				line = line[:i]
				break
			}
			n++
		}
		k = `"` + line + `…"` + rest
	}
	return k
}

// mdHeads: Markdown sections, as the status and hook commands see them.
func mdHeads(text string) []*piece {
	var out []*piece
	cur := &piece{key: "<top>"}
	head := regexp.MustCompile(`^#{1,6} `)
	for _, l := range splitLines(text) {
		if head.MatchString(l) {
			out = append(out, cur)
			cur = &piece{key: jsTrim(l)}
		}
		cur.text += l
	}
	return append(out, cur)
}

// changedPieces: which named pieces differ between two versions (ok=false: the file isn't there).
func changedPieces(file, before string, bok bool, after string, aok bool) []string {
	if !aok {
		return []string{"(deleted)"}
	}
	if !bok {
		return []string{"(new file)"}
	}
	after = asGitSees(after, before)
	bm, am := namedPieces(file, before, true), namedPieces(file, after, true)
	if bm == nil || am == nil {
		return []string{"(whole file)"}
	}
	out := []string{}
	seen := map[string]bool{}
	for _, k := range append(append([]string{}, bm.keys...), am.keys...) {
		if seen[k] {
			continue
		}
		seen[k] = true
		x, hx := bm.m[k]
		y, hy := am.m[k]
		same := hx && hy && jsTrimEnd(x) == jsTrimEnd(y) // blank lines at the end don't count
		if !same && k != "<end>" && !strings.HasSuffix(k, ".<end>") {
			out = append(out, k)
		}
	}
	return out
}

// asGitSees: a worktree copy as git stores it, beside blob (a version git gave us). With
// core.autocrlf or an eol attribute the copy has CRLF line ends where git's has LF, and every
// line would look changed.
func asGitSees(copy, blob string) string {
	if strings.IndexByte(blob, '\r') < 0 && strings.Contains(copy, "\r\n") {
		return strings.ReplaceAll(copy, "\r\n", "\n")
	}
	return copy
}

// Abandoned copies (no commit and no edit to this file in 3 days) don't count as "another agent".
const staleMs = 3 * 864e5

func mtimeMs(p string) float64 {
	if st, err := os.Stat(p); err == nil {
		return float64(st.ModTime().UnixNano()) / 1e6
	}
	return -1
}
func nowMs() float64 { return float64(time.Now().UnixNano()) / 1e6 }
func isStale(w wtree, common, file string) bool {
	m := mtimeMs(filepath.Join(w.top, file))
	if m < 0 {
		m = 0
	}
	return nowMs()-max(headTime(w.gitDir, common), m) > staleMs
}

// headTime: when a worktree's branch last moved, from its ref file's modification time.
func headTime(gitDir, common string) float64 {
	h, ok := read(filepath.Join(gitDir, "HEAD"))
	if !ok {
		return nowMs() // unsure: treat as active
	}
	h = strings.TrimSpace(h)
	if strings.HasPrefix(h, "ref: ") {
		if t := mtimeMs(filepath.Join(common, h[5:])); t >= 0 {
			return t
		}
	}
	if t := mtimeMs(filepath.Join(gitDir, "HEAD")); t >= 0 {
		return t
	}
	return nowMs()
}
func blobId(b []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

type other struct {
	top    string
	branch string
	head   string            // the commit its branch is on
	ids    map[string]string // git's id for its copy of each file
	files  *omap[[]string]
}

// theirWork: what the other agents' worktrees have changed in `fs` and not landed yet. Answers
// are remembered by (file, where that worktree left main, its copy's contents), so they survive
// other agents landing. What's left goes to git all at once: the merge bases side by side, then
// every old version through one process. `only` (piece names, worked out only if needed) asks
// just "did they touch these?": a copy that still holds main's exact text of each is ruled out
// with a text search.
func theirWork(r *repoInfo, up string, fs []string, onlyOf func() []string) ([]other, int) {
	upSha := tip(r.common, up)
	cache := openMemo(r.common)
	type copy_ struct {
		f    string
		path string
		id   string // git's id for its contents ("-": not there)
		buf  []byte // read only when needed
		ok   bool
	}
	text := func(c *copy_) string {
		if c.buf == nil && c.ok { // read late: name it by what was read, in case it changed meanwhile
			b, err := os.ReadFile(c.path)
			if c.buf, c.ok, c.id = b, err == nil, "-"; c.ok {
				c.id = blobId(b)
			}
		}
		return string(c.buf)
	}
	type wk struct {
		w      wtree
		h      head
		copies []copy_
		got    *omap[[]string]
	}
	var res []*wk
	for _, w := range worktrees(r.common) {
		if w.top == r.top {
			continue
		}
		x := &wk{w: w, h: headOf(w.gitDir, r.common), got: newOmap[[]string]()}
		for _, f := range fs {
			p := filepath.Join(w.top, f)
			id, b, ok := fileId(cache, p)
			x.copies = append(x.copies, copy_{f, p, id, b, ok}) // not ok: not there (deleted, or never had it)
		}
		res = append(res, x)
	}
	for _, x := range res { // a file outside a sparse checkout isn't there, and isn't deleted either
		var gone []string
		for _, c := range x.copies {
			if !c.ok {
				gone = append(gone, c.f)
			}
		}
		if len(gone) == 0 || !exists(filepath.Join(x.w.gitDir, "info", "sparse-checkout")) {
			continue
		}
		o, err := gitIn(x.w.top, append([]string{"ls-files", "-t", "-z", "--"}, gone...), nil)
		if err != nil {
			continue
		}
		skip := map[string]bool{}
		for _, e := range strings.Split(o, "\x00") {
			if strings.HasPrefix(e, "S ") { // S: skip-worktree, git leaves it alone
				skip[e[2:]] = true
			}
		}
		kept := x.copies[:0]
		for _, c := range x.copies {
			if c.ok || !skip[c.f] {
				kept = append(kept, c)
			}
		}
		x.copies = kept
	}
	mbKey := func(h string) string { return "mb|" + h + "|" + upSha }
	cstr := func(k string) string {
		v, ok := cache.get(k)
		if !ok {
			return ""
		}
		var s string
		_ = json.Unmarshal(v, &s)
		return s
	}
	var heads []string
	seenH := map[string]bool{}
	for _, x := range res {
		if !seenH[x.h.sha] && cstr(mbKey(x.h.sha)) == "" {
			seenH[x.h.sha] = true
			heads = append(heads, x.h.sha)
		}
	}
	var calls [][]string
	for _, h := range heads {
		calls = append(calls, []string{"merge-base", h, upSha})
	}
	for i, b := range gitAll(r.top, calls) {
		if b.ok && b.out != "" {
			cache.set(mbKey(heads[i]), b.out)
		}
	}
	type miss struct {
		x    *wk
		c    *copy_
		base string
	}
	keyOf := func(m miss) string { return "p|" + m.c.f + "|" + m.base + "|" + m.c.id }
	var misses []miss
	for _, x := range res {
		base := cstr(mbKey(x.h.sha))
		if base == "" {
			continue
		}
		for i := range x.copies {
			m := miss{x, &x.copies[i], base}
			raw, hit := cache.get(keyOf(m))
			if !hit {
				misses = append(misses, m)
				continue
			}
			var ps []string
			if json.Unmarshal(raw, &ps) == nil && len(ps) > 0 {
				x.got.set(m.c.f, ps)
			}
		}
	}
	// A copy still exactly as its agent found it changed nothing: settle those by git's id for
	// that old version (asked once, remembered: old versions never change), with no reading,
	// splitting or text search.
	idKey := func(m miss) string { return "id|" + m.base + ":" + m.c.f }
	var ask []string
	asked := map[string]bool{}
	for _, m := range misses {
		if k := idKey(m); cstr(k) == "" && !asked[k] {
			asked[k] = true
			ask = append(ask, k[3:])
		}
	}
	if ids := blobIds(r.top, ask); ids != nil {
		for i, spec := range ask {
			cache.set("id|"+spec, ids[i])
		}
	}
	open := misses[:0]
	for _, m := range misses {
		if cstr(idKey(m)) == m.c.id {
			cache.set(keyOf(m), 0)
		} else {
			open = append(open, m)
		}
	}
	misses = open
	var only []string
	if onlyOf != nil && len(misses) > 0 {
		only = onlyOf()
	}
	if len(only) > 0 {
		ukeys := func(m miss) []string {
			var ks []string
			for _, n := range only {
				ks = append(ks, "u|"+keyOf(m)+"|"+upSha+"|"+n)
			}
			return ks
		}
		var open []miss
		for _, m := range misses {
			all := true
			for _, k := range ukeys(m) {
				if v, ok := cache.get(k); !ok || string(v) == "0" || string(v) == "null" {
					all = false
				}
			}
			if !all {
				open = append(open, m)
			}
		}
		var mp *named
		onMain := ""
		if len(open) > 0 {
			s := show(r.top, []string{upSha + ":" + fs[0]})[0] // (the hook asks about one file)
			mp, onMain = namedPieces(fs[0], s.out, s.ok), s.out
		}
		misses = misses[:0]
		for _, m := range open {
			ok := mp != nil && m.c.ok
			if ok {
				text := asGitSees(text(m.c), onMain)
				ok = m.c.ok // (gone since it was looked at)
				for _, n := range only {
					t, has := mp.m[n]
					if !ok || !has || !strings.Contains(text, jsTrim(t)) {
						ok = false
						break
					}
				}
			}
			if ok {
				for _, k := range ukeys(m) {
					cache.set(k, 1)
				}
			} else {
				misses = append(misses, m)
			}
		}
	}
	var specs []string
	for _, m := range misses {
		specs = append(specs, m.base+":"+m.c.f)
	}
	before := show(r.top, specs)
	got := make([][]string, len(misses))
	each(len(misses), func(i int) {
		m := misses[i]
		now := asGitSees(text(m.c), before[i].out)
		if before[i].ok == m.c.ok && before[i].out == now {
			got[i] = []string{}
		} else {
			got[i] = changedPieces(m.c.f, before[i].out, before[i].ok, now, m.c.ok)
		}
	})
	for i, m := range misses {
		p := got[i]
		if len(p) > 0 {
			m.x.got.set(m.c.f, p)
			cache.set(keyOf(m), p)
		} else {
			cache.set(keyOf(m), 0)
		}
	}
	cache.save()
	var others []other
	abandoned := 0
	for _, x := range res {
		if len(x.got.keys) == 0 {
			continue
		}
		stale := true
		for _, f := range x.got.keys {
			if !isStale(x.w, r.common, f) {
				stale = false
				break
			}
		}
		if stale {
			abandoned++
			continue
		}
		ids := map[string]string{}
		for _, c := range x.copies {
			ids[c.f] = c.id
		}
		others = append(others, other{x.w.top, x.h.branch, x.h.sha, ids, x.got})
	}
	return others, abandoned
}

func orNull(s string) J {
	if s == "" {
		return nil
	}
	return s
}

// names: the file names in git's -z output (any name, even one with a newline or a quote).
func names(s string) []string {
	var out []string
	for _, n := range strings.Split(s, "\x00") {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}
func lines(s string) []string { // s.split('\n').filter(Boolean)
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// devPorts: local servers listening on a port whose process runs inside one of this repo's
// worktrees, so "port already in use" comes with whose server it is. The listeners are asked
// for beside status's own git work; matching them to worktrees stays on the main thread, so
// the two never share git's remembered answers.
func devPorts(r *repoInfo, ls []listener) []J {
	found := []J{}
	if len(ls) == 0 {
		return found
	}
	wts := worktrees(r.common)
	for _, l := range ls {
		cwd, best := l.cwd, ""
		if cwd == "" {
			continue
		}
		for _, w := range wts { // the deepest worktree holding it (worktrees can sit inside the main one)
			if (cwd == w.top || strings.HasPrefix(cwd, w.top+"/")) && len(w.top) > len(best) {
				best = w.top
			}
		}
		if best == "" {
			continue
		}
		who := filepath.Base(best)
		if best == r.top {
			who = "this worktree"
		}
		for _, port := range l.ports {
			found = append(found, "port "+port+": "+l.cmd+" (pid "+l.pid+"), running in "+who)
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].(string) < found[j].(string) })
	return found
}

func status() {
	r := repo()
	for _, note := range recoverInterrupted(r) {
		fmt.Fprintln(os.Stderr, note)
	}
	var ports []listener
	portsDone := background(func() { ports = listeners() })
	up := upstream(r.common) // no fetch here: status should be instant (sync fetches)
	g := func(a ...string) []string { return append([]string{"-C", r.top}, a...) }
	calls := [][]string{g("merge-base", "HEAD", up), g("ls-files", "-z", "--others", "--exclude-standard"), g("status", "--porcelain"), g("rev-list", "--left-right", "--count", up+"...HEAD")}
	// Where I left main, if remembered (it never changes for the same two commits): then what I
	// changed since can be asked in the same round. The merge base is still asked, as a check.
	h, upSha, memo := headOf(r.gitDir, r.common).sha, tip(r.common, up), openMemo(r.common)
	mbKey, known := "mb|"+h+"|"+upSha, ""
	if v, ok := memo.get(mbKey); ok {
		_ = json.Unmarshal(v, &known)
	}
	if known != "" {
		calls = append(calls, g("diff", "--name-only", "-z", known))
	}
	rs := gitAll("", calls)
	counts := "0 0"
	if rs[3].ok && rs[3].out != "" {
		counts = rs[3].out
	}
	ab := jsre(`\s+`).Split(counts, -1)
	num := func(s string) J {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil
		}
		return f
	}
	behind, ahead := num(ab[0]), J(nil)
	if len(ab) > 1 {
		ahead = num(ab[1])
	}
	changed := NewObj()
	var mine []string
	if rs[0].ok && rs[0].out != "" {
		base := rs[0].out
		var d res
		if base == known {
			d = rs[4]
		} else {
			d = gitAll("", [][]string{g("diff", "--name-only", "-z", base)})[0]
			if h != "" && upSha != "" {
				memo.set(mbKey, base)
				memo.save()
			}
		}
		seen := map[string]bool{}
		for _, f := range append(names(d.out), names(rs[1].out)...) {
			// A worktree inside this one (.claude/wt/) or a submodule is a folder, not a file:
			// read as one, it showed as "(deleted)".
			if st, err := os.Lstat(filepath.Join(r.top, f)); strings.HasSuffix(f, "/") || err == nil && st.IsDir() {
				continue
			}
			if !seen[f] {
				seen[f] = true
				mine = append(mine, f)
			}
		}
		var specs []string
		for _, f := range mine {
			specs = append(specs, base+":"+f)
		}
		// Remembered by (file, where I left main, my copy's contents): only what changed since the
		// last run is fetched and split again.
		got := make([][]string, len(mine))
		keys := make([]string, len(mine))
		var miss []int
		for i, f := range mine {
			id, _, _ := fileId(memo, filepath.Join(r.top, f))
			keys[i] = "m|" + f + "|" + base + "|" + id
			if v, ok := memo.get(keys[i]); !ok || json.Unmarshal(v, &got[i]) != nil {
				miss = append(miss, i)
			}
		}
		var missSpecs []string
		for _, i := range miss {
			missSpecs = append(missSpecs, specs[i])
		}
		before := show(r.top, missSpecs)
		each(len(miss), func(k int) {
			i := miss[k]
			b, err := os.ReadFile(filepath.Join(r.top, mine[i]))
			got[i] = changedPieces(mine[i], before[k].out, before[k].ok, string(b), err == nil)
			id := "-" // remember it by what was read, in case it changed since it was looked at
			if err == nil {
				id = blobId(b)
			}
			keys[i] = "m|" + mine[i] + "|" + base + "|" + id
		})
		for _, i := range miss {
			memo.set(keys[i], got[i])
		}
		memo.save()
		for i, f := range mine {
			changed.Set(f, got[i])
		}
	}
	var inProgress []J
	for _, f := range []string{"MERGE_HEAD", "rebase-merge", "rebase-apply", "CHERRY_PICK_HEAD"} {
		if exists(filepath.Join(r.gitDir, f)) {
			inProgress = append(inProgress, f)
		}
	}
	if inProgress == nil {
		inProgress = []J{}
	}
	br := headOf(r.gitDir, r.common).branch
	if br == "" {
		br = "(detached)"
	}
	s := obj("branch", br, "main", up, "ahead", ahead, "behind", behind, "uncommitted", len(lines(rs[2].out)), "inProgress", inProgress, "changed", changed)
	overlaps := []J{}
	s.Set("overlaps", overlaps)
	// Other agents = other worktrees of this repo with work not yet on main.
	keys := changed.Keys()
	if len(keys) > 0 {
		others, abandoned := theirWork(r, up, keys, nil)
		if abandoned > 0 {
			s.Set("abandoned", abandoned)
		}
		for _, o := range others {
			for _, f := range o.files.keys {
				pieces := o.files.m[f]
				mv, _ := changed.Get(f)
				mineP := mv.([]string)
				both := []string{}
				for _, p := range mineP {
					if containsS(pieces, p) || strings.HasPrefix(p, "(") || anyParen(pieces) {
						both = append(both, p)
					}
				}
				risk := "same file, different parts: will merge cleanly"
				if len(both) > 0 {
					risk = "same part: check before landing"
				}
				overlaps = append(overlaps, obj("file", f, "worktree", o.top, "branch", orNull(o.branch), "sameParts", both, "risk", risk))
			}
		}
		s.Set("overlaps", overlaps)
	}
	if ps := devPorts(r, func() []listener { portsDone(); return ports }()); len(ps) > 0 {
		s.Set("devServers", ps)
	}
	out(s)
}
func containsS(a []string, s string) bool { return contains(a, s) }
func anyParen(a []string) bool {
	for _, q := range a {
		if strings.HasPrefix(q, "(") {
			return true
		}
	}
	return false
}

// ---------- sync: bring my branch up to date with main ----------

// progress says what a slow command is doing, on stderr (stdout stays the answer), once it has
// run 5 seconds and every 15 after, so nobody mistakes a long run for a hang.
type progress struct {
	mu   sync.Mutex
	now  string // the one stage it is in
	done chan struct{}
}

func startProgress(cmd, first string) *progress {
	p := &progress{now: first, done: make(chan struct{})}
	t0 := time.Now()
	go func() {
		t := time.NewTimer(5 * time.Second)
		for {
			select {
			case <-p.done:
				return
			case <-t.C:
				p.mu.Lock()
				fmt.Fprintf(os.Stderr, "kempt %s: still working, %d s so far (%s)\n", cmd, int(time.Since(t0).Seconds()), p.now)
				p.mu.Unlock()
				t.Reset(15 * time.Second)
			}
		}
	}()
	return p
}
func (p *progress) at(stage string) { p.mu.Lock(); p.now = stage; p.mu.Unlock() }
func (p *progress) end()            { close(p.done) }

func sync_(args []string) {
	r := repo()
	if contains(args, "-m") && !contains(args, "--squash") { // (it was once quietly ignored)
		fmt.Fprintln(os.Stderr, "kempt sync -m names the one commit --squash folds your work into, so it needs --squash: kempt sync --squash -m \"...\". Nothing was done.")
		exit(2)
	}
	for _, note := range recoverInterrupted(r) {
		fmt.Fprintln(os.Stderr, note)
	}
	// git names files from the top of the worktree; what sync tells the agent is from where it stands.
	here := realPath(".")
	must(os.Chdir(r.top))
	rel := func(f string) string {
		if p, err := filepath.Rel(here, filepath.Join(r.top, f)); err == nil {
			return p
		}
		return f
	}
	cfg, _ := read(filepath.Join(r.common, "config"))
	// Other agents' work lands on local main, so fetching only catches pushes from elsewhere. One
	// fetch every 30 seconds serves every agent on this machine (a fetch from GitHub takes ~0.4 s).
	// A fetch that fails or stalls costs at most 30 s and isn't fatal: sync goes on with what's here.
	stamp := filepath.Join(r.common, "kempt-fetched")
	fetch := regexp.MustCompile(`(?m)^\s*\[remote\s`).MatchString(cfg) && nowMs()-mtimeMs(stamp) > 30e3
	p := startProgress("sync", "fetching from the remote")
	defer p.end()
	fetched := make(chan bool, 1)
	if fetch {
		go func() { // at the same time as the status check
			_, err := gitNetOnce(30*time.Second, []string{"fetch", "-q"})
			fetched <- err == nil
		}()
	} else {
		fetched <- false
	}
	if exists(filepath.Join(r.gitDir, "rebase-merge")) || exists(filepath.Join(r.gitDir, "rebase-apply")) {
		// (kempt once answered "already up to date" here: mid-rebase, HEAD sits on top of main)
		die("a rebase is in progress in this folder, so there is nothing to sync yet. If you were fixing a conflict: finish the edit, git add the file, then git -c core.editor=true rebase --continue. To drop it and go back to how your branch was: git rebase --abort. Then run kempt sync again.")
	}
	status, err := gitIn("", []string{"status", "--porcelain", "-z", "--untracked-files=no"}, nil)
	if err != nil {
		die("git status failed here")
	}
	if <-fetched {
		_ = os.WriteFile(stamp, nil, 0o644)
	}
	if status != "" {
		var fs []string
		ents := names(status)
		for k := 0; k < len(ents); k++ {
			if l := ents[k]; len(l) > 3 {
				fs = append(fs, l[3:])
				if l[0] == 'R' || l[0] == 'C' {
					k++ // the name it had before comes next
				}
			}
		}
		more := ""
		if len(fs) > 3 {
			fs, more = fs[:3], " and "+itoa(len(fs)-3)+" more"
		}
		die("kempt sync needs your changes committed first (" + strings.Join(fs, ", ") + more + "). " +
			"A normal commit is fine: git add -A && git commit -m \"what you changed\". Then run kempt sync again.")
	}
	up := upstream(r.common)
	if contains(args, "--squash") { // one commit to rebase: conflicts get resolved once, not once per commit
		fold(up, flagValue(args, "-m"))
	}
	before := headOf(r.gitDir, r.common).sha
	upSha := tip(r.common, up)
	if before == upSha || isAncestor(r.common, upSha, before) {
		out(obj("ok", true, "onTopOf", up, "note", "already up to date"))
		return
	}
	base, shared := TryGit("merge-base", "HEAD", up)
	if !shared {
		die(noSharedHistory(r.common, up))
	}
	if why := newFileClash(r.top, base, upSha, "land"); why != "" {
		die("kempt sync didn't move your branch: " + why)
	}
	p.at("putting your commits on top of " + up)
	res, ok, why := tryRebase(up, before, base, p)
	if ok {
		out(res)
		return
	}
	if why != "" && !exists(filepath.Join(r.gitDir, "rebase-merge")) && !exists(filepath.Join(r.gitDir, "rebase-apply")) {
		out(obj("ok", false, "why", "git refused to start the rebase, so nothing changed: "+gitReason(why), "next", rebaseRefusedNext(why, rel)))
		exit(1)
	}
	p.at("finding what each side was doing")
	// Stuck. Lead with what to do; then each conflict, next to the main commit it collides with.
	fn := jsre(`^\s*(?:(?:async|static|private|public|protected|get|set)\s+)*(?:function\s+)?([\w$#]+)\s*\(`)
	kw := jsre(`^\s*(if|for|while|switch|catch|return)\b`)
	mine, _ := TryGit("log", "-1", "--format=%h %s", "REBASE_HEAD")
	u, _ := TryGit("diff", "--name-only", "-z", "--diff-filter=U")
	files := names(u)
	conflicts := []J{}
	for _, f := range files {
		b, _ := os.ReadFile(f) // (from the top: sync moved there)
		upText, _ := TryGit("show", upSha+":"+f)
		ls := strings.Split(string(b), "\n")
		near := ""
		for i := 0; i < len(ls); i++ {
			if m := match(fn, ls[i]); m != nil && !kw.MatchString(ls[i]) {
				near = m[1]
			}
			if !strings.HasPrefix(ls[i], "<<<<<<<") {
				continue
			}
			at := i + 1
			var ours []string // main's side of the block
			for i++; i < len(ls) && !strings.HasPrefix(ls[i], "=======") && !strings.HasPrefix(ls[i], "|||||||"); i++ {
				ours = append(ours, ls[i])
			}
			c := rel(f) + " line " + itoa(at)
			if near != "" {
				c += ", in " + near
			}
			if who := blameOn(f, upText, strings.Join(ours, "\n"), at, base, upSha); who != "" {
				c += ": main has " + who
			}
			conflicts = append(conflicts, c)
		}
	}
	if len(files) == 0 { // not a conflict: the rebase stopped for another reason, or kempt's check after it failed
		next := "run git status to see why the rebase stopped; to give up: git rebase --abort"
		if !exists(filepath.Join(r.gitDir, "rebase-merge")) && !exists(filepath.Join(r.gitDir, "rebase-apply")) {
			next = "your commits are on top of " + up + ", but kempt's check afterwards failed; kempt land checks again before main moves"
		}
		out(obj("ok", false, "next", next))
		exit(1)
	}
	shown := make([]string, len(files))
	quoted := make([]string, len(files))
	for i, f := range files {
		shown[i] = rel(f)
		quoted[i] = shQuote(shown[i])
	}
	next := "edit the marked spots, keeping what both sides wanted, then: git add " + strings.Join(quoted, " ") +
		" && git -c core.editor=true rebase --continue, then kempt sync again. (To give up: git rebase --abort)"
	o := obj("ok", false, "files", shown, "next", next)
	if mine != "" {
		o.Set("yourCommit", mine)
	}
	o.Set("conflicts", conflicts)
	out(o)
	exit(1)
}

// shQuote: a file name as it can be pasted into a shell.
func shQuote(f string) string {
	if strings.ContainsAny(f, " '\"$`\\&;|()<>*?!#~\t\n") {
		return "'" + strings.ReplaceAll(f, "'", `'\''`) + "'"
	}
	return f
}

// rebaseRefusedNext: what to do when git wouldn't start the rebase. The usual reason is a file
// this branch never committed that main now has: git won't overwrite it, and names it.
func rebaseRefusedNext(stderr string, rel func(string) string) string {
	var fs []string
	listing := false
	for _, l := range strings.Split(stderr, "\n") {
		switch {
		case strings.Contains(l, "untracked working tree files would be"):
			listing = true
		case listing && strings.HasPrefix(l, "\t"):
			fs = append(fs, shQuote(rel(strings.TrimPrefix(l, "\t"))))
		default:
			listing = false
		}
	}
	if len(fs) > 0 {
		return "main now has " + strings.Join(fs, ", ") + ", and the same name here is a file you never committed. Move or delete it (or commit it, if it's yours), then kempt sync again."
	}
	return "fix what git names above, then kempt sync again"
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// blameOn: the newest main commit (since `base`) behind the lines `chunk` of file f, found where
// main has that text closest to line `near` (a chunk like "}" occurs all over), as
// `abc1234 "subject"`; or the newest main commit to touch f, if the chunk can't be placed.
func blameOn(f, upText, chunk string, near int, base, upSha string) string {
	var args []string
	a := -1
	for off := 0; chunk != ""; {
		i := strings.Index(upText[off:], chunk)
		if i < 0 {
			break
		}
		l := strings.Count(upText[:off+i], "\n") + 1
		if a < 0 || abs(l-near) < abs(a-near) {
			a = l
		}
		off += i + 1
	}
	if a >= 0 {
		args = []string{"blame", "--porcelain", "-L", itoa(a) + "," + itoa(a+strings.Count(chunk, "\n")), base + ".." + upSha, "--", f}
	}
	if args != nil {
		if s, ok := TryGit(args...); ok {
			sum, when, sha := map[string]string{}, map[string]int{}, ""
			for _, l := range strings.Split(s, "\n") {
				if m := match(jsre(`^([0-9a-f]{40}) \d+ \d+`), l); m != nil {
					sha = m[1]
				} else if strings.HasPrefix(l, "committer-time ") {
					when[sha] = atoiJS(l[15:])
				} else if strings.HasPrefix(l, "summary ") {
					sum[sha] = l[8:]
				} else if l == "boundary" {
					when[sha] = -1 // older than base: not main's new work
				}
			}
			best := ""
			for c, t := range when {
				if t >= 0 && (best == "" || t > when[best]) {
					best = c
				}
			}
			if best != "" {
				return best[:7] + ` "` + sum[best] + `"`
			}
		}
	}
	s, _ := TryGit("log", "-1", "--format=%h \"%s\"", base+".."+upSha, "--", f)
	return s
}

// tryRebase: the rebase and what follows it; ok=false if any of it failed (then: stuck). why is
// what git said when the rebase itself failed ("" when it ran and kempt's check after it failed).
func tryRebase(up, before, base string, p *progress) (res *Obj, ok bool, why string) {
	defer func() {
		if e := recover(); e != nil {
			if _, isExit := e.(exitCode); isExit {
				panic(e)
			}
			ok = false
		}
	}()
	env := append(os.Environ(), "GIT_EDITOR=true")
	g := repo()
	h := headOf(g.gitDir, g.common)
	if h.branch == "" { // on no branch: name the commit, or a stopped sync can't say where it put you back
		h.branch = h.sha[:min(8, len(h.sha))]
	}
	busyStart(g.gitDir, "sync", h.branch) // until the rebase returns: done, or handed to the agent at a conflict
	_, err := gitLong(g.gitDir, []string{"rebase", "--no-autosquash", up}, env)
	busyEnd(g.gitDir)
	if err != nil {
		e := err.(*gitErr)
		return nil, false, e.stderr + e.stdout
	}
	// Exact renames meeting the other side's new code get carried here too, not only at landing.
	note := "rebased onto " + up
	if before == Git("rev-parse", "HEAD") {
		note = "already up to date"
	}
	res = obj("ok", true, "onTopOf", up, "note", note)
	mainTip := Git("rev-parse", up)
	var problems []problem
	if base != mainTip {
		p.at("checking your code and main's still fit together")
		problems = breaksTogether(".", base, before, mainTip)
	}
	var fixes []*fix
	var names, rest []J
	for _, p := range problems {
		if p.fix != nil {
			fixes = append(fixes, p.fix)
			names = append(names, p.fix.from+" → "+p.fix.to)
		} else {
			rest = append(rest, p.detail)
		}
	}
	if len(fixes) > 0 && carryRenames(".", base, mainTip, fixes) > 0 {
		// kempt's own mechanical commit, like its others: the repo's pre-commit hook is for the
		// agent's work, and one that refused here left the edits behind with sync saying ok.
		if _, err := gitIn("", []string{"commit", "-q", "--no-verify", "-am", "kempt: carry renames into new code (" + joinJ(names) + ")"}, nil); err == nil {
			res.Set("carried", names)
		} else {
			Git("reset", "-q", "--hard") // only kempt's edits: sync starts with nothing uncommitted
			rest = append(rest, "main renamed "+joinJ(names)+" and your new code still uses the old name; kempt couldn't commit the rename here ("+gitReason(err.(*gitErr).stderr)+"), so it put the files back as they were")
		}
	}
	if len(rest) > 0 {
		res.Set("heads_up", rest)
		res.Set("next", "fix these before landing (kempt land will refuse them otherwise)")
	}
	return res, true, ""
}
func joinJ(a []J) string {
	var s []string
	for _, x := range a {
		s = append(s, x.(string))
	}
	return strings.Join(s, ", ")
}

// ---------- commit: never leave behind changes a hook made ----------
func commit(args []string) {
	for _, note := range recoverInterrupted(repo()) {
		fmt.Fprintln(os.Stderr, note)
	}
	i := indexOf(args, "-m")
	if i < 0 || i+1 >= len(args) || args[i+1] == "" {
		die(`usage: kempt commit -m "message" [files...]`)
	}
	msg := args[i+1]
	var fs []string
	for k, a := range args {
		if k != i && k != i+1 {
			fs = append(fs, a)
		}
	}
	if len(fs) > 0 {
		Git(append([]string{"add", "--"}, fs...)...)
	} else {
		Git("add", "-A")
	}
	staged := names(Git("diff", "--cached", "--name-only", "-z"))
	if len(staged) == 0 {
		out(obj("ok", true, "note", "nothing to commit"))
		return
	}
	if _, err := gitIn("", []string{"commit", "-q", "-m", msg}, nil); err != nil {
		e := err.(*gitErr)
		o := e.stderr
		if o == "" {
			o = e.stdout
		}
		out(obj("ok", false, "why", "a pre-commit check refused the commit", "output", jsTail(o, 2000)))
		exit(1)
	}
	// A hook that reformats files changes them after they were staged: the commit has the old version.
	var left []string
	for _, f := range names(Git("diff", "--name-only", "-z")) {
		if contains(staged, f) {
			left = append(left, f)
		}
	}
	if len(left) > 0 {
		// git names them from the top of the worktree, whatever folder the agent is in.
		Git(append([]string{"--literal-pathspecs", "-C", repo().top, "add", "--"}, left...)...)
		Git("commit", "-q", "--amend", "--no-edit", "--no-verify")
	}
	o := obj("ok", true, "commit", Git("rev-parse", "--short", "HEAD"), "files", len(staged))
	if len(left) > 0 {
		o.Set("fixed", "a commit hook changed "+strings.Join(left, ", ")+" after staging; those changes are now in the commit too")
	}
	out(o)
}

// ---------- hook: warn an agent *before* it edits a function another agent is changing ----------
type pieceSpan struct {
	key  string
	s, e int // byte range in the file
	kids bool
}

// pieceSpans: where each named piece sits in the file, children before their parent.
func pieceSpans(file, text string) []pieceSpan {
	ps := splitAny(file, text)
	if ps == nil {
		return nil
	}
	p0 := 0
	var out []pieceSpan
	var walk func(list []*piece, pre string)
	walk = func(list []*piece, pre string) {
		for _, p := range list {
			s := p0
			if p.kids != nil {
				p0 += len(p.head)
				walk(p.kids, short(p.key)+".")
				p0 += len(p.tail)
			} else {
				p0 += len(p.text)
			}
			out = append(out, pieceSpan{short(pre + p.key), s, p0, p.kids != nil})
		}
	}
	walk(ps, "")
	return out
}

// piecesAt: which pieces (from pieceSpans) the texts `needles`, about to be edited, sit in:
// every place each occurs (an edit of text that isn't unique replaces it everywhere, or fails).
// A needle not in the text (a MultiEdit's later edit of an earlier one's result) is skipped.
func piecesAt(sp []pieceSpan, text string, needles []string) ([]string, bool) {
	if sp == nil {
		return nil, false
	}
	found, seen := []string{}, false
	for _, needle := range needles {
		for from := 0; needle != "" && from <= len(text); {
			k := strings.Index(text[from:], needle)
			if k < 0 {
				break
			}
			pos := from + k
			from = pos + len(needle)
			seen = true
			n := 0 // a class's own piece counts only when the edit is in none of the pieces before it
			for _, x := range sp {
				if (!x.kids && pos < x.e && pos+len(needle) > x.s) || (x.kids && n == 0 && pos >= x.s && pos < x.e) {
					n++
					if !contains(found, x.key) {
						found = append(found, x.key)
					}
				}
			}
		}
	}
	return found, seen
}

// relIn: file's path in the worktree at top, links followed (an edit through a link changes the
// file it points to; git keeps only the link's text), or false if it lies outside.
func relIn(top, file string) (string, bool) {
	dir := realPath(filepath.Dir(file)) // the same spelling of the path as top (/tmp vs /private/tmp)
	full := filepath.Join(dir, filepath.Base(file))
	if st, err := os.Lstat(full); err == nil && st.Mode()&os.ModeSymlink != 0 {
		full = realPath(full)
	}
	if !strings.HasPrefix(full, top+"/") {
		return "", false
	}
	return full[len(top)+1:], true
}

func hook() {
	defer func() { recover() }() // a broken hook must never block an edit
	var input struct {
		Cwd       string `json:"cwd"`
		ToolInput struct {
			Command   string  `json:"command"`
			FilePath  string  `json:"file_path"`
			OldString *string `json:"old_string"`
			Edits     []struct {
				OldString *string `json:"old_string"`
			} `json:"edits"`
		} `json:"tool_input"`
	}
	data, _ := io.ReadAll(os.Stdin)
	if json.Unmarshal(data, &input) != nil {
		return
	}
	say := func(notes []string) { // tell the agent, without blocking anything
		if len(notes) > 0 {
			out(obj("hookSpecificOutput", obj("hookEventName", "PreToolUse", "additionalContext", strings.Join(notes, "\n"))))
		}
	}
	if cmd := input.ToolInput.Command; cmd != "" { // a shell command
		if strings.Contains(cmd, "--soft") {
			if why := softResetDenial(cmd, input.Cwd); why != "" {
				out(obj("hookSpecificOutput", obj("hookEventName", "PreToolUse", "permissionDecision", "deny", "permissionDecisionReason", why)))
				return
			}
		}
		if r := repoOf(input.Cwd); r != nil && kemptOn(r.common) { // (off means off: no recovery, no notes)
			say(append(recoverInterrupted(r), inboxTake(r.gitDir)...))
		}
		return
	}
	file := input.ToolInput.FilePath
	if file == "" {
		return
	}
	r := repoOf(filepath.Dir(file))
	if r == nil || !kemptOn(r.common) {
		return // not a repo, or kempt is off for it: say nothing
	}
	inbox := append(recoverInterrupted(r), inboxTake(r.gitDir)...) // before an edit lands on no branch
	defer func() { say(inbox) }()
	if findMain(r.common) == "" {
		return // never get in the way
	}
	must(os.Chdir(r.top))
	rel, in := relIn(r.top, file)
	if !in {
		return // outside this worktree: not a file git has here
	}
	up := upstream(r.common)
	cur, err := os.ReadFile(file)
	var olds []string // the texts about to be edited: an Edit's, or every one of a MultiEdit's
	if o := input.ToolInput.OldString; o != nil && *o != "" {
		olds = append(olds, *o)
	}
	for _, e := range input.ToolInput.Edits {
		if e.OldString != nil && *e.OldString != "" {
			olds = append(olds, *e.OldString)
		}
	}
	var spans []pieceSpan // where each piece of my copy is: split once, only if another agent changed this file
	spansOf := sync.OnceValue(func() []pieceSpan {
		if err == nil && splittable().MatchString(rel) {
			spans = pieceSpans(rel, string(cur))
		}
		return spans
	})
	if len(olds) > 0 {
		go func() { // split my copy while theirWork looks at the others' (it is needed whenever they changed this file)
			defer func() { _ = recover() }() // a panic here would exit 2 and block the edit; the next call re-panics where hook recovers
			spansOf()
		}()
	}
	var mine []string
	hasMine, done := false, false
	mineOf := func() []string {
		if !done && len(olds) > 0 {
			mine, hasMine = piecesAt(spansOf(), string(cur), olds) // Write = whole file
		}
		done = true
		return mine
	}
	others, _ := theirWork(r, up, []string{rel}, mineOf)
	if len(others) > 0 {
		mineOf()
	}
	type hit struct {
		o     other
		clash []string
	}
	var hits []hit
	for _, o := range others {
		theirs := o.files.m[rel]
		clash := theirs
		if hasMine {
			clash = nil
			for _, p := range mine {
				if contains(theirs, p) {
					clash = append(clash, p)
				}
			}
		}
		if len(clash) > 5 {
			clash = clash[:5]
		}
		if len(clash) > 0 {
			hits = append(hits, hit{o, clash})
		}
	}
	if len(hits) == 0 {
		return
	}
	// Five agents say it; more is noise.
	more := 0
	if len(hits) > 5 {
		hits, more = hits[:5], len(hits)-5
	}
	// Where each agent's change stands (still being typed, committed, or landed), remembered by
	// their commit and their copy's contents. Only what's new asks git: main's and each branch's
	// version in one call, and the latest commit message beside it.
	memo, upSha := openMemo(r.common), tip(r.common, up)
	type state struct {
		Is   string // "editing", "committed" or "landed"
		Subj string // the commit's message, when committed
		Main string // git's id for main's text of the piece, when landed
	}
	stKey := func(h hit, k string) string {
		return "st|" + rel + "|" + upSha + "|" + h.o.head + "|" + h.o.ids[rel] + "|" + k
	}
	states := make([][]state, len(hits))
	var miss []int
	for i, h := range hits {
		states[i] = make([]state, len(h.clash))
		for j, k := range h.clash {
			v, ok := memo.get(stKey(h, k))
			if !ok || json.Unmarshal(v, &states[i][j]) != nil {
				miss = append(miss, i)
				break
			}
		}
	}
	if len(miss) > 0 {
		specs := []string{up + ":" + rel}
		var calls [][]string
		for _, i := range miss {
			specs = append(specs, hits[i].o.head+":"+rel)
			calls = append(calls, []string{"log", "-1", "--format=%s", upSha + ".." + hits[i].o.head, "--", rel})
		}
		var vers []res
		shown := background(func() { vers = show(r.top, specs) })
		subj := gitAll("", calls)
		shown()
		if !vers[0].ok { // not on main: maybe a local file git doesn't track (like .claude/launch.json)
			if _, ignored := TryGit("check-ignore", "-q", rel); ignored {
				return // every copy differs, and that's fine
			}
		}
		textOf := func(t string, ok bool, k string) (string, bool) { // piece k ("(whole file)" etc.: all of it)
			if !ok || strings.HasPrefix(k, "(") {
				return t, ok
			}
			n := namedPieces(rel, t, true)
			if n == nil {
				return "", false
			}
			x, has := n.m[k]
			return jsTrimEnd(x), has
		}
		copies := make([]string, len(miss))
		copyOk := make([]bool, len(miss))
		each(len(miss)*2+1, func(n int) { // read and split every version on every core
			switch {
			case n == len(miss)*2:
				namedPieces(rel, vers[0].out, vers[0].ok)
			case n%2 == 0:
				b, rerr := os.ReadFile(filepath.Join(hits[miss[n/2]].o.top, rel))
				copies[n/2], copyOk[n/2] = asGitSees(string(b), vers[0].out), rerr == nil
				namedPieces(rel, copies[n/2], copyOk[n/2])
			default:
				namedPieces(rel, vers[n/2+1].out, vers[n/2+1].ok)
			}
		})
		for m, i := range miss {
			for j, k := range hits[i].clash {
				theirs, tok := textOf(copies[m], copyOk[m], k)
				onMain, mok := textOf(vers[0].out, vers[0].ok, k)
				atHead, hok := textOf(vers[m+1].out, vers[m+1].ok, k)
				st := state{Is: "editing"}
				switch {
				case tok && mok && theirs == onMain:
					st = state{Is: "landed", Main: blobId([]byte(onMain))}
				case tok && hok && theirs == atHead:
					st = state{Is: "committed", Subj: subj[m].out}
				}
				states[i][j] = st
				memo.set(stKey(hits[i], k), st)
			}
		}
		memo.save()
	}
	where := map[string]string{} // piece -> "lines a–b" in my copy
	for _, x := range spansOf() {
		if _, seen := where[x.key]; !seen && x.e > x.s {
			a, b := strings.Count(string(cur[:x.s]), "\n")+1, strings.Count(string(cur[:x.e-1]), "\n")+1
			where[x.key] = "line " + itoa(a)
			if b > a {
				where[x.key] = "lines " + itoa(a) + "–" + itoa(b)
			}
		}
	}
	var notes []string
	for i, h := range hits {
		who := h.o.branch
		if who == "" {
			who = filepath.Base(h.o.top)
		}
		for j, k := range h.clash {
			name := k
			if l := where[k]; l != "" {
				name += " (" + l + ")"
			}
			st, say := states[i][j], "is editing it now (not committed yet)"
			switch st.Is {
			case "landed":
				mineNow := string(cur)
				if !strings.HasPrefix(k, "(") {
					n := namedPieces(rel, mineNow, err == nil)
					if n == nil {
						continue // my copy can't be split right now (mid-edit): can't tell, so don't nag
					}
					mineNow = jsTrimEnd(n.m[k])
				}
				if err == nil && (blobId([]byte(mineNow)) == st.Main || blobId([]byte(asGitSees(mineNow, ""))) == st.Main) {
					continue // landed, and I have it already (CRLF line ends or not)
				}
				say = "already landed it on main: run kempt sync to get it before you edit"
			case "committed":
				say = "has it committed, not landed yet"
				if st.Subj != "" {
					say = "has it committed (\"" + st.Subj + "\"), not landed yet"
				}
			}
			notes = append(notes, "- "+name+": "+who+" "+say+".")
		}
	}
	if more > 0 { // said even when the five shown were all settled: the rest weren't looked at

		notes = append(notes, "- and "+itoa(more)+" more agents are changing this file.")
	}
	if len(notes) == 0 {
		return
	}
	inbox = append(inbox, "kempt: another agent is changing the same part of "+rel+".\n"+strings.Join(notes, "\n")+"\n"+
		"Different functions merge cleanly; the same lines will clash. If you can, change something else, keep it small, and land soon (kempt land).")
}

// ---------- checks: pass, or at least add no new errors ----------
// runCmdEnv: "" and ok=true when the command passes; its output when it fails. env nil = kempt's.
func runCmdEnv(check string, env []string) (string, bool) {
	cmd := checkCmd(check, env)
	cmd.Dir = repo().top // where `npm test` and `make` work, whichever folder kempt was run from
	var o, e strings.Builder
	cmd.Stdout, cmd.Stderr = &o, &e
	// A check that leaves something running in the background (`server & npm test`, a watcher)
	// holds the output pipe open after it ends, and Wait waited for it: up to the 30-minute limit,
	// then a pass reported as "timed out". Now the output stops a second after the check ends,
	// and whatever it left running in its group is ended with it.
	cmd.WaitDelay = time.Second
	done := make(chan error, 1)
	gate()
	if err := cmd.Start(); err != nil {
		return "exited with code -1", false
	}
	checkStarted(cmd)
	inflight.Add(1)
	defer traced("check", check)()
	go func() {
		err := cmd.Wait()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // what it left behind
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil // it passed; only its leftovers held the output open
		}
		done <- err
	}()
	select {
	case err := <-done:
		inflight.Add(-1)
		checkEnded(cmd)
		gate() // stopped mid-check: the check was killed, which says nothing about the change
		if err == nil {
			return "", true
		}
		s := o.String() + e.String()
		if s == "" {
			code := -1
			if x, ok := err.(*exec.ExitError); ok {
				code = x.ExitCode()
			}
			s = "exited with code " + itoa(code)
		}
		return s, false
	case <-time.After(30 * time.Minute):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done // (the output is read only once nothing writes it)
		inflight.Add(-1)
		checkEnded(cmd)
		return o.String() + e.String() + "timed out", false
	}
}

var (
	tscErr  = sync.OnceValue(func() *regexp.Regexp { return jsre(`^(.+?)\(\d+,\d+\): (error \w+: .*)$`) })
	tscErr2 = sync.OnceValue(func() *regexp.Regexp { return jsre(`^(.+?):\d+:\d+ - (error \w+: .*)$`) })
)

func errorsOf(s string) *omap[int] {
	m := newOmap[int]()
	for _, l := range strings.Split(s, "\n") {
		x := match(tscErr(), l)
		if x == nil {
			x = match(tscErr2(), l)
		}
		if x != nil {
			k := x[1] + " " + x[2]
			m.set(k, m.m[k]+1)
		}
	}
	return m
}

// newErrors: the errors in `after` that `before` didn't have; ok=false when they can't be compared.
func newErrors(before, after string) ([]string, bool) {
	b, a := errorsOf(before), errorsOf(after)
	if len(a.keys) == 0 || len(b.keys) == 0 {
		return nil, false
	}
	out := []string{}
	for _, k := range a.keys {
		if a.m[k] > b.m[k] {
			out = append(out, k)
		}
	}
	return out, true
}

// generated: is this committed file someone else's code or build output, which a rename must
// leave alone? Anything in node_modules; a dist/ or build/ folder only as a package's output (at
// the top, or beside a package.json), so source in src/build/ is still renamed.
var pkgDirs = map[string]bool{}

func generated(p string) bool {
	parts := strings.Split(p, "/")
	for i, d := range parts[:len(parts)-1] {
		if d == "node_modules" {
			return true
		}
		if d != "dist" && d != "build" {
			continue
		}
		dir := strings.Join(parts[:i], "/")
		has, seen := pkgDirs[dir]
		if !seen {
			has = dir == "" || exists(filepath.Join(dir, "package.json"))
			pkgDirs[dir] = has
		}
		if has {
			return true
		}
	}
	return false
}

// ---------- rename: a function, method, class, type or constant, everywhere, safely ----------
func rename(args []string) {
	opt := func(k string) string {
		if i := indexOf(args, k); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	var pos []string
	for i, a := range args {
		if !strings.HasPrefix(a, "--") && !(i > 0 && (args[i-1] == "--in" || args[i-1] == "--file")) {
			pos = append(pos, a)
		}
	}
	if len(pos) < 2 || pos[0] == "" || pos[1] == "" {
		die("usage: kempt rename <old-name> <new-name> [--in Class] [--file path] [--dry-run] [--no-check]")
	}
	from, to := pos[0], pos[1]
	must(os.Chdir(repo().top)) // (read from .git directly, as the other commands do)
	var fs []srcFile
	var paths []string
	for _, p := range names(Git("ls-files", "-z", "*.ts", "*.tsx", "*.js", "*.jsx", "*.mjs", "*.cjs", "*.mts", "*.cts", "*.go", "*.py", "*.pyi", "*.rs")) {
		if !generated(p) {
			paths = append(paths, p)
		}
	}
	traceMark("listed")
	texts, there := readTexts(paths) // side by side: 800 files one after another took 15 ms
	traceMark("read")
	for i, p := range paths {
		if there[i] {
			fs = append(fs, srcFile{p, texts[i]})
		}
	}
	plan, found := planRenameLang(fs, from, to, opt("--in"), opt("--file"))
	if !found {
		var js []srcFile
		for _, f := range fs {
			if langOf(f.path) == nil {
				js = append(js, f)
			}
		}
		plan = planRename(js, from, to, opt("--in"), opt("--file"))
	}
	traceMark("planned")
	if plan.refused != "" {
		out(obj("ok", false, "refused", plan.refused))
		exit(1)
	}
	summary := obj("renamed", plan.what, "to", to, "changes", plan.changes, "files", plan.files)
	if plan.skipped != "" {
		summary.Set("leftAlone", plan.skipped)
	}
	withOk := func(extra ...any) *Obj {
		o := obj(extra...)
		for _, k := range summary.Keys() {
			o.Set(k, summary.vals[k])
		}
		return o
	}
	if contains(args, "--dry-run") {
		out(withOk("ok", true, "dryRun", true))
		return
	}
	checkCmd := func() string {
		if contains(args, "--no-check") {
			return ""
		}
		if c, ok := TryGit("config", "kempt.check"); ok && c != "" {
			return c
		}
		return renameCheck()
	}
	if plan.needsCheck && checkCmd() == "" {
		out(obj("ok", false, "refused", from+` has look-alikes, so kempt needs a type check to sort them out, and this project has none set (git config kempt.check "npx tsc --noEmit")`))
		exit(1)
	}
	before := map[string]string{}
	var order []string
	for _, f := range fs {
		before[f.path] = f.text
		order = append(order, f.path)
	}
	// Stopped part-way (Ctrl-C, a kill): every file goes back as it was before the rename. The
	// lock keeps a write on this goroutine from landing after the files are put back.
	var wmu sync.Mutex
	stoppedHere := false
	write := func(p, t string) {
		wmu.Lock()
		defer wmu.Unlock()
		if !stoppedHere {
			must(os.WriteFile(p, []byte(t), 0o644))
		}
	}
	readS := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	onStop = func() string {
		wmu.Lock()
		defer wmu.Unlock()
		stoppedHere = true
		for _, p := range order {
			if readS(p) != before[p] {
				_ = os.WriteFile(p, []byte(before[p]), 0o644)
			}
		}
		return "kempt: stopped before the rename finished; every file is back as it was."
	}
	for _, p := range order {
		if t, ok := plan.texts[p]; ok && t != before[p] {
			write(p, t)
		}
	}
	check := checkCmd()
	if check == "" {
		summary.Set("check", `none run (set one: git config kempt.check "npm test")`)
		out(withOk("ok", true))
		return
	}
	// Only the check's first step (usually the type check): the rest run once, for everyone, when
	// this lands, so a rename doesn't run a slow test suite of its own.
	steps := checkSteps(check)
	later := ""
	if len(steps) > 1 {
		later = " (the other " + itoa(len(steps)-1) + " steps run when you land)"
		if len(steps) == 2 {
			later = " (the other step runs when you land)"
		}
	}
	check = steps[0].cmd
	baseline, haveBaseline := "", false // the project's errors before the rename, fetched only if the check fails
	run := func() string {              // "" = passed
		o, ok := steps[0].run()
		if ok {
			return ""
		}
		if !haveBaseline { // put the files back, run the check, then re-apply the rename
			now := map[string]string{}
			for _, p := range order {
				now[p] = readS(p)
			}
			for _, p := range order {
				if now[p] != before[p] {
					write(p, before[p])
				}
			}
			baseline, _ = steps[0].run()
			haveBaseline = true
			for _, p := range order {
				if now[p] != before[p] {
					write(p, now[p])
				}
			}
		}
		if baseline == "" {
			return o // it passed before, so any failure is new
		}
		fresh, ok := newErrors(baseline, o)
		if !ok {
			return o
		}
		if len(fresh) == 0 {
			return ""
		}
		var keep []string
		for _, l := range strings.Split(o, "\n") {
			if x := match(tscErr(), l); x != nil && contains(fresh, x[1]+" "+x[2]) {
				keep = append(keep, l)
			}
		}
		return strings.Join(keep, "\n")
	}
	failed, guided := run(), 0
	// Let the type checker point at what the text alone couldn't tell: an error naming the new
	// name at a spot kempt changed is undone; an error naming the old name is renamed. Then again.
	errRe := regexp.MustCompile(`(?m)^([^\t\n\v\f\r (][^(\n]*)\((\d+),(\d+)\): error TS\d+: ([^\n\r]*)$`)
	// Go's compiler, the same way: "x.go:12:7: v.new undefined (type T has no field or method new)"
	// and Rust's: "error[E0599]: no method named `new` found …\n  --> src/x.rs:12:7"
	rustErrRe := regexp.MustCompile("(?m)^error\\[E\\d+\\]: ([^\\n]*)\\n\\s*--> ([^:\\n]+\\.rs):(\\d+):(\\d+)")
	goErrRe := regexp.MustCompile(`(?m)^(?:vet: )?([^\s:][^:\n]*\.go):(\d+):(\d+): ([^\n]*(?:undefined|has no field or method)[^\n]*)$`)
	for round := 0; failed != "" && round < 4; round++ {
		acted := 0
		ms := errRe.FindAllStringSubmatch(failed, -1)
		for _, m := range goErrRe.FindAllStringSubmatch(failed, -1) {
			ms = append(ms, append(m, "go"))
		}
		for _, m := range rustErrRe.FindAllStringSubmatch(failed, -1) { // file, line, column, message
			ms = append(ms, []string{m[0], m[2], m[3], m[4], m[1], "rust"})
		}
		for _, m := range ms {
			file, ln, col, msg := m[1], atoiJS(m[2]), atoiJS(m[3]), m[4]
			isGo := len(m) > 5
			if !exists(file) {
				continue
			}
			text := readS(file)
			ls := strings.Split(text, "\n")
			if ln > len(ls) {
				continue
			}
			pos := 0
			for _, l := range ls[:max(0, ln-1)] {
				pos += len(l) + 1
			}
			if isGo && m[5] == "rust" { // Rust counts characters
				l := ls[max(0, ln-1)]
				k := 0
				for i := range l {
					if k == col-1 {
						pos += i
						break
					}
					k++
				}
			} else if isGo {
				pos += col - 1 // Go counts bytes
			} else {
				pos += utf16Offset(ls[max(0, ln-1)], col-1)
			}
			for _, nm := range [][2]string{{to, from}, {from, to}} {
				name, otherN := nm[0], nm[1]
				named := strings.Contains(msg, "'"+name+"'") || isGo && hasWord(msg, name)
				if pos < 0 || pos+len(name) > len(text) || text[pos:pos+len(name)] != name || wordAt(text, pos+len(name)) || !named {
					continue
				}
				write(file, text[:pos]+otherN+text[pos+len(name):])
				acted++
				break
			}
		}
		if acted == 0 {
			break
		}
		guided += acted
		failed = run()
	}
	if failed != "" { // all or nothing: put every file back
		for _, p := range order {
			if readS(p) != before[p] {
				write(p, before[p])
			}
		}
		out(obj("ok", false, "why", "the checks failed after renaming, so nothing was changed", "check", check, "output", jsTail(failed, 2000), "plan", summary))
		exit(1)
	}
	if baseline != "" {
		summary.Set("check", "no new errors: "+check+" (it already failed before)"+later)
	} else {
		summary.Set("check", "passed: "+check+later)
	}
	if guided > 0 {
		summary.Set("fixedWithChecks", itoa(guided)+" spots adjusted where the type checker showed kempt was wrong")
	}
	out(withOk("ok", true))
}
func atoiJS(s string) int { n, _ := strconv.Atoi(s); return n }

// utf16Offset: the byte offset in line of the n-th UTF-16 unit (type checkers count columns that way).
func utf16Offset(line string, n int) int {
	u := 0
	for i, r := range line {
		if u >= n {
			return i
		}
		if r >= 0x10000 {
			u += 2
		} else {
			u++
		}
	}
	return len(line) + (n - u)
}

// ---------- land: checked, onto main, in batches ----------
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// paused: the process is stopped (SIGSTOP, as a memory manager or a debugger does), not working.
func paused(pid int) bool {
	o, err := exec.Command("ps", "-o", "state=", "-p", itoa(pid)).Output()
	return err == nil && strings.HasPrefix(strings.TrimSpace(string(o)), "T")
}

// The landing lock: a lock the operating system holds for the process (flock) and gives back the
// moment the process ends, however it ends. It used to be a file holding a process id, removed
// by whoever noticed its owner had died; two waiters could both notice, the second removing the
// first's fresh lock, and both lead (seen in bench/kill.mjs: git refused the second move of main,
// so nothing broke, but an agent got a raw git error). The file stays; what it says (who, since
// when) is only for telling waiting agents whose landing they are behind.
var lockFd *os.File

// lock: true, or what the holder wrote about itself.
func lock(file, who string) (bool, *Obj) {
	fh, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o644)
	must(err)
	if syscall.Flock(int(fh.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		fh.Close()
		if held := qparse(read(file)); held != nil {
			return false, held
		}
		return false, NewObj()
	}
	_ = fh.Truncate(0)
	_, _ = fh.WriteAt([]byte(stringify(obj("pid", os.Getpid(), "who", who, "at", time.Now().UTC().Format("2006-01-02T15:04:05.000Z")), "")), 0)
	lockFd = fh
	return true, nil
}

// landingHere: one `kempt land` per folder at a time, held until kempt exits. A second one here
// took the first's queue entry for its own (a bare "not landed"), or found the folder off its
// branch while the first was stacking in it. false, and the other's process id, if one runs.
var hereFd *os.File

func landingHere(gitDir string) (int, bool) {
	f := filepath.Join(gitDir, "kempt-land-here.lock")
	fh, err := os.OpenFile(f, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return 0, true // can't tell: go on as before
	}
	if syscall.Flock(int(fh.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		fh.Close()
		s, _ := read(f)
		pid, _ := strconv.Atoi(strings.TrimSpace(s))
		return pid, false
	}
	_ = fh.Truncate(0)
	_, _ = fh.WriteAt([]byte(itoa(os.Getpid())), 0)
	hereFd = fh
	return 0, true
}

func unlockLanding() {
	if lockFd != nil {
		_ = lockFd.Truncate(0)
		lockFd.Close() // closing gives the lock back
		lockFd = nil
	}
}

// Landing in batches (like a merge queue, but local): every agent that runs `kempt land` joins a
// queue. Whoever gets the lock lands everyone waiting at once: stack each branch on main in turn
// (code-aware merge, breaks-together check, rename carry), run the checks once, move main once.
// If the batch fails its checks, it falls back to one at a time so one bad change can't block
// the rest.
var qd string

func qdir() string {
	if qd == "" {
		qd = filepath.Join(repo().common, "kempt-queue")
	}
	return qd
}

// qfile: one file per branch, and never one for two. Anything but lowercase letters, digits and
// ._- is written as %XX, capitals too: feat/a and feat_a used to share a file (each '_'), and
// Fix and fix do on a Mac's disk, so one agent got the other's result.
func qfile(b string) string {
	var s strings.Builder
	for _, c := range []byte(b) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			s.WriteByte(c)
		} else {
			fmt.Fprintf(&s, "%%%02X", c)
		}
	}
	return filepath.Join(qdir(), s.String()+".json")
}
func qparse(s string, ok bool) *Obj {
	if !ok {
		return nil
	}
	v, ok := parseJSON(s)
	if !ok {
		return nil
	}
	o, _ := v.(*Obj)
	return o
}
func qread(b string) *Obj {
	if e := qparse(read(qfile(b))); e != nil && str(e, "branch") == b { // (only ever my own entry)
		return e
	}
	return nil
}
func qwrite(e *Obj) {
	_ = os.MkdirAll(qdir(), 0o755)
	f := qfile(e.vals["branch"].(string))
	t := f + "." + itoa(os.Getpid())
	must(os.WriteFile(t, []byte(stringify(e, "")), 0o644))
	must(os.Rename(t, f))
}

// qsweep: drop what dead kempt processes left in the queue (a killed landing can't tidy up).
func qsweep() {
	ents, _ := os.ReadDir(qdir())
	for _, e := range ents {
		f := filepath.Join(qdir(), e.Name())
		if i := strings.LastIndex(e.Name(), ".json."); i >= 0 { // a half-written entry: named for its writer
			if pid, err := strconv.Atoi(e.Name()[i+6:]); err == nil && !alive(pid) {
				_ = os.Remove(f)
			}
			continue
		}
		if o := qparse(read(f)); o != nil && num(o, "pid") != 0 && !alive(int(num(o, "pid"))) {
			_ = os.Remove(f)
		}
	}
}
func qall() []*Obj {
	ents, err := os.ReadDir(qdir())
	if err != nil {
		return nil
	}
	var out []*Obj
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			if o := qparse(read(filepath.Join(qdir(), e.Name()))); o != nil {
				out = append(out, o)
			}
		}
	}
	return out
}
func (o *Obj) copyWith(kv ...any) *Obj {
	c := NewObj()
	for _, k := range o.keys {
		c.Set(k, o.vals[k])
	}
	for i := 0; i+1 < len(kv); i += 2 {
		c.Set(kv[i].(string), kv[i+1])
	}
	return c
}
func (o *Obj) Del(k string) {
	if _, ok := o.vals[k]; !ok {
		return
	}
	delete(o.vals, k)
	for i, x := range o.keys {
		if x == k {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			return
		}
	}
}
func str(o *Obj, k string) string  { s, _ := o.vals[k].(string); return s }
func num(o *Obj, k string) float64 { f, _ := o.vals[k].(float64); return f }

func land(args []string) {
	traceMark("land")
	if contains(args, "-m") && !contains(args, "--squash") { // (it was quietly ignored)
		fmt.Fprintln(os.Stderr, "kempt land -m names the one commit --squash folds your work into, so it needs --squash: kempt land --squash -m \"...\". Nothing was done.")
		exit(2)
	}
	r := repo()
	if pid, ok := landingHere(r.gitDir); !ok {
		who := ""
		if pid != 0 {
			who = " (process " + itoa(pid) + ")"
		}
		die("kempt land is already running in this folder" + who + " and is landing this branch; its own output says how that went. Nothing was done here. Wait for it to finish; if your work isn't on main then, run kempt land again")
	}
	for _, note := range recoverInterrupted(r) {
		fmt.Fprintln(os.Stderr, note)
	}
	anyway := contains(args, "--anyway")
	m := mainBranch(r.common)
	h := headOf(r.gitDir, r.common)
	if h.branch == "" {
		die("this folder isn't on a branch (a detached HEAD), so there is nothing to land. If your work is on a branch, git checkout <that branch>, then kempt land")
	}
	if h.branch == m {
		die("land from your own branch, not " + m)
	}
	if _, shared := TryGit("merge-base", h.sha, m); !shared {
		die(noSharedHistory(r.common, m))
	}
	lockFile := filepath.Join(r.common, "kempt-land.lock")
	qsweep()
	busySweep(r.common)
	var hMu sync.Mutex       // h changes after a squash, and onStop runs on the signal's goroutine
	onStop = func() string { // stopped politely: leave this folder, the queue and the lock as if I never ran
		hMu.Lock()
		h := h
		hMu.Unlock()
		if b, ok := busyRead(r.gitDir); ok && b.Pid == os.Getpid() && b.Doing == "land" {
			backOnBranch(r.top, r.gitDir, b.Branch)
		}
		for _, n := range putBack(r.gitDir) {
			fmt.Fprintln(os.Stderr, n)
		}
		as := movedWith(r.common, h.branch, h.sha) // a leader may have landed me already: that isn't undone
		if e := qread(h.branch); e != nil && int(num(e, "pid")) == os.Getpid() {
			if str(e, "status") == "landed" {
				as = str(e, "landedAs")
			}
			_ = os.Remove(qfile(h.branch))
		}
		if s, _ := settled.Load().(string); s != "" { // settle got there first and removed the entry
			as = s
		}
		if as != "" {
			return "kempt: stopped, but your work had already landed on " + m + " (" + as[:min(7, len(as))] + "). Your branch wasn't brought level with " + m + " yet: run kempt sync"
		}
		return ""
	}
	// Say I'm coming before the slower checks, so a leader landing right now waits for me
	// instead of landing without me and running the checks twice.
	qwrite(obj("branch", h.branch, "head", h.sha, "at", float64(time.Now().UnixMilli()), "pid", os.Getpid(), "status", "arriving"))
	if Git("status", "--porcelain", "--untracked-files=no") != "" {
		_ = os.Remove(qfile(h.branch))
		die(`you have uncommitted changes: commit them first (kempt commit -m "...")`)
	}
	if mt := tip(r.common, m); mt != "" {
		if base, ok := TryGit("merge-base", "HEAD", mt); ok {
			if why := newFileClash(r.top, base, mt, "land"); why != "" {
				_ = os.Remove(qfile(h.branch))
				die("not landed: " + why)
			}
		}
	}
	if contains(args, "--squash") {
		// from where the branch left the main it synced onto: after kempt sync onto an origin/main
		// that was ahead, folding from this machine's main swept the other machine's commits into
		// this agent's one
		fold(upstream(r.common), flagValue(args, "-m"))
	}
	if rp := flagValue(args, "--replaces"); rp != "" {
		if mt := tip(r.common, m); mt != "" && isAncestor(r.common, strings.TrimSpace(Git("rev-parse", "HEAD")), mt) {
			// nothing of this branch's own to mark: amending would land main's last commit again
			_ = os.Remove(qfile(h.branch))
			die("not landed: this branch has no commits of its own past " + m + ", so there is nothing to mark as replacing " + rp + ". Commit your work first, then kempt land --replaces " + rp)
		}
		addReplaces(rp)
	}
	nh := headOf(r.gitDir, r.common)
	hMu.Lock()
	h = nh
	hMu.Unlock()
	qwrite(obj("branch", h.branch, "head", h.sha, "at", float64(time.Now().UnixMilli()), "pid", os.Getpid(), "status", "waiting", "anyway", anyway, "top", r.top))
	until := time.Now().Add(time.Hour) // slow checks and a culprit hunt can keep the queue busy a while
	// While waiting, say who holds the queue (after 5 s, then every 30 s): an agent that sees
	// nothing can't tell slow checks from a hang. A holder that something has paused (a memory
	// manager stopped two kempt runs for hours on 3 Dec 2026, and every landing queued behind them)
	// can't finish, and its lock can't safely be taken: after 2 minutes of that, stop and say so.
	said, pausedSince, waitStart := time.Now().Add(5*time.Second), time.Time{}, time.Now()
	var wake *waker
	quick := 0
	defer func() { wake.close() }()
	for { // wait for my turn, unless a leader lands (or refuses) me first
		if e := qread(h.branch); e != nil && str(e, "status") != "waiting" {
			settle(e, m, args)
			return
		}
		got, held := lock(lockFile, h.branch)
		if got {
			traceMark("lock taken")
			break
		}
		if time.Now().After(until) {
			_ = os.Remove(qfile(h.branch))
			die("not landed: the landing queue has been busy for over an hour. Your work is committed and safe on your branch; run kempt land again later")
		}
		if time.Now().After(said) {
			said = time.Now().Add(30 * time.Second)
			pid, who := int(num(held, "pid")), str(held, "who")
			if pid != 0 && paused(pid) {
				if pausedSince.IsZero() {
					pausedSince = time.Now()
					said = time.Now().Add(5 * time.Second) // look again soon: a short pause is normal
				}
				if time.Since(pausedSince) > 2*time.Minute {
					_ = os.Remove(qfile(h.branch))
					die("not landed: the landing queue is held by " + who + "'s landing (process " + itoa(pid) + "), and something on this machine has paused that process, so it can't finish. Your work is committed and safe on your branch. Tell the owner; once that process is resumed or stopped, run kempt land again")
				}
				fmt.Fprintf(os.Stderr, "kempt land: waiting for %s's landing, which is paused (process %d)\n", who, pid)
			} else {
				pausedSince = time.Time{}
				fmt.Fprintf(os.Stderr, "kempt land: waiting for %s's landing to finish\n", who)
			}
		}
		// Wake when my entry changes (a leader landed or refused me) or the lock is let go. Where
		// the system can't say (not Linux), look every 5 ms at first, so a batch's agents hear they
		// landed the moment it happens, and every 50 ms once the queue has been busy a while.
		if wake == nil {
			if wake = newWaker(qdir(), []string{qfile(h.branch)}, lockFile); wake != nil {
				continue // look once more: what changed before it watched isn't news to it
			}
		}
		switch {
		case wake != nil && quick > 0:
			// Just woken: the holder empties the lock file a moment before it lets the lock go,
			// so look again a few times soon rather than sleep through the hand-over.
			quick--
			time.Sleep(2 * time.Millisecond)
		case wake != nil:
			if wake.wait(250 * time.Millisecond) { // and look anyway now and then: a killed holder says nothing
				quick = 10
			}
		case time.Since(waitStart) > 2*time.Second:
			time.Sleep(50 * time.Millisecond)
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	// Hand the lock on before settling: settling may push, and a push can wait on the network for
	// minutes. Main has already moved here, so nobody needs to wait for it.
	held := true
	unlock := func() {
		if held {
			held = false
			unlockLanding()
		}
	}
	defer unlock()
	finishMove(r.common) // if a killed leader moved main without telling its batch, tell them now
	if e := qread(h.branch); e != nil && str(e, "status") != "waiting" {
		unlock()
		settle(e, m, args)
		return
	}
	gather()
	traceMark("gathered")
	// Keep landing whoever is waiting (agents who joined during the last batch too) before
	// handing the lock on. Capped so a busy queue can't hold me forever.
	for stop := time.Now().Add(time.Minute); time.Now().Before(stop); {
		var batch []*Obj
		for _, x := range qall() {
			if str(x, "status") == "waiting" && alive(int(num(x, "pid"))) {
				batch = append(batch, x)
			}
		}
		if len(batch) == 0 {
			break
		}
		sortStable(batch, func(a, b *Obj) bool { return num(a, "at") < num(b, "at") })
		if e := qread(h.branch); e != nil && str(e, "status") != "waiting" {
			// My own landing is settled: a later batch going wrong must not end this run with
			// its error, as if mine had failed. Its agents are still waiting and land themselves.
			if !leadLater(batch, m, h.branch) {
				break
			}
		} else if !leadBatch(batch, m, h.branch) {
			break
		}
	}
	unlock()
	settle(qread(h.branch), m, args)
}

// leadLater: lead a batch after my own landing is settled. false if it stopped with an error,
// which is then said as being about their batch, not mine.
func leadLater(batch []*Obj, m, myBranch string) (ok bool) {
	defer func() {
		if x := recover(); x != nil {
			if _, quiet := x.(exitCode); !quiet {
				fmt.Fprintln(os.Stderr, x)
			}
			fmt.Fprintln(os.Stderr, "kempt land: landing the agents who queued after you stopped (above). They are still queued and will land on their own; your own landing is unaffected.")
			ok = false
		}
	}()
	return leadBatch(batch, m, myBranch)
}

// gather: before the first batch, wait (at most 2 s) for agents that have said they're coming
// but are still checking their work, so one batch and one run of the checks covers them all.
// Group commit, as databases do it; with nobody else on the way it doesn't wait at all.
func gather() {
	wake := newWaker(qdir(), nil) // any entry that changes (arriving becomes waiting, or goes)
	defer wake.close()
	wait := 5 * time.Millisecond
	if wake != nil {
		wait = 50 * time.Millisecond // and look anyway now and then: an agent killed while arriving says nothing
	}
	for start := time.Now(); time.Since(start) < 2*time.Second; wake.wait(wait) {
		coming := false
		for _, x := range qall() {
			if str(x, "status") == "arriving" && alive(int(num(x, "pid"))) {
				coming = true
				break
			}
		}
		if !coming {
			return
		}
	}
}

func sortStable(a []*Obj, less func(a, b *Obj) bool) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && less(a[j], a[j-1]); j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

type onEntry struct {
	e        *Obj
	carried  []J
	from, to string    // main before and after this entry
	replaced []clobber // others' recent work it replaces on purpose
	orig     []string  // the branch's own commits that went on
}

// leadBatch: I hold the lock: land the whole batch, working in my own (clean) worktree so the
// project's installed packages are there for the checks. My branch is restored afterwards.
func leadBatch(batch []*Obj, m, myBranch string) bool {
	g := repo()
	HEAD := func() string { return headOf(g.gitDir, g.common).sha } // detached while stacking: HEAD holds the commit itself
	check, _ := TryGit("config", "kempt.check")                      // "": the project's own check script, read from the batch's package.json
	env := append(os.Environ(), "GIT_EDITOR=true")
	var gd guard
	gd.load(g.common)
	busyStart(g.gitDir, "land", myBranch) // from here until the deferred restore, this folder is off its branch
	var heads []string
	for _, e := range batch {
		heads = append(heads, str(e, "head"))
	}
	if way := inTheWay(g, tip(g.common, m), heads); len(way) > 0 {
		if err := moveAside(g, way); err != nil {
			// Nobody else's fault: lead nothing, so the others can land with another leader.
			busyEnd(g.gitDir)
			if e := qread(myBranch); e != nil && str(e, "status") == "waiting" {
				qwrite(e.copyWith("status", "refused", "steps", []J{obj("step", "lead the landing", "ok", false, "why", way[0]+" in this folder isn't tracked by git, the work being landed writes that path, and kempt couldn't move it out of the way ("+err.Error()+")")}, "next", "nothing changed: move "+way[0]+" out of this folder, then run kempt land again"))
			}
			return false
		}
	}
	defer func() { // after the restore below, even if that fails
		for _, n := range putBack(g.gitDir) {
			inboxAdd(g.common, g.top, n)
		}
	}()
	alreadyLanded := landedOrig(g.common)
	ck := newChecker(check, HEAD)
	upTo := -1 // while hunting a culprit: the last step to run
	type stacked struct {
		start string
		on    []onEntry
	}
	// stack entries on the current main; the ones that went on cleanly
	stack := func(entries []*Obj) stacked {
		start := tip(g.common, m)
		var on []onEntry
		// -f once a check has run here: a check can rewrite tracked files (a formatter), and those
		// edits mean nothing for the next stack (git refused to move over them, ending the land).
		Git(ck.discard("checkout", "-q", "--detach", start)...)
		// What doesn't depend on the stacking order, for every entry at once: where each branch
		// left main, its commits, and whether it touches any definitions.
		// With recent landings to protect, also what all their commits add and remove, in one call.
		heads := []string{"log", "--no-merges"}
		heads = append(heads, patchFlags...)
		graph := []string{"rev-list", "--parents"}
		for _, e := range entries {
			heads = append(heads, str(e, "head"))
			graph = append(graph, str(e, "head"))
		}
		calls := [][]string{append(graph, "^"+start)}
		if gd.on() {
			calls = append(calls, append(heads, "^"+start))
		}
		first := gitAll("", calls)
		// pre: per entry, where it left main and its commits (oldest first), then the patches.
		// For a branch that is a simple chain of commits, both come from the one graph above:
		// walk back from its head to the first commit already on main. Anything else (a merge,
		// a root commit) asks git, as before.
		pre := make([]res, 2*len(entries), 2*len(entries)+1)
		parent := map[string][]string{}
		for _, l := range lines(first[0].out) {
			f := strings.Fields(l)
			parent[f[0]] = f[1:]
		}
		var ask [][]string
		var askAt []int
		for i, e := range entries {
			h, chain, simple := str(e, "head"), []string{}, first[0].ok
			for c := h; simple; {
				ps, mine := parent[c]
				if !mine {
					pre[2*i] = res{c, true}
					break
				}
				chain = append(chain, c)
				simple = len(ps) == 1
				if simple {
					c = ps[0]
				}
			}
			if simple {
				for a, b := 0, len(chain)-1; a < b; a, b = a+1, b-1 {
					chain[a], chain[b] = chain[b], chain[a]
				}
				pre[2*i+1] = res{strings.Join(chain, "\n"), true}
				continue
			}
			ask = append(ask, []string{"merge-base", h, start}, []string{"rev-list", "--reverse", "--no-merges", h, "^" + start})
			askAt = append(askAt, 2*i, 2*i+1)
		}
		for k, r := range gitAll("", ask) {
			pre[askAt[k]] = r
		}
		// A branch whose landing was cut short can come back with commits that are already on
		// main under new ids: leave those out, or they would land twice.
		for i := range entries {
			if !pre[2*i+1].ok {
				continue
			}
			var fresh []string
			for _, c := range lines(pre[2*i+1].out) {
				if !alreadyLanded[c] {
					fresh = append(fresh, c)
				}
			}
			pre[2*i+1].out = strings.Join(fresh, "\n")
		}
		// A branch started from another branch in the batch has that one's commits too: they go
		// on once, with the entry that owns them (picked again, they came out as empty duplicates
		// or a conflict with themselves). own: entry i's own base and commits, given which earlier
		// entries went on; if one didn't, its commits go on with this one, as before.
		entries = append([]*Obj(nil), entries...)
		for moved := true; moved; { // so stack each one after the branch it was started from
			moved = false
			for i := 0; i < len(entries) && !moved; i++ {
				in := map[string]bool{}
				for _, c := range lines(pre[2*i+1].out) {
					in[c] = true
				}
				for j := i + 1; j < len(entries); j++ {
					if h := str(entries[j], "head"); in[h] && h != str(entries[i], "head") {
						e, b, c := entries[j], pre[2*j], pre[2*j+1]
						copy(entries[i+1:j+1], entries[i:j])
						copy(pre[2*i+2:2*j+2], pre[2*i:2*j])
						entries[i], pre[2*i], pre[2*i+1] = e, b, c
						moved = true
						break
					}
				}
			}
		}
		full := append([]res(nil), pre...)
		own := func(i int, went func(j int) bool) (res, res) {
			gone := map[string]bool{}
			for j := 0; j < i; j++ {
				if went(j) && full[2*j+1].ok {
					gone[str(entries[j], "head")] = true
					for _, c := range lines(full[2*j+1].out) {
						gone[c] = true
					}
				}
			}
			base, kept := full[2*i], []string{}
			if !full[2*i+1].ok || len(gone) == 0 {
				return base, full[2*i+1]
			}
			for _, c := range lines(full[2*i+1].out) {
				if !gone[c] {
					kept = append(kept, c)
				}
			}
			if len(kept) == 0 {
				base = res{str(entries[i], "head"), true} // nothing of its own
			} else if ps := parent[kept[0]]; len(ps) == 1 && gone[ps[0]] {
				base = res{ps[0], true} // it starts where the other branch ends
			}
			return base, res{strings.Join(kept, "\n"), true}
		}
		for i := range entries {
			pre[2*i], pre[2*i+1] = own(i, func(int) bool { return true })
		}
		if gd.on() {
			pre = append(pre, first[1])
		}
		patchOf := map[string]*patch{}
		if gd.on() && pre[len(pre)-1].ok {
			for _, p := range parsePatches(pre[len(pre)-1].out) {
				patchOf[p.sha] = p
			}
		}
		var pairs [][2]string
		for i, e := range entries {
			if pre[2*i].ok {
				pairs = append(pairs, [2]string{pre[2*i].out, str(e, "head")})
			}
		}
		// The agents' side of the breaks-together check doesn't depend on the stacking: work it
		// out while the stacking runs (that is mostly one git process at a time).
		agentsSide := background(func() { touchesDefsAll(".", pairs) })
		mineOf := func(commits []string) []*patch {
			var mine []*patch
			for _, c := range commits {
				if p := patchOf[c]; p != nil {
					mine = append(mine, p)
				}
			}
			return mine
		}
		// Fast way: every entry's commits in one cherry-pick (one git process, not one per entry),
		// then every entry's breaks-together check side by side. Each entry's commits still go on
		// top of the entries before it, as one at a time would. From the first entry that needs
		// anything else (a conflict, a problem, the guard), the rest go one at a time below.
		from := 0
		went := make([]bool, len(entries)) // which entries went on
		var all []string
		allOk := len(entries) > 1
		for i := range entries {
			allOk = allOk && pre[2*i].ok && pre[2*i+1].ok
			if allOk {
				all = append(all, lines(pre[2*i+1].out)...)
			}
		}
		if allOk && len(all) > 0 {
			// Merges git does cleanly alone are kempt's answer anyway (the driver tries git's line
			// merge first), so this pass merges with git alone, one process per file instead of the
			// driver's three. Anything git can't do stops it, and the one-at-a-time way below uses
			// the full driver.
			lineOnly := "merge.kempt.driver=exec \"" + gitBin() + "\" merge-file -q %A %O %B"
			// One new commit per pick, in order: entry i's commits end at its tip. Made on objects
			// alone where it can be (see chainPick); the folder then moves once, below.
			revs, chained := chainPick(g, start, all, lineOnly)
			if !chained {
				if _, err := gitLong(g.gitDir, append([]string{"-c", lineOnly, "-c", "rerere.enabled=false", "cherry-pick", "--allow-empty", "--keep-redundant-commits"}, all...), env); err != nil {
					TryGit("cherry-pick", "--quit") // keep the commits picked before the one git couldn't do
					Git("reset", "-q", "--hard")
				}
				revs = lines(Git("rev-list", "--reverse", start+"..HEAD"))
			}
			saves, tips := make([]string, len(entries)+1), make([]string, len(entries))
			cur, k, full := start, 0, 0
			for i := range entries {
				saves[i] = cur
				if k += len(lines(pre[2*i+1].out)); k > len(revs) {
					break
				}
				if k > 0 {
					cur = revs[k-1]
				}
				tips[i], full = cur, i+1
			}
			saves[full] = cur
			var mainSide [][2]string // each entry's breaks-together check asks what main changed under it
			for i := 0; i < full; i++ {
				mainSide = append(mainSide, [2]string{pre[2*i].out, saves[i]})
			}
			agentsSide()
			touchesDefsAll(".", mainSide)
			probs := make([][]problem, full)
			each(full, func(i int) { probs[i] = breaksTogether(".", pre[2*i].out, str(entries[i], "head"), saves[i]) })
			for i, e := range entries[:full] {
				if len(probs[i]) > 0 {
					break
				}
				commits := lines(pre[2*i+1].out)
				var replaced []clobber
				if gd.on() {
					var refuse []clobber
					if refuse, replaced = gd.check(str(e, "branch"), saves[i], tips[i], mineOf(commits)); len(refuse) > 0 {
						break
					}
				}
				on = append(on, onEntry{e.copyWith("base", pre[2*i].out, "commits", len(commits)), nil, saves[i], tips[i], replaced, commits})
				from, went[i] = i+1, true
			}
			if from < len(entries) || (chained && saves[from] != start) {
				Git("reset", "-q", "--hard", saves[from])
			}
		}
		agentsSide()
		for i := from; i < len(entries); i++ {
			e := entries[i]
			// (one before it may not have gone on)
			pre[2*i], pre[2*i+1] = own(i, func(j int) bool { return went[j] })
			got := func(k int, args ...string) string { // (if it failed, run it again here to fail as before)
				if pre[k].ok {
					return pre[k].out
				}
				return Git(args...)
			}
			save, base := HEAD(), got(2*i, "merge-base", str(e, "head"), start)
			commits := lines(got(2*i+1, "rev-list", "--reverse", "--no-merges", str(e, "head"), "^"+start))
			picked, why := true, ""
			if len(commits) > 0 {
				_, err := gitLong(g.gitDir, append([]string{"cherry-pick", "--allow-empty", "--keep-redundant-commits"}, commits...), env)
				picked = err == nil
				why = pickWhy(err)
			}
			if !picked {
				TryGit("cherry-pick", "--abort")
				Git("reset", "-q", "--hard", save)
				next := "run: kempt sync   (it shows exactly where), then kempt land"
				if why != "same lines changed on both sides" {
					next = "that isn't a clash with main, and nothing changed: run kempt land again, and if it stops the same way, fix what git names"
				}
				qwrite(e.copyWith("status", "refused", "steps", []J{obj("step", "catch up with main", "ok", false, "why", why)}, "next", next))
				continue
			}
			problems := breaksTogether(".", base, str(e, "head"), save)
			var carried []J
			allFix := len(problems) > 0
			for _, p := range problems {
				if p.fix == nil {
					allFix = false
				}
			}
			if allFix {
				var fixes []*fix
				var names []J
				for _, p := range problems {
					fixes = append(fixes, p.fix)
					names = append(names, p.fix.from+" → "+p.fix.to)
				}
				if carryRenames(".", base, save, fixes) > 0 {
					// --no-verify: kempt's own mechanical commit (as in sync); a hook that refused it
					// left the edits in the leader's folder for the next batch to pick up.
					if _, ok := TryGit("commit", "-q", "--no-verify", "-am", "kempt: carry renames into new code ("+joinJ(names)+")"); ok {
						carried, problems = names, nil
					} else {
						Git("reset", "-q", "--hard") // only kempt's edits: the problems stand, as if never carried
					}
				}
			}
			if len(problems) > 0 && e.vals["anyway"] != true {
				Git("reset", "-q", "--hard", save)
				var ps []J
				for _, p := range problems {
					ps = append(ps, p.json())
				}
				qwrite(e.copyWith("status", "refused", "steps", []J{obj("step", "breaks-together check", "ok", false, "problems", ps)}, "next", "fix these (run kempt sync first to get main's changes), commit, and land again; or `kempt land --anyway` if they are false alarms"))
				continue
			}
			var replaced []clobber
			if gd.on() {
				var refuse []clobber
				refuse, replaced = gd.check(str(e, "branch"), save, HEAD(), mineOf(commits))
				if len(refuse) > 0 {
					Git("reset", "-q", "--hard", save)
					why := refusal(refuse)
					qwrite(e.copyWith("status", "refused", "steps", []J{obj("step", "keeps others' recent work", "ok", false, "why", why)}, "next", refuseNext))
					for _, c := range refuse {
						inboxAdd(g.common, c.rec.Top, "kempt: "+str(e, "branch")+" tried to land a change that removes "+itoa(c.pct)+"% of what "+c.yours()+". kempt stopped it and told them.")
					}
					continue
				}
			}
			on = append(on, onEntry{e.copyWith("base", base, "commits", len(commits)), carried, save, HEAD(), replaced, commits})
			went[i] = true
		}
		return stacked{start, on}
	}
	// moveMain: an error (and main's folder) when git refused to move main's folder (uncommitted
	// edits there to a file the batch changes): git then changed nothing, main included.
	moveMain := func(tipSha, before string) (string, error) {
		wl := Git("worktree", "list", "--porcelain")
		for _, b := range strings.Split(wl, "\n\n") {
			// the whole line: a worktree on main-docs is not main's folder
			if contains(strings.Split(b, "\n"), "branch refs/heads/"+m) {
				dir := regexp.MustCompile(`(?m)^worktree (.*)$`).FindStringSubmatch(b)[1]
				_, err := gitIn(dir, []string{"merge", "--ff-only", "-q", tipSha}, nil)
				return dir, err
			}
		}
		_, err := gitIn("", []string{"update-ref", "refs/heads/" + m, tipSha, before}, nil)
		return "", err
	}
	landed := func(r stacked, size int, checks []J) {
		t := HEAD()
		gate()
		commitPoint.Lock()   // a stop now waits until main has moved and the whole batch is told
		if stopping.Load() { // the stop got in first: let it have the commit point, and wait to be ended
			commitPoint.Unlock()
			select {}
		}
		committing.Store(true)
		defer func() { committing.Store(false); commitPoint.Unlock() }()
		// Everything is worked out and written down before main moves (see finishMove).
		revs := lines(Git("rev-list", "--reverse", r.start+".."+t))
		var recs []landRec
		now := time.Now().UnixMilli()
		k := 0
		for _, x := range r.on {
			first := true
			for ; k < len(revs) && x.to != x.from; k++ { // (an entry with nothing new owns no commits)
				rec := landRec{Sha: revs[k], Branch: str(x.e, "branch"), Top: str(x.e, "top"), At: now}
				if first {
					rec.Orig, first = x.orig, false
				}
				recs = append(recs, rec)
				if revs[k] == x.to {
					k++
					break
				}
			}
		}
		cs := obj("step", "checks", "ok", true, "ran", checks)
		if ck.check == "" {
			cs = obj("step", "checks", "ok", true, "note", `none set (git config kempt.check "npm test")`)
		}
		var told []*Obj
		mv := moving{Main: m, Tip: t, Recs: recs}
		for _, x := range r.on {
			steps := []J{obj("step", "catch up with main", "ok", true)}
			if len(x.carried) > 0 {
				steps = append(steps, obj("step", "carry renames", "ok", true, "renames", x.carried))
			}
			steps = append(steps, obj("step", "breaks-together check", "ok", true), cs,
				obj("step", "move main", "ok", true, "main", t[:min(8, len(t))], "landedTogether", size))
			e := x.e.copyWith("status", "landed", "main", t, "batch", size, "steps", steps, "landedAs", x.to, "onTopOf", x.from)
			told = append(told, e)
			mv.Told = append(mv.Told, stringify(e, ""))
		}
		movingStart(g.common, mv)
		traceMark("moving main")
		if dir, err := moveMain(t, r.start); err != nil {
			if now := tip(g.common, m); now == t {
				panic(err) // main moved after all: the next landing tells the batch (finishMove)
			} else if now != r.start {
				// Someone moved main themselves (a commit in main's folder, a push from elsewhere)
				// while this batch was being checked: nothing landed. git's own words ("Not
				// possible to fast-forward") told the agents nothing and left the note behind.
				_ = os.Remove(movingFile(g.common))
				for _, x := range r.on {
					qwrite(x.e.copyWith("status", "refused", "steps", []J{obj("step", "move main", "ok", false, "why", m+" moved while this landing was being checked (a commit made on "+m+" directly, not through kempt land), so this batch, checked against the old "+m+", can't go on top of it")},
						"next", "nothing landed and nothing was lost: run kempt land again, and it lands on the new "+m))
				}
				return
			}
			_ = os.Remove(movingFile(g.common))
			why := m + "'s own folder (" + dir + ") has uncommitted changes to files this landing changes, and moving " + m + " there would overwrite them"
			if names := gitNames(err.(*gitErr).stderr); len(names) > 0 {
				why += " (" + strings.Join(names, ", ") + ")"
			} else {
				why += " (git: " + gitReason(err.(*gitErr).stderr) + ")"
			}
			for _, x := range r.on {
				qwrite(x.e.copyWith("status", "refused", "steps", []J{obj("step", "move main", "ok", false, "why", why)},
					"next", "nothing landed and "+m+" didn't move. Whoever works in "+dir+" needs to commit or stash those changes there; then run kempt land again"))
			}
			return
		}
		traceMark("main moved")
		writeLandLog(g.common, recs) // who landed which commit, so the guard knows whose work it protects
		for _, x := range r.on {
			for _, c := range x.replaced {
				inboxAdd(g.common, c.rec.Top, "kempt: "+str(x.e, "branch")+" landed "+x.to[:7]+", which replaces "+itoa(c.pct)+"% of what "+c.yours()+", on purpose (a revert or --replaces). Check it still does what you meant.")
			}
		}
		for _, e := range told {
			qwrite(e)
		}
		_ = os.Remove(movingFile(g.common))
	}
	refuseCheck := func(e *Obj, c checkResult) {
		qwrite(e.copyWith("status", "refused", "steps", []J{obj("step", "checks", "ok", false, "ran", c.steps, "output", c.output)}, "next", "your change fails the checks on main's code: run kempt sync, fix, commit, land again"))
	}
	defer func() {
		gate() // if a stop is under way, it does the restore
		if onMainHere(g, myBranch, m) {
			return
		}
		if !backOnBranch(g.top, g.gitDir, myBranch) {
			Git("checkout", "-q", myBranch) // fails with git's own reason
		}
	}()
	entries := func(on []onEntry) []*Obj {
		var es []*Obj
		for _, x := range on {
			es = append(es, x.e)
		}
		return es
	}
	// culprits: which of these changes, stacked on main plus `good`, fail step `upTo`? Halve and
	// test (adaptive group testing), running only the steps up to the one that failed, so a
	// broken change costs a few type checks instead of a slow full check per change.
	var culprits func(good, these []*Obj, known bool) (pass []*Obj, bad map[*Obj]checkResult)
	culprits = func(good, these []*Obj, known bool) ([]*Obj, map[*Obj]checkResult) {
		bad := map[*Obj]checkResult{}
		if !known {
			r := stack(append(append([]*Obj{}, good...), these...))
			on := map[string]bool{} // by branch: stacking hands back copies of the entries
			for _, x := range r.on {
				on[str(x.e, "branch")] = true
			}
			var kept []*Obj // stacking can refuse a change; it then drops out here
			for _, e := range these {
				if on[str(e, "branch")] {
					kept = append(kept, e)
				}
			}
			these = kept
			if len(these) == 0 {
				return nil, bad
			}
			c := ck.runUpTo(r.start, upTo)
			if c.ok {
				return these, bad
			}
			if len(these) == 1 {
				bad[these[0]] = c
				return nil, bad
			}
		}
		h := len(these) / 2
		p1, b1 := culprits(good, these[:h], false)
		p2, b2 := culprits(append(append([]*Obj{}, good...), p1...), these[h:], false)
		for k, v := range b2 {
			b1[k] = v
		}
		return append(p1, p2...), b1
	}
	r := stack(batch)
	traceMark("stacked")
	for len(r.on) > 0 {
		c := ck.runUpTo(r.start, -1)
		if c.ok {
			landed(r, len(r.on), c.steps)
			return true
		}
		if len(r.on) == 1 {
			refuseCheck(r.on[0].e, c)
			return true
		}
		upTo = c.failed
		pass, bad := culprits(nil, entries(r.on), true)
		if len(bad) == 0 { // together they fail, yet no change is to blame: a flaky check?
			for _, x := range r.on {
				refuseCheck(x.e, c)
			}
			return true
		}
		for e, br := range bad {
			refuseCheck(e, br)
		}
		r = stack(pass)
	}
	return true
}

// pickWhy: why putting a branch's commits on main stopped. A clash says so; anything else (a file
// in the leader's way, a hook) is git's own words, never "same lines changed" when none were.
func pickWhy(err error) string {
	ge, ok := err.(*gitErr)
	if err == nil {
		return ""
	}
	if !ok || strings.Contains(ge.stdout+ge.stderr, "CONFLICT") {
		return "same lines changed on both sides"
	}
	if names := gitNames(ge.stderr); len(names) > 0 {
		return "git: " + gitReason(ge.stderr) + " (" + strings.Join(names, ", ") + ")"
	}
	return "git: " + gitReason(ge.stderr)
}

// gitNames: the files git lists, indented, under an error ("would be overwritten by merge:").
func gitNames(stderr string) []string {
	var names []string
	for _, l := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(l, "\t") {
			names = append(names, strings.TrimSpace(l))
		}
	}
	return names
}

// settle: report how my entry went; if it landed, bring my branch level with main. One plain
// line first (so it survives `| tail`), then the details; --json for the full report.
func settle(e *Obj, m string, args []string) {
	traceMark("settle")
	defer traceMark("settled")
	if e == nil { // my entry went missing from the queue: whatever happened, it can't be reported
		die("not landed: kempt lost track of this landing (its place in the queue was gone when it came to report). Your work is committed and safe on your branch; run kempt land again")
	}
	steps, _ := e.vals["steps"].([]J)
	if steps == nil {
		steps = []J{}
	}
	report := obj("branch", e.vals["branch"], "onto", m, "steps", steps)
	next := ""
	if n, ok := e.vals["next"].(string); ok && n != "" {
		next = n
		report.Set("next", n)
	}
	if str(e, "status") == "landed" { // a stop that arrives now must still say the work landed
		settled.Store(str(e, "landedAs"))
	}
	_ = os.Remove(qfile(str(e, "branch")))
	code := 1
	var summary string
	var details []string
	if str(e, "status") == "landed" {
		summary, details = landNews(e, m)
		stale := false
		g := repo()
		if now, queued, mt := headOf(g.gitDir, g.common).sha, str(e, "head"), tip(g.common, m); now != mt {
			// My work is on main now. Only the commits that landed, though: ones made while the
			// landing waited would be lost to a reset (kept only in the reflog), so they stay.
			if now != queued && !isAncestor(g.common, now, mt) {
				// (on the first line: an agent that reads "landed" and stops there must see it)
				if !isAncestor(g.common, queued, now) {
					summary += ". Your branch moved while this landing waited, so it was left as it is; run kempt sync, then kempt land if there's more to land"
				} else if n := strings.TrimSpace(Git("rev-list", "--count", queued+".."+now)); n == "1" {
					summary += ". Not on " + m + " yet: the commit you made while this landing waited, left on your branch; run kempt sync, then kempt land"
				} else {
					summary += ". Not on " + m + " yet: the " + n + " commits you made while this landing waited, left on your branch; run kempt sync, then kempt land"
				}
			} else if why := landedClash(g.top, queued, mt); why != "" {
				// (another change in the same batch renamed what a file not committed yet uses)
				stale = true
				summary += ", but this folder was left on your old commits: " + why
			} else if _, err := gitIn("", []string{"reset", "-q", "--keep", m}, nil); err != nil {
				// (a file git doesn't track where main now has one): the work is on main, but this
				// folder isn't, and carrying on from it would build on the old commits.
				why := "git refused"
				if ge, ok := err.(*gitErr); ok {
					why = gitReason(ge.stderr)
				}
				stale = true
				summary += ", but this folder couldn't be moved onto it, so your branch is still on your old commits (git: " + why + "). Move what git names out of the way, then run: git reset --keep " + m
			}
		}
		if contains(args, "--push") {
			code = 0
			limit := 90 * time.Second
			if prePushHook() {
				limit = 10 * time.Minute // the hook may be a build
			}
			if _, err := gitNet(limit, "push", "-q", "origin", m); err == nil {
				steps = append(steps, obj("step", "push", "ok", true))
				summary += ", pushed"
			} else {
				ge := err.(*gitErr)
				why, fix := gitReason(ge.stderr), "run kempt land --push again to push it"
				if regexp.MustCompile(`non-fast-forward|fetch first`).MatchString(ge.stderr) {
					// Both mains have commits the other lacks (a pull request merged on GitHub while work
					// landed here unpushed). Joining them is a judgement call, and the tempting way out, a
					// force push, deletes the other side's work.
					why = "the remote's " + m + " has commits this machine's " + m + " doesn't, and this machine's has commits the remote doesn't"
					fix = "the two need joining once, which is the owner's call: tell them, and never force-push to get past this"
				} else if !netFlaky(ge) {
					fix = "fix that, then run kempt land --push again"
					if prePushHook() && !strings.Contains(ge.stderr, "! [") {
						why, fix = "the repo's pre-push hook refused it; its output is below", "fix what the hook names, then run kempt land --push again"
						details = append(details, strings.Split(jsTrim(jsTail(ge.stderr, 1500)), "\n")...)
					}
				}
				steps = append(steps, obj("step", "push", "ok", false, "why", why, "output", jsTail(ge.stderr, 1000)))
				summary = strings.Replace(summary, "landed", "landed here", 1) + ", but the push failed (" + why + "). Your work is safe on this machine's main; " + fix
				code = 1 // agents read the exit code: a push that didn't happen isn't a success
			}
			report.Set("steps", steps)
		} else {
			code = 0
		}
		if stale {
			code = 1 // as with a failed push: landed, but not everything this said it would do happened
		}
	} else {
		// (never a bare "not landed": a failed step below says why)
		summary = "not landed: its turn never came (the entry says \"" + str(e, "status") + "\"). Your work is committed and safe on your branch; run kempt land again"
		for _, st := range steps {
			if o, ok := st.(*Obj); ok && o.vals["ok"] == false {
				why, more := stepWhy(o)
				summary = "not landed: " + why
				details = append(details, more...)
				break
			}
		}
	}
	report.Set("ok", code == 0)
	report.Set("summary", summary)
	// The diary counts landings: work that reached main landed, even when the push or the folder's
	// move after it failed (the exit code says that part; the report used to count it "not landed").
	landedHere := str(e, "status") == "landed"
	try := landTry{At: time.Now().UnixMilli(), Branch: str(e, "branch"), Ok: landedHere, Ms: time.Now().UnixMilli() - int64(num(e, "at"))}
	for _, st := range steps {
		if landedHere {
			break
		}
		if o, ok := st.(*Obj); ok && o.vals["ok"] == false {
			try.Step, _ = o.vals["step"].(string)
			break
		}
	}
	logLand(repo().common, try)
	if len(details) > 0 {
		report.Set("details", details)
	}
	if contains(args, "--json") {
		out(report)
	} else {
		if next != "" {
			details = append(details, "next: "+next)
		}
		if msgs := inboxTake(repo().gitDir); len(msgs) > 0 {
			details = append(details, msgs...)
		}
		out(strings.Join(append([]string{summary}, details...), "\n"))
	}
	if code != 0 {
		exit(code)
	}
}

// stepWhy: a failed step in a few words, and anything worth showing under it.
func stepWhy(o *Obj) (string, []string) {
	name := str(o, "step")
	if w := str(o, "why"); w != "" {
		if name == "catch up with main" {
			return "it can't go on top of main (" + w + ")", nil
		}
		return w, nil
	}
	if ps, ok := o.vals["problems"].([]J); ok {
		var more []string
		for _, p := range ps {
			if po, ok := p.(*Obj); ok {
				more = append(more, "  "+str(po, "detail"))
			}
		}
		return "your change and main's would break each other", more
	}
	if out := str(o, "output"); out != "" {
		return "the checks fail with your change on main", []string{jsTrim(out)}
	}
	return name + " failed", nil
}

// autoCheck: no check set? Use the project's own quick check if package.json has one (at the top
// of the repo, not wherever kempt was run from).
// renameCheck: the check a rename runs when the project sets none: its own, or else the
// compiler's type check (land doesn't use this: it never adds a check the project didn't ask for).
func renameCheck() string {
	if c := autoCheck(); c != "" {
		return c
	}
	if _, ok := read(filepath.Join(repo().top, "go.mod")); ok {
		return "go vet ./..." // type-checks every package, tests included
	}
	if _, ok := read(filepath.Join(repo().top, "Cargo.toml")); ok {
		return "cargo check --quiet --all-targets"
	}
	return ""
}

func autoCheck() string {
	s, ok := read(filepath.Join(repo().top, "package.json"))
	if !ok {
		return ""
	}
	v, ok := parseJSON(s)
	if !ok {
		return ""
	}
	o, _ := v.(*Obj)
	if o == nil {
		return ""
	}
	sc, _ := o.vals["scripts"].(*Obj)
	if sc == nil {
		return ""
	}
	for _, k := range []string{"check", "typecheck", "type-check", "lint"} {
		if v, ok := sc.vals[k]; ok && v != nil && v != "" && v != false && v != 0.0 {
			return "npm run -s " + k
		}
	}
	return ""
}

const usage = `usage: kempt <command>
  install   turn on for every git repo on this Mac, plus Claude Code's warning hook and agent
            notes (--git-only for just git). Undo: kempt off
  off       back to plain git everywhere (and removes the Claude Code hook and notes)
  version   which kempt this is
  rollback  go back to the kempt installed before the last update (again to return)
  notes     print the agent instructions, to paste into AGENTS.md for other agents
  report    is kempt helping? merges it finished, landings and refusals in this repo, from its
            own diaries (--all for every repo on this Mac, --days N, --json)
  setup     turn on for this repo only
  status    where am I, and which other agents are editing the same functions
  sync      catch up with main; if stuck, says exactly which functions clash. --squash folds your
            commits into one first, so a conflict is resolved once
  commit    kempt commit -m "msg" [files]  (also catches changes made by commit hooks)
  land      put my branch on main, together with everyone else waiting, checked for 'breaks
            together' and by the project's checks (git config kempt.check "npm test"): run once
            per batch, never twice on the same code; a failing change is found with the fast
            step that failed. Refuses a change that wipes out most of what another agent landed
            in the last 6 hours (--replaces <commit> if you mean it). --push to push main after;
            --squash [-m "msg"] to land your commits as one; --json for the full report
  rename    kempt rename <old> <new>: rename a function, method, class, type or constant everywhere it's
            used (only real code: not strings, comments or same-named fields of other objects);
            runs the checks and undoes everything if they fail. --dry-run to preview
  hook      (for Claude Code) warn an agent before it edits a function another agent is changing`

// dropGitEnv: git sets GIT_DIR (and in hooks GIT_INDEX_FILE) for its hooks and for `!` aliases.
// kempt finds the repo from the folder it runs in and runs git in other folders (the leader's,
// main's), where an inherited GIT_DIR points every call at the wrong worktree: `git -c
// alias.land='!kempt land' land` said it landed, left main where it was and reset the branch to
// main, its commit only in the reflog. git starts aliases and hooks at the folder's top, so the
// folder alone still says which repo this is. (The merge driver keeps them: git runs it mid-merge.)
func dropGitEnv() {
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_PREFIX", "GIT_NAMESPACE"} {
		os.Unsetenv(k)
	}
}

func main() {
	// Asked for a goroutine dump (SIGQUIT), Go 1.26 on Apple silicon sometimes loops forever printing
	// it, spinning a core and holding the landing lock (1 in 60 tries while spawning git). Just exit.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGQUIT)
	go func() { <-quit; os.Exit(131) }()
	catchStops()
	memoryCeiling()
	code := 0
	func() {
		defer func() {
			if e := recover(); e != nil {
				if c, ok := e.(exitCode); ok {
					code = int(c)
					return
				}
				fmt.Fprintln(os.Stderr, e)
				code = 1
			}
		}()
		args := os.Args[1:]
		cmd, rest := "", []string{}
		if len(args) > 0 {
			cmd, rest = args[0], args[1:]
		}
		// Nothing runs on arguments kempt doesn't understand: asking for help must never land work.
		if why := checkArgs(cmd, rest); why == "help" {
			out(usage)
			return
		} else if why != "" {
			fmt.Fprintln(os.Stderr, why+". Nothing was done. Run `kempt` to see every command and its options.")
			code = 2
			return
		}
		if cmd != "merge-driver" {
			dropGitEnv()
		}
		switch cmd {
		case "install":
			install(rest)
		case "off":
			off()
		case "notes":
			fmt.Println(strings.TrimSpace(regexp.MustCompile(`<!-- kempt:(start|end) -->\n?`).ReplaceAllString(agentNote, "")))
		case "version":
			out("kempt " + version)
		case "rollback":
			rollback()
		case "report", "diary":
			report(rest)
		case "setup":
			setup()
		case "status":
			status()
		case "sync":
			sync_(rest)
		case "commit":
			commit(rest)
		case "land":
			land(rest)
		case "rename":
			rename(rest)
		case "hook":
			hook()
		case "merge-driver":
			mergeDriver(rest)
		case "debug":
			debugCmd(rest)
		default:
			out(usage)
			if cmd != "" {
				code = 1
			}
		}
	}()
	traceCPU()
	os.Exit(code)
}
