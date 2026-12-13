package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

// A file reached through a link is the file the link points to; one outside the worktree isn't
// the worktree's at all.
func TestRelIn(t *testing.T) {
	d, _ := filepath.EvalSymlinks(t.TempDir())
	top, out := filepath.Join(d, "repo-with-a-long-name"), filepath.Join(d, "o")
	os.MkdirAll(filepath.Join(top, "src"), 0o755)
	os.MkdirAll(filepath.Join(out, "deep", "er"), 0o755)
	os.WriteFile(filepath.Join(top, "src", "a.ts"), nil, 0o644)
	os.WriteFile(filepath.Join(out, "deep", "er", "b.ts"), nil, 0o644)
	os.Symlink("src", filepath.Join(top, "inside"))
	os.Symlink("src/a.ts", filepath.Join(top, "alink.ts"))
	os.Symlink(filepath.Join(out, "deep", "er"), filepath.Join(top, "ext"))
	os.Symlink(filepath.Join(out, "deep", "er", "b.ts"), filepath.Join(top, "outlink.ts"))
	for f, want := range map[string]string{
		"src/a.ts": "src/a.ts", "inside/a.ts": "src/a.ts", "alink.ts": "src/a.ts", "src/new.ts": "src/new.ts",
		"ext/b.ts": "", "outlink.ts": "",
	} {
		got, in := relIn(top, filepath.Join(top, f))
		if got != want || in != (want != "") {
			t.Errorf("%s: got %q %v, want %q", f, got, in, want)
		}
	}
	if _, in := relIn(top, filepath.Join(d, "repo-with-a-long-name-2", "x.ts")); in {
		t.Errorf("a sibling folder with the same start is outside")
	}
}

// The hook names every piece an edit touches: each of a MultiEdit's edits, and every place a
// text that isn't unique sits (replace_all edits them all).
func TestPiecesAt(t *testing.T) {
	text := "function f() {\n  return a\n}\n\nfunction g() {\n  return b\n}\n\nclass C {\n  m() {\n    return a\n  }\n}\n"
	sp := pieceSpans("x.ts", text)
	for _, c := range []struct {
		needles []string
		want    []string
		ok      bool
	}{
		{[]string{"return b"}, []string{"g"}, true},
		{[]string{"return a"}, []string{"f", "C.m"}, true},
		{[]string{"return b", "return a"}, []string{"g", "f", "C.m"}, true},
		{[]string{"made by an earlier edit", "return b"}, []string{"g"}, true},
		{[]string{"class C {"}, []string{"C"}, true},
		{[]string{"nowhere"}, []string{}, false},
	} {
		got, ok := piecesAt(sp, text, c.needles)
		if ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v %v, want %v %v", c.needles, got, ok, c.want, c.ok)
		}
	}
	// Go, Python and Rust name their pieces the same way: methods as Type.method.
	for file, c := range map[string]struct{ text, needle, want string }{
		"x.go": {"package x\n\ntype T struct {\n\tName string\n}\n\nfunc (t *T) Get() string {\n\treturn t.Name\n}\n", "return t.Name", "T.Get"},
		"x.py": {"class C:\n    def m(self):\n        return 1\n\n\ndef f():\n    return 2\n", "return 1", "C.m"},
		"x.rs": {"struct S;\n\nimpl S {\n    fn m(&self) -> i32 {\n        1\n    }\n}\n", "        1", "S.m"},
	} {
		got, _ := piecesAt(pieceSpans(file, c.text), c.text, []string{c.needle})
		if !reflect.DeepEqual(got, []string{c.want}) {
			t.Errorf("%s: got %v, want %v", file, got, c.want)
		}
	}
}

