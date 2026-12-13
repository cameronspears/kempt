package main

// Stacking a batch without touching the folder: each commit goes on top of the one before with
// `git merge-tree --write-tree` (git's own merge, the same one cherry-pick uses, but done on
// objects alone), and the new commit is written as cherry-pick would write it. One cherry-pick
// of 24 commits rewrote the leader's folder and index 24 times and printed a diffstat of each
// commit (a fresh diff of the big shared file every time): about 33 ms a commit on a real
// project, against about 12 here. The folder moves once, at the end.

import (
	"bufio"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type rawObj struct {
	typ  string // "" when there is no such object
	body string
}

// rawObjects: many objects (any type) through one git process.
func rawObjects(dir string, specs []string) []rawObj {
	out := make([]rawObj, len(specs))
	if !visitObjects(dir, specs, func(i int, obj rawObj) { out[i] = obj }) {
		clear(out)
	}
	return out
}

// Stream large batches so a landing can check each version and let it go.
func visitObjects(dir string, specs []string, visit func(int, rawObj)) (ok bool) {
	if len(specs) == 0 {
		return true
	}
	cmd := exec.Command(gitBin(), "cat-file", "--batch")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(strings.Join(specs, "\n") + "\n")
	defer traced("git cat-file --batch", itoa(len(specs)))()
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return false
	}
	defer func() {
		pipe.Close()
		if cmd.Wait() != nil {
			ok = false
		}
	}()
	r := bufio.NewReader(pipe)
	for k := range specs {
		line, err := r.ReadString('\n')
		if err != nil {
			return false
		}
		f := strings.Fields(line)
		if len(f) != 3 || !isOid(f[0]) {
			visit(k, rawObj{})
			continue
		}
		size, err := strconv.Atoi(f[2])
		if err != nil || size < 0 {
			return false
		}
		buf := make([]byte, size+1)
		if _, err := io.ReadFull(r, buf); err != nil || buf[size] != '\n' {
			return false
		}
		visit(k, rawObj{f[1], string(buf[:size])})
	}
	return true
}

func isOid(s string) bool { return (len(s) == 40 || len(s) == 64) && isHex(s) }

// skipBlankLines: git's skip_blank_lines (cherry-pick drops blank lines before the subject).
func skipBlankLines(s string) string {
	for s != "" {
		n := strings.IndexByte(s, '\n') + 1
		if n == 0 {
			n = len(s)
		}
		if strings.TrimLeft(s[:n], " \t\n\r") != "" { // git's isspace: no \v or \f
			break
		}
		s = s[n:]
	}
	return s
}

// pickedCommit: what cherry-pick would write for commit c put on parent with tree: c's own author
// line and message (leading blank lines dropped, any signature dropped), committed now by
// committer. ok=false for a commit cherry-pick would treat differently (a merge, a root, a
// re-encoded message).
func pickedCommit(c, tree, parent, committer string) (string, bool) {
	head, msg, found := strings.Cut(c, "\n\n")
	if !found {
		head, msg = strings.TrimSuffix(c, "\n"), ""
	}
	var author string
	parents, sig := 0, false
	for _, l := range strings.Split(head, "\n") {
		k, v, _ := strings.Cut(l, " ")
		if k == "" && sig {
			continue // a line of the signature
		}
		sig = false
		switch k {
		case "tree", "committer":
		case "parent":
			parents++
		case "author":
			author = v
		case "gpgsig", "gpgsig-sha256":
			sig = true // cherry-pick drops the signature (and signs anew only with commit.gpgsign)
		default:
			return "", false // encoding, mergetag...: cherry-pick re-encodes or treats these specially
		}
	}
	if parents != 1 || author == "" || strings.TrimSpace(msg) == "" {
		return "", false // (cherry-pick has its own rules for an empty message: let it decide)
	}
	return "tree " + tree + "\nparent " + parent + "\nauthor " + author + "\ncommitter " + committer + "\n\n" + skipBlankLines(msg), true
}

