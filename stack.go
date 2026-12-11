package main

// Stacking a batch without touching the folder: each commit goes on top of the one before with
// `git merge-tree --write-tree` (git's own merge, the same one cherry-pick uses, but done on
// objects alone), and the new commit is written as cherry-pick would write it. One cherry-pick
// of 24 commits rewrote the leader's folder and index 24 times and printed a diffstat of each
// commit (a fresh diff of the big shared file every time): about 33 ms a commit on a real
// project, against about 12 here. The folder moves once, at the end.

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type rawObj struct {
	typ  string // "" when there is no such object
	body string
}

// rawObjects: many objects (any type) through one git process.
func rawObjects(dir string, specs []string) []rawObj {
	out := make([]rawObj, len(specs))
	if len(specs) == 0 {
		return out
	}
	cmd := exec.Command(gitBin(), "cat-file", "--batch")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(strings.Join(specs, "\n") + "\n")
	done := traced("git cat-file --batch", itoa(len(specs)))
	data, err := cmd.Output()
	done()
	if err != nil {
		return out
	}
	r := bufio.NewReader(bytes.NewReader(data))
	for k := range specs {
		line, err := r.ReadString('\n')
		if err != nil {
			break
		}
		f := strings.Fields(line)
		if len(f) != 3 {
			continue // missing or ambiguous
		}
		size, err := strconv.Atoi(f[2])
		if err != nil {
			break
		}
		buf := make([]byte, size+1)
		if _, err := io.ReadFull(r, buf); err != nil {
			break
		}
		out[k] = rawObj{f[1], string(buf[:size])}
	}
	return out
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

// chainPick puts commits on start one after another, as `git cherry-pick --allow-empty
// --keep-redundant-commits` with the given merge-driver setting would, and returns the new
// commits. It stops before the first commit git can't merge cleanly (revs then holds the ones
// before it). ok=false: nothing was done and cherry-pick should do it (an older git, a hook, a
// commit cherry-pick would treat specially).
func chainPick(g *repoInfo, start string, commits []string, driver string) (revs []string, ok bool) {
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
	w := exec.Command(gitBin(), "hash-object", "-t", "commit", "-w", "--stdin-paths")
	win, _ := w.StdinPipe()
	wout, _ := w.StdoutPipe()
	if w.Start() != nil {
		return nil, false
	}
	defer func() { win.Close(); _ = w.Wait() }()
	wr := bufio.NewReader(wout)
	h := start
	for i, c := range commits {
		args := []string{"--attr-source=" + h, "-c", driver, "-c", "rerere.enabled=false", "merge-tree", "--write-tree", "--no-messages", "--merge-base=" + parents[i], h, c}
		o, code, _, _ := runGit("", args, nil)
		if code == 1 {
			return revs, true // git can't merge it cleanly: stop before it
		}
		tree := strings.TrimSpace(strings.SplitN(o, "\n", 2)[0])
		if code != 0 || !isOid(tree) {
			if i == 0 {
				return nil, false // a git without merge-tree --merge-base (before 2.40), or another refusal
			}
			return revs, true // let cherry-pick do the rest, and say what went wrong
		}
		body, _ := pickedCommit(objs[i].body, tree, h, committer)
		f := filepath.Join(tmp, itoa(i))
		if os.WriteFile(f, []byte(body), 0o644) != nil {
			return revs, i > 0
		}
		done := traced("git hash-object commit")
		_, err1 := io.WriteString(win, f+"\n")
		sha, err2 := wr.ReadString('\n')
		done()
		sha = strings.TrimSpace(sha)
		if err1 != nil || err2 != nil || !isOid(sha) {
			return revs, i > 0
		}
		revs = append(revs, sha)
		h = sha
	}
	return revs, true
}
