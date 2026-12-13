package main

// Guard by result: before main moves, check that a landing doesn't quietly wipe out what another
// agent landed recently. It looks at what the landing does to the lines, not at how the agent
// got there, so it catches `git reset --soft main` onto a stale tree and a file rewritten from a
// copy read an hour ago alike. (Jeff King's advice for spotting evil merges, on the git list:
// replay and compare the result, since the commands can't tell you.)

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const recentMs = 6 * 3600e3 // how far back "landed recently" reaches

// ---------- what kempt landed, and for whom (kempt-landed.log: one JSON line per commit) ----------
type landRec struct {
	Sha    string `json:"sha"`
	Branch string `json:"branch"`
	Top    string `json:"top"`
	At     int64  `json:"at"`
	// Older logs grouped the branch's originals on its first landed commit.
	Orig []string `json:"orig,omitempty"`
	// For the submitted tip, preserve the start of its whole range.
	// A merge or mechanical rename can finish after the original pick.
	Onto string `json:"onto,omitempty"`
	As   string `json:"as,omitempty"`
}

func (r *landRec) replay(e *Obj, common, target string) *Obj {
	as := r.Sha
	if r.As != "" && isAncestor(common, r.As, target) {
		as = r.As
	}
	return e.Set("landedAs", as).Set("onTopOf", r.Onto).Set("replayed", true)
}

// A receipt on a different main is not evidence that this target has the
// change. Only ask Git for original commits an agent actually resubmits.
func landedOrig(common string) func(string, string) *landRec {
	records, err := readLandLog(common, 0)
	must(err)
	done := make(map[string][]*landRec)
	for i, r := range records {
		for _, o := range r.Orig {
			done[o] = append(done[o], &records[i])
		}
	}
	// A retried batch often has many receipts on the same target.
	// Prove recent hits in one walk. Older receipts still need Git's
	// full ancestry check, as do misses on a different line of work.
	var tip string
	var recent map[string]bool
	return func(original, target string) *landRec {
		var failed error
		for _, rec := range done[original] {
			if target != tip {
				tip, recent = target, nil
				if len(done) > 1 {
					if ids, ok := TryGit("rev-list", "--max-count=1024", target); ok {
						recent = setOf(lines(ids))
					}
				}
			}
			if recent[rec.Sha] {
				return rec
			}
			ok, err := ancestorResult(common, rec.Sha, target)
			if ok {
				return rec
			}
			if err != nil {
				failed = err
			}
		}
		must(failed)
		return nil
	}
}

// ---------- moving main, crash-safe ----------
// Main moving and the batch being told are two steps, and kempt can be killed between them: the
// agents still waiting then landed their work a second time (2 of 60 landings killed at random
// moments, bench/kill.mjs). So the plan is written down first (write-ahead, as databases do),
// and whoever holds the landing lock next finishes it.
type moving struct {
	Main string    `json:"main"`
	Tip  string    `json:"tip"`  // where main is going
	Recs []landRec `json:"recs"` // what the log will say
	Told []string  `json:"told"` // results that depend on this move
}

func movingFile(common string) string { return filepath.Join(common, "kempt-moving") }

func movingStart(common string, mv moving) {
	j, _ := json.Marshal(mv)
	t := movingFile(common) + "." + itoa(os.Getpid())
	must(os.WriteFile(t, j, 0o644))
	must(os.Rename(t, movingFile(common)))
}

// movedOn: the move written down, and whether main made it. Main may have moved on since (an
// outside commit on top), which still counts: the batch's work is on it.
func movedOn(common string) (mv moving, moved bool, err error) {
	data, err := os.ReadFile(movingFile(common))
	if os.IsNotExist(err) {
		return mv, false, nil
	}
	if err != nil {
		return mv, false, err
	}
	if err := json.Unmarshal(data, &mv); err != nil || mv.Main == "" || mv.Tip == "" {
		return mv, false, fmt.Errorf("cannot read the landing plan in %s", movingFile(common))
	}
	moved, err = ancestorResult(common, mv.Tip, tip(common, mv.Main))
	return mv, moved, err
}