// chainOk: nothing in this repo's set-up makes cherry-pick do more than merge and write the commit
// (hooks it runs on each commit, signing, message clean-up, re-encoding). cfg is `git config -z
// --get-regexp`; hooks is the hooks folder as git resolves it (core.hooksPath, ~ and all).
func chainOk(cfg, hooks string) bool {
	for _, kv := range strings.Split(cfg, "\x00") {
		if kv == "" {
			continue
		}
		k, v, hasValue := strings.Cut(kv, "\n")
		switch strings.ToLower(k) {
		case "commit.gpgsign":
			b := strings.ToLower(strings.TrimSpace(v))
			if !hasValue || (b != "false" && b != "no" && b != "off" && b != "0" && b != "") { // a bare key means true
				return false
			}
		case "commit.cleanup":
			return false
		case "i18n.commitencoding":
			if e := strings.ToLower(strings.TrimSpace(v)); e != "utf-8" && e != "utf8" {
				return false // cherry-pick re-encodes the message and says so in the commit
			}
		}
	}
	for _, h := range []string{"prepare-commit-msg", "post-commit", "reference-transaction"} {
		if st, err := os.Stat(filepath.Join(hooks, h)); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return false
		}
	}
	return true
}

// Reuse a file merge only inside one landing, after checking the driver
// and attributes again. The path selects the language. The three blob
// IDs identify the exact base, current contents and incoming change.
type pickCache struct {
	checkedDriver string
	files         map[[4]string]pickedBlob
	size          int
}

type pickedBlob struct {
	text string
	id   []byte
}

func (c *pickCache) pickArgs(args ...string) []string {
	if c.checkedDriver != "" {
		return append([]string{"-c", c.checkedDriver}, args...)
	}
	return args
}

type pickMode int

const (
	ordinaryPicks pickMode = iota
	streamPicks
	sharedPicks
)

// A single merge-tree process can read the previous pick's commit as
// soon as Git writes it. Keep its attribute source fixed only when all
// changes start at the same commit and leave merge rules untouched.
func pickStrategy(start string, parents, commits []string) pickMode {
	for _, p := range parents {
		if p != start {
			return ordinaryPicks
		}
	}
	cmd := exec.Command(gitBin(), "diff-tree", "--stdin", "--no-commit-id", "--no-renames", "-r", "--name-status", "-z")
	cmd.Stdin = strings.NewReader(strings.Join(commits, "\n") + "\n")
	defer traced("git diff-tree --stdin --name-status")()
	out, err := cmd.Output()
	if err != nil {
		return ordinaryPicks
	}
	paths := names(string(out))
	seen := map[string]bool{}
	mode := streamPicks
	for len(paths) >= 2 {
		status, path := paths[0], paths[1]
		if status != "A" && status != "M" || filepath.Base(path) == ".gitattributes" {
			return ordinaryPicks
		}
		if seen[path] {
			mode = sharedPicks
		}
		seen[path] = true
		paths = paths[2:]
	}
	if len(paths) != 0 {
		return ordinaryPicks
	}
	return mode
}

// --stdin replies with a status, tree id and empty conflict list, all
// NUL terminated. Any other reply goes back through the normal merge.
func streamTrees(start, driver string) (func(string, string) string, func()) {
	cmd := exec.Command(gitBin(), "--attr-source="+start, "-c", driver, "-c", "rerere.enabled=false", "merge-tree", "--write-tree", "--stdin", "--no-messages")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, nil
	}
	if cmd.Start() != nil {
		in.Close()
		out.Close()
		return nil, nil
	}
	done := traced("git merge-tree --stdin")
	finish := func() { in.Close(); out.Close(); _ = cmd.Wait(); done() }
	reply := make([]byte, len(start)+4)
	return func(head, c string) string {
		gate()
		pipe, ok := out.(*os.File)
		if !ok || pipe.SetReadDeadline(time.Now().Add(5*time.Second)) != nil {
			return ""
		}
		if _, err := io.WriteString(in, start+" -- "+head+" "+c+"\n"); err != nil {
			return ""
		}
		if _, err := io.ReadFull(out, reply); err != nil || string(reply[:2]) != "1\x00" || string(reply[len(reply)-2:]) != "\x00\x00" {
			return ""
		}
		tree := string(reply[2 : len(reply)-2])
		if !isOid(tree) {
			return ""
		}
		return tree
	}, finish
}

