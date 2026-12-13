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
	told := obj("branch", "agent-b", "head", head, "pid", os.Getpid(), "status", "landed", "landedAs", landedTip, "main", landedTip, "top", dir, "at", 2)
	// A new submission can reuse both the branch and commit but target a different release.
	qwrite(obj("branch", "agent-c", "head", head, "pid", os.Getpid(), "status", "waiting", "target", "release"))
	// A fresh attempt must not inherit an older refusal for the same commit.
	retry := obj("branch", "agent-d", "head", head, "pid", os.Getpid(), "at", 2, "status", "waiting")
	qwrite(retry)
	j, _ := json.Marshal(moving{Main: "main", Tip: landedTip, Told: []string{
		stringify(told, ""), stringify(told.copyWith("branch", "agent-c"), ""),
		stringify(retry.copyWith("at", 1, "status", "refused"), ""),
	}})
	if err := os.WriteFile(movingFile(common), j, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := movedWith(common, "agent-b", head, "main"); got != landedTip {
		t.Errorf("movedWith: got %q, want %q", got, landedTip)
	}
	if err := os.WriteFile(plansFile(common), []byte("["), 0600); err != nil {
		t.Fatal(err)
	}
	if err := finishMove(common); err == nil || !exists(movingFile(common)) {
		t.Fatal("discarded recovery record before saving task results")
	}
	saved, _ := json.Marshal([]editPlan{{ID: "billing", Branch: "agent-b", Top: dir, At: 1, Until: 1e13}})
	if err := os.WriteFile(plansFile(common), saved, 0600); err != nil {
		t.Fatal(err)
	}
	if err := finishMove(common); err != nil {
		t.Fatal(err)
	}
	if plans, err := readPlans(common, 3); err != nil || len(plans) != 1 || plans[0].Role != "completed" || plans[0].Revision != landedTip || plans[0].ID != "billing" {
		t.Fatalf("lost task completion after retry: %+v %v", plans, err)
	}
	if e := qread("agent-c"); e == nil || str(e, "status") != "waiting" {
		t.Fatal("a landing on main was reported as landed on release")
	}
	if e := qread("agent-d"); e == nil || str(e, "status") != "waiting" {
		t.Fatal("a fresh attempt received an earlier refusal")
	}
	if e := qread("agent-b"); e == nil || str(e, "status") != "landed" {
		t.Errorf("the batch wasn't told it landed: %v", e)
	}
	if exists(movingFile(common)) {
		t.Error("the move note should be gone")
	}
}

