package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// gitRepo: a fresh repo with main checked out in d/main, git's config and HOME kept away from
// the user's own.
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	d, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", d)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(d, "gitconfig"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(d, "xdg"))
	os.WriteFile(filepath.Join(d, "gitconfig"), []byte("[user]\n\tname = t\n\temail = t@t\n"), 0o644)
	m := filepath.Join(d, "main")
	for f, s := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(m, f)), 0o755)
		os.WriteFile(filepath.Join(m, f), []byte(s), 0o644)
	}
	run(t, m, "init", "-q", "-b", "main")
	run(t, m, "add", "-A")
	run(t, m, "commit", "-qm", "base")
	return m
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// A file outside another worktree's sparse checkout isn't there, but it isn't deleted: it
// mustn't look like that agent's change.
func TestTheirWorkSparse(t *testing.T) {
	m := gitRepo(t, map[string]string{
		"lib/a.ts": "export function f() {\n  return 1\n}\n",
		"app/b.ts": "export function h() {\n  return 1\n}\n",
	})
	wt := filepath.Join(filepath.Dir(m), "wt")
	run(t, m, "worktree", "add", "-q", wt, "-b", "x")
	run(t, wt, "sparse-checkout", "set", "app")
	if _, err := os.Stat(filepath.Join(wt, "lib/a.ts")); err == nil {
		t.Skip("this git doesn't do sparse checkouts")
	}
	os.WriteFile(filepath.Join(m, "lib/a.ts"), []byte("export function f() {\n  return 2\n}\n"), 0o644)
	r := repoOf(m)
	others, _ := theirWork(r, "main", []string{"lib/a.ts", "app/b.ts"}, nil)
	if len(others) != 0 {
		t.Fatalf("want no other agent's work, got %v", others[0].files.m)
	}
	// a real deletion inside the cone still counts
	os.Remove(filepath.Join(wt, "app/b.ts"))
	others, _ = theirWork(r, "main", []string{"lib/a.ts", "app/b.ts"}, nil)
	if len(others) != 1 || len(others[0].files.m["app/b.ts"]) == 0 || len(others[0].files.m["lib/a.ts"]) != 0 {
		t.Fatalf("want app/b.ts deleted, got %+v", others)
	}
}