// chainPick puts commits on start one after another, as `git cherry-pick --allow-empty
// --keep-redundant-commits` would, trying the cheap line driver first, and returns the new
// commits. It stops before the first commit git can't merge cleanly (revs then holds the ones
// before it). ok=false: nothing was done and cherry-pick should do it (an older git, a hook, a
// commit cherry-pick would treat specially).
func chainPick(g *repoInfo, start string, commits []string, driver string, cache *pickCache) (revs []string, ok bool) {
	var objs []rawObj
	var info []res
	both := make(chan struct{})
	go func() { objs = rawObjects("", commits); close(both) }()
	info = gitAll("", [][]string{
		{"config", "-z", "--get-regexp", `^(commit\.gpgsign|commit\.cleanup|i18n\.commitencoding)$`},
		{"var", "GIT_COMMITTER_IDENT"},
		{"rev-parse", "--path-format=absolute", "--git-path", "hooks"},
	})
	<-both
	if !info[1].ok || !info[2].ok || !chainOk(info[0].out, strings.TrimSpace(info[2].out)) {
		return nil, false
	}
	committer := info[1].out
	parents := make([]string, len(commits))
	for i, o := range objs {
		if o.typ != "commit" {
			return nil, false
		}
		p := ""
		for _, l := range strings.Split(o.body, "\n") {
			if strings.HasPrefix(l, "parent ") {
				if p != "" {
					return nil, false // a merge
				}
				p = l[len("parent "):]
			} else if l == "" {
				break
			}
		}
		if p == "" {
			return nil, false // a root commit
		}
		if _, ok := pickedCommit(o.body, p, p, committer); !ok {
			return nil, false
		}
		parents[i] = p
	}
	tmp, err := os.MkdirTemp("", "kempt-pick-")
	if err != nil {
		return nil, false
	}
	defer os.RemoveAll(tmp)
	// Keep one Git writer open per object type. Reuse its file only
	// after Git has read it and returned the object's id.
	writers := map[string]func(string) string{}
	var closeWriters []func()
	defer func() {
		for _, closeWriter := range closeWriters {
			closeWriter()
		}
	}()
	write := func(kind, body string) string {
		if writers[kind] == nil {
			w := exec.Command(gitBin(), "hash-object", "-t", kind, "-w", "--no-filters", "--stdin-paths")
			win, _ := w.StdinPipe()
			wout, _ := w.StdoutPipe()
			if w.Start() != nil {
				return ""
			}
			closeWriters = append(closeWriters, func() { win.Close(); _ = w.Wait() })
			wr := bufio.NewReader(wout)
			f := filepath.Join(tmp, kind)
			writers[kind] = func(text string) string {
				if os.WriteFile(f, []byte(text), 0o600) != nil {
					return ""
				}
				defer traced("git hash-object " + kind)()
				if _, err := io.WriteString(win, f+"\n"); err != nil {
					return ""
				}
				id, err := wr.ReadString('\n')
				id = strings.TrimSpace(id)
				if err != nil || !isOid(id) {
					return ""
				}
				return id
			}
		}
		return writers[kind](body)
	}
	var trees []string
	var next func(string, string) string
	mode := ordinaryPicks
	if len(commits) >= 4 {
		mode = pickStrategy(start, parents, commits)
	}
	if mode != streamPicks {
		trees = sharedTrees(g, start, parents, commits, write, cache)
	}
	if mode != ordinaryPicks && len(trees) == 0 {
		var finish func()
		next, finish = streamTrees(start, driver)
		if finish != nil {
			defer finish()
		}
	}
	h := start
	lineOnly := driver
	mergeTree := func(parent, c string) (string, int) {
		args := []string{"--attr-source=" + h, "-c", driver, "-c", "rerere.enabled=false", "merge-tree", "--write-tree", "--no-messages", "--merge-base=" + parent, h, c}
		o, code, _, _ := runGit("", args, nil)
		return o, code
	}
	for i, c := range commits {
		o, code := "", 0
		if i < len(trees) {
			o = trees[i]
		} else if next != nil {
			o = next(h, c)
			if o == "" {
				next = nil
			}
		}
		if o == "" {
			o, code = mergeTree(parents[i], c)
		}
		// Once edits overlap, let the installed Kempt driver handle the
		// rest on objects too. Never substitute it for a custom driver.
		if code == 1 && driver == lineOnly {
			if cache.checkedDriver != "" {
				driver = cache.checkedDriver
			} else if configured, ok := TryGit("config", "--get", "merge.kempt.driver"); ok && configured == driverCmd(self()) {
				driver = "merge.kempt.driver=" + configured
			}
			if driver != lineOnly {
				o, code = mergeTree(parents[i], c)
			}
		}
		if code == 1 {
			return revs, true // git can't merge it cleanly: stop before it
		}
		tree := strings.TrimSpace(strings.SplitN(o, "\n", 2)[0])
		if code != 0 || !isOid(tree) {
			if len(revs) == 0 {
				return nil, false // a git without merge-tree --merge-base (before 2.40), or another refusal
			}
			return revs, true // let cherry-pick do the rest, and say what went wrong
		}
		body, _ := pickedCommit(objs[i].body, tree, h, committer)
		sha := write("commit", body)
		if sha == "" {
			return revs, len(revs) > 0
		}
		revs = append(revs, sha)
		h = sha
	}
	return revs, true
}

