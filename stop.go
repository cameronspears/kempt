package main

// Being stopped part-way. A landing works in the agent's own folder with HEAD off its branch, so
// a kempt that is killed there used to leave the agent stranded: in 60 landings killed at random
// moments (bench/kill.mjs, v0.2.10), 12 left a folder on no branch and its next `kempt land`
// refused. Two halves:
//   - a polite stop (TERM, INT, HUP: a stopped session, Ctrl-C) undoes what was in progress
//     before kempt exits;
//   - a kill that can't be caught (kill -9, a crash, power loss) leaves a note in the folder's
//     git dir, and the next kempt command there puts the folder back first.

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"runtime/metrics"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var (
	stopping atomic.Bool  // a stop was asked for: start nothing new
	inflight atomic.Int32 // child processes running right now
	// commitPoint: held while main moves and everyone in the batch is told. A stop waits for it:
	// once main has moved, telling the batch must finish, or their work would land twice.
	commitPoint sync.Mutex
	committing  atomic.Bool
	checksMu    sync.Mutex
	checkGroups = map[int]bool{} // process groups of checks running now
	onStop      func() string    // undo what this command has in progress; or say what had already happened
	settled     atomic.Value     // landedAs, once settle has read and removed a "landed" queue entry
	restoring   sync.Mutex       // held while a folder is being put back on its branch
)

// gate: called around every child process. After a stop is asked for, whoever gets here waits
// forever (the stopper exits the program), except inside the commit point.
func gate() {
	if stopping.Load() && !committing.Load() {
		select {}
	}
}

func catchStops() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		sig := <-c
		stopping.Store(true)
		checksMu.Lock()
		for g := range checkGroups {
			_ = syscall.Kill(-g, syscall.SIGKILL)
		}
		checksMu.Unlock()
		commitPoint.Lock() // if main is moving, let that finish
		for t := time.Now(); inflight.Load() > 0 && time.Since(t) < 10*time.Second; {
			time.Sleep(5 * time.Millisecond)
		}
		note := "kempt: stopped before it finished; what was in progress is undone. Your commits are safe on your branch."
		if onStop != nil {
			if s := onStop(); s != "" { // what was in progress had already finished
				note = s
			}
		}
		fmt.Fprintln(os.Stderr, note)
		os.Exit(128 + int(sig.(syscall.Signal)))
	}()
}

// memoryCeiling: kempt normally uses 10 to 20 MB (measured on a 300-file TypeScript project). If its
// own memory ever passes 2 GB that is a bug in kempt, and on a 16 GB laptop shared by many agents
// a runaway freezes everyone: stop the same way a polite stop does, undoing what was in
// progress, and say so. (It watches kempt's own heap, not the checks or git it starts.)
const memoryLimit = 2 << 30

// A timer that re-arms itself rather than a goroutine with a ticker: a command that ends within
// 100 ms (most do) never starts it.
//
// Garbage collection waits too: most commands are done in a few milliseconds, and collecting a
// 3 MB heap over and over (a merge of a 10,000-line file did it 11 times) only adds to that.
// So collection starts off, held back only by a 128 MB limit, and turns on as usual the first
// time the timer fires: a long-running command (a landing waiting for checks) collects normally.
func memoryCeiling() {
	// Most runs finish in a few milliseconds: collect nothing until 128 MB or the first 100 ms,
	// then as usual. Not when GOGC or GOMEMLIMIT asks for something else.
	held := os.Getenv("GOGC") == "" && os.Getenv("GOMEMLIMIT") == ""
	gc, limit := 100, int64(math.MaxInt64)
	if held {
		gc, limit = debug.SetGCPercent(-1), debug.SetMemoryLimit(128<<20)
	}
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	var look func()
	look = func() {
		if held { // first time round
			held = false
			debug.SetGCPercent(gc)
			debug.SetMemoryLimit(limit)
		}
		metrics.Read(s)
		if s[0].Value.Kind() == metrics.KindUint64 && s[0].Value.Uint64() > memoryLimit {
			fmt.Fprintln(os.Stderr, "kempt stopped itself: it was using over 2 GB of memory, which is a bug in kempt (it normally needs under 50 MB). Please report what you were doing.")
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
			return
		}
		time.AfterFunc(100*time.Millisecond, look)
	}
	time.AfterFunc(100*time.Millisecond, look)
}

