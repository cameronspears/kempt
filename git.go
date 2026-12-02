package main

// Talking to git quickly: run the real binary (macOS's /usr/bin/git is a launcher that adds
// about 15ms a call), read the small files git keeps (HEAD, refs, the worktree list) directly,
// start independent calls at the same time, and fetch many file versions through one process.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

var gitPath string

// gitBin: the real git binary behind any launcher, found once and remembered.
func gitBin() string {
	if gitPath != "" {
		return gitPath
	}
	gitPath = "git"
	if runtime.GOOS != "darwin" {
		return gitPath
	}
	home, _ := os.UserHomeDir()
	memo := filepath.Join(home, "Library", "Caches", "weft-git-path")
	if b, err := os.ReadFile(memo); err == nil {
		if p := strings.TrimSpace(string(b)); p != "" && exists(p) {
			gitPath = p
			return p
		}
	}
	if out, err := exec.Command("git", "--exec-path").Output(); err == nil {
		if p, err := filepath.EvalSymlinks(filepath.Join(strings.TrimSpace(string(out)), "git")); err == nil {
			_ = os.MkdirAll(filepath.Dir(memo), 0o755)
			_ = os.WriteFile(memo, []byte(p), 0o644)
			gitPath = p
		}
	}
	return gitPath
}

type gitErr struct {
	code           int
	stdout, stderr string
}

func (e *gitErr) Error() string { return e.stderr }

// runGit runs git in dir ("" = here): raw stdout, exit code, stderr.
func runGit(dir string, args []string, env []string) (string, int, string, error) {
	cmd := exec.Command(gitBin(), args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if err != nil {
		code = -1
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		}
	}
	return out.String(), code, errb.String(), err
}

// gitIn: git's output without trailing whitespace; an error carries the exit code and output.
func gitIn(dir string, args []string, env []string) (string, error) {
	raw, code, stderr, err := runGit(dir, args, env)
	s := jsTrimEnd(raw)
	if err != nil {
		return s, &gitErr{code, raw, stderr}
	}
	return s, nil
}

// Git runs git here and stops weft with git's message if it fails.
func Git(args ...string) string {
	s, err := gitIn("", args, nil)
	if err != nil {
		panic(err)
	}
	return s
}

// TryGit: git's output, or ok=false if it failed.
func TryGit(args ...string) (string, bool) {
	s, err := gitIn("", args, nil)
	return s, err == nil
}

// gitAll runs several git calls at once. Each gives its output and whether it worked.
type res struct {
	out string
	ok  bool
}

func gitAll(dir string, calls [][]string) []res {
	out := make([]res, len(calls))
	var wg sync.WaitGroup
	for i, a := range calls {
		wg.Add(1)
		go func(i int, a []string) {
			defer wg.Done()
			s, err := gitIn(dir, a, nil)
			out[i] = res{s, err == nil}
		}(i, a)
	}
	wg.Wait()
	return out
}

