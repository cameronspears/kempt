package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestQfileOnePerBranch: two branches never share a queue file, on a disk that ignores case too
// (feat/a and feat_a once did, and an agent got the other's result).
func TestQfileOnePerBranch(t *testing.T) {
	qd = t.TempDir()
	defer func() { qd = "" }()
	seen := map[string]string{}
	for _, b := range []string{"feat/a", "feat_a", "feat-a", "feat%2Fa", "Fix", "fix", "FIX", "agent-b"} {
		f := strings.ToLower(qfile(b))
		if o, dup := seen[f]; dup {
			t.Errorf("%q and %q share the queue file %s", o, b, f)
		}
		seen[f] = b
	}
	if got := filepath.Base(qfile("agent-b")); got != "agent-b.json" {
		t.Errorf("a plain branch name should stay readable, got %s", got)
	}
}

// TestFinishMoveAfterMainMovedOn: a leader killed after moving main left its batch untold; main
// then moved on (an outside commit). The next leader still tells the batch it landed.
func TestFinishMoveAfterMainMovedOn(t *testing.T) {
	dir := t.TempDir()
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "a", "GIT_AUTHOR_EMAIL": "a@a", "GIT_COMMITTER_NAME": "a", "GIT_COMMITTER_EMAIL": "a@a"} {
		t.Setenv(k, v)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	head := git("rev-parse", "HEAD") // the agent's queued work (stands in for it)
	git("commit", "-q", "--allow-empty", "-m", "landed by the killed leader")
	landedTip := git("rev-parse", "HEAD")
	git("commit", "-q", "--allow-empty", "-m", "an outside commit, after")
	was, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(was)
	common := filepath.Join(dir, ".git")
	qd = filepath.Join(common, "kempt-queue")
	defer func() { qd = "" }()
	qwrite(obj("branch", "agent-b", "head", head, "pid", os.Getpid(), "status", "waiting"))
	told := obj("branch", "agent-b", "head", head, "pid", os.Getpid(), "status", "landed", "landedAs", landedTip)
	j, _ := json.Marshal(moving{Main: "main", Tip: landedTip, Told: []string{stringify(told, "")}})
	if err := os.WriteFile(movingFile(common), j, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := movedWith(common, "agent-b", head); got != landedTip {
		t.Errorf("movedWith: got %q, want %q", got, landedTip)
	}
	finishMove(common)
	if e := qread("agent-b"); e == nil || str(e, "status") != "landed" {
		t.Errorf("the batch wasn't told it landed: %v", e)
	}
	if exists(movingFile(common)) {
		t.Error("the move note should be gone")
	}
}