// movedWith: where a leader landed this branch's head, if main has moved with it but the leader
// hasn't told it yet ("" if not).
func movedWith(common, branch, head, target string) string {
	if mv, ok, _ := movedOn(common); ok && mv.Main == target {
		for _, t := range mv.Told {
			if e := qparse(t, true); e != nil && str(e, "branch") == branch && str(e, "head") == head {
				return str(e, "landedAs")
			}
		}
	}
	return ""
}

// finishMove: complete a move a killed leader left half-told. Called with the landing lock held.
func finishMove(common string) error {
	mv, moved, err := movedOn(common)
	if err != nil || mv.Tip == "" {
		return err
	}
	if moved {
		err = writeLandLog(common, mv.Tip, mv.Recs)
		var landed []*Obj
		for _, t := range mv.Told {
			e := qparse(t, true)
			if e == nil {
				continue
			}
			if str(e, "status") == "landed" {
				landed = append(landed, e)
			}
			// only an agent still waiting with the same work; one that died comes back through the log
			if cur := qread(str(e, "branch")); waitingFor(cur, mv.Main) && str(cur, "head") == str(e, "head") {
				// A later attempt at the same commit may have different options.
				if str(e, "status") == "refused" && (num(cur, "pid") != num(e, "pid") || num(cur, "at") != num(e, "at")) {
					continue
				}
				qwrite(e.copyWith("pid", cur.vals["pid"]))
			}
		}
		err = errors.Join(err, releaseLandedPlans(common, landed))
	}
	if err != nil {
		return err
	}
	return os.Remove(movingFile(common))
}

func landLogPath(common string) string { return filepath.Join(common, "kempt-landed.log") }

func readLandLog(common string, sinceMs int64) ([]landRec, error) {
	data, err := os.ReadFile(landLogPath(common))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var recs []landRec
	for _, l := range lines(string(data)) {
		var r landRec
		if json.Unmarshal([]byte(l), &r) != nil || r.Sha == "" {
			return nil, fmt.Errorf("cannot read landing history in %s", landLogPath(common))
		}
		if r.At >= sinceMs {
			recs = append(recs, r)
		}
	}
	// Expand older records before pruning so each original stays paired
	// with the right commit even if a destination contains only a prefix.
	for i, r := range recs {
		if len(r.Orig) <= 1 {
			continue
		}
		for j := 1; j < len(r.Orig); j++ {
			if i+j >= len(recs) || recs[i+j].Branch != r.Branch || recs[i+j].At != r.At || len(recs[i+j].Orig) > 0 {
				return nil, fmt.Errorf("incomplete landing history in %s", landLogPath(common))
			}
			recs[i+j].Orig = r.Orig[j : j+1]
		}
		recs[i].Orig = r.Orig[:1]
	}
	return recs, nil
}