// All editors see clean files. Only one can own a given function even
// if every editor asks before the first write.
func TestConcurrentPlans(t *testing.T) {
	common := t.TempDir()
	ready := make(chan struct{})
	result := make(chan bool, 100)
	for i := 0; i < 100; i++ {
		go func() {
			<-ready
			who := "w" + itoa(i)
			r := &repoInfo{top: who, common: common}
			busy, err := reserveEdits(r, who, "edit", []editPlan{{File: "shared.ts", Part: "rule" + itoa(i%75)}, {File: who}})
			if err != nil {
				t.Error(err)
			}
			result <- len(busy.Owners) == 0
		}()
	}
	close(ready)
	n := 0
	for range 100 {
		if <-result {
			n++
		}
	}
	plans, err := activePlans(common, 0)
	if err != nil || n != 75 || len(plans) != 150 {
		t.Fatalf("got %d reservations and %d targets: %v", n, len(plans), err)
	}
	p := plans[0]
	owner := &repoInfo{top: p.Top, common: common}
	busy, err := reserveEdits(owner, p.Branch, "change", []editPlan{{File: "shared.ts"}})
	if err != nil || len(busy.Owners) != 74 {
		t.Fatalf("whole file failed to identify the other owners: %d, %v", len(busy.Owners), err)
	}
	releaseLandedPlans(common, []*Obj{obj("top", p.Top, "branch", p.Branch, "at", float64(p.At+1))})
	if live, err := activePlans(common, 0); err != nil || len(live) != 148 {
		t.Fatalf("handoff left %d plans: %v", len(live), err)
	}
	if live, err := activePlans(common, p.Until+10000); err != nil || len(live) != 0 {
		t.Fatal("abandoned plan survived expiration")
	}
}

// A change of units compiles even if every caller still expects cents.
func TestPlanAgreement(t *testing.T) {
	common := t.TempDir()
	ask := func(who, want string, targets ...editPlan) planResult {
		t.Helper()
		got, err := reserveEdits(&repoInfo{top: who, common: common}, who, "billing", targets)
		if err != nil || got.Status != want {
			t.Fatalf("%s wants %s: %+v, %v", who, want, got, err)
		}
		return got
	}
	need := editPlan{Role: "needs", Interface: "price"}
	price := editPlan{Role: "provides", Interface: "price", Contract: "cents"}
	ask("caller", "waiting", editPlan{File: "invoice.ts"}, need)
	ask("provider", "reserved", editPlan{File: "price.ts"}, price)
	pending := []editPlan{{File: "receipt.ts"}, need, {Role: "needs", Interface: "tax"}}
	ask("waiting", "waiting", pending...)
	if pending[1].Contract != "" {
		t.Fatal("a blocked worker adopted a partial agreement")
	}
	caller := ask("caller", "reserved", editPlan{File: "invoice.ts"}, need)
	if len(caller.Providers) != 1 || caller.Providers[0].Contract != "cents" {
		t.Fatal("missing agreement")
	}
	price.Contract = "dollars"
	ask("provider", "mismatch", editPlan{File: "prices.ts"}, price)
	ask("other", "busy", editPlan{File: "price.ts"})
	ask("provider", "reserved")
	ask("other", "mismatch", editPlan{File: "price.ts"}, price)
	ask("caller", "reserved")
	ask("other", "reserved", editPlan{File: "price.ts"}, price)
	worker := &repoInfo{top: "worker", common: common}
	choices := []editRequest{
		{"blocked", []editPlan{{File: "price.ts"}}},
		{"waiting", []editPlan{{File: "report.ts"}, {Role: "needs", Interface: "tax"}}},
		{"ready", []editPlan{{File: "invoice.ts"}, need}},
	}
	next, err := choosePlan(worker, "work", choices, nextPlan)
	if err != nil || next.Index == nil || *next.Index != 2 || len(next.Providers) != 1 || next.Providers[0].Contract != "dollars" {
		t.Fatalf("expected first ready task: %+v %v", next, err)
	}
	extra := []editRequest{{targets: []editPlan{{File: "totals.ts"}, {File: "price.ts"}}}}
	if r, err := choosePlan(worker, "work", extra, extendPlan); err != nil || r.Status != "busy" {
		t.Fatalf("claimed a busy file: %+v %v", r, err)
	}
	ask("helper", "reserved", editPlan{File: "totals.ts"})
	ask("helper", "reserved")
	ask("other", "reserved")
	if r, err := choosePlan(worker, "work", extra, extendPlan); err != nil || r.Task != "ready" || r.Status != "reserved" {
		t.Fatalf("extension lost its task: %+v %v", r, err)
	}
	ask("helper", "busy", editPlan{File: "invoice.ts"})
	price.Contract = "cents"
	ask("helper", "mismatch", editPlan{File: "update.ts"}, price)
	again, err := choosePlan(worker, "work", choices, nextPlan)
	if err != nil || again.Status != "assigned" || again.Task != "ready" {
		t.Fatalf("retry reassigned active work: %+v %v", again, err)
	}
}