// rawGit: git in dir with no gate, for undoing things while stopping or recovering.
func rawGit(dir string, args ...string) (string, bool) {
	cmd := exec.Command(gitBin(), args...)
	cmd.Dir = dir
	done := traced(append([]string{"git"}, args...)...)
	o, err := cmd.Output()
	done()
	return strings.TrimSpace(string(o)), err == nil
}

// ---------- the note kempt leaves while a folder is part-way through something ----------
// One file per folder (in its git dir), one stage at a time: `doing` says which.
type busy struct {
	Pid    int    `json:"pid"`
	Doing  string `json:"doing"`           // "land": stacking with HEAD off the branch. "sync": rebasing
	Branch string `json:"branch"`          // the branch the folder belongs on
	Group  int    `json:"group,omitempty"` // process group of the long git command running now
}

func busyFile(gitDir string) string { return filepath.Join(gitDir, "kempt-busy") }
func busyWrite(gitDir string, b busy) {
	j, _ := json.Marshal(b)
	t := busyFile(gitDir) + "." + itoa(os.Getpid())
	if os.WriteFile(t, j, 0o644) == nil {
		_ = os.Rename(t, busyFile(gitDir))
	}
}
func busyRead(gitDir string) (b busy, ok bool) {
	s, ok := read(busyFile(gitDir))
	return b, ok && json.Unmarshal([]byte(s), &b) == nil && b.Branch != ""
}
func busyStart(gitDir, doing, branch string) {
	busyWrite(gitDir, busy{Pid: os.Getpid(), Doing: doing, Branch: branch})
}
func busyEnd(gitDir string) { _ = os.Remove(busyFile(gitDir)) }

// busyDone: the folder holds nothing of what the note was about, so there is nothing to undo.
func busyDone(gitDir, common string, b busy) bool {
	if b.Doing == "sync" { // the rebase had finished, or never began
		return !exists(filepath.Join(gitDir, "rebase-merge")) && !exists(filepath.Join(gitDir, "rebase-apply"))
	}
	return headOf(gitDir, common).branch != "" // a landing, and the folder is already back on its branch
}

// busySweep: drop the notes dead kempt processes left in any folder of this repo with nothing to
// undo. kempt killed in the instant between putting a folder back on its branch and removing its
// note leaves one (two separate files can't change as one). The folder's own next kempt command
// would clear it, but an agent whose work landed may never run one there.
func busySweep(common string) {
	dirs, _ := filepath.Glob(filepath.Join(common, "worktrees", "*"))
	for _, gd := range append(dirs, common) {
		b, ok := busyRead(gd)
		if !ok || b.Pid == os.Getpid() || alive(b.Pid) {
			continue
		}
		// A sync's rebase may be starting in its last second (see gitLong). A landing's long
		// commands only cherry-pick off the branch, so back on it there is none to wait for.
		if b.Doing == "sync" && b.Group > 1 && syscall.Kill(-b.Group, 0) == nil {
			continue
		}
		if busyDone(gd, common, b) {
			busyEnd(gd)
		}
	}
}

