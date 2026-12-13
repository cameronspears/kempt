package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	revs, ok := chainPick(g, start, commits, driver, &pickCache{})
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
	if !gitAtLeast(t, 2, 42) {
		return
	}
	// The streamed path must preserve each intermediate commit, including
	// authors and blank lines. Only the last edit conflicts.
	independent := commits[:4]
	bases := []string{base, base, base, base}
	if pickStrategy(base, bases, independent) != streamPicks || pickStrategy(base, append(bases, base), commits) != sharedPicks {
		t.Fatal("wrong group for streaming")
	}
	attrs := commit(".gitattributes", "* merge=custom\n", "attributes")
	if pickStrategy(base, bases, []string{plain, signed, formfeed, attrs}) != ordinaryPicks {
		t.Fatal("streamed an attribute change")
	}
	git("checkout", "-q", "--detach", base)
	streamed, ok := chainPick(g, base, commits, driver, &pickCache{})
	if !ok || len(streamed) != len(independent) {
		t.Fatal("incomplete streamed picks")
	}
	for i, c := range independent {
		git("-c", driver, "cherry-pick", c)
		if streamed[i] != git("rev-parse", "HEAD") {
			t.Fatalf("streamed commit %d differs from cherry-pick", i)
		}
	}
	git("checkout", "-q", "--detach", start)
	// Two directories start with identical content. Later picks must
	// read each directory's own intermediate version.
	if err := os.MkdirAll("pkg/sub", 0755); err != nil {
		t.Fatal(err)
	}
	write(".gitattributes", "*.py merge=kempt\n")
	text := "a = 0\nb = 0\nc = 0\nd = 0\ne = 0\n"
	for _, tc := range []struct {
		ours, theirs string
		same         bool
	}{
		{"a\nx\nb\n", "a\ny\nb\n", true},
		{"a\nx\nb\n", "a\nb\ny\n", false},
		{"a\nx\na\nb\n", "a\ny\nb\n", false},
		{"a\nx\nb\nz\n", "a\ny\nb\n", true},
		{"a\nx\nb\nz\n", "a\nx\nb\n", false},
		{"a\nx\nb\nb\n", "a\ny\nb\n", false},
		{"a\nx\nz\n", "a\ny\nb\n", false},
		{"a\nb\nx\n", "a\nb\ny\n", true},
	} {
		const original = "a\nb\n"
		got := sameInsertionPoint(original, tc.ours, tc.theirs)
		if got != tc.same {
			t.Fatalf("unexpected insertion match for %q and %q", tc.ours, tc.theirs)
		}
		if got {
			if r, err := lineMerge(tc.ours, original, tc.theirs); err != nil || !r.conflict {
				t.Fatal("predicted a conflict Git did not report")
			}
		}
	}
	write("root.py", text)
	write("pkg/sub/lib.py", text)
	git("add", ".")
	git("commit", "-qm", "package")
	base = git("rev-parse", "HEAD")
	commits = nil
	for _, name := range []string{"root.py", "pkg/sub/lib.py"} {
		for _, letter := range []string{"a", "c", "e"} {
			commits = append(commits, commit(name, strings.Replace(text, letter+" = 0", letter+" = 1", 1), letter))
		}
	}
	commits = append(commits, commit("root.py", strings.Replace(text, "a = 0", "a = 2", 1), "clash"))
	git("checkout", "-q", "--detach", base)
	git("config", "merge.kempt.driver", driverCmd(self()))
	parents := make([]string, len(commits))
	for i := range parents {
		parents[i] = base
	}
	writeObject := func(kind, body string) string {
		write("raw", body)
		return git("hash-object", "-w", "--no-filters", "-t", kind, "raw")
	}
	var cache pickCache
	trees := sharedTrees(g, base, parents, commits, writeObject, &cache)
	if len(trees) != 6 {
		t.Fatalf("got %d trees before the conflict", len(trees))
	}
	replay := sharedTrees(g, base, parents, commits, func(kind, body string) string {
		if kind == "blob" {
			t.Fatal("rewrote an identical file on retry")
		}
		return writeObject(kind, body)
	}, &cache)
	if !slices.Equal(trees, replay) {
		t.Fatal("retry changed the merged files or missed the conflict")
	}
	for i, c := range commits[:6] {
		git("-c", driver, "cherry-pick", c)
		if trees[i] != git("rev-parse", "HEAD^{tree}") {
			t.Fatalf("different files at pick %d", i)
		}
	}
	git("checkout", "-q", "--detach", base)
	write("extra.py", "added = True\n")
	write("pkg/sub/extra.py", "nested = True\n")
	write("z.py", "last = True\n")
	git("add", "extra.py", "pkg/sub/extra.py", "z.py")
	git("commit", "-qm", "unrelated files")
	extra := git("rev-parse", "HEAD")
	trees = sharedTrees(g, extra, parents, commits, writeObject, &cache)
	if len(trees) != 6 {
		t.Fatalf("extra files interrupted the batch after %d picks", len(trees))
	}
	for i, c := range commits[:6] {
		git("-c", driver, "cherry-pick", c)
		if trees[i] != git("rev-parse", "HEAD^{tree}") {
			t.Fatalf("extra files changed at pick %d", i)
		}
	}
	// New files can sort before, between or after existing entries.
	// Include an addition without a sibling edit in a nested directory.
	mixed := slices.Clone(commits[:6])
	for i, file := range []string{"pkg/sub/y.py", "pkg/sub/x.py", "a.py", "r.py", "pkg.py", "zz.py"} {
		git("checkout", "-q", "--detach", mixed[i])
		write(file, "new = True\n")
		git("add", file)
		git("commit", "-q", "--amend", "--no-edit")
		mixed[i] = git("rev-parse", "HEAD")
	}
	git("checkout", "-q", "--detach", extra)
	trees = sharedTrees(g, extra, parents[:6], mixed, writeObject, &cache)
	if len(trees) != len(mixed) {
		t.Fatalf("added files interrupted the batch after %d picks", len(trees))
	}
	for i, c := range mixed {
		git("-c", driver, "cherry-pick", c)
		if trees[i] != git("rev-parse", "HEAD^{tree}") {
			t.Fatalf("added files differ at pick %d", i)
		}
	}
	mixed[1] = mixed[0]
	if sharedTrees(g, extra, parents[:6], mixed, writeObject, &cache) != nil {
		t.Fatal("expected Git to handle two additions at one path")
	}
	write(".git/info/attributes", "pkg/sub/lib.py merge=custom\n")
	if got := sharedTrees(g, base, parents, commits, writeObject, &cache); got != nil {
		t.Fatal("bypassed a custom driver")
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