// An edit can have started even while Git still reports a clean tree.
func TestPlanYield(t *testing.T) {
	dir, git, write := testRepo(t)
	git("commit", "--allow-empty", "-qm", "base")
	git("checkout", "-qb", "worker")
	r := repoOf(dir)
	peer := &repoInfo{top: "peer", common: r.common}
	a, b := editPlan{File: "a.ts"}, editPlan{File: "b.ts"}
	if _, err := reserveEdits(peer, "peer", "other", []editPlan{b}); err != nil {
		t.Fatal(err)
	}
	extra := editRequest{"first", []editPlan{b}}
	cycle := func() {
		t.Helper()
		if _, err := reserveEdits(r, "worker", "first", []editPlan{a}); err != nil {
			t.Fatal(err)
		}
		if _, err := choosePlan(peer, "peer", []editRequest{{targets: []editPlan{a}}}, extendPlan); err != nil {
			t.Fatal(err)
		}
		if got, err := choosePlan(r, "worker", []editRequest{extra}, extendPlan); err != nil || got.Status != "cycle" {
			t.Fatalf("missing cycle: %+v %v", got, err)
		}
	}
	cycle()
	if retry, err := yieldPlan(r, "worker", extra); err != nil || len(retry.targets) != 2 || retry.task != "first" {
		t.Fatalf("lost targets: %+v %v", retry, err)
	}
	cycle()
	beforeEdit(r, "a.ts", nil)
	protected := func() {
		t.Helper()
		if retry, err := yieldPlan(r, "worker", extra); err != nil || retry.task != "" {
			t.Fatalf("released work in progress: %+v %v", retry, err)
		}
	}
	protected()
	cycle()
	write("a.ts", "pending")
	protected()
	if _, err := reserveEdits(r, "worker", "replacement", []editPlan{a}); err != nil {
		t.Fatal(err)
	}
	if got, err := choosePlan(r, "worker", []editRequest{extra}, extendPlan); err != nil || got.Status != "assigned" || got.Task != "replacement" {
		t.Fatalf("stale request affected replacement: %+v %v", got, err)
	}
}

