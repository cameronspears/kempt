package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSoftResetDenialTrunk: a repo whose main is called trunk gets the same guard as main.
func TestSoftResetDenialTrunk(t *testing.T) {
	dir, git, write := testRepo(t)
	git("checkout", "-q", "-b", "trunk")
	git("config", "kempt.main", "trunk")
	git("config", "merge.kempt.driver", "kempt merge %O %A %B %P")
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
	// run from somewhere else, after a cd into the stale folder: still refused
	if got := softResetDenial("cd "+dir+" && git reset --soft trunk", t.TempDir()); got == "" {
		t.Error("cd <folder> && git reset --soft trunk: not refused")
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
		"cat <<EOF > f\nhi\nEOF\ngit reset --soft main":      "main",
		"git reset --soft refs/heads/main":                   "refs/heads/main",
		"sudo git reset --soft main":                         "main",
		"env GIT_EDITOR=true git reset --soft main":          "main",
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
		"git commit -m \"use `kempt land` not git reset --soft main\"",
		`grep -r "git reset --soft main" docs`,
		// heredoc bodies are text: Claude Code's usual way to write a commit message
		"git commit -m \"$(cat <<'EOF'\nUndo the squash\n\ngit reset --soft main lost work\nEOF\n)\"",
		"git commit -F - <<EOF\ngit reset --soft master\nEOF",
		"cat <<-\"END\" | tee x\n\tgit reset --soft main\n\tEND",
	} {
		if got := softResets(cmd); len(got) != 0 {
			t.Errorf("%q: got %v, want none", cmd, got)
		}
	}
}

// TestGuardFileNames: a wipe-out of another agent's lines is refused whatever the file is called:
// git ends the diff's file line with a tab for a name with a space, and quotes one with a quote.
func TestGuardFileNames(t *testing.T) {
	for _, name := range []string{"plain.txt", "my notes.txt", "café.txt", "dir with space/x.go", `say "hi".txt`} {
		t.Run(name, func(t *testing.T) {
			dir, git, write := testRepo(t)
			old, _ := os.Getwd()
			os.Chdir(dir)
			defer os.Chdir(old)
			write(name, "header line one\n")
			git("add", ".")
			git("commit", "-qm", "base")
			base := git("rev-parse", "HEAD")
			write(name, "header line one\nalpha function one\nbeta function two\ngamma function three\ndelta function four\nepsilon five\n")
			git("commit", "-qam", "their work")
			theirs := git("rev-parse", "HEAD")
			j, _ := json.Marshal(landRec{Sha: theirs, Branch: "other", At: time.Now().UnixMilli()})
			os.WriteFile(filepath.Join(dir, ".git", "kempt-landed.log"), append(j, '\n'), 0o644)
			// my stale copy: written from the base version
			git("checkout", "-q", "-b", "mine", base)
			write(name, "header line one\nmine added\n")
			git("commit", "-qam", "my work")
			// stacked on main (theirs): the stale rewrite, as a land would cherry-pick it
			git("checkout", "-q", "--detach", theirs)
			write(name, "header line one\nmine added\n")
			git("commit", "-qam", "my work stacked")
			head := git("rev-parse", "HEAD")
			var g guard
			g.load(filepath.Join(dir, ".git"))
			mine := parsePatches(git(append(append([]string{"log"}, patchFlags...), theirs+".."+head)...))
			refuse, _ := g.check("mine", theirs, head, mine)
			if len(refuse) == 0 {
				t.Errorf("%q: wipe-out of all 5 of their lines NOT refused", name)
			}
		})
	}
}
