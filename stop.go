package main

// Being stopped part-way. A landing works in the agent's own folder with HEAD off its branch, so
// a weft that is killed there used to leave the agent stranded: in 60 landings killed at random
// moments (bench/kill.mjs, v0.2.10), 12 left a folder on no branch and its next `weft land`
// refused. Two halves:
//   - a polite stop (TERM, INT, HUP: a stopped session, Ctrl-C) undoes what was in progress
//     before weft exits;
//   - a kill that can't be caught (kill -9, a crash, power loss) leaves a note in the folder's
//     git dir, and the next weft command there puts the folder back first.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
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
	onStop      func()           // undo what this command has in progress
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
		if onStop != nil {
			onStop()
		}
		fmt.Fprintln(os.Stderr, "weft: stopped before it finished; what was in progress is undone. Your commits are safe on your branch.")
		os.Exit(128 + int(sig.(syscall.Signal)))
	}()
}

// rawGit: git in dir with no gate, for undoing things while stopping or recovering.
func rawGit(dir string, args ...string) (string, bool) {
	cmd := exec.Command(gitBin(), args...)
	cmd.Dir = dir
	o, err := cmd.Output()
	return strings.TrimSpace(string(o)), err == nil
}

// ---------- the note a landing leaves while its folder is off its branch ----------
type leading struct {
	Pid    int    `json:"pid"`
	Branch string `json:"branch"`
}

func leadingFile(gitDir string) string { return filepath.Join(gitDir, "weft-leading") }

func leadingStart(gitDir, branch string) {
	j, _ := json.Marshal(leading{os.Getpid(), branch})
	_ = os.WriteFile(leadingFile(gitDir), j, 0o644)
}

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
		_ = os.Remove(leadingFile(gitDir))
	}
	return ok
}

// recoverLanding: if a landing was killed in this folder, put the folder back on its branch.
// Returns what to tell the agent (nothing if there was nothing to do).
func recoverLanding(r *repoInfo) []string {
	s, ok := read(leadingFile(r.gitDir))
	if !ok {
		return nil
	}
	var l leading
	if json.Unmarshal([]byte(s), &l) != nil || l.Branch == "" {
		_ = os.Remove(leadingFile(r.gitDir))
		return nil
	}
	if l.Pid != os.Getpid() && alive(l.Pid) {
		return nil // that landing is still running
	}
	if headOf(r.gitDir, r.common).branch != "" { // already back on a branch
		_ = os.Remove(leadingFile(r.gitDir))
		return nil
	}
	// Changes made since the kill are the agent's own: never throw them away.
	picking := exists(filepath.Join(r.gitDir, "CHERRY_PICK_HEAD")) || exists(filepath.Join(r.gitDir, "sequencer"))
	if st, _ := rawGit(r.top, "status", "--porcelain", "--untracked-files=no"); st != "" && !picking {
		if _, ok := rawGit(r.top, "checkout", "-q", l.Branch); ok {
			_ = os.Remove(leadingFile(r.gitDir))
			return []string{"weft: your last landing was stopped part-way and left this folder off its branch. You are back on " + l.Branch + " with your uncommitted changes kept. Nothing was lost; run weft land again when ready."}
		}
		return []string{"weft: your last landing was stopped part-way and left this folder off its branch (" + l.Branch + "), and you have uncommitted changes that are in the way. Your commits are safe on " + l.Branch + ". To get back: git stash push -m rescue && git checkout " + l.Branch + " && git stash pop"}
	}
	if backOnBranch(r.top, r.gitDir, l.Branch) {
		return []string{"weft: your last landing was stopped part-way. This folder is back on " + l.Branch + " and nothing was lost; if your work isn't on main yet, run weft land again."}
	}
	return []string{"weft: your last landing was stopped part-way and weft couldn't put this folder back on " + l.Branch + ". Your commits are safe there: run git checkout " + l.Branch}
}

// ---------- checks: stopped with weft, however weft stops ----------
// checkScript runs the check ($2) while a watcher makes sure it can't outlive weft ($1): if weft
// is killed outright, the watcher kills the check's whole process group within a second. (A
// landing killed mid-check used to leave the check running: a 5-minute simulation, orphaned.)
const checkScript = `(while kill -0 "$1" 2>/dev/null; do sleep 1; done; kill -s KILL -- -$$ || kill -KILL -$$) >/dev/null 2>&1 &
w=$!; trap 'kill "$w" 2>/dev/null' EXIT; eval "$2"`

func checkCmd(check string, env []string) *exec.Cmd {
	cmd := exec.Command("sh", "-c", checkScript, "weft-check", itoa(os.Getpid()), check)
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