// Every probe of the same batch can use the same ancestry.
type landingGraph struct {
	trees   map[string]string
	start   string
	parents map[string][]string
	order   []string
}

func readLandingGraph(start string, heads []string) landingGraph {
	args := []string{"rev-list", "--no-commit-header", "--format=%H %T %P", "--reverse", "--topo-order", "^" + start}
	g := landingGraph{start: start, parents: map[string][]string{}, trees: map[string]string{}}
	for _, line := range lines(Git(append(args, heads...)...)) {
		f := strings.Fields(line)
		if len(f) < 2 || !isOid(f[0]) || !isOid(f[1]) {
			die("kempt: cannot read the submitted history")
		}
		g.trees[f[0]] = f[1]
		g.parents[f[0]] = f[2:]
		g.order = append(g.order, f[0])
	}
	return g
}

// A merge can contain work found in neither parent. Picking only the
// ordinary commits loses that work. Find a queued tip containing such
// a merge and the submissions already incorporated in that tip.
func mergedGroup(g landingGraph, entries []*Obj) (*Obj, []*Obj, map[string]*Obj) {
	parents, order := g.parents, g.order
	heads := map[string]*Obj{}
	for _, e := range entries {
		heads[str(e, "head")] = e
	}
	includesMerge := map[string]bool{}
	var last *Obj
	for _, h := range order {
		ps := parents[h]
		if len(ps) > 1 || len(ps) == 1 && includesMerge[ps[0]] {
			includesMerge[h] = true
			if e := heads[h]; e != nil {
				last = e
			}
		}
	}
	if last == nil {
		return nil, nil, nil
	}
	// The first submitted branch in topological order to include a
	// shared commit owns it. Later branches stop at that boundary.
	in := map[string]bool{str(last, "head"): true}
	for i := len(order) - 1; i >= 0; i-- {
		if in[order[i]] {
			for _, p := range parents[order[i]] {
				in[p] = true
			}
		}
	}
	owners := map[string]*Obj{}
	var group []*Obj
	for _, h := range order {
		e := heads[h]
		if !in[h] || e == nil {
			continue
		}
		group = append(group, e)
		pending := []string{h}
		for len(pending) > 0 {
			c := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if _, ok := parents[c]; !ok || owners[c] != nil {
				continue
			}
			owners[c] = e
			pending = append(pending, parents[c]...)
		}
	}
	return last, group, owners
}