// A retry can see the log replacement already done but the queue only
// partly notified. Preserve existing records and add each commit once.
func writeLandLog(common, mainTip string, add []landRec) error {
	if len(add) == 0 {
		return nil
	}
	recs, err := readLandLog(common, 0)
	if err != nil {
		return err
	}
	// Retire names and paths after a week. An offline branch may still
	// carry the original commits. Keep their IDs until no local branch
	// can submit them again. Revisit IDs only when another record expires.
	cutoff := time.Now().UnixMilli() - 7*864e5
	var pending map[string]bool
	for _, r := range recs {
		if r.At > 0 && r.At < cutoff {
			const limit = 50000
			out, ok := TryGit("rev-list", "--max-count="+itoa(limit), "--branches", "^"+mainTip)
			if ids := lines(out); ok && len(ids) < limit {
				pending = make(map[string]bool, len(ids))
				for _, id := range ids {
					pending[id] = true
				}
			}
			break // An incomplete walk cannot prove an ID is safe to forget.
		}
	}
	seen := make(map[string]bool, len(recs))
	var b strings.Builder
	for _, r := range append(recs, add...) {
		if r.At < cutoff {
			ids := r.Orig[:0]
			for _, id := range r.Orig {
				if pending == nil || pending[id] {
					ids = append(ids, id)
				}
			}
			if len(ids) == 0 {
				continue
			}
			r = landRec{Sha: r.Sha, Orig: ids, Onto: r.Onto, As: r.As}
		}
		if seen[r.Sha] {
			continue
		}
		seen[r.Sha] = true
		j, _ := json.Marshal(r)
		b.Write(j)
		b.WriteByte('\n')
	}
	p := landLogPath(common)
	t := p + "." + itoa(os.Getpid())
	if err := os.WriteFile(t, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(t, p)
}

// ---------- notes for another agent, shown by its next `kempt` hook or sync ----------
func inboxAdd(common, top, msg string) {
	if top == "" {
		return
	}
	for _, w := range worktrees(common) {
		if w.top == top {
			f, err := os.OpenFile(filepath.Join(w.gitDir, "kempt-inbox"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			if err == nil {
				_, _ = f.WriteString(msg + "\n")
				f.Close()
			}
			return
		}
	}
}
func inboxTake(gitDir string) []string {
	f := filepath.Join(gitDir, "kempt-inbox")
	s, ok := read(f)
	if !ok {
		return nil
	}
	_ = os.Remove(f)
	return lines(s)
}

// ---------- patches: the lines each commit added and removed, by file ----------
type patch struct {
	sha, subject, msg string
	add, del          map[string]map[string]bool // file -> meaningful lines (trimmed)
}

// meaningful: a line worth counting. Braces, blank lines and the like turn up everywhere.
func meaningful(l string) (string, bool) {
	t := strings.TrimSpace(l)
	if len(t) < 3 {
		return t, false
	}
	return t, strings.IndexFunc(t, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0
}

var patchFlags = []string{"-U0", "--no-renames", "--no-color", "--no-ext-diff", "--src-prefix=a/", "--dst-prefix=b/", "--format=%x01%H%x02%s%n%B%x03"}

func parsePatches(s string) []*patch {
	var ps []*patch
	var p *patch
	oldF, newF, inMsg, inHead := "", "", false, false
	put := func(m map[string]map[string]bool, f, l string) {
		if t, ok := meaningful(l); ok && f != "" {
			if m[f] == nil {
				m[f] = map[string]bool{}
			}
			m[f][t] = true
		}
	}
	for _, l := range strings.Split(s, "\n") {
		switch {
		case strings.HasPrefix(l, "\x01"):
			h := strings.SplitN(l[1:], "\x02", 2)
			p = &patch{sha: h[0], add: map[string]map[string]bool{}, del: map[string]map[string]bool{}}
			if len(h) > 1 {
				p.subject = h[1]
			}
			ps = append(ps, p)
			inMsg, inHead = true, false
		case p == nil:
		case inMsg:
			if i := strings.Index(l, "\x03"); i >= 0 {
				p.msg += l[:i]
				inMsg = false
			} else {
				p.msg += l + "\n"
			}
		case strings.HasPrefix(l, "diff --git "):
			inHead, oldF, newF = true, "", ""
		case inHead && strings.HasPrefix(l, "--- "):
			oldF = diffName(l, "a/")
		case inHead && strings.HasPrefix(l, "+++ "):
			newF = diffName(l, "b/")
		case strings.HasPrefix(l, "@@"):
			inHead = false
		case inHead || l == "":
		case l[0] == '+':
			put(p.add, newF, l[1:])
		case l[0] == '-':
			put(p.del, oldF, l[1:])
		}
	}
	return ps
}

// ---------- the guard itself ----------
type clobber struct {
	rec     landRec
	subject string
	pct     int
	file    string // set when it's most of what they added to this one file (a file rewritten from an old copy)
}

func (c clobber) short() string { return c.rec.Sha[:min(7, len(c.rec.Sha))] }
func (c clobber) describe() string {
	s := c.short() + " (" + c.rec.Branch + ", " + ago(c.rec.At) + ") added"
	if c.file != "" {
		s += " to " + c.file
	}
	return s
}
func (c clobber) yours() string { // the same, told to its owner
	s := "your " + c.short() + " (\"" + c.subject + "\") added"
	if c.file != "" {
		s += " to " + c.file
	}
	return s
}
func ago(ms int64) string {
	d := time.Since(time.UnixMilli(ms))
	switch {
	case d < time.Minute:
		return itoa(int(d.Seconds())) + " s ago"
	case d < time.Hour:
		return itoa(int(d.Minutes())) + " min ago"
	}
	return itoa(int(d.Hours())) + " h ago"
}

type guard struct {
	recent    []landRec
	bySha     map[string]*patch // what each still-findable one added
	readTrees bool              // a verdict in this batch depended on the stack order
}

// load reads the recent landings, once per batch. on() is false when there are none: then the
// guard costs nothing.
func (g *guard) load(common string) {
	var err error
	g.recent, err = readLandLog(common, time.Now().UnixMilli()-int64(recentMs))
	must(err)
	if len(g.recent) == 0 {
		return
	}
	g.bySha = map[string]*patch{}
	args := append([]string{"show", "--diff-merges=first-parent"}, patchFlags...)
	for _, r := range g.recent {
		args = append(args, r.Sha)
	}
	if s, ok := TryGit(args...); ok {
		for _, p := range parsePatches(s) {
			g.bySha[p.sha] = p
		}
	}
}
func (g *guard) on() bool { return len(g.bySha) > 0 }

var revertRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`This reverts commit ([0-9a-f]{7,40})`) })
var replacesRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?mi)^Kempt-Replaces:\s*(.+)$`) })

// check: for an entry stacked from `save` to `head` (its own commits as patches), the recent
// landings by other branches it would mostly wipe out (refuse), and those it replaces on purpose
// (--replaces trailer, or a real `git revert`).
func (g *guard) check(branch, save, head string, mine []*patch) (refuse, replaced []clobber) {
	removed, added := map[string]bool{}, map[string]bool{}
	var names []string
	for _, p := range mine {
		for _, ls := range p.del {
			for l := range ls {
				removed[l] = true
			}
		}
		for _, ls := range p.add {
			for l := range ls {
				added[l] = true
			}
		}
		for _, m := range revertRe().FindAllStringSubmatch(p.msg, -1) {
			names = append(names, m[1])
		}
		for _, m := range replacesRe().FindAllStringSubmatch(p.msg, -1) {
			names = append(names, strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == ' ' })...)
		}
	}
	if len(removed) == 0 {
		return nil, nil // adds only: nothing of anyone's can be lost
	}
	exempt := func(sha string) bool {
		for _, n := range names {
			if len(n) >= 7 && strings.HasPrefix(sha, n) {
				return true
			}
		}
		return false
	}
	afterOf := map[string]map[string]bool{} // file -> lines on main after this landing
	beforeOf := map[string]map[string]bool{}
	setOf := func(text string) map[string]bool {
		m := map[string]bool{}
		for _, l := range strings.Split(text, "\n") {
			if t, ok := meaningful(l); ok {
				m[t] = true
			}
		}
		return m
	}
	for _, r := range g.recent {
		c := g.bySha[r.Sha]
		if c == nil || r.Branch == branch {
			continue // gone from history, or this branch's own earlier work
		}
		hits := 0
		for _, ls := range c.add {
			for l := range ls {
				if removed[l] {
					hits++
				}
			}
		}
		if hits < 3 {
			continue
		}
		g.readTrees = true
		var need []string // file versions not read yet
		for f := range c.add {
			if afterOf[f] == nil {
				need = append(need, f)
			}
		}
		var specs []string
		for _, f := range need {
			specs = append(specs, save+":"+f, head+":"+f)
		}
		vs := show(".", specs)
		for i, f := range need {
			beforeOf[f], afterOf[f] = setOf(vs[2*i].out), setOf(vs[2*i+1].out)
		}
		// Most of it gone, overall or from one file.
		present, gone, worst := 0, 0, clobber{}
		for f, ls := range c.add {
			fp, fg := 0, 0
			for l := range ls {
				if !beforeOf[f][l] {
					continue // someone changed it since: not theirs to lose any more
				}
				fp++
				if !afterOf[f][l] && !added[l] { // (moved code shows up as added somewhere)
					fg++
				}
			}
			present, gone = present+fp, gone+fg
			if fg >= 3 && fg*2 > fp && fg*100/fp > worst.pct {
				worst = clobber{r, c.subject, fg * 100 / fp, f}
			}
		}
		if gone >= 3 && gone*2 > present {
			worst = clobber{r, c.subject, gone * 100 / present, ""}
		}
		if worst.pct > 0 {
			cl := worst
			if exempt(r.Sha) {
				replaced = append(replaced, cl)
			} else {
				refuse = append(refuse, cl)
			}
		}
	}
	return refuse, replaced
}

// refusal: what the landing agent is told.
func refusal(cs []clobber) string {
	var what, shas []string
	for _, c := range cs {
		what = append(what, itoa(c.pct)+"% of what "+c.describe())
		shas = append(shas, c.short())
	}
	return "this removes " + strings.Join(what, ", and ") + ". If that's intended, land with `kempt land --replaces " + strings.Join(shas, ",") + "`."
}

const refuseNext = "if it's not intended, you are probably working from an old copy: run `git diff main` to see what you would remove, put their work back, commit, and land again"

// ---------- folding a branch into one commit (land --squash, sync --squash) ----------
// fold: everything since the branch left main, as one commit with msg ("" = the last message).
// Safe where `git reset --soft main` isn't: it resets to where the branch left main, so the
// commit holds exactly this branch's changes.
func fold(m, msg string) {
	base := Git("merge-base", "HEAD", m)
	if n := Git("rev-list", "--count", base+"..HEAD"); n == "0" || (n == "1" && msg == "") {
		return
	}
	if msg == "" {
		msg = Git("log", "-1", "--format=%B")
	}
	Git("reset", "-q", "--soft", base)
	Git("commit", "-q", "--no-verify", "--allow-empty", "--cleanup=verbatim", "-m", msg)
}

// addReplaces: put a Kempt-Replaces trailer on the last commit.
func addReplaces(shas string) {
	msg := Git("log", "-1", "--format=%B")
	if replacesRe().MatchString(msg) {
		return
	}
	msg = strings.TrimRight(msg, "\n") + "\n\nKempt-Replaces: " + shas + "\n"
	Git("commit", "-q", "--amend", "--no-verify", "--allow-empty", "--cleanup=verbatim", "-m", msg)
}

func flagValue(args []string, name string) string {
	if i := indexOf(args, name); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// ---------- the Bash hook: stop the squash that caused the accident ----------
// shellCommands: the simple commands in a shell line, each as its words with the quotes taken
// off. A light tokenizer, enough to tell a command from text that only mentions one (a commit
// message, an echo): it knows quotes, escapes, comments, ; & | ( ) newlines, $( ) and backticks.
func shellCommands(s string) [][]string {
	var cmds [][]string
	var cur []string
	var w strings.Builder
	inWord, dq := false, false
	var outer []bool // for each open $( or backtick: whether it sits in double quotes
	inTick := 0      // how many of those are backticks
	endWord := func() {
		if inWord {
			cur = append(cur, w.String())
			w.Reset()
			inWord = false
		}
	}
	endCmd := func() {
		endWord()
		if len(cur) > 0 {
			cmds = append(cmds, cur)
			cur = nil
		}
	}
	var heredocs []string // delimiters of << heredocs whose bodies start at the next line (a "-" first: tabs stripped)
	open := func() { endCmd(); outer = append(outer, dq); dq = false }
	closeSub := func() { endCmd(); dq = outer[len(outer)-1]; outer = outer[:len(outer)-1] }
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			i++
			if s[i] != '\n' {
				w.WriteByte(s[i])
				inWord = true
			}
		case c == '\'' && !dq:
			e := strings.IndexByte(s[i+1:], '\'')
			if e < 0 {
				e = len(s) - i - 1
			}
			w.WriteString(s[i+1 : i+1+e])
			inWord = true
			i += e + 1
		case c == '"':
			dq = !dq
			inWord = true
		case c == '$' && i+1 < len(s) && s[i+1] == '(':
			open()
			i++
		case c == '`' && inTick > 0:
			inTick--
			closeSub()
		case c == '`':
			inTick++
			open()
		case dq:
			w.WriteByte(c)
			inWord = true
		case c == ')' && len(outer) > inTick:
			closeSub()
		case c == '<' && !dq && strings.HasPrefix(s[i:], "<<") && !strings.HasPrefix(s[i:], "<<<"):
			// a heredoc: its body is text, not commands (a commit message line that starts with
			// `git reset --soft main` was once refused as one)
			j := i + 2
			strip := j < len(s) && s[j] == '-'
			if strip {
				j++
			}
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			k := j
			for k < len(s) && strings.IndexByte(" \t\n;&|()<>", s[k]) < 0 {
				k++
			}
			d := strings.NewReplacer("'", "", "\"", "", "\\", "").Replace(s[j:k])
			if d != "" {
				if strip {
					d = "-" + d
				}
				heredocs = append(heredocs, d)
			}
			endWord()
			i = k - 1
		case c == '\n' && len(heredocs) > 0:
			endCmd()
			for _, d := range heredocs { // skip each body, up to its delimiter line
				strip := strings.HasPrefix(d, "-")
				d = strings.TrimPrefix(d, "-")
				for i < len(s) {
					e := strings.IndexByte(s[i+1:], '\n')
					end := len(s)
					if e >= 0 {
						end = i + 1 + e
					}
					line := s[i+1 : end]
					if strip {
						line = strings.TrimLeft(line, "\t")
					}
					i = end
					if line == d {
						break
					}
				}
			}
			heredocs = nil
			i-- // the delimiter line's newline ends the command after it
		case c == ';' || c == '&' || c == '|' || c == '(' || c == ')' || c == '\n':
			endCmd()
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '#' && !inWord:
			if e := strings.IndexByte(s[i:], '\n'); e < 0 {
				i = len(s)
			} else {
				i += e - 1
			}
		default:
			w.WriteByte(c)
			inWord = true
		}
	}
	endCmd()
	return cmds
}

