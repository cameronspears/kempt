package main

import (
	"strings"
	"testing"
)

// TestSoftResetDenialTrunk: a repo whose main is called trunk gets the same guard as main.
func TestSoftResetDenialTrunk(t *testing.T) {
	dir, git, write := testRepo(t)
	git("checkout", "-q", "-b", "trunk")
	git("config", "weft.main", "trunk")
	git("config", "merge.weft.driver", "weft merge %O %A %B %P")
	write("a.txt", "a\n")
	git("add", "a.txt")
	git("commit", "-qm", "one")
	git("checkout", "-q", "-b", "work")
	git("checkout", "-q", "trunk")
	write("a.txt", "b\n")
	git("commit", "-qam", "landed")
	git("checkout", "-q", "work")
	for _, c := range []string{"git reset --soft trunk", "git reset --soft main"} {
		got := softResetDenial(c, dir)
		if want := strings.HasSuffix(c, "trunk"); (got != "") != want {
			t.Errorf("%q: denial %q", c, got)
		}
	}
}

// The Bash hook stops a soft reset onto main that runs, not one a commit message mentions.
func TestSoftResets(t *testing.T) {
	runs := map[string]string{
		"git reset --soft main":                              "main",
		"git reset --soft main && git commit -m x":           "main",
		"cd x; git -C ../B reset --soft origin/main":         "origin/main",
		"echo hi | git reset --soft master":                  "master",
		"true || git reset -q --soft main\n":                 "main",
		"git status\ngit reset --soft main":                  "main",
		"echo \"$(git reset --soft main)\"":                  "main",
		"echo `git reset --soft main`":                       "main",
		"(git reset --soft main)":                            "main",
		"GIT_EDITOR=true git reset --soft main":              "main",
		"/usr/bin/git reset --soft 'main'":                   "main",
		"git -c core.x=1 reset --soft main":                  "main",
		"git commit -m \"a\" && git reset --soft main":       "main",
		"git commit -m 'x'; \\\ngit reset --soft main":       "main",
		"git commit -m \"$(echo x)\"; git reset --soft main": "main",
	}
	for cmd, want := range runs {
		got := softResets(cmd)
		if len(got) != 1 || got[0][1] != want {
			t.Errorf("%q: got %v, want %s", cmd, got, want)
		}
	}
	if got := softResets("git -C ../B reset --soft main"); len(got) != 1 || got[0][0] != "../B" {
		t.Errorf("-C folder: got %v", got)
	}
	for _, cmd := range []string{
		`git commit -m "docs: never run git reset --soft main here"`,
		`git commit -m 'git reset --soft main is bad'`,
		`echo git reset --soft main`,
		"git log # then git reset --soft main",
		`git reset --soft HEAD~2`,
		`git reset main`,
		`git commit -m "a; git reset --soft main"`,
		"git commit -m \"use `weft land` not git reset --soft main\"",
		`grep -r "git reset --soft main" docs`,
	} {
		if got := softResets(cmd); len(got) != 0 {
			t.Errorf("%q: got %v, want none", cmd, got)
		}
	}
}
