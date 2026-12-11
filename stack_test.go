package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestChainPickMatchesCherryPick: the stacked commits are byte for byte what cherry-pick writes,
// for a plain commit, a signed one, one whose message starts with blank lines, and it stops at
// the first commit git can't merge.
func TestChainPickMatchesCherryPick(t *testing.T) {
	dir := t.TempDir()
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "a", "GIT_AUTHOR_EMAIL": "a@a", "GIT_COMMITTER_NAME": "c", "GIT_COMMITTER_EMAIL": "c@c",
		"GIT_COMMITTER_DATE": "1700000000 +0000", "GIT_AUTHOR_DATE": "1600000000 +0000"} {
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
	write := func(f, s string) {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write("f", "1\n2\n3\n4\n5\n6\n7\n8\n9\n")
	git("add", "f")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	commit := func(f, text, msg string) string {
		git("checkout", "-q", "--detach", base)
		write(f, text)
		git("add", f)
		git("commit", "-qm", msg)
		return git("rev-parse", "HEAD")
	}
	plain := commit("g", "g\n", "plain")
	// A signed commit, written by hand (cherry-pick drops the signature) with blank lines before its subject.
	other := commit("h", "h\n", "x")
	raw := "tree " + git("rev-parse", other+"^{tree}") + "\nparent " + base + "\nauthor a <a@a> 1600000000 +0000\ncommitter a <a@a> 1600000000 +0000\n" +
		"gpgsig -----BEGIN SSH SIGNATURE-----\n abc\n -----END SSH SIGNATURE-----\n\n\n\nsigned\n\nbody\n"
	write("raw", raw)
	signed := git("hash-object", "-t", "commit", "-w", "raw")
	os.Remove(filepath.Join(dir, "raw"))
	// A message starting with a line holding only a form feed: git keeps that line.
	ff := commit("k", "k\n", "x")
	write("raw", strings.Replace(git("cat-file", "commit", ff), "\n\nx", "\n\n\f\nsubject", 1)+"\n")
	formfeed := git("hash-object", "-t", "commit", "-w", "raw")
	os.Remove(filepath.Join(dir, "raw"))
	edit := commit("f", "1\n2\nX\n4\n5\n6\n7\n8\n9\n", "edit")
	clash := commit("f", "1\n2\nY\n4\n5\n6\n7\n8\n9\n", "clash")
	git("checkout", "-q", "main")
	write("m", "m\n")
	git("add", "m")
	git("commit", "-qm", "main moved")
	start := git("rev-parse", "HEAD")

	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)
	g := &repoInfo{top: dir, gitDir: filepath.Join(dir, ".git"), common: filepath.Join(dir, ".git")}
	driver := "merge.kempt.driver=exec \"" + gitBin() + "\" merge-file -q %A %O %B"
	commits := []string{plain, signed, formfeed, edit, clash}
	revs, ok := chainPick(g, start, commits, driver)
	if !ok && !gitAtLeast(t, 2, 42) {
		t.Skip("git before 2.42 has no --attr-source: chainPick hands the batch to cherry-pick")
	}
	if !ok || len(revs) != 4 {
		t.Fatalf("chainPick: ok %v, %d commits (want 4, stopping at the clash)", ok, len(revs))
	}
	git("checkout", "-q", "--detach", start)
	for i, c := range commits[:4] {
		git("-c", driver, "cherry-pick", "--allow-empty", "--keep-redundant-commits", c)
		if want := git("rev-parse", "HEAD"); revs[i] != want {
			t.Fatalf("commit %d: chainPick wrote\n%s\ncherry-pick wrote\n%s", i, git("cat-file", "-p", revs[i]), git("cat-file", "-p", want))
		}
	}
}

// gitAtLeast: the git on this machine is major.minor or newer.
func gitAtLeast(t *testing.T, major, minor int) bool {
	out, err := exec.Command("git", "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	var a, b int
	fmt.Sscanf(strings.TrimPrefix(strings.TrimSpace(string(out)), "git version "), "%d.%d", &a, &b)
	return a > major || a == major && b >= minor
}

// TestChainOk: set-ups where cherry-pick does more than merge and write the commit send the batch
// to cherry-pick: signing (also as a bare key, which git reads as true), message clean-up, a
// message encoding other than UTF-8, and hooks it runs, including under a hooks path given with ~.
func TestChainOk(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	ok := func(config string) bool {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, "gitconfig"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
		get := func(args ...string) string {
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			out, _ := cmd.Output()
			return string(out)
		}
		cfg := get("config", "-z", "--get-regexp", `^(commit\.gpgsign|commit\.cleanup|i18n\.commitencoding)$`)
		return chainOk(cfg, strings.TrimSpace(get("rev-parse", "--path-format=absolute", "--git-path", "hooks")))
	}
	for _, c := range []struct {
		config string
		want   bool
	}{
		{"", true},
		{"[commit]\n\tgpgsign = false\n", true},
		{"[commit]\n\tgpgsign = true\n", false},
		{"[commit]\n\tgpgsign\n", false},
		{"[commit]\n\tcleanup = strip\n", false},
		{"[i18n]\n\tcommitEncoding = UTF-8\n", true},
		{"[i18n]\n\tcommitEncoding = ISO-8859-1\n", false},
		{"[core]\n\thooksPath = ~/hooks\n", true},
	} {
		if got := ok(c.config); got != c.want {
			t.Errorf("%q: chainOk %v, want %v", c.config, got, c.want)
		}
	}
	os.MkdirAll(filepath.Join(home, "hooks"), 0o755)
	for _, h := range []string{"prepare-commit-msg", "post-commit", "reference-transaction"} {
		f := filepath.Join(home, "hooks", h)
		os.WriteFile(f, []byte("#!/bin/sh\n"), 0o755)
		if ok("[core]\n\thooksPath = ~/hooks\n") {
			t.Errorf("a %s hook under hooksPath ~/hooks: chainOk true", h)
		}
		os.Remove(f)
	}
}