// softResetArgs: each `git [-C dir] reset … --soft …` that cmd runs as a command (not one a
// commit message or an echo mentions), as its -C folder and the words after reset.
func softResetArgs(cmd string) (out []softReset) {
	for _, sr := range softResetsIn(cmd, "") {
		out = append(out, sr)
	}
	return out
}

// softResetsIn: softResetArgs, each with the folder it runs in: cwd, as moved by any `cd` before
// it in the same line (`cd ../stale && git reset --soft main` once went unchecked).
func softResetsIn(cmd, cwd string) (out []softReset) {
	for _, words := range shellCommands(cmd) {
		for len(words) > 0 && (strings.Contains(words[0], "=") || words[0] == "sudo" || words[0] == "env" || words[0] == "command") { // FOO=bar git …, sudo git …
			words = words[1:]
		}
		if len(words) == 2 && words[0] == "cd" && cwd != "" && !strings.HasPrefix(words[1], "~") && words[1] != "-" {
			cwd = resolvePath(cwd, words[1])
			continue
		}
		if len(words) == 0 || filepath.Base(words[0]) != "git" {
			continue
		}
		gitDir, k := "", 1
		for k < len(words) && strings.HasPrefix(words[k], "-") {
			if (words[k] == "-C" || words[k] == "-c") && k+1 < len(words) {
				if words[k] == "-C" {
					gitDir = words[k+1]
				}
				k++
			}
			k++
		}
		if k >= len(words) || words[k] != "reset" || !contains(words[k+1:], "--soft") {
			continue
		}
		out = append(out, softReset{gitDir, words[k+1:], cwd})
	}
	return out
}