// show: many file versions ("main:src/a.ts") through one git process. ok=false where missing.
func show(dir string, specs []string) []res {
	out := make([]res, len(specs))
	if len(specs) == 0 {
		return out
	}
	cmd := exec.Command(gitBin(), "cat-file", "--batch")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(strings.Join(specs, "\n") + "\n")
	data, _ := cmd.Output()
	r := bufio.NewReader(bytes.NewReader(data))
	head := regexp.MustCompile(`^[0-9a-f]{40,64} (\w+) (\d+)$`)
	for k := range specs {
		line, err := r.ReadString('\n')
		if err != nil {
			break
		}
		m := head.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if m == nil {
			continue // missing or ambiguous
		}
		size, _ := strconv.Atoi(m[2])
		buf := make([]byte, size+1)
		if _, err := readFull(r, buf); err != nil {
			break
		}
		if m[1] == "blob" {
			out[k] = res{string(buf[:size]), true}
		}
	}
	return out
}
func readFull(r *bufio.Reader, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		k, err := r.Read(b[n:])
		n += k
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// ---------- git's own files, read directly ----------
func read(f string) (string, bool) {
	b, err := os.ReadFile(f)
	return string(b), err == nil
}
func exists(p string) bool { _, err := os.Stat(p); return err == nil }
func realPath(p string) string {
	a, _ := filepath.Abs(p)
	if r, err := filepath.EvalSymlinks(a); err == nil {
		return r
	}
	return a
}

type repoInfo struct{ top, gitDir, common string }

// repoOf: the worktree that holds dir, its git dir and the repo's shared git dir.
func repoOf(dir string) *repoInfo {
	gitdirRe := regexp.MustCompile(`(?m)^gitdir: (.*)$`)
	for d := realPath(dir); ; d = filepath.Dir(d) {
		dot := filepath.Join(d, ".git")
		link, isFile := read(dot)
		if isFile || exists(filepath.Join(dot, "HEAD")) {
			gd := dot
			if isFile {
				if m := gitdirRe.FindStringSubmatch(link); m != nil {
					gd = resolvePath(d, strings.TrimSpace(m[1]))
				}
			}
			common := gd
			if cd, ok := read(filepath.Join(gd, "commondir")); ok {
				common = resolvePath(gd, strings.TrimSpace(cd))
			}
			return &repoInfo{d, gd, common}
		}
		if filepath.Dir(d) == d {
			return nil
		}
	}
}
func resolvePath(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(base, p)
}

// refSha: a ref's commit, from its own file or the packed-refs list. "" if there is none.
func refSha(common, ref string) string {
	if exists(filepath.Join(common, "reftable")) { // newer ref storage: ask git
		s, _ := TryGit("--git-dir", common, "rev-parse", "-q", "--verify", ref)
		return s
	}
	if s, ok := read(filepath.Join(common, ref)); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	packed, _ := read(filepath.Join(common, "packed-refs"))
	re := regexp.MustCompile(`(?m)^([0-9a-f]{40,64}) ` + regexp.QuoteMeta(ref) + `$`)
	if m := re.FindStringSubmatch(packed); m != nil {
		return m[1]
	}
	return ""
}

type head struct{ sha, branch string } // branch "" when detached

func headOf(gitDir, common string) head {
	h, _ := read(filepath.Join(gitDir, "HEAD"))
	h = strings.TrimSpace(h)
	if !strings.HasPrefix(h, "ref: ") {
		return head{h, ""}
	}
	ref := h[5:]
	return head{refSha(common, ref), strings.TrimPrefix(ref, "refs/heads/")}
}

type wtree struct{ top, gitDir string }

// worktrees: every worktree of the repo.
func worktrees(common string) []wtree {
	var out []wtree
	cfg, _ := read(filepath.Join(common, "config"))
	if exists(filepath.Join(common, "HEAD")) && !regexp.MustCompile(`(?m)^\s*bare\s*=\s*true`).MatchString(cfg) && strings.HasSuffix(common, ".git") {
		out = append(out, wtree{realPath(filepath.Dir(common)), common})
	}
	ents, _ := os.ReadDir(filepath.Join(common, "worktrees"))
	for _, e := range ents {
		gd := filepath.Join(common, "worktrees", e.Name())
		if dot, ok := read(filepath.Join(gd, "gitdir")); ok && exists(strings.TrimSpace(dot)) {
			out = append(out, wtree{realPath(filepath.Dir(strings.TrimSpace(dot))), gd})
		}
	}
	return out
}

// weftOn: is weft's merger set up for this repo? (Its section in the repo's or the user's git config.)
func weftOn(common string) bool {
	home, _ := os.UserHomeDir()
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(home, ".config")
	}
	global := os.Getenv("GIT_CONFIG_GLOBAL")
	if global == "" {
		global = filepath.Join(home, ".gitconfig")
	}
	re := regexp.MustCompile(`(?m)^\s*\[merge\s+"weft"\]`)
	for _, f := range []string{filepath.Join(common, "config"), global, filepath.Join(xdg, "git", "config")} {
		if s, ok := read(f); ok && re.MatchString(s) {
			return true
		}
	}
	return false
}

// memo: a small JSON file in the repo's git dir that remembers answers between runs. Written
// whole and renamed into place, so agents writing at once never leave a torn file.
type memoFile struct {
	f     string
	data  map[string]json.RawMessage
	order []string
	dirty bool
}

func openMemo(common string) *memoFile {
	m := &memoFile{f: filepath.Join(common, "weft-cache.json"), data: map[string]json.RawMessage{}}
	if b, err := os.ReadFile(m.f); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		if t, err := dec.Token(); err == nil && t == json.Delim('{') {
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					break
				}
				var v json.RawMessage
				if dec.Decode(&v) != nil {
					break
				}
				k := kt.(string)
				if _, ok := m.data[k]; !ok {
					m.order = append(m.order, k)
				}
				m.data[k] = v
			}
		}
	}
	return m
}
func (m *memoFile) get(k string) (json.RawMessage, bool) { v, ok := m.data[k]; return v, ok }
func (m *memoFile) set(k string, v any) {
	b, _ := json.Marshal(v)
	if _, ok := m.data[k]; !ok {
		m.order = append(m.order, k)
	}
	m.data[k] = b
	m.dirty = true
}
func (m *memoFile) save() {
	if !m.dirty {
		return
	}
	const keep = 2000
	ks := m.order
	if len(ks) > keep {
		for _, k := range ks[:len(ks)-keep] {
			delete(m.data, k)
		}
		ks = ks[len(ks)-keep:]
	}
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range ks {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		b.Write(m.data[k])
	}
	b.WriteByte('}')
	t := m.f + "." + strconv.Itoa(os.Getpid())
	if os.WriteFile(t, b.Bytes(), 0o644) == nil {
		_ = os.Rename(t, m.f)
	}
}
