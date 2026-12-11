package main

// Talking to git quickly: run the real binary (macOS's /usr/bin/git is a launcher that adds
// about 3-4ms a call), read the small files git keeps (HEAD, refs, the worktree list) directly,
// start independent calls at the same time, and fetch many file versions through one process.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	gitPath string
	gitOnce sync.Once
)

// gitBin: the real git binary behind any launcher, found once and remembered.
func gitBin() string {
	gitOnce.Do(findGit)
	return gitPath
}
func findGit() {
	gitPath = "git"
	if runtime.GOOS != "darwin" {
		return
	}
	// Only Apple's /usr/bin/git is a launcher. Any other git first on the PATH (Homebrew's) is
	// the real thing: use it. The remembered path is only for the launcher, or a git installed
	// later was never used (kempt stayed on Apple's 2.39 after brew install git).
	if p, err := exec.LookPath("git"); err == nil && p != "/usr/bin/git" {
		gitPath = p
		return
	}
	home, _ := os.UserHomeDir()
	memo := filepath.Join(home, "Library", "Caches", "kempt-git-path")
	if b, err := os.ReadFile(memo); err == nil {
		if p := strings.TrimSpace(string(b)); p != "" && exists(p) {
			gitPath = p
			return
		}
	}
	if out, err := exec.Command("git", "--exec-path").Output(); err == nil {
		if p, err := filepath.EvalSymlinks(filepath.Join(strings.TrimSpace(string(out)), "git")); err == nil {
			_ = os.MkdirAll(filepath.Dir(memo), 0o755)
			_ = os.WriteFile(memo, []byte(p), 0o644)
			gitPath = p
		}
	}
}

type gitErr struct {
	code           int
	stdout, stderr string
	what           string // the git command, for when git itself said nothing
}

// Error: git's own message. When git failed without one (merge-base on two histories that share
// nothing does), say which command failed: kempt must never stop with nothing said.
func (e *gitErr) Error() string {
	if jsTrim(e.stderr) != "" || e.what == "" {
		return e.stderr
	}
	return "kempt stopped: `git " + e.what + "` failed without saying why (exit " + itoa(e.code) + "). Nothing was landed."
}

// runGit runs git in dir ("" = here): raw stdout, exit code, stderr.
// File names come back as they are: by default git writes "café.ts" as "caf\303\251.ts", which
// kempt then looked for and called deleted.
func runGit(dir string, args []string, env []string) (string, int, string, error) {
	cmd := exec.Command(gitBin(), append([]string{"-c", "core.quotePath=false"}, args...)...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	gate()
	inflight.Add(1)
	done := traced(append([]string{"git"}, args...)...)
	err := cmd.Run()
	done()
	inflight.Add(-1)
	gate()
	code := 0
	if err != nil {
		code = -1
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		}
	}
	return out.String(), code, errb.String(), err
}

// gitNet runs a git command that talks to a remote (push, fetch). git has no network timeout of
// its own, so a dropped connection can hang it forever: on 3 Dec 2026 a push sat 16 minutes on a
// closed socket while every other agent waited. Here a stalled transfer ends in 15 s (curl's
// low-speed limit; SSH keepalives), git never stops to ask for a password nobody will type, and
// anything still running at `limit` is killed with its helpers. A stall or a dropped connection
// is tried once more; a hang that ran the whole limit isn't. Borrowed from GitLab's advice for
// stalled pushes (http.lowSpeedLimit/Time).
func gitNet(limit time.Duration, args ...string) (string, error) {
	var out string
	var err error
	for try := 0; try < 2; try++ {
		out, err = gitNetOnce(limit, args)
		if err == nil || err.(*gitErr).code == codeTimedOut || !netFlaky(err.(*gitErr)) {
			break // a hang that lasted the whole limit won't clear in a second try
		}
	}
	return out, err
}

var netFlakyRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)timed out|unable to access|could not resolve|connection (reset|refused|closed)|early EOF|RPC failed|operation too slow|remote end hung up|broken pipe`)
})

func netFlaky(e *gitErr) bool { return e.code == codeTimedOut || netFlakyRe().MatchString(e.stderr) }

const codeTimedOut = -2

func gitNetOnce(limit time.Duration, args []string) (string, error) {
	cmd := exec.Command(gitBin(), append([]string{"-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=15"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if own, _ := TryGit("config", "--get", "core.sshCommand"); os.Getenv("GIT_SSH_COMMAND") == "" && own == "" {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o ConnectTimeout=15 -o ServerAliveInterval=5 -o ServerAliveCountMax=3 -o BatchMode=yes")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so the kill reaches git-remote-https and ssh too
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	gate()
	if err := cmd.Start(); err != nil {
		return "", &gitErr{-1, "", err.Error(), ""}
	}
	var timedOut atomic.Bool
	t := time.AfterFunc(limit, func() { timedOut.Store(true); _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	checkStarted(cmd) // its own process group too: a stop ends a push or fetch in flight
	inflight.Add(1)
	defer traced(append([]string{"git"}, args...)...)()
	err := cmd.Wait()
	inflight.Add(-1)
	checkEnded(cmd)
	t.Stop()
	gate()
	switch {
	case timedOut.Load():
		return "", &gitErr{codeTimedOut, o.String(), "timed out after " + itoa(int(limit.Seconds())) + " s with no answer from the remote", ""}
	case err != nil:
		code := -1
		if x, ok := err.(*exec.ExitError); ok {
			code = x.ExitCode()
		}
		return "", &gitErr{code, o.String(), e.String(), strings.Join(args, " ")}
	}
	return jsTrimEnd(o.String()), nil
}

// gitReason: git's own reason out of a failed command's output, not whatever a hook printed
// before it (a push once reported 40 lines of a build tool's warnings as its error).
func gitReason(stderr string) string {
	var keep []string
	for _, l := range lines(stderr) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "error:") || strings.HasPrefix(t, "fatal:") || strings.HasPrefix(t, "! [") || strings.HasPrefix(t, "timed out") {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		ls := lines(strings.TrimSpace(stderr))
		if len(ls) == 0 {
			return "no message from git"
		}
		keep = ls[len(ls)-1:]
	}
	return jsTrim(strings.Join(keep, "; "))
}

// prePushHook: the repo has a pre-push hook. It runs inside git push and may rightly take
// minutes (a build), so a push with one gets a longer limit.
func prePushHook() bool {
	p, _ := TryGit("rev-parse", "--git-path", "hooks/pre-push")
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.Mode()&0o111 != 0
}

// gitIn: git's output without trailing whitespace; an error carries the exit code and output.
func gitIn(dir string, args []string, env []string) (string, error) {
	raw, code, stderr, err := runGit(dir, args, env)
	s := jsTrimEnd(raw)
	if err != nil {
		return s, &gitErr{code, raw, stderr, strings.Join(args, " ")}
	}
	return s, nil
}

// Git runs git here and stops kempt with git's message if it fails.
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
// blobIds: git's ids for many file versions ("main:src/a.ts") through one process; "-" where
// there is no such file.
func blobIds(dir string, specs []string) []string {
	out := make([]string, len(specs))
	for i := range out {
		out[i] = "-"
	}
	if len(specs) == 0 {
		return out
	}
	cmd := exec.Command(gitBin(), "cat-file", "--batch-check")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(strings.Join(specs, "\n") + "\n")
	done := traced("git cat-file --batch-check", itoa(len(specs)))
	data, err := cmd.Output()
	done()
	if err != nil {
		return nil
	}
	ls := strings.Split(string(data), "\n")
	for k := range specs {
		if k < len(ls) {
			if f := strings.Fields(ls[k]); len(f) == 3 && f[1] == "blob" {
				out[k] = f[0]
			}
		}
	}
	return out
}

func show(dir string, specs []string) []res {
	out := make([]res, len(specs))
	if len(specs) == 0 {
		return out
	}
	cmd := exec.Command(gitBin(), "cat-file", "--batch")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(strings.Join(specs, "\n") + "\n")
	done := traced("git cat-file --batch", itoa(len(specs)))
	data, _ := cmd.Output()
	done()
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
// read: a whole file. Git's small files (HEAD, refs, gitdir) are read with one open, one read and
// one close: os.ReadFile also asks the file's size twice and reads again to find the end, which
// doubles the cost of reading 24 worktrees' worth of them on every hook.
func read(f string) (string, bool) {
	fd, err := syscall.Open(f, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	for err == syscall.EINTR {
		fd, err = syscall.Open(f, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	}
	if err != nil {
		return "", false
	}
	var buf [4096]byte
	n, err := syscall.Read(fd, buf[:])
	for err == syscall.EINTR {
		n, err = syscall.Read(fd, buf[:])
	}
	syscall.Close(fd)
	if err != nil {
		return "", false
	}
	if n < len(buf) { // a short read of a plain file is its end
		return string(buf[:n]), true
	}
	b, err := os.ReadFile(f) // bigger than a page: read it the usual way
	return string(b), err == nil
}
func exists(p string) bool { _, err := os.Stat(p); return err == nil }
func realPath(p string) string {
	a, _ := filepath.Abs(p)
	if r, ok := realOf(a); ok {
		return r
	}
	return a
}

// realOf: a path with every link followed. Folders already resolved are remembered, so the
// worktrees side by side in one folder cost one lookup each instead of one per folder above.
var realSeen = map[string]string{}

func realOf(a string) (string, bool) {
	r, ok := realSeen[a]
	if ok {
		return r, true
	}
	d := filepath.Dir(a)
	if d == a {
		return a, true
	}
	st, err := os.Lstat(a)
	if err != nil {
		return "", false
	}
	if st.Mode()&os.ModeSymlink != 0 {
		if r, err = filepath.EvalSymlinks(a); err != nil {
			return "", false
		}
	} else {
		rd, ok := realOf(d)
		if !ok {
			return "", false
		}
		r = filepath.Join(rd, filepath.Base(a))
	}
	realSeen[a] = r
	return r, true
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
// Asked once per run: whether a repo keeps refs in a reftable, and its packed-refs list.
var (
	reftables = map[string]bool{}
	packeds   = map[string]packedList{}
)

type packedList struct {
	sig  string // size, time and inode: read again when the file changes (a long land, git gc)
	refs map[string]string
}

func isReftable(common string) bool {
	v, ok := reftables[common]
	if !ok {
		v = exists(filepath.Join(common, "reftable"))
		reftables[common] = v
	}
	return v
}

// packedRef: a ref's commit from the packed-refs list, read and indexed once until it changes.
func packedRef(common, ref string) string {
	f := filepath.Join(common, "packed-refs")
	sig := ""
	if st, err := os.Stat(f); err == nil {
		sig = statSig(st)
	}
	p, ok := packeds[common]
	if !ok || p.sig != sig {
		m := map[string]string{}
		b, _ := os.ReadFile(f)
		for _, l := range strings.Split(string(b), "\n") {
			if sp := strings.IndexByte(l, ' '); sp >= 40 && sp <= 64 && isHex(l[:sp]) {
				if _, seen := m[l[sp+1:]]; !seen {
					m[l[sp+1:]] = l[:sp]
				}
			}
		}
		p = packedList{sig, m}
		packeds[common] = p
	}
	return p.refs[ref]
}
func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func refSha(common, ref string) string {
	if isReftable(common) { // newer ref storage: ask git
		s, _ := TryGit("--git-dir", common, "rev-parse", "-q", "--verify", ref)
		return s
	}
	for hops := 0; hops < 5; hops++ {
		s, ok := read(filepath.Join(common, ref))
		s = strings.TrimSpace(s)
		if !ok || s == "" {
			break
		}
		if !strings.HasPrefix(s, "ref: ") {
			return s
		}
		ref = s[5:] // a branch that points at another (refs/heads/master -> main): follow it
	}
	return packedRef(common, ref)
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
		dot, ok := read(filepath.Join(gd, "gitdir"))
		dot = strings.TrimSpace(dot)
		if ok && dot != "" && !filepath.IsAbs(dot) {
			dot = filepath.Join(gd, dot) // worktree.useRelativePaths (git 2.48): relative to this folder
		}
		if ok && dot != "" && exists(dot) {
			out = append(out, wtree{realPath(filepath.Dir(dot)), gd})
		}
	}
	return out
}

// kemptOn: is kempt's merger set up for this repo? (Its section in the repo's or the user's git config.)
func kemptOn(common string) bool {
	home, _ := os.UserHomeDir()
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(home, ".config")
	}
	global := os.Getenv("GIT_CONFIG_GLOBAL")
	if global == "" {
		global = filepath.Join(home, ".gitconfig")
	}
	re := regexp.MustCompile(`(?m)^\s*\[merge\s+"kempt"\]`)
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

// openMemo: one memo per repo per run, read once, shared by everything that asks.
var memos = map[string]*memoFile{}

func openMemo(common string) *memoFile {
	if m, ok := memos[common]; ok {
		return m
	}
	m := readMemo(common)
	memos[common] = m
	return m
}

func readMemo(common string) *memoFile {
	m := &memoFile{f: filepath.Join(common, "kempt-cache.json"), data: map[string]json.RawMessage{}}
	if b, err := os.ReadFile(m.f); err == nil && !m.scan(b) {
		m.data, m.order = map[string]json.RawMessage{}, nil // not the shape save writes: read it slowly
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

// scan reads the file in the one shape save writes ({"key":value,...}, no spaces) about 6x faster
// than a general JSON reader. False if it isn't that shape.
func (m *memoFile) scan(b []byte) bool {
	n := len(b)
	if n < 2 || b[0] != '{' || b[n-1] != '}' {
		return false
	}
	// strEnd: the index just past the JSON string starting at b[i] (a '"'), or -1.
	strEnd := func(i int) int {
		for i++; i < n; i++ {
			switch b[i] {
			case '\\':
				i++
			case '"':
				return i + 1
			}
		}
		return -1
	}
	i := 1
	for i < n-1 {
		if b[i] != '"' {
			return false
		}
		ke := strEnd(i)
		if ke < 0 || ke >= n || b[ke] != ':' {
			return false
		}
		k := string(b[i+1 : ke-1])
		if bytes.IndexByte(b[i+1:ke-1], '\\') >= 0 {
			if json.Unmarshal(b[i:ke], &k) != nil {
				return false
			}
		}
		v, depth := ke+1, 0
		j := v
		for ; j < n-1; j++ {
			c := b[j]
			if c == '"' {
				if j = strEnd(j); j < 0 {
					return false
				}
				j--
			} else if c == '[' || c == '{' {
				depth++
			} else if c == ']' || c == '}' {
				depth--
			} else if c == ',' && depth == 0 {
				break
			}
		}
		if depth != 0 || j == v || !json.Valid(b[v:j]) {
			return false
		}
		if _, ok := m.data[k]; !ok {
			m.order = append(m.order, k)
		}
		m.data[k] = json.RawMessage(b[v:j])
		i = j + 1
	}
	return true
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

// fileId: git's id for a file's contents, and whether it's there. Like git's index, it
// remembers each file's id by its size, modification time and inode, so an unchanged file is
// never read again. A file changed within the last 2 seconds isn't remembered: a quick second
// edit could leave its size and time the same (git calls this "racy"). Returns the contents
// when it had to read them.
// statSig: a file's size, modification time and inode, the way git's index tells files apart.
func statSig(st os.FileInfo) string {
	var ino uint64
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		ino = uint64(sys.Ino)
	}
	return strconv.FormatInt(st.Size(), 10) + "." + strconv.FormatInt(st.ModTime().UnixNano(), 10) + "." + strconv.FormatUint(ino, 10)
}

func fileId(cache *memoFile, p string) (string, []byte, bool) {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "-", nil, false
	}
	sig := statSig(st)
	key := "s|" + p
	if v, ok := cache.get(key); ok {
		var e [2]string
		if json.Unmarshal(v, &e) == nil && e[0] == sig {
			return e[1], nil, true
		}
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "-", nil, false
	}
	id := blobId(b)
	if time.Since(st.ModTime()) > 2*time.Second && int64(len(b)) == st.Size() {
		cache.set(key, [2]string{sig, id})
	}
	return id, b, true
}

// readText: a whole file as a string, read once into a buffer of its size (os.ReadFile then
// string() copies it a second time; across a project's 800 source files that is 8 MB more).
func readText(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	b := make([]byte, 0, st.Size()+1) // +1: a file that grew since is still read to its end
	for {
		n, err := f.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if len(b) == cap(b) {
			b = append(b, 0)[:len(b)]
		}
	}
	if len(b) == 0 {
		return "", nil
	}
	return unsafe.String(&b[0], len(b)), nil // b is never written again
}

// readTexts: many files side by side. A file that isn't there (or can't be reached, or is a
// folder) is left out (ok false).
func readTexts(paths []string) (texts []string, ok []bool) {
	texts, ok = make([]string, len(paths)), make([]bool, len(paths))
	errs := make([]error, len(paths))
	k := runtime.NumCPU()
	each(k, func(c int) {
		for i := c; i < len(paths); i += k {
			texts[i], errs[i] = readText(paths[i])
			ok[i] = errs[i] == nil
		}
	})
	for i, err := range errs {
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if st, serr := os.Stat(paths[i]); serr != nil || st.IsDir() {
			continue // a path through a file, a link loop, a folder with no way in, a folder
		}
		panic(err) // a file that is there and won't read: here, not on a reader's goroutine, so kempt says it and exits as usual
	}
	return texts, ok
}