// Different insertions at the same line boundary conflict in Git.
// If either adjacent line repeats in an insertion, let Git choose the alignment.
func sameInsertionPoint(base, ours, theirs string) bool {
	if base == "" || ours == theirs || len(ours) <= len(base) || len(theirs) <= len(base) {
		return false
	}
	at := strings.LastIndexByte(commonPrefix(base, ours), '\n') + 1
	if !strings.HasPrefix(theirs, base[:at]) {
		return false
	}
	before := base[:at]
	if at > 0 {
		before = before[strings.LastIndexByte(before[:at-1], '\n')+1:]
	}
	after, _, _ := strings.Cut(base[at:], "\n")
	for _, side := range []string{theirs, ours} {
		add, ok := strings.CutSuffix(side[at:], base[at:])
		if !ok && side == ours {
			// Earlier picks may have inserted other entries farther
			// down the file. If every original line still occurs in
			// order, with no extra copies, the first insertion has
			// just one possible alignment.
			return differentFirstInsert(base, ours, theirs, at)
		}
		if !ok || !strings.HasSuffix(add, "\n") ||
			(at > 0 && (len(before) == 1 || strings.Contains(add, before))) ||
			(at < len(base) && (after == "" || strings.Contains(add, after+"\n"))) {
			return false
		}
	}
	return true
}

func differentFirstInsert(base, ours, theirs string, at int) bool {
	if at >= len(base) || len(base) > 64<<10 || !strings.HasSuffix(base, "\n") {
		return false
	}
	known := setOf(diffLines(base))
	theirAdd := theirs[at : at+len(theirs)-len(base)]
	for _, line := range diffLines(theirAdd) {
		if known[line] {
			return false
		}
	}
	pos, end := at, at
	for _, line := range diffLines(ours[at:]) {
		if known[line] {
			if !strings.HasPrefix(base[pos:], line) {
				return false
			}
			pos += len(line)
		} else if pos == at {
			end += len(line)
		}
	}
	return pos == len(base) && end > at && ours[at:end] != theirAdd
}

// If each replacement removes a unique line and introduces a new one,
// every shared line stays in order. Leave adjacent edits to Git.
func separateReplacements(base, ours, theirs string) (string, bool) {
	if len(base)+len(ours)+len(theirs) > 192<<10 || strings.Count(base, "\n") > 256 {
		return "", false
	}
	lines, left, right := diffLines(base), diffLines(ours), diffLines(theirs)
	if len(left) != len(lines) || len(right) != len(lines) {
		return "", false
	}
	count := make(map[string]int, len(lines))
	for _, line := range lines {
		count[line]++
	}
	last := -2
	for i, line := range lines {
		if left[i] == line && right[i] == line {
			continue
		}
		if i == last+1 || count[line] != 1 || left[i] != line && right[i] != line {
			return "", false
		}
		if left[i] == line {
			left[i] = right[i]
		}
		if count[left[i]] != 0 {
			return "", false
		}
		count[left[i]]++
		last = i
	}
	return strings.Join(left, ""), true
}

// Keep the ids of existing entries at fixed offsets. Save each new
// regular file at its position in Git's ordering until its pick arrives.
type treeAddition struct {
	at, pick  int
	name, raw string
}

func alignTrees(trees []rawObj, width int) ([]treeAddition, bool) {
	base := trees[0].body
	var added []treeAddition
	seen := map[string]bool{}
	for k := 1; k < len(trees); k++ {
		body := trees[k].body
		if len(body) <= len(base) {
			continue
		}
		var aligned strings.Builder
		aligned.Grow(len(base))
		for body != "" {
			header, rest, ok := strings.Cut(body, "\x00")
			if !ok || len(rest) < width {
				return nil, false
			}
			n := len(header) + 1 + width
			raw := body[:n]
			body = body[n:]
			at := aligned.Len()
			if strings.HasPrefix(base[at:], raw[:len(header)+1]) {
				if at+n > len(base) {
					return nil, false
				}
				aligned.WriteString(raw)
				continue
			}
			mode, name, ok := strings.Cut(header, " ")
			if !ok || (mode != "100644" && mode != "100755") || name == ".gitattributes" || seen[name] || len(added) >= 256 {
				return nil, false
			}
			seen[name] = true
			added = append(added, treeAddition{at, k - 2, name, raw})
		}
		if aligned.Len() != len(base) {
			return nil, false
		}
		trees[k].body = aligned.String()
	}
	slices.SortFunc(added, func(a, b treeAddition) int {
		if a.at != b.at {
			return a.at - b.at
		}
		return strings.Compare(a.name, b.name)
	})
	return added, true
}