func TestProviderLanded(t *testing.T) {
	qd = t.TempDir()
	defer func() { qd = "" }()
	_, git, write := testRepo(t)
	write("names.py", "def normalize(s):\n    raise NotImplementedError\n")
	git("add", ".")
	git("commit", "-qm", "stub")
	start := git("rev-parse", "HEAD")
	git("checkout", "-qb", "caller")
	write("user.py", "def display(s):\n    return label(normalize(s))\n")
	git("add", ".")
	git("commit", "-qm", "caller")
	r := repo()
	h := headOf(r.gitDir, r.common)
	git("checkout", "-q", "main")
	write("names.py", "def normalize(s):\n    return s.strip()\n")
	git("commit", "-qam", "implementation")
	git("checkout", "-q", "caller")
	step := obj("step", "checks", "output", "display requires normalize")
	e := obj("status", "refused", "head", h.sha, "steps", []J{step})
	var wait providerWait
	if !providerLanded(e, r, h, "main", start, &wait) {
		t.Fatal("missed a provider whose signature did not change")
	}
	if providerLanded(e, r, h, "main", start, &wait) {
		t.Fatal("same provider triggered a second retry")
	}
	first := tip(r.common, "main")
	git("checkout", "-q", "main")
	write("label.py", "def label(s): return s.upper()\n")
	git("add", ".")
	git("commit", "-qm", "second helper")
	git("checkout", "-q", "caller")
	step.Set("output", "display requires label")
	limit := wait.until
	if !providerLanded(e, r, h, "main", first, &wait) || wait.until != limit {
		t.Fatal("second helper should retry within the original time limit")
	}
	step.Set("output", "display requires normalize")
	git("branch", "other", start)
	qwrite(obj("branch", "main", "head", tip(r.common, "main"), "target", "other", "status", "waiting", "pid", os.Getpid()))
	var pending providerWait
	if !providerLanded(e, r, h, "other", start, &pending) {
		t.Fatal("missed a queued implementation")
	}
	if !providerLanded(e, r, h, "main", start, &pending) || providerLanded(e, r, h, "main", start, &pending) {
		t.Fatal("a queued helper should trigger one more retry when it lands")
	}
	// Only an independent caller that can requeue may step aside.
	caller := e.copyWith("branch", "caller", "status", "waiting", "target", "other", "pid", os.Getpid())
	on := []onEntry{{e: caller, from: start, to: h.sha, orig: []string{h.sha}}}
	failure := checkResult{output: "display requires normalize"}
	if deferCallers(on, landingGraph{}, failure) != nil {
		t.Fatal("deferred a caller that cannot requeue")
	}
	caller.Set("canWait", true)
	graph := landingGraph{parents: map[string][]string{"child": {h.sha}}}
	if deferCallers(on, graph, failure) != nil {
		t.Fatal("deferred an ancestor")
	}
	if got := deferCallers(on, landingGraph{}, failure); got == nil || len(got) != 0 || str(qread("caller"), "needs") != "normalize" {
		t.Fatal("missed an independent caller")
	}
	// A caller can already be waiting when its provider arrives.
	var offers providerOffers
	leader := head{branch: "main", sha: tip(r.common, "main")}
	if offers.invite(qall(), r, leader, "main") || !offers.invite(qall(), r, leader, "other") || str(qread("main"), "offers") != "normalize" {
		t.Fatal("a provider should invite callers only on its own target")
	}
	if str(qread("caller"), "status") != "needs" {
		t.Fatal("only the caller can resubmit its work")
	}
	qwrite(caller.copyWith("status", "waiting"))
	if offers.invite(qall(), r, leader, "other") {
		t.Fatal("still waiting for a caller that already joined")
	}
	step.Set("why", "unreliable check")
	if providerLanded(e, r, h, "main", start, &providerWait{}) {
		t.Fatal("retried an inconclusive failure")
	}
	// Two suites use the same test name. Only one fails through the
	// public method and its imported helper.
	write("go.mod", "module example.com/bounds\n\ngo 1.22\n")
	write("span.go", `package bounds
import engine "example.com/bounds/internal/core"
type Span struct{}
func (Span) Contains(i int) bool {return engine.Within(i)}
func calculate(i int) bool {return engine.Within(i)}
func Measure(i int) bool {f:=func()bool{return calculate(i)}; return f()}
func Idle() {unused:=func(){engine.Within(0)}; _=unused}
`)
	git("add", "span.go", "go.mod")
	git("commit", "-qm", "existing method")
	var changes []onEntry
	for _, edit := range [][2]string{
		{"internal/core/limit.go", "package core\nconst limit = 0"},
		{"internal/core/other.go", "package core\nconst input = 20\ntype other struct{}\nfunc (other) Contains(i int) bool {return false}"},
		{"internal/core/bounds.go", "package core\nfunc Within(input int) bool {unused:=func() bool{return (other{}).Contains(input)}; _=unused;return input < limit}"},
		{"suite/bounds_test.go", `package suite_test
import "testing"
import api "example.com/bounds"
func TestBounds(t *testing.T) {if !(api.Span{}).Contains(3) {t.Fatal("input")}}`},
		{"other/bounds_test.go", "package other_test\nimport \"testing\"\nfunc TestBounds(t *testing.T) {}"},
	} {
		from := git("rev-parse", "HEAD")
		write(edit[0], edit[1]+"\n")
		git("add", edit[0])
		git("commit", "-qm", edit[0])
		to := git("rev-parse", "HEAD")
		changes = append(changes, onEntry{e: obj("branch", edit[0], "head", to), from: from, to: to})
	}
	queue := draftQueue(r, []string{"Change Span.Contains()", "Update Within()", "Investigate TestBounds()", "Fix Measure()", "Check Idle()"}, "--calls")
	if len(queue[3]) != 6 || queue[3][5] != queue[1][3] || len(queue[4]) != 4 {
		t.Fatalf("mistook declaring a closure for calling it: %v", queue)
	}
	if len(queue[0]) != 6 || queue[0][1] != "span.go#Span.Contains" || queue[0][4] != "--after" || queue[0][5] != queue[1][3] || queue[1][1] != "internal/core/bounds.go#Within" || queue[2][1] != "--explore" {
		t.Fatalf("wrong Go call order or ambiguous test assignment: %v", queue)
	}
	write("inactive_test.go", "//go:build ignore\n\npackage bounds\nimport \"testing\"\nfunc TestInactive(t *testing.T){Idle()}\n")
	write("dispatch.go", `package bounds
type Matcher interface {Contains(int) bool}
type Reverse struct{}
func (*Reverse) Contains(n int) bool {return n<0}
func Relay(m Matcher, n int) bool {return through(n,m)}
func through(n int, m Matcher) bool {alias:=m; return alias.Contains(n)}
func Forward(s Span) bool {return Relay(s,1)}
func Backward() bool {var r Matcher=&Reverse{}; return Relay(r,2)}
func Changed(m Matcher) bool {m=&Reverse{}; return m.Contains(3)}
func Unknown() bool {return Changed(Span{})}
func Even(n int) bool {return n == 0 || Odd(n-1)}
func Odd(n int) bool {return n > 0 && Even(n-1)}
func CheckParity(n int) bool {return Even(n)}
`)
	git("add", "dispatch.go", "inactive_test.go")
	git("commit", "-qm", "shared interface and inactive test")
	dispatch := draftQueue(r, []string{"Edit Span.Contains()", "Edit Reverse.Contains()", "Update Forward()", "Update Backward()", "Update Unknown()"}, "--calls")
	if len(dispatch[2]) != 6 || dispatch[2][5] != dispatch[0][3] || len(dispatch[3]) != 6 || dispatch[3][5] != dispatch[1][3] || len(dispatch[4]) != 4 {
		t.Fatalf("mixed up callers of a shared interface: %v", dispatch)
	}
	cycle := draftQueue(r, []string{"Edit Even()", "Edit Odd()", "Update CheckParity()"}, "--calls")
	if len(cycle[0]) != 4 || len(cycle[1]) != 4 || len(cycle[2]) != 8 || cycle[2][5] != cycle[0][3] || cycle[2][7] != cycle[1][3] {
		t.Fatalf("outside caller must wait for both members of a cycle: %v", cycle)
	}
	tested := draftQueue(r, []string{"Change Span.Contains()", "Update Within()", "Fix Idle()"}, "--tests")
	if len(tested[0]) != 8 || tested[0][6] != "--passes" || tested[0][7] != "example.com/bounds/suite/TestBounds" || len(tested[1]) != 4 || len(tested[2]) != 4 {
		t.Fatalf("test must follow its closest task across packages: %v", tested)
	}
	// Tests written during the run must not change a retry's request IDs.
	home := t.TempDir()
	const titles = `["Fix Idle()"]`
	before, queuePath, _ := teamQueue(r, home, true, strings.NewReader(titles))
	write("new_test.go", "package bounds\nimport \"testing\"\nfunc TestNew(t *testing.T){Idle()}\n")
	git("add", "new_test.go")
	git("commit", "-qm", "new test for the same task")
	retry, retryPath, _ := teamQueue(r, home, true, strings.NewReader(titles))
	if len(before[0]) != 4 || len(retry[0]) != 4 || retryPath != queuePath || len(draftQueue(r, []string{"Fix Idle()"}, "--tests")[0]) != 6 {
		t.Fatal("a newly written test changed the original queue on retry")
	}
	for _, output := range []string{
		"--- FAIL: TestBounds (0.00s)\nFAIL\texample.com/bounds/suite\t0.012s",
		`{"Action":"fail","Package":"example.com/bounds/suite","Test":"TestBounds/subtest"}`,
	} {
		failure := checkResult{output: output, failedTests: goTestFailures(output)}
		held := failedGoPeers(changes, map[*Obj]checkResult{changes[3].e: failure, changes[4].e: failure})
		if len(held) != 3 || held["internal/core/limit.go"].output == "" || held["internal/core/bounds.go"].output == "" || held["suite/bounds_test.go"].output == "" {
			t.Fatalf("wrong branches held after a failed test: %v", held)
		}
		step := obj("step", "checks", "ok", false, "why", sharedTestFailure, "output", output, "related", held["internal/core/limit.go"].related)
		verdict := changes[0].e.copyWith("status", "refused", "steps", []J{step})
		if workerCheck(verdict) {
			t.Fatal("assigned a shared failure to one worker")
		}
		step.Set("related", []J{obj("test", "TestBounds", "changes", []J{changes[0].e})})
		if workerCheck(verdict.copyWith("head", changes[1].to)) || !workerCheck(verdict) || str(step, "output") != "TestBounds" {
			t.Fatal("failed to isolate the test for the exact submitted commit")
		}
		book := loadRetryTests(r.common, "main")
		history := readLandingGraph(changes[0].from, []string{changes[4].to})
		book.remember(held, history)
		id := str(changes[0].e, "head")
		tip := changes[4].to
		retry := loadRetryTests(r.common, "main")
		if loadRetryTests(r.common, "release").pending[history.trees[id]] != nil || retry.missing(tip, nil, []string{id}, history) == nil {
			t.Fatal("lost a failed test or applied it to a different target")
		}
		retry.record("tree", "step", `{"Action":"pass","Package":"example.com/bounds/other","Test":"TestBounds"}`)
		if retry.missing(tip, retry.proof["tree"], []string{id}, history) == nil {
			t.Fatal("wrong package cleared a failed test")
		}
		retry.record("tree", "step", `{"Action":"pass","Package":"example.com/bounds/suite","Test":"TestBounds"}`)
		if retry.missing(tip, retry.proof["tree"], []string{id}, history) != nil {
			t.Fatal("missed a passing retry")
		}
		for _, i := range []int{0, 2, 3} {
			links := held[str(changes[i].e, "branch")].related
			if len(links) != 1 {
				t.Fatalf("unexpected failure links: %v", links)
			}
			group := links[0].(*Obj)
			if str(group, "test") != "example.com/bounds/suite/TestBounds" || stringify(group.vals["changes"], "") != stringify([]J{changes[0].e, changes[2].e, changes[3].e}, "") {
				t.Fatalf("wrong test or retry commits: %s", stringify(group, ""))
			}
		}
	}
}