// gitLong: a git command that rewrites the folder over many steps (rebase, cherry-pick). Run so
// it cannot outlive kempt: a rebase left running after kempt was killed would fight the recovery.
// The note says which process group it is, so recovery can wait for it to be gone.
func gitLong(gitDir string, args, env []string) (string, error) {
	cmd := exec.Command("sh", append([]string{"-c", longScript, "kempt-git", itoa(os.Getpid()), gitBin()}, args...)...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var o, e strings.Builder
	cmd.Stdout, cmd.Stderr = &o, &e
	gate()
	if err := cmd.Start(); err != nil {
		return "", &gitErr{-1, "", err.Error(), ""}
	}
	if b, ok := busyRead(gitDir); ok && b.Pid == os.Getpid() {
		b.Group = cmd.Process.Pid
		busyWrite(gitDir, b)
	}
	inflight.Add(1)
	done := traced(append([]string{"git"}, args...)...)
	err := cmd.Wait()
	done()
	inflight.Add(-1)
	gate()
	if err != nil {
		code := -1
		if x, ok := err.(*exec.ExitError); ok {
			code = x.ExitCode()
		}
		return jsTrimEnd(o.String()), &gitErr{code, o.String(), e.String(), strings.Join(args, " ")}
	}
	return jsTrimEnd(o.String()), nil
}

const longScript = `(while kill -0 "$1" 2>/dev/null; do sleep 1; done; kill -s KILL -- -$$ || kill -KILL -$$) >/dev/null 2>&1 &
w=$!; trap 'kill "$w" 2>/dev/null' EXIT; shift; "$@"`

// backOnBranch: undo a half-made stack in the folder at top and return to its branch. Only
// called for a folder that was clean when its landing began (land refuses otherwise).
func backOnBranch(top, gitDir, branch string) bool {
	// One restore at a time: a stop arriving while the landing's own tidy-up is running must
	// wait for it, not run a second restore on the same folder (that left files staged).
	restoring.Lock()
	defer restoring.Unlock()
	rawGit(top, "cherry-pick", "--abort")
	rawGit(top, "reset", "-q", "--hard")
	_, ok := rawGit(top, "checkout", "-q", branch)
	if ok {
		busyEnd(gitDir)
	}
	return ok
}

// recoverInterrupted: if kempt was killed part-way through a landing or a sync in this folder, put
// the folder back as it was before. Returns what to tell the agent (nothing if nothing to do).
func recoverInterrupted(r *repoInfo) (notes []string) {
	defer func() { notes = append(notes, putBack(r.gitDir)...) }() // files a landing moved aside (see aside.go)
	b, ok := busyRead(r.gitDir)
	if !ok {
		if _, there := read(busyFile(r.gitDir)); there {
			busyEnd(r.gitDir) // unreadable: nothing to go on
		}
		return nil
	}
	if b.Pid != os.Getpid() && alive(b.Pid) {
		return nil // still running
	}
	// Its long git command dies with it within a second (see gitLong); don't start before it has.
	// Only if that group is still kempt's: a note left long ago names a process group whose number
	// the system may have given to something else since, which was waited on for 3 s on every
	// hook and then killed, its index.lock removed from under it.
	ours := b.Group > 1 && syscall.Kill(-b.Group, 0) == nil && kemptGroup(b.Group)
	if ours {
		for t := time.Now(); syscall.Kill(-b.Group, 0) == nil && time.Since(t) < 3*time.Second; {
			time.Sleep(50 * time.Millisecond)
		}
		_ = syscall.Kill(-b.Group, syscall.SIGKILL)
	}
	// A git killed with it leaves its lock behind, the plain ones too (a checkout or reset killed
	// part-way): the owner is gone, so it is stale, unless a git started in this folder just now.
	lk := filepath.Join(r.gitDir, "index.lock")
	if st, err := os.Stat(lk); err == nil && (ours || time.Since(st.ModTime()) > time.Second) {
		_ = os.Remove(lk)
	}
	if busyDone(r.gitDir, r.common, b) {
		busyEnd(r.gitDir)
		return nil
	}
	picking := exists(filepath.Join(r.gitDir, "CHERRY_PICK_HEAD")) || exists(filepath.Join(r.gitDir, "sequencer"))
	st, _ := rawGit(r.top, "status", "--porcelain", "--untracked-files=no")
	if b.Doing == "sync" {
		// What is in the folder may be half of a commit being replayed, or an edit made since:
		// they can't be told apart, so keep a copy before putting the branch back.
		kept := ""
		if st != "" {
			if sha, ok := rawGit(r.top, "stash", "create"); ok && sha != "" {
				rawGit(r.top, "update-ref", "refs/kempt/rescued", sha)
				kept = " Uncommitted changes found here were kept as " + sha[:8] + " (git stash apply " + sha[:8] + " brings them back)."
			}
		}
		if _, ok := rawGit(r.top, "rebase", "--abort"); !ok {
			return []string{"kempt: your last sync was stopped part-way and left a rebase half done, and kempt couldn't undo it. Your commits are safe on " + b.Branch + ". Run: git rebase --abort   then kempt sync." + kept}
		}
		busyEnd(r.gitDir)
		return []string{"kempt: your last sync was stopped part-way. This folder is back on " + b.Branch + " as it was before, and nothing was lost; run kempt sync again." + kept}
	}
	// Changes made since the kill are the agent's own: never throw them away.
	if st != "" && !picking {
		if _, ok := rawGit(r.top, "checkout", "-q", b.Branch); ok {
			busyEnd(r.gitDir)
			return []string{"kempt: your last landing was stopped part-way and left this folder off its branch. You are back on " + b.Branch + " with your uncommitted changes kept. Nothing was lost; run kempt land again when ready."}
		}
		return []string{"kempt: your last landing was stopped part-way and left this folder off its branch (" + b.Branch + "), and you have uncommitted changes that are in the way. Your commits are safe on " + b.Branch + ". To get back: git stash push -m rescue && git checkout " + b.Branch + " && git stash pop"}
	}
	if backOnBranch(r.top, r.gitDir, b.Branch) {
		return []string{"kempt: your last landing was stopped part-way. This folder is back on " + b.Branch + " and nothing was lost; if your work isn't on main yet, run kempt land again."}
	}
	return []string{"kempt: your last landing was stopped part-way and kempt couldn't put this folder back on " + b.Branch + ". Your commits are safe there: run git checkout " + b.Branch}
}

// kemptGroup: process group g is one kempt started (a long git command or a check), not a group
// whose number was handed out again after kempt's ended.
func kemptGroup(g int) bool {
	o, err := exec.Command("ps", "-A", "-o", "pgid=,command=").Output()
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(o), "\n") {
		f := strings.Fields(l)
		if len(f) > 1 && f[0] == itoa(g) && (strings.Contains(l, " kempt-git ") || strings.Contains(l, " kempt-check ")) {
			return true
		}
	}
	return false
}