func treeAtPick(tree []byte, added []treeAddition, pick int) string {
	if len(added) == 0 {
		return string(tree)
	}
	var out strings.Builder
	at := 0
	for _, file := range added {
		if file.pick <= pick {
			out.Write(tree[at:file.at])
			out.WriteString(file.raw)
			at = file.at
		}
	}
	out.Write(tree[at:])
	return out.String()
}

// sharedTrees handles regular files in existing directories from a common parent.
func sharedTrees(g *repoInfo, start string, parents, commits []string, write func(string, string) string, cache *pickCache) []string {
	if len(commits) < 4 {
		return nil
	}
	for _, p := range parents {
		if p != parents[0] {
			return nil
		}
	}
	if driver, ok := TryGit("config", "--get", "merge.kempt.driver"); !ok || driver != driverCmd(self()) {
		return nil
	}
	if value, ok := TryGit("config", "--bool", "--default=false", "merge.renormalize"); !ok || value != "false" {
		return nil
	}
	var specs []string
	for _, id := range append([]string{parents[0], start}, commits...) {
		specs = append(specs, id+"^{tree}")
	}
	width := len(start) / 2
	type folder struct {
		versions []rawObj
		added    []treeAddition
		tree     []byte
		parent   *folder
		offset   int
		dirty    bool
	}
	type edit struct {
		name    string
		dir     *folder
		offset  int
		current string
	}
	var dirs []*folder
	var changes []edit
	var blobs, paths []string
	seen := map[string]bool{}
	budget := 32 << 20
	// Git stores each tree entry as mode, space, name, NUL, raw id.
	// Compare the headers byte for byte and only patch those ids.
	var walk func(string, []string, *folder, int) bool
	walk = func(prefix string, versions []string, parent *folder, offset int) bool {
		if len(dirs) >= 16 {
			return false
		}
		trees := smallObjects(versions, "tree", &budget)
		if trees == nil || trees[0].body == "" {
			return false
		}
		added, ok := alignTrees(trees, width)
		if !ok {
			return false
		}
		d := &folder{trees, added, []byte(trees[1].body), parent, offset, false}
		dirs = append(dirs, d)
		base := trees[0].body
		for i := 0; i < len(base); {
			j := strings.IndexByte(base[i:], 0)
			if j < 0 {
				return false
			}
			at := i + j + 1
			end := at + width
			if end > len(base) {
				return false
			}
			mode, name, _ := strings.Cut(base[i:at-1], " ")
			changed := false
			for _, t := range trees[1:] {
				if len(t.body) != len(base) || t.body[i:at] != base[i:at] {
					return false
				}
				changed = changed || t.body[at:end] != base[at:end]
			}
			i = end
			if !changed {
				continue
			}
			if name == ".gitattributes" || strings.ContainsAny(name, "/\r\n") || len(paths) >= 256 {
				return false
			}
			idAt := func(k int) string {
				return trees[k].body[at:end]
			}
			if mode == "40000" {
				var children []string
				for k := range trees {
					children = append(children, hex.EncodeToString([]byte(idAt(k))))
				}
				if !walk(prefix+name+"/", children, d, at) {
					return false
				}
				continue
			}
			if mode != "100644" && mode != "100755" {
				return false
			}
			changes = append(changes, edit{name: prefix + name, dir: d, offset: at})
			paths = append(paths, prefix+name)
			for k := range trees {
				id := idAt(k)
				if !seen[id] {
					seen[id] = true
					blobs = append(blobs, hex.EncodeToString([]byte(id)))
				}
			}
		}
		return true
	}
	if !walk("", specs, nil, 0) {
		return nil
	}
	if len(paths) == 0 {
		return nil
	}
	attrs, ok := TryGit(append([]string{"check-attr", "--source=" + start, "-z", "merge", "--"}, paths...)...)
	if !ok {
		return nil
	}
	for _, name := range paths {
		var matched bool
		attrs, matched = strings.CutPrefix(attrs, name+"\x00merge\x00kempt\x00")
		if !matched {
			return nil
		}
	}
	data := smallObjects(blobs, "blob", &budget)
	if data == nil {
		return nil
	}
	text := map[string]string{}
	for i, b := range data {
		if strings.IndexByte(b.body, 0) >= 0 {
			return nil
		}
		id, _ := hex.DecodeString(blobs[i])
		text[string(id)] = b.body
	}

	var result []string
	for i := range commits {
		for k := range changes {
			e := &changes[k]
			d := e.dir
			dst := d.tree[e.offset : e.offset+width]
			b, o, t := d.versions[0].body[e.offset:e.offset+width], string(dst), d.versions[i+2].body[e.offset:e.offset+width]
			if b == t || o == t {
				continue
			}
			d.dirty = true
			if b == o {
				copy(dst, t)
				e.current = ""
				continue
			}
			key := [4]string{e.name, b, o, t}
			if hit, ok := cache.files[key]; ok {
				e.current = hit.text
				copy(dst, hit.id)
				continue
			}
			old, ours, theirs := text[b], text[o], text[t]
			if !seen[o] {
				ours = e.current
			}
			merged, simple := separateReplacements(old, ours, theirs)
			r := mergeResult{merged, false, "line"}
			if !simple {
				var err error
				r, err = checkedMerge(e.name, old, ours, theirs, sameInsertionPoint(old, ours, theirs), cache.checkedDriver != "")
				if err != nil || r.conflict {
					return result
				}
			}
			id, err := hex.DecodeString(write("blob", r.text))
			if err != nil || len(id) != width {
				return result
			}
			if r.how != "line" {
				recordMerge(g, e.name, old, ours, theirs, r)
			}
			e.current = r.text
			copy(dst, id)
			if cost := len(r.text) + len(e.name) + 256; cache.size+cost <= 32<<20 {
				if cache.files == nil {
					cache.files = make(map[[4]string]pickedBlob)
				}
				// The ids are slices of much larger Git trees.
				key[1], key[3] = strings.Clone(b), strings.Clone(t)
				cache.files[key] = pickedBlob{r.text, id}
				cache.size += cost
			}
		}
		// Write children before their parents. Never rewrite a clean subtree.
		for j := len(dirs) - 1; j >= 0; j-- {
			d := dirs[j]
			if !d.dirty && d.parent != nil && !slices.ContainsFunc(d.added, func(a treeAddition) bool { return a.pick == i }) {
				continue
			}
			id := write("tree", treeAtPick(d.tree, d.added, i))
			raw, err := hex.DecodeString(id)
			if err != nil || len(raw) != width {
				return result
			}
			d.dirty = false
			if d.parent == nil {
				result = append(result, id)
				continue
			}
			copy(d.parent.tree[d.offset:], raw)
			d.parent.dirty = true
		}
	}
	return result
}

func smallObjects(specs []string, kind string, budget *int) []rawObj {
	cmd := exec.Command(gitBin(), "cat-file", "--batch-check=%(objectsize)")
	cmd.Stdin = strings.NewReader(strings.Join(specs, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	left := *budget
	for _, f := range strings.Fields(string(out)) {
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 || n > left {
			return nil
		}
		left -= n
	}
	*budget = left
	objs := rawObjects("", specs)
	for _, obj := range objs {
		if obj.typ != kind {
			return nil
		}
	}
	return objs
}