type softReset struct {
	gitDir string
	args   []string
	cwd    string // the folder it runs in ("" when not asked)
}

// target: the last argument naming one of the main branches (bare or origin/), or "".
func (sr softReset) target(names map[string]bool) string {
	t := ""
	for _, a := range sr.args {
		n := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(a, "refs/heads/"), "refs/remotes/"), "origin/")
		if names[n] {
			t = a
		}
	}
	return t
}

// softResets: softResetArgs aimed at main or master, as -C folder and target.
func softResets(cmd string) (out [][2]string) {
	for _, sr := range softResetArgs(cmd) {
		if t := sr.target(map[string]bool{"main": true, "master": true}); t != "" {
			out = append(out, [2]string{sr.gitDir, t})
		}
	}
	return out
}

// softResetDenial: why a `git reset --soft main` should not run here, or "".
func softResetDenial(cmd, cwd string) string {
	for _, sr := range softResetsIn(cmd, cwd) {
		gitDir := sr.gitDir
		dir := sr.cwd
		if gitDir != "" {
			dir = resolvePath(dir, gitDir)
		}
		r := repoOf(dir)
		if r == nil || !kemptOn(r.common) {
			continue
		}
		names := map[string]bool{"main": true, "master": true}
		if b := findMain(r.common); b != "" {
			names[b] = true // a repo whose main is trunk or develop
		}
		target := sr.target(names)
		if target == "" || tip(r.common, target) == "" {
			continue // (no such branch here: git will refuse the reset itself)
		}
		if _, err := gitIn(dir, []string{"merge-base", "--is-ancestor", target, "HEAD"}, nil); err == nil {
			continue // already contains main: the reset can't undo anyone's work
		}
		return "kempt: " + target + " has moved on since your branch left it, so `git reset --soft " + target + "` would make your next commit quietly undo the work other agents just landed. " +
			"To fold your commits into one, use `kempt land --squash -m \"...\"` (or `kempt sync --squash` to catch up first); it squashes from where your branch left main, so nothing is lost."
	}
	return ""
}