// ---------- checks: stopped with kempt, however kempt stops ----------
// checkScript runs the check ($2) while a watcher makes sure it can't outlive kempt ($1): if kempt
// is killed outright, the watcher kills the check's whole process group within a second. (A
// landing killed mid-check used to leave the check running: a 5-minute simulation, orphaned.)
const checkScript = `(while kill -0 "$1" 2>/dev/null; do sleep 1; done; kill -s KILL -- -$$ || kill -KILL -$$) >/dev/null 2>&1 &
w=$!; trap 'kill "$w" 2>/dev/null' EXIT; eval "$2"`

func checkCmd(check string, env []string) *exec.Cmd {
	cmd := exec.Command("sh", "-c", checkScript, "kempt-check", itoa(os.Getpid()), check)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // its own group, so all of it can be stopped
	return cmd
}
func checkStarted(cmd *exec.Cmd) {
	checksMu.Lock()
	checkGroups[cmd.Process.Pid] = true
	checksMu.Unlock()
}
func checkEnded(cmd *exec.Cmd) {
	checksMu.Lock()
	delete(checkGroups, cmd.Process.Pid)
	checksMu.Unlock()
}

// onMainHere: after leading a batch that landed my own work, this folder already holds main's
// tip (detached). Rather than going back to my branch only to move it to main a moment later
// (two rewrites of the folder), drop anything the checks left in tracked files, point my branch
// at main and put the folder on it. Killed part-way, recovery finds what it always does: a
// detached folder (it goes back on the branch, which is already at main) or one on its branch.
func onMainHere(g *repoInfo, branch, m string) bool {
	e := qread(branch)
	h := headOf(g.gitDir, g.common)
	if e == nil || str(e, "status") != "landed" || h.branch != "" || h.sha == "" || h.sha != tip(g.common, m) || h.sha != str(e, "main") {
		return false
	}
	if exists(filepath.Join(g.gitDir, "CHERRY_PICK_HEAD")) || exists(filepath.Join(g.gitDir, "sequencer")) {
		return false
	}
	if landedClash(g.top, str(e, "head"), h.sha) != "" {
		return false // back on the branch instead: settle says why
	}
	restoring.Lock()
	defer restoring.Unlock()
	if _, ok := rawGit(g.top, "reset", "-q", "--hard"); !ok {
		return false
	}
	if _, ok := rawGit(g.top, "update-ref", "-m", "kempt land: landed on "+m, "refs/heads/"+branch, h.sha, str(e, "head")); !ok {
		return false
	}
	if _, ok := rawGit(g.top, "symbolic-ref", "-m", "kempt land: back on "+branch, "HEAD", "refs/heads/"+branch); !ok {
		return false
	}
	busyEnd(g.gitDir)
	return true
}
