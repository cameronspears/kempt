package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// testRepo: a fresh repo in a temp folder with git's config isolated, and kempt working in it
// (the current directory) until the test ends.
func testRepo(t *testing.T) (dir string, git func(args ...string) string, write func(f, s string)) {
	t.Helper()
	dir, _ = filepath.EvalSymlinks(t.TempDir())
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "a", "GIT_AUTHOR_EMAIL": "a@a", "GIT_COMMITTER_NAME": "c", "GIT_COMMITTER_EMAIL": "c@c"} {
		t.Setenv(k, v)
	}
	git = func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write = func(f, s string) {
		t.Helper()
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	here, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(here) })
	return
}

// TestSplitAndKeepsShellState: a chain is only split where each part means the same in a shell
// of its own. `cd sub && test -f x` split in two ran `test -f x` at the top.
func TestSplitAndKeepsShellState(t *testing.T) {
	for in, want := range map[string][]string{
		"tsc --noEmit && node sim.mjs":          {"tsc --noEmit", "node sim.mjs"},
		"FOO=bar make && make test":             {"FOO=bar make", "make test"},
		"a; b && c":                             {"a; b && c"},
		"cd sub && test -f x":                   {"cd sub && test -f x"},
		"export X=1 && test $X = 1":             {"export X=1 && test $X = 1"},
		"source venv/bin/activate && pytest":    {"source venv/bin/activate && pytest"},
		". venv/bin/activate && pytest":         {". venv/bin/activate && pytest"},
		"set -e && make":                        {"set -e && make"},
		"VAR=1 && test $VAR = 1":                {"VAR=1 && test $VAR = 1"},
		`X="a b" Y=2 && echo $X`:                {`X="a b" Y=2 && echo $X`},
		"npm run lint && pushd web && npm test": {"npm run lint && pushd web && npm test"},
		"tsc # fast && rm -rf dist":             {"tsc # fast && rm -rf dist"},
		"[[ -f a && -f b ]] && make":            {"[[ -f a && -f b ]] && make"},
		"command cd x && make":                  {"command cd x && make"},
		"make a#b && make c":                    {"make a#b", "make c"},
	} {
		if got := splitAnd(in); !reflect.DeepEqual(got, want) {
			t.Errorf("splitAnd(%q) = %q, want %q", in, got, want)
		}
	}
	// And what that one step does: the whole chain in one shell.
	testRepo(t)
	if err := os.MkdirAll("sub", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("sub/x", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, s := range checkSteps("cd sub && test -f x") {
		if o, ok := s.run(); !ok {
			t.Errorf("step %q failed: %s", s.cmd, o)
		}
	}
}

// TestChecksRunAtTop: kempt land run from a subfolder finds the project's check in the top
// package.json and runs checks at the top (it used to skip them, or run them in the subfolder,
// and remember a pass for that code).
func TestChecksRunAtTop(t *testing.T) {
	dir, git, write := testRepo(t)
	write("package.json", `{"scripts":{"check":"test -f package.json"}}`)
	write("sub/s.txt", "s\n")
	git("add", "-A")
	git("commit", "-qm", "base")
	if err := os.Chdir(filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	if got := autoCheck(); got != "npm run -s check" {
		t.Errorf("autoCheck from a subfolder = %q", got)
	}
	if o, ok := runCmdEnv("test -f package.json", nil); !ok {
		t.Errorf("a check run from a subfolder didn't run at the top: %s", o)
	}
	write("package.json", `{"scripts":{"type-check":"true","test":"vitest run"}}`)
	git("commit", "-qam", "type check and unit tests")
	head := func() string { return git("rev-parse", "HEAD") }
	ck := newChecker("", head)
	base := git("rev-parse", "HEAD^")
	ck.runUpTo(base, 0)
	if len(ck.steps) != 2 || !strings.Contains(ck.steps[1].cmd, "--changed="+base) {
		t.Fatalf("missing tests against main: %v", ck.steps)
	}
	explicit := newChecker("npm run type-check", head)
	explicit.runUpTo(base, 0)
	if len(explicit.steps) != 1 {
		t.Fatal("added tests to an explicit check")
	}
}

// TestNoNewErrorsIsNotAPass: a step that fails, but only with errors main has too, lets the
// change through; it must not be remembered as passing on that code. Once main is fixed, the
// same code (a revert of the fix) has to fail the step, not skip it as "already passed".
func TestNoNewErrorsIsNotAPass(t *testing.T) {
	_, git, write := testRepo(t)
	write("check.sh", "if [ -s errs ]; then cat errs; exit 1; fi\n")
	write("errs", "a.ts(1,1): error TS2304: Cannot find name 'x'.\n")
	git("add", "-A")
	git("commit", "-qm", "main, with an error")
	m1 := git("rev-parse", "HEAD")
	write("b.txt", "b\n")
	git("add", "-A")
	git("commit", "-qm", "a change that adds no new error")
	bad := git("rev-parse", "HEAD")
	head := func() string { return Git("rev-parse", "HEAD") }
	if c := newChecker("sh check.sh", head).runUpTo(m1, -1); !c.ok {
		t.Fatalf("a change adding no new errors was refused: %s", c.output)
	}
	strict := newChecker("sh check.sh", head)
	strict.requirePass = true
	if strict.runUpTo(m1, -1).ok {
		t.Fatal("a baseline failure cannot verify a comparison merge")
	}
	// The existing diagnostic and a passing log tail once hid a new failure.
	prior := "a.ts(1,1): error TS2304: Cannot find name 'x'.\n"
	added := "view.tsx(163,13): error TS2741: Property 'jobs' is missing."
	write("errs", added+"\n"+prior+strings.Repeat("ok\n", 1200))
	git("commit", "-qam", "new error before a long log")
	report := newChecker("sh check.sh", head).runUpTo(m1, -1)
	if report.ok || !strings.Contains(report.output, added) || !reflect.DeepEqual(report.steps[0].(*Obj).vals["diagnostics"], []string{added}) {
		t.Fatal("the worker lost the new compiler error and its location")
	}
	write("errs", prior+`{"Action":"fail","Package":"example.com/suite","Test":"TestBounds"}`+"\n"+strings.Repeat("ok\n", 1200))
	git("commit", "-qam", "new test failure")
	mixed := newChecker("sh check.sh", head).runUpTo(m1, -1)
	if mixed.ok || !reflect.DeepEqual(mixed.failedTests, []string{"example.com/suite/TestBounds"}) || !strings.Contains(mixed.output, "TestBounds") {
		t.Fatal("a repeated TypeScript error hid a new test failure")
	}
	if _, ok := newErrors(prior, prior+"FAIL\texample.com/suite [build failed]\n"); ok {
		t.Fatal("a repeated TypeScript error hid a failed build")
	}
	write("errs", "")
	git("commit", "-qam", "main fixes the error")
	m2 := git("rev-parse", "HEAD")
	git("checkout", "-q", "--detach", bad) // the same code again, now on a main that passes
	c := newChecker("sh check.sh", head).runUpTo(m2, -1)
	if c.ok {
		t.Fatalf("the step was skipped as passed on code that fails it: %v", c.steps)
	}
	failed := c.steps[c.failed].(*Obj)
	if str(failed, "tree") != git("rev-parse", bad+"^{tree}") || str(failed, "against") != m2 {
		t.Fatal("the failed check needs the tested tree and its main commit")
	}
}

// TestPickWhy: a cherry-pick that stops for something other than a clash says git's reason.
func TestPickWhy(t *testing.T) {
	_, git, write := testRepo(t)
	write("a.txt", "a\n")
	git("add", "-A")
	git("commit", "-qm", "base")
	git("checkout", "-q", "-b", "other")
	write("notes.txt", "theirs\n")
	write("a.txt", "theirs\n")
	git("add", "-A")
	git("commit", "-qm", "other")
	git("checkout", "-q", "main")
	write("notes.txt", "mine, untracked\n")
	_, err := gitIn("", []string{"cherry-pick", "other"}, nil)
	if why := pickWhy(err); strings.Contains(why, "same lines") || !strings.Contains(why, "notes.txt") {
		t.Errorf("untracked file in the way: %q", why)
	}
	os.Remove("notes.txt")
	write("a.txt", "mine\n")
	git("commit", "-qam", "mine")
	_, err = gitIn("", []string{"cherry-pick", "other"}, nil)
	if why := pickWhy(err); why != "same lines changed on both sides" {
		t.Errorf("a real clash: %q", why)
	}
}

// TestMoveAside: the leader's untracked and ignored files at paths the batch writes are moved
// out of the way, nothing else is, and they come back, or are kept safe where the landing put a
// tracked file of the same name.
func TestMoveAside(t *testing.T) {
	dir, git, write := testRepo(t)
	write(".gitignore", ".env\nbuild/\n")
	write("a.txt", "a\n")
	git("add", "-A")
	git("commit", "-qm", "base")
	start := git("rev-parse", "HEAD")
	git("checkout", "-q", "-b", "other")
	write("notes.txt", "theirs\n")
	write(".env", "theirs\n")
	write("build", "a file where I have a folder\n")
	write("a.txt", "theirs\n")
	git("add", "-f", "-A")
	git("commit", "-qm", "other")
	head := git("rev-parse", "HEAD")
	git("checkout", "-q", "main")
	write("notes.txt", "mine\n")
	write(".env", "SECRET=mine\n")
	write("build/out.js", "built\n")
	write("scratch.txt", "not in the way\n")
	g := repoOf(dir)
	way := inTheWay(g, start, []string{head})
	// scratch.txt isn't in the way, but untracked and not ignored: it goes too, so the checks
	// see only what lands
	if want := []string{".env", "build", "notes.txt", "scratch.txt"}; !reflect.DeepEqual(way, want) {
		t.Fatalf("in the way: %q, want %q", way, want)
	}
	if err := moveAside(g, way); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "notes.txt")) || exists(filepath.Join(dir, "scratch.txt")) {
		t.Fatal("moved the wrong files")
	}
	git("reset", "-q", "--hard", head) // what landing does here: other's files now in their place
	git("reset", "-q", "--hard", start)
	write("notes.txt", "a new file of the same name since\n")
	notes := putBack(g.gitDir)
	if b, _ := os.ReadFile(filepath.Join(dir, ".env")); string(b) != "SECRET=mine\n" {
		t.Errorf(".env not put back: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "scratch.txt")); string(b) != "not in the way\n" {
		t.Errorf("scratch.txt not put back: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "build/out.js")); string(b) != "built\n" {
		t.Errorf("build/ not put back: %q", b)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "notes.txt") {
		t.Fatalf("notes: %q", notes)
	}
	if b, _ := os.ReadFile(filepath.Join(g.gitDir, "kempt-kept", "notes.txt")); string(b) != "mine\n" {
		t.Errorf("notes.txt not kept: %q", b)
	}
	if exists(asideDir(g.gitDir)) {
		t.Error("aside folder left behind")
	}
}

// TestCheckLeavesBackgroundJob: a check that passes but leaves something running in the
// background returns at once (it once waited up to 30 minutes, then said "timed out"), and what
// it left is ended.
func TestCheckLeavesBackgroundJob(t *testing.T) {
	dir, _, _ := testRepo(t)
	pidFile := filepath.Join(dir, "bg.pid")
	st := time.Now()
	out, ok := runCmdEnv("sleep 30 & echo $! > "+pidFile+"; echo started", nil)
	if !ok || time.Since(st) > 10*time.Second {
		t.Fatalf("ok %v after %v: %s", ok, time.Since(st), out)
	}
	b, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	time.Sleep(100 * time.Millisecond)
	if pid > 0 && syscall.Kill(pid, 0) == nil {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("the background job %d was left running", pid)
	}
}

// TestCachedBuildStepStillRuns: a build step that passed on this code before still runs when a
// later step must run, or the later step tests another tree's build left in the folder.
func TestCachedBuildStepStillRuns(t *testing.T) {
	_, git, write := testRepo(t)
	write(".gitignore", "out.txt\n")
	write("src.txt", "bad\n")
	git("add", "-A")
	git("commit", "-qm", "T")
	T := git("rev-parse", "HEAD")
	ck := newChecker("cp src.txt out.txt && grep -q good out.txt", func() string { return git("rev-parse", "HEAD") })
	ck.runUpTo(T, -1)
	write("src.txt", "good\n")
	git("commit", "-qam", "U")
	ck.runUpTo(git("rev-parse", "HEAD"), -1)
	git("checkout", "-q", T)
	if r := ck.runUpTo(T, -1); r.ok {
		t.Errorf("broken tree T passed the second time: %v", r.steps)
	}
}

func TestIndependentExports(t *testing.T) {
	const fee = "export const fee = 12;\n"
	const weight = "export const weight = (grams) => Math.ceil(grams / 1000);\n"
	if got := independentExports(fee + weight); len(got) != 2 || got["weight"] != "(grams) => Math.ceil(grams / 1000)" {
		t.Fatalf("lost independent calculation: %v", got)
	}
	for _, extra := range []string{
		"export const cost = (x) => x + fee;",
		"export const cost = (x) => Math.max(x, fee);",
		"export const cost = (x) => x, other = charge();",
		"export const Math = 0;",
		"export const cost = (x) => x /* hidden */ + fee;",
	} {
		if independentExports(fee+weight+extra) != nil {
			t.Errorf("unsafe to split %s", extra)
		}
	}
}

func TestCombinedGoCalls(t *testing.T) {
	_, git, write := testRepo(t)
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	for output, want := range map[string]string{
		"./use.go:2:8: too many arguments in call to send":                        "send",
		"./use.go:2:8: assignment mismatch: 2 variables but send returns 1 value": "send",
		"./use.go:2:8: too few values in struct literal of type Message":          "Message",
		"./use.go:2:8: \"regexp\" imported and not used":                          "/use.go",
		"comparison failed: too many arguments in call to send":                   "",
	} {
		if got := goDependency(output); got != want {
			t.Errorf("dependency in %q: got %q, want %q", output, got, want)
		}
	}
	write("go.mod", "module example.com/calls\n\ngo 1.22\n")
	write("api.go", "package calls\nfunc send(x int) {}\n")
	git("add", ".")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	write("api.go", "package calls\nfunc send(x, y int) {}\n")
	git("commit", "-qam", "add parameter")
	api := git("rev-parse", "HEAD")
	for _, tc := range []struct {
		arg, tag string
		want     bool
	}{
		{"1", "", false},
		{"1, 2", "", true},
		{"1", "//go:build ignore\n\n", false},
	} {
		git("checkout", "-q", "--detach", base)
		write("use.go", tc.tag+"package calls\nfunc use(){send("+tc.arg+")}\n")
		write("other.go", "//go:build ignore\n\npackage calls\n// send\nvar label = \"send\"\n")
		git("add", "use.go", "other.go")
		git("commit", "-qm", "caller")
		caller := git("rev-parse", "HEAD")
		var cache definitionCache
		pairs := [][2]string{{base, caller}, {base, api}, {base, base}, {api, api}}
		cache.prefetch(append(pairs, pairs...))
		ps := cache.compare(".", base, caller, api)
		if len(cache.inputs) != 4 || !reflect.DeepEqual(ps, breaksTogether(".", base, caller, api)) {
			t.Fatal("batch reads changed the signature warning")
		}
		if len(ps) != 1 || !ps[0].compilerCheckable {
			t.Fatalf("missing signature warning: %+v", ps)
		}
		git("cherry-pick", api)
		head := func() string { return Git("rev-parse", "HEAD") }
		c := newChecker("go test .", head)
		result := c.confirmsGoCalls(base, head(), [][]problem{ps})
		if (result == nil) != (tc.tag != "") {
			t.Fatalf("wrong compiler coverage for %+v", tc)
		}
		if got := result != nil && result.ok; got != tc.want {
			t.Errorf("caller %+v: got %t", tc, got)
		}
	}
	defs := defined("package calls\nvar pattern = regexp.MustCompile(\"x\")\nvar callback = func(s string) {}\n", true, "api.go")
	if !defs.has("pattern") || defs.m["pattern"].hasSig || !defs.m["callback"].hasSig {
		t.Fatalf("initializer or callback misidentified: %+v", defs)
	}
	if !goCallChange([2]string{"x, y int", "x int"}) || !goCallChange([2]string{"sp []pieceSpan, text, needle string", "sp []pieceSpan, text string, needles []string"}) {
		t.Fatal("missing compiler-checkable change")
	}
	if !goCallChange([2]string{"", "x int"}) || goCallChange([2]string{"", "xs ...int"}) {
		t.Fatal("only a required first argument makes the old call fail")
	}
	if goCallChange([2]string{"x, y int", "y, x int"}) {
		t.Fatal("swapped parameters still compile")
	}
}