// ---------- what a landing did, in plain words ----------
// A shared export list can look like one function. Only skip the overlap
// notice for simple, distinct additions that preserve every original line.
func separateExports(base, mine, onto string) bool {
	if !strings.HasPrefix(base, "module.exports = {") {
		return false
	}
	lines := strings.Split(strings.TrimSpace(base), "\n")
	if len(lines) < 2 || lines[0] != "module.exports = {" || lines[len(lines)-1] != "};" {
		return false
	}
	field := jsre(`^\s*([a-zA-Z_$][\w$]*):\s*(?:require\((?:'[./\w-]+'|"[./\w-]+")\)|[\w$]+(?:\s*=>\s*[\w$]+)?)(?:\.[\w$]+)*,\s*$`)
	added := map[string]bool{}
	for _, side := range []string{mine, onto} {
		rows := strings.Split(strings.TrimSpace(side), "\n")
		if len(rows) < len(lines) || rows[0] != lines[0] || rows[len(rows)-1] != "};" {
			return false
		}
		i := 1
		seen := map[string]bool{}
		for _, row := range rows[1 : len(rows)-1] {
			m := field.FindStringSubmatch(row)
			if m == nil || seen[m[1]] || added[m[1]] || m[1] == "__proto__" {
				return false
			}
			seen[m[1]] = true
			if row == lines[i] {
				i++
			} else {
				added[m[1]] = true
			}
		}
		if i != len(lines)-1 {
			return false
		}
	}
	return true
}