func TestLandingHistoryFollowsTarget(t *testing.T) {
	dir, git, write := testRepo(t)
	for _, name := range []string{"base", "first", "second"} {
		git("commit", "-qm", name, "--allow-empty")
	}
	base, first, second := git("rev-parse", "HEAD~2"), git("rev-parse", "HEAD~1"), git("rev-parse", "HEAD")
	// Older Kempt versions grouped the originals at the first commit.
	a, _ := json.Marshal(landRec{Sha: first, Branch: "work", At: 1, Orig: []string{"a", "b"}})
	b, _ := json.Marshal(landRec{Sha: second, Branch: "work", At: 1})
	write(".git/kempt-landed.log", string(a)+"\n"+string(b)+"\n")
	done := landedOrig(filepath.Join(dir, ".git"))
	if done("a", base) != nil || done("a", first) == nil || done("b", first) != nil || done("b", second) == nil {
		t.Fatal("the target must contain each individual commit before a retry can skip it")
	}
	if done("a", second).Sha != first || done("b", second).Sha != second {
		t.Fatal("a retry must identify each original pick")
	}
}

// Git merges these edits without a conflict. Python silently uses the
// last binding, so both the single and batched checks must catch it.
func TestPythonImportShadow(t *testing.T) {
	dir, git, write := testRepo(t)
	file := "café tools.py"
	body := "a = 1\nb = 2\nc = 3\n"
	write(file, body)
	git("add", ".")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	write(file, "from .a import fruit\n"+body)
	git("commit", "-qam", "first")
	first := git("rev-parse", "HEAD")
	git("checkout", "-qb", "second", base)
	write(file, body+"from .b import banana as fruit\n")
	git("commit", "-qam", "second")
	second := git("rev-parse", "HEAD")
	for _, batched := range []bool{false, true} {
		if batched {
			touchesDefsAll(dir, [][2]string{{base, first}, {base, second}})
		}
		got := breaksTogether(dir, base, second, first)
		if len(got) != 1 || got[0].kind != "conflicting import" || got[0].name != "fruit" {
			t.Fatalf("batched %v, got %v", batched, got)
		}
	}
	// Separate insertions compile, but only the last route works.
	body = "handlers = {\n    'help': usage,\n    'list': listing,\n}\n"
	write(file, body)
	git("commit", "-qam", "handlers")
	base = git("rev-parse", "HEAD")
	write(file, strings.Replace(body, "    'help'", "    'clean-label': clean,\n    'help'", 1))
	git("commit", "-qam", "clean")
	first = git("rev-parse", "HEAD")
	git("checkout", "-q", "--detach", base)
	write(file, strings.Replace(body, "}", "    \"clean-label\": reverse,\n}", 1))
	git("commit", "-qam", "reverse")
	second = git("rev-parse", "HEAD")
	git("checkout", "-q", "--detach", first)
	git("cherry-pick", second)
	tip := git("rev-parse", "HEAD")
	for _, from := range []string{base, first} {
		mine := second
		if from == first {
			mine = tip
		}
		got := checkPick(dir, from, mine, first, tip)
		if len(got) != 1 || got[0].kind != "duplicate key" || got[0].name != "clean-label" {
			t.Fatalf("missed duplicate after %s: %v", from, got)
		}
	}
	if bad := repeatedPythonKeys(`x = {"a": {"a": 1}, "b": {"a": 2}}
y = {'a': "x", b'a': 2} # 'a': 3
raw = {r'clean\x2dlabel': 1, 'clean-label': 2, 'other\\x2dlabel': 3}
doc = """{"a": 1, "a": 2}"""
`); len(bad) != 0 {
		t.Fatalf("distinct keys: %v", bad)
	}
	if got := repeatedPythonKeys(`routes = {"clean-label": 1, 'clean\x2dlabel': 2, "clean\u002dlabel": 3}
labels = {"café": 1, u"caf\xe9": 2}
paths = {r"a\b": 1, "a\\b": 2}`); len(got) != 3 || got["clean-label"] != 2 || got["café"] != 1 || got["a\\b"] != 1 {
		t.Fatalf("missed escaped override: %v", got)
	}
	write(file, git("show", tip+":"+file)+"\nother = {'clean-label': clean}\n")
	git("commit", "-qam", "unrelated")
	if got := checkPick(dir, tip, git("rev-parse", "HEAD"), tip, git("rev-parse", "HEAD")); len(got) != 0 {
		t.Fatalf("pre-existing duplicate: %v", got)
	}

	// JSON escapes can spell the same key two ways. A different object
	// can use that same key without hiding anything.
	start := git("rev-parse", "HEAD")
	write("package.json", `{"scripts":{"format":"first"},"names":[{"format":"other"}]}`)
	git("add", "package.json")
	git("commit", "-qm", "scripts")
	mid := git("rev-parse", "HEAD")
	write("package.json", `{"scripts":{"format":"first","f\u006frmat":"second"},"names":[{"format":"other"}]}`)
	git("commit", "-qam", "conflicting script")
	end := git("rev-parse", "HEAD")
	issues := make([][]problem, 3)
	checkDuplicateKeys(dir, []string{start, mid, end}, []string{mid, end, end}, issues)
	if len(issues[0]) != 0 || len(issues[1]) != 1 || issues[1][0].name != "format" || len(issues[2]) != 0 {
		t.Fatalf("wrong owner for duplicate key: %v", issues)
	}

	// In JavaScript these keys have the same runtime spelling even
	// when the edits share no lines and the syntax check succeeds.
	write("metrics.cjs", `module.exports = {units: count, detail: {units: count}}`)
	git("add", "metrics.cjs")
	git("commit", "-qm", "report")
	start = git("rev-parse", "HEAD")
	write("metrics.cjs", `module.exports = {units: count, detail: {units: count}, /* other branch */ ["un\u0069ts"]: total}`)
	git("commit", "-qam", "override")
	end = git("rev-parse", "HEAD")
	got := checkPick(dir, start, end, start, end)
	if len(got) != 1 || got[0].kind != "duplicate key" || got[0].name != "units" {
		t.Fatalf("missed JavaScript override: %v", got)
	}
	if got := repeatedKeys("metrics.ts", `const report = Object.freeze({a: {id: 1, 'id': 2}, b: {id: 1}})`); len(got) != 1 || got["id"] != 1 {
		t.Fatalf("mixed up nested objects: %v", got)
	}
	for _, member := range []string{"units", "units() {}", "async units() {}", "*units() {}", "get units() {}", "set units(x) {}"} {
		if got := repeatedKeys("metrics.cjs", "module.exports = {units, "+member+"}"); got["units"] != 1 {
			t.Fatalf("missed override by %s: %v", member, got)
		}
	}
	if got := repeatedKeys("metrics.ts", `const {a: {id: oldId, id: otherId}} = x
const valid = {id: 1, x: "id: 2", y: /,id: 3/, z: {id: 4}, [id]: 5}
const pair = {get units() { return value }, set units(x) { value = x }}
type API = {units(): number, units(n: number): number}
function f() { loop: for (;;) break loop; loop: for (;;) break loop }
`); len(got) != 0 {
		t.Fatalf("not duplicate keys: %v", got)
	}

}