func TestLandedAgreement(t *testing.T) {
	dir, git, write := testRepo(t)
	write("price.ts", "export const cents = 10;\n\nexport const tax = 0;\n")
	git("add", "price.ts")
	git("commit", "-qm", "price")
	r := repoOf(dir)
	for _, name := range []string{"price", "absent"} {
		owner := &repoInfo{common: r.common, top: name}
		if _, err := reserveEdits(owner, name, "price", []editPlan{{File: name + ".ts", Part: "cents", ID: name}, {Role: "provides", Interface: name, Contract: "cents"}}); err != nil {
			t.Fatal(err)
		}
		head := git("rev-parse", "HEAD")
		releaseLandedPlans(r.common, []*Obj{obj("branch", name, "top", name, "at", float64(1e13), "main", head, "landedAs", head)})
	}
	check := func(name, want string) {
		t.Helper()
		got, err := reserveEdits(r, "caller", "invoice", []editPlan{{File: "invoice.ts"}, {Role: "needs", Interface: name}})
		if err != nil || got.Status != want {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
		if want == "reserved" && (len(got.Providers) != 1 || got.Providers[0].Revision != git("rev-parse", "HEAD") || got.Providers[0].Contract != "cents") {
			t.Fatal(got)
		}
	}
	check("absent", "waiting")
	snapshot, err := readPlans(r.common, 1)
	if err != nil {
		t.Fatal(err)
	}
	snapshot = append(snapshot, editPlan{Role: "deferred", ID: "currency", Scope: []editPlan{{Role: "provides", Interface: "price", Contract: "dollars"}}})
	if got := agreePlans(r.common, "client", r.top, snapshot, []editPlan{{Role: "needs", Interface: "price"}}); got.Status != "waiting" || len(got.Providers) != 0 {
		t.Fatalf("adopted old units while their replacement waited: %+v", got)
	}
	queue := []editRequest{
		parsePlan(r, []string{"receipt", "receipt.ts", "--needs", "price", "--id", "receipt"}, nextPlan),
		parsePlan(r, []string{"new units", "price.ts", "--provides", "price=dollars", "--id", "new"}, nextPlan),
	}
	if got, err := choosePlan(r, "units", queue, nextPlan); err != nil || got.ID != "new" || queue[0].targets[1].Contract != "" {
		t.Fatalf("caller pinned stale units: %+v %v", got, err)
	}
	if got, err := choosePlan(r, "client", queue, nextPlan); err != nil || got.ID != "receipt" || len(got.Providers) != 1 || got.Providers[0].Contract != "dollars" {
		t.Fatalf("missed replacement: %+v %v", got, err)
	}
	for _, branch := range []string{"client", "units"} {
		if _, err := reserveEdits(r, branch, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	check("price", "reserved")
	tax := []editRequest{parsePlan(r, []string{"set tax", "price.ts#tax", "--id", "tax"}, nextPlan)}
	if got, err := choosePlan(r, "tax", tax, nextPlan); err != nil || got.Status != "reserved" {
		t.Fatalf("tax: %+v %v", got, err)
	}
	original := git("rev-parse", "HEAD")
	write("price.ts", "export const cents = 10;\n\nexport const tax = 1;\n")
	git("commit", "-qam", "different export in same file")
	tip := git("rev-parse", "HEAD")
	if err := releaseLandedPlans(r.common, []*Obj{obj("branch", "tax", "top", r.top, "at", float64(1e13), "main", tip, "onTopOf", original, "landedAs", tip)}); err != nil {
		t.Fatal(err)
	}
	git("config", "kempt.check", "true")
	if result := verifyTeam(r, tax); !result.OK || result.Confirmed != 1 {
		t.Fatal(result)
	}
	git("config", "kempt.check", "false")
	if result := verifyTeam(r, tax); result.OK || result.Problem == "" {
		t.Fatal("waived a failing final check")
	}
	git("config", "kempt.check", "true")

	scope := []editPlan{{File: "price.ts", Part: "cents"}, {File: "price.ts", Part: "tax"}}
	if err := checkPlannedCommit(original, git("rev-parse", "HEAD"), scope, scope[:1]); err == nil {
		t.Fatal("changing only the extra function completed the original task")
	}
	if err := checkPlannedCommit(original, git("rev-parse", "HEAD"), scope, scope[1:]); err != nil {
		t.Fatal(err)
	}
	check("price", "reserved")
	if got, err := reserveEdits(r, "report", "summary", []editPlan{{File: "report.ts"}, {Role: "after", After: "price"}}); err != nil || got.Status != "reserved" || got.After["price"] != original {
		t.Fatalf("missing prerequisite: %+v %v", got, err)
	}
	write("price.ts", "export const dollars = 10")
	git("commit", "-qam", "change units")
	if result := verifyTeam(r, tax); result.OK || result.Issues["tax"] == "" {
		t.Fatal("credited a removed change")
	}
	check("price", "waiting")
}

func TestPlanRetry(t *testing.T) {
	dir, git, write := testRepo(t)
	r := repoOf(dir)
	// A planned file can matter before the repository's first commit.
	peer := &repoInfo{top: "other", common: r.common}
	if _, err := reserveEdits(peer, "other", "invoice", []editPlan{{File: "lib/price.ts", Part: "subtotal"}}); err != nil {
		t.Fatal(err)
	}
	hits := suggestTasks(r, []string{"Change ./lib/price.ts#subtotal", "Change lib/price.tsx"})
	if a := hits[0].Suggestions; len(a) != 1 || !a[0].Named || !a[0].Planned || len(a[0].Owners) != 1 || a[0].Owners[0].Part != "subtotal" {
		t.Fatalf("lost the owner of a planned file: %+v", a)
	}
	if a := hits[1].Suggestions; len(a) > 0 && a[0].Named {
		t.Fatal("treated a similar filename as an exact match")
	}
	if _, err := reserveEdits(peer, "other", "", nil); err != nil {
		t.Fatal(err)
	}
	write("price.ts", "export const cents = 10")
	git("add", "price.ts")
	git("commit", "-qm", "price")
	job := func(id, file string) editRequest {
		return parsePlan(r, []string{"price", "--id", id, file}, nextPlan)
	}
	withTests := parsePlan(r, []string{"price", "price.ts", "--passes", "shop/TestPrice", "--passes", "shop/TestTax"}, nextPlan)
	if _, err := choosePlan(r, "main", []editRequest{withTests}, nextPlan); err != nil {
		t.Fatal(err)
	}
	rules := loadRetryTests(r.common, "main")
	rules.includePlans(r.common, []*Obj{obj("top", r.top, "branch", "main", "head", "price")})
	graph := landingGraph{}
	if rules.forGraph(graph) == nil || len(rules.declared["price"]) != 2 {
		t.Fatal("lost required tests")
	}
	rules.record("tree", "", `{"Action":"pass","Package":"shop","Test":"TestPrice"}
{"Action":"pass","Package":"other","Test":"TestTax"}`)
	missing := func(id string) *requiredTest { return rules.missing("", rules.proof["tree"], []string{id}, graph) }
	if m := missing("price"); m == nil || m.Name != "shop/TestTax" || missing("peer") != nil {
		t.Fatal("applied a test to the wrong task or package")
	}
	rules.record("tree", "", `{"Action":"pass","Package":"shop","Test":"TestTax"}`)
	if missing("price") != nil {
		t.Fatal("rejected passing tests")
	}
	rules.record("tree", "", `{"Action":"skip","Package":"shop","Test":"TestTax"}`)
	if missing("price") == nil {
		t.Fatal("accepted a skipped test")
	}
	if _, err := reserveEdits(r, "main", "", nil); err != nil {
		t.Fatal(err)
	}
	first := job("q1", "price.ts")
	first.targets[0].Worker = os.Getpid()
	pick := func(who string, choices ...editRequest) planResult {
		t.Helper()
		result, err := choosePlan(r, who, choices, nextPlan)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	draft := parseChoices(r, draftQueue(r, []string{"change price.ts"}, ""), nextPlan, 0, 0)
	initial := pick("main", draft...)
	if len(initial.Hints) != 1 || initial.Hints[0] != "price.ts" || pick("peer", first).ID != "q1" {
		t.Fatal("a guessed path blocked a confirmed edit")
	}
	scope := editRequest{initial.ID, []editPlan{{File: "price.ts", Part: "cents"}, {File: "price.test.ts"}}}
	if got, err := choosePlan(r, "main", []editRequest{scope}, scopePlan); err != nil || got.Status != "deferred" {
		t.Fatalf("lost scope: %+v %v", got, err)
	}
	if got := pick("main", draft...); got.Blocked["busy"] != 1 {
		t.Fatalf("redispatched blocked work: %+v", got)
	}
	if _, err := reserveEdits(r, "peer", "", nil); err != nil {
		t.Fatal(err)
	}
	draft[0].targets[0].Hints = nil
	if got := pick("main", draft...); got.ID != initial.ID || len(got.Scope) != 2 || pick("peer", first).Blocked["busy"] != 1 {
		t.Fatalf("lost confirmed scope: %+v", got)
	}
	if _, err := reserveEdits(r, "main", "", nil); err != nil {
		t.Fatal(err)
	}
	discover := parseChoices(r, draftQueue(r, []string{"print total", "choose currency"}, ""), nextPlan, 0, 0)
	deferScope := func(args ...string) string {
		t.Helper()
		picked := pick("main", discover...)
		request := parsePlan(r, append([]string{picked.ID}, args...), scopePlan)
		if got, err := choosePlan(r, "main", []editRequest{request}, scopePlan); err != nil || got.Status != "deferred" {
			t.Fatalf("lost discovered dependency: %+v %v", got, err)
		}
		return picked.ID
	}
	printID := deferScope("print.ts", "--needs", "currency")
	currencyID := deferScope("currency.ts", "--provides", "currency=USD", "--after", printID)
	if got := pick("main", discover...); got.Blocked["cycle"] != 2 || got.Issues[printID].Requires != currencyID || got.Issues[currencyID].Requires != printID {
		t.Fatalf("missed cycle discovered after assignment: %+v", got)
	}
	consumer := parsePlan(r, []string{"receipt", "receipt.ts", "--id", "receipt", "--needs", "units"}, nextPlan)
	provider := parsePlan(r, []string{"units", "units.ts", "--id", "units", "--provides", "units=USD", "--after", "receipt"}, nextPlan)
	mail := parsePlan(r, []string{"mail", "mail.ts", "--id", "mail", "--after", "receipt"}, nextPlan)
	broken := []editRequest{consumer, provider, mail, first, job("q1", "other.ts")}
	if got := pick("a", broken...); got.Blocked["cycle"] != 2 || got.Blocked["conflict"] != 2 || got.Issues["mail"] != (queueIssue{Reason: "dependent", Requires: "receipt"}) || got.Issues["receipt"].Requires != "units" {
		t.Fatalf("missed a queue conflict: %+v", got)
	}
	free := job("free", "free.ts")
	free.targets[0].Worker, free.targets[0].Supervisor = os.Getpid(), os.Getpid()
	queue := append(broken, free)
	selected := pick("main", queue...)
	if selected.ID != "free" || selected.Index == nil {
		t.Fatal(selected)
	}
	worker := workerJob{repo: r, branch: "main", choices: queue, selected: selected}
	if got, err := worker.bind(os.Getpid()); err != nil || got.ID != "free" || got.Issues["units"].Requires != "receipt" {
		t.Fatalf("lost the queue warning during handoff: %+v %v", got, err)
	}
	if err := worker.failed(os.Getpid(), 1); err != nil {
		t.Fatal(err)
	}
	downstream := parsePlan(r, []string{"dependent", "read.ts", "--after", "free", "--id", "read"}, nextPlan)
	if report := verifyTeam(r, []editRequest{free, downstream}); report.OK || report.Issues["free"] != "worker exited with code 1" || report.Issues["read"] != "blocked by free" {
		t.Fatalf("lost the cause of a blocked task: %+v", report)
	}
	if got := pick("peer", free, downstream); got.Blocked["failed"] != 1 || got.Issues["read"].Requires != "free" || got.Issues["free"].ExitCode != 1 {
		t.Fatal(got)
	}
	if _, err := reserveEdits(r, "main", "", nil); err != nil {
		t.Fatal(err)
	}
	if pick("a", first).ID != "q1" || pick("b", first).Blocked["busy"] != 1 {
		t.Fatal("overlapping assignments")
	}
	if active, err := activePlans(r.common, 1e13); err != nil || len(active) != 1 {
		t.Fatalf("expired a running worker: %v %v", active, err)
	}
	if pick("a", first).Status != "assigned" {
		t.Fatal("took work from a live worker")
	}
	assignment, err := repairPlans(r.common, r.top, "a")
	if err != nil || !sameRepairPlan(r.common, r.top, "a", assignment) {
		t.Fatalf("lost the assignment before repair: %v", err)
	}
	if _, err := reserveEdits(r, "a", "price", job("replacement", "price.ts").targets); err != nil {
		t.Fatal(err)
	}
	if sameRepairPlan(r.common, r.top, "a", assignment) {
		t.Fatal("accepted a repair for an old assignment with the same name and file")
	}
	if _, err := reserveEdits(r, "a", "", nil); err != nil {
		t.Fatal(err)
	}
	exited := exec.Command("git", "version")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	first.targets[0].Worker = exited.Process.Pid
	if pick("b", first).ID != "q1" {
		t.Fatal("abandoned job stayed blocked")
	}
	if expired, err := activePlans(r.common, 1e13); err != nil || len(expired) != 0 {
		t.Fatalf("retained a dead worker: %v %v", expired, err)
	}
	different := job("q1", "other.ts")
	different.targets[0].Worker = os.Getpid()
	if pick("b", different).Status != "assigned" {
		t.Fatal("changed scope on restart")
	}
	first.targets[0].Worker = os.Getpid()
	if got := pick("b", different, first); len(got.Resumed) != 1 || got.Resumed[0].Worker != os.Getpid() || got.Index == nil || *got.Index != 1 {
		t.Fatalf("lost assignment on restart: %+v", got)
	}
	if pick("b", first).Status != "assigned" {
		t.Fatal("restarted a job twice")
	}
	rev := git("rev-parse", "HEAD")
	releaseLandedPlans(r.common, []*Obj{obj("branch", "b", "top", r.top, "at", float64(1e13), "main", rev, "landedAs", rev, "onTopOf", "base")})
	if got := pick("c", first, job("q1", "other.ts")); got.Blocked["completed"] != 1 || got.Blocked["mismatch"] != 1 {
		t.Fatalf("lost retry history: %+v", got)
	}
	if got := pick("c", first, job("q2", "price.ts")); got.ID != "q2" || got.Index == nil || *got.Index != 1 {
		t.Fatalf("blocked fresh work: %+v", got)
	}

	// A worker can discover a prerequisite after it has written a test.
	// A plain plan reader must not consume that test as a fresh assignment.
	oldQueue := qd
	qd = t.TempDir()
	defer func() { qd = oldQueue }()
	git("checkout", "-qb", "writer")
	late := job("late", "partial.ts")
	ready := job("ready", "extra.ts")
	for _, c := range []editRequest{late, ready} {
		c.targets[0].Worker, c.targets[0].Supervisor = os.Getpid(), os.Getpid()
	}
	pair := []editRequest{late, ready}
	w := workerJob{repo: r, branch: "writer", base: rev, choices: pair, selected: pick("writer", pair...)}
	if id, err := w.providerFor("extra.ts#Price"); err != nil || id != "ready" {
		t.Fatalf("missing queued provider %q: %v", id, err)
	}
	ambiguous := w
	ambiguous.choices = []editRequest{ready, job("other", "extra.ts")}
	if _, err := ambiguous.providerFor("extra.ts#Price"); err == nil {
		t.Fatal("guessed between two owners")
	}
	write("partial.ts", "saved")
	git("add", "partial.ts")
	git("commit", "-qm", "started", "-m", "Kempt-After: ready")
	saved := git("rev-parse", "HEAD")
	w.park(os.Getpid())
	if !isCheckpoint(r.common, saved) || git("rev-parse", "writer") != saved || pick(w.branch, pair...).ID != "ready" {
		t.Fatal("checkpoint blocked the provider or lost the original branch")
	}
	releaseLandedPlans(r.common, []*Obj{obj("branch", w.branch, "top", r.top, "at", float64(1e13), "main", rev, "landedAs", rev, "onTopOf", "base")})
	if got := pick("another", late); got.Status == "reserved" {
		t.Fatal("lost saved edits to an ordinary reader")
	}
	late.targets[0].canRestore = true
	w.selected = pick(w.branch, late)
	if w.selected.Checkpoint != saved || w.selected.After["ready"] != rev {
		t.Fatalf("lost checkpoint or provider: %+v", w.selected)
	}
	w.prepare("main")
	if git("show", ":partial.ts") != "saved" || git("rev-parse", "HEAD") != rev {
		t.Fatal("did not restore the staged edit on the new base")
	}
	if !w.unchangedCheckpoint() {
		t.Fatal("an untouched checkpoint must be retryable")
	}
	write("partial.ts", "later edit")
	copyID := w.saveEdits(os.Getpid())
	if !isOid(copyID) || git("show", copyID+"^:partial.ts") != "saved" || git("show", copyID+":partial.ts") != "later edit" || git("show", ":partial.ts") != "saved" {
		t.Fatal("the retry backup must preserve both versions without staging anything")
	}
	if w.unchangedCheckpoint() {
		t.Fatal("ignored an unstaged edit")
	}
	git("add", "partial.ts")
	if w.unchangedCheckpoint() {
		t.Fatal("ignored a staged edit")
	}
	write("unassigned.ts", "keep private")
	if w.saveEdits(os.Getpid()) != "" {
		t.Fatal("accepted an edit outside the assignment")
	}
}