// landNews: "landed abc on main on top of 78af7e3 (rebased over: 2906a9a buildings, …)", and
// the other agents' commits since my last sync that changed the same functions I did.
func landNews(e *Obj, m string) (string, []string) {
	as, onto := str(e, "landedAs"), str(e, "onTopOf")
	if as == "" || onto == "" { // landed by an older kempt
		return "landed on " + m, nil
	}
	sh := func(s string) string { return s[:min(7, len(s))] }
	if e.vals["replayed"] == true {
		return "already landed as " + sh(as) + " on " + m, nil
	}
	if as == onto {
		return "nothing new to land: " + m + " is at " + sh(as), nil
	}
	summary := "landed " + sh(as) + " on " + m + " on top of " + sh(onto)
	g := repo()
	// My work as I queued it: by now the folder may already be on main (a leader moves its own
	// folder there before reporting), and main holds everyone's changes.
	mine, base := str(e, "head"), str(e, "base") // (where my branch left main, from the leader)
	if mine == "" {
		mine = headOf(g.gitDir, g.common).sha
	}
	if base == "" {
		return summary, nil
	}
	// Two cheap questions, side by side (no per-commit diffs): their commits, and my files.
	rs := gitAll("", [][]string{{"log", "--no-merges", "--format=%H%x02%s", base + ".." + onto}, {"diff", "--name-only", base, mine}})
	var details []string
	if n := int(num(e, "commits")); n > 1 {
		details = append(details, "tip: your branch had "+itoa(n)+" commits; `kempt land --squash -m \"...\"` puts them on main as one")
	}
	theirs := lines(rs[0].out)
	if len(theirs) == 0 {
		return summary, details
	}
	var over []string
	for _, l := range theirs[:min(3, len(theirs))] {
		h := strings.SplitN(l, "\x02", 2)
		over = append(over, sh(h[0])+" "+h[len(h)-1])
	}
	if len(theirs) > 3 {
		over = append(over, "+"+itoa(len(theirs)-3)+" more")
	}
	summary += " (rebased over: " + strings.Join(over, ", ") + ")"
	// Functions both sides changed since my last sync, and only then, which of their commits did it.
	var files []string
	for _, f := range lines(rs[1].out) {
		if splittable().MatchString(f) {
			files = append(files, f)
		}
	}
	var specs []string
	for _, f := range files {
		specs = append(specs, base+":"+f, mine+":"+f, onto+":"+f)
	}
	vs := show(".", specs)
	// For each function I changed: if main still has my starting text of it verbatim, nobody else
	// changed it.
	both := map[string][]string{} // file -> pieces both changed
	var bothFiles []string
	for i, f := range files {
		b, me, on := vs[3*i], vs[3*i+1], vs[3*i+2]
		if !on.ok || on.out == b.out {
			continue // they didn't touch it
		}
		if separateExports(b.out, me.out, on.out) {
			continue
		}
		was := namedPieces(f, b.out, b.ok)
		if was == nil {
			continue
		}
		for _, n := range changedPieces(f, b.out, b.ok, me.out, me.ok) {
			if t, ok := was.m[n]; ok && !strings.Contains(on.out, jsTrimEnd(t)) {
				both[f] = append(both[f], n)
			}
		}
		if len(both[f]) > 0 {
			bothFiles = append(bothFiles, f)
		}
	}
	if len(bothFiles) == 0 {
		return summary, details
	}
	who := map[string]string{}
	records, _ := readLandLog(g.common, 0) // optional names for the summary
	for _, r := range records {
		who[r.Sha] = r.Branch
	}
	ps := parsePatches(Git(append(append(append([]string{"log", "--no-merges"}, patchFlags...), base+".."+onto, "--"), bothFiles...)...))
	var clash []string
	for _, p := range ps {
		var hit []string
		for i, f := range files {
			now := namedPieces(f, vs[3*i+2].out, vs[3*i+2].ok)
			if now == nil {
				continue
			}
			for _, n := range both[f] {
				for l := range p.add[f] {
					if strings.Contains(now.m[n], l) {
						hit = append(hit, short(n))
						break
					}
				}
			}
		}
		if len(hit) > 0 {
			line := "  " + sh(p.sha) + " " + p.subject
			if w := who[p.sha]; w != "" {
				line += " (" + w + ")"
			}
			clash = append(clash, line+": "+strings.Join(hit, ", "))
		}
	}
	if len(clash) > 0 {
		if len(clash) > 5 {
			clash = append(clash[:5], "  +"+itoa(len(clash)-5)+" more")
		}
		details = append([]string{"other agents changed the same functions since your last sync (check they still fit together):"}, append(clash, details...)...)
	}
	return summary, details
}

// diffName: the file named on a diff's "--- a/…" or "+++ b/…" line. git ends the line with a tab
// when the name has a space, and quotes a name holding a quote, a backslash or a control
// character ("b/say \"hi\".txt"), even with core.quotePath=false. Read raw, "my notes.txt\t"
// was no file at all: the wipe-out guard saw none of its lines, and carrying a rename into it
// crashed the whole batch (7 Dec). "" for /dev/null.
func diffName(l, prefix string) string {
	n := strings.TrimSuffix(l[4:], "\t")
	if strings.HasPrefix(n, `"`) {
		if u, err := strconv.Unquote(n); err == nil {
			n = u
		}
	}
	if n == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(n, prefix)
}
