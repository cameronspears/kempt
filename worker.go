package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Retry only a worker that still owns the same job and has left no
// processes behind. Retry exit 1 only when the caller opts in and Git stayed clean.
func runWorker(args []string) {
	var timeout, wait time.Duration
	var limit int
	if args[0] == "--limit" {
		limit, _ = strconv.Atoi(args[1])
		args = args[2:]
	}
	var retryClean, integrate, repair, resumeEdits bool
	if args[0] == "--queue" {
		wait, _ = time.ParseDuration(args[1])
		args = args[2:]
		if args[0] == "--land" {
			integrate = true
			args = args[1:]
			if args[0] == "--repair" {
				repair = true
				args = args[1:]
			}
			if args[0] == "--resume-edits" {
				resumeEdits = true
				args = args[1:]
			}
		}
		if args[0] == "--retry-clean" {
			retryClean = true
			args = args[1:]
		}
	}
	if args[0] == "--watchdog" {
		timeout, _ = time.ParseDuration(args[1])
		args = args[2:]
	}
	args = args[1:]
	r := repo()
	branch := headOf(r.gitDir, r.common).branch
	if branch == "" {
		die("kempt worker needs a branch")
	}
	if wait == 0 {
		supervise(r, branch, args, timeout, nil, false)
		return
	}
	var target string
	if integrate {
		target = mainBranch(r.common)
		if branch == target || r.gitDir == r.common {
			die("use --land in a separate worktree on a work branch")
		}
	}
	options := readQueue()
	choices := parseChoices(r, options, nextPlan, os.Getpid(), os.Getpid())
	for _, c := range choices {
		c.targets[0].canRestore = integrate
	}
	var result planResult
	if integrate {
		start := cleanWorkerHead(r)
		if start.branch != branch || !isAncestor(r.common, start.sha, tip(r.common, target)) {
			if retryClean {
				plans, err := repairPlans(r.common, r.top, branch)
				must(err)
				result, err = recoverCheckpoint(r, choices, plans)
				must(err)
			}
			if result.Status != "reserved" {
				die("start --land on a clean branch with no unlanded commits")
			}
		}
	}
	deadline := time.Now().Add(wait)
	for {
		if result.Status == "" {
			var err error
			result, err = waitNextPlan(r, branch, choices, time.Until(deadline), integrate && retryClean)
			must(err)
		}
		if result.Status != "reserved" {
			if integrate && result.Blocked["completed"] == len(choices) {
				return
			}
			must(json.NewEncoder(os.Stdout).Encode(result))
			exit(3)
		}
		job := workerJob{resumeEdits: resumeEdits, repo: r, branch: result.Branch, args: options[*result.Index], choices: choices, selected: result}
		result = planResult{}
		again := job.run(args, timeout, retryClean, repair, target)
		if job.repo.top == r.top {
			branch = job.branch
		}
		if !again {
			if !integrate {
				return
			}
			if limit > 0 {
				limit--
				if limit == 0 {
					return
				}
			}
		}
		deadline = time.Now().Add(wait)
	}
}

func (job *workerJob) run(args []string, timeout time.Duration, retryClean, repair bool, target string) bool {
	if len(job.selected.Resumed) > 0 && job.selected.Checkpoint != "" {
		previous := job.selected.Resumed[0]
		job.base = previous.RetryBase
		old := repoOf(previous.Top)
		if old == nil || old.top != previous.Top || old.common != job.repo.common || old.gitDir == old.common {
			die("the checkpoint worktree moved")
		}
		job.repo = old
		here, err := os.Getwd()
		must(err)
		must(os.Chdir(job.repo.top))
		defer func() { must(os.Chdir(here)) }()
		if !job.unchangedCheckpoint() {
			_ = job.failed(os.Getpid(), 1)
			die("the saved edits changed during handoff")
		}
	} else if target != "" {
		job.prepare(target)
	}
	if supervise(job.repo, job.branch, args, timeout, job, retryClean) {
		return true
	}
	if target != "" {
		var repairArgs []string
		if repair {
			repairArgs = args
		}
		job.landCommit(target, repairArgs, timeout)
	}
	return false
}

// A draft worker can return to the queue after it defers an untouched
// task. A new task gets its own retry budget.
func supervise(r *repoInfo, branch string, args []string, timeout time.Duration, job *workerJob, retryClean bool) bool {
	var initial head
	if job != nil && len(job.selected.Resumed) == 0 && (retryClean || job.args[1] == "--explore") {
		initial = cleanWorkerHead(r)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(stop)
	var retryID, retryPID string
	for {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), "KEMPT_SUPERVISOR_PID="+itoa(os.Getpid()), "KEMPT_RETRY_ID="+retryID, "KEMPT_RETRY_PID="+retryPID)
		select {
		case sig := <-stop:
			exit(128 + int(sig.(syscall.Signal)))
		default:
		}
		code, retry := workerAttempt(cmd, timeout, stop, job)
		if code == 0 {
			if job != nil && job.base != "" {
				if syscall.Kill(-cmd.Process.Pid, 0) != syscall.ESRCH {
					die("the worker left a running process")
				}
				job.pid = cmd.Process.Pid
			}
			return false
		}
		pid := cmd.Process.Pid
		if syscall.Kill(-pid, 0) != syscall.ESRCH || headOf(r.gitDir, r.common).branch != branch {
			exit(code)
		}
		if job != nil && job.repair != nil {
			must(job.failed(pid, code))
			exit(code)
		}
		if code == 76 && job != nil && job.args[1] == "--explore" && initial.branch == branch && initial == cleanWorkerHead(r) {
			plans, err := readPlans(r.common, time.Now().UnixMilli())
			must(err)
			if slices.ContainsFunc(plans, func(p editPlan) bool {
				return p.ID == job.selected.ID && (p.Role == "deferred" || p.Role == "completed" || p.Role == "explore" && len(p.Scope) > 0 && p.Top != r.top)
			}) {
				return true
			}
		}
		if code == 76 && job != nil && job.base != "" {
			job.park(pid)
			return true
		}
		if retryClean && code == 1 {
			retry = initial.branch == branch && initial == cleanWorkerHead(r) || job != nil && len(job.selected.Resumed) == 0 && job.unchangedCheckpoint()
		}
		if code == 1 && !retry && retryPID == "" && job != nil && job.resumeEdits && len(job.selected.Resumed) == 0 {
			job.savedEdits = job.saveEdits(pid)
			retry = job.savedEdits != ""
		}
		if !retry || retryPID != "" {
			if job != nil {
				must(job.failed(pid, code))
			}
			exit(code)
		}
		plans, err := activePlans(r.common, time.Now().UnixMilli())
		must(err)
		for _, p := range plans {
			if p.Top == r.top && p.Branch == branch && p.Worker == pid && p.ID != "" {
				retryID, retryPID = p.ID, itoa(pid)
				break
			}
		}
		if retryPID == "" {
			exit(code)
		}
	}
}

// A quiet program may be healthy. Only workers that explicitly opt in
// have a deadline. Their output and logs never count as progress.
func workerAttempt(cmd *exec.Cmd, timeout time.Duration, stop <-chan os.Signal, job *workerJob) (int, bool) {
	var deadline <-chan time.Time
	var timer *time.Timer
	var progress chan struct{}
	var reader, writer *os.File
	if timeout > 0 {
		var err error
		reader, writer, err = os.Pipe()
		must(err)
		defer reader.Close()
		defer writer.Close()
		cmd.ExtraFiles = []*os.File{writer}
		cmd.Env = append(cmd.Env, "KEMPT_PROGRESS_FD=3")
	} else {
		cmd.Env = append(cmd.Env, "KEMPT_PROGRESS_FD=")
	}
	var input *os.File
	if job != nil {
		read, write, err := os.Pipe()
		must(err)
		defer read.Close()
		defer write.Close()
		cmd.Stdin, input = read, write
	}
	must(cmd.Start())
	if job != nil {
		// Only the child should keep the read end. If it exits before
		// reading a large assignment, the writer must be able to finish.
		cmd.Stdin.(*os.File).Close()
		assignment, err := job.bind(cmd.Process.Pid)
		if err != nil || assignment.Status != "reserved" {
			input.Close()
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			_ = cmd.Wait()
			must(err)
			must(json.NewEncoder(os.Stdout).Encode(assignment))
			return 3, false
		}
		saved := ""
		if job.repair == nil {
			saved = job.savedEdits
		}
		go func() {
			defer input.Close()
			_ = json.NewEncoder(input).Encode(struct {
				planResult
				Args   []string      `json:"args"`
				Repair *workerRepair `json:"repair,omitempty"`
				Saved  string        `json:"savedEdits,omitempty"`
			}{assignment, job.args, job.repair, saved})
		}()
	}
	if timeout > 0 {
		writer.Close()
		progress = make(chan struct{}, 1)
		go func() {
			var buf [256]byte
			for {
				if _, err := reader.Read(buf[:]); err != nil {
					return
				}
				select {
				case progress <- struct{}{}:
				default:
				}
			}
		}()
		timer = time.NewTimer(timeout)
		defer timer.Stop()
		deadline = timer.C
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	group := -cmd.Process.Pid
	for {
		select {
		case sig := <-stop:
			_ = syscall.Kill(group, sig.(syscall.Signal))
			<-done
			return 128 + int(sig.(syscall.Signal)), false
		case <-progress:
			if !timer.Stop() {
				<-timer.C
			}
			timer.Reset(timeout)
		case <-deadline:
			_ = syscall.Kill(group, syscall.SIGTERM)
			<-done
			return 124, true
		case err := <-done:
			if err == nil {
				return 0, false
			}
			if code := cmd.ProcessState.ExitCode(); code >= 0 {
				return code, code == 75
			}
			sig := cmd.ProcessState.Sys().(syscall.WaitStatus).Signal()
			switch sig {
			case syscall.SIGABRT, syscall.SIGSEGV, syscall.SIGBUS, syscall.SIGILL, syscall.SIGFPE, syscall.SIGXCPU:
				return 128 + int(sig), timeout > 0
			}
			return 128 + int(sig), false
		}
	}
}

// Reserve before launch. Bind the child to that same job before sending
// its assignment, even when the child is a replacement after a crash.
type workerJob struct {
	resumeEdits bool
	savedEdits  string
	repair      *workerRepair
	repo        *repoInfo
	branch      string
	args        []string
	choices     []editRequest
	selected    planResult
	base        string
	pid         int
}

func (job *workerJob) owns(plans []editPlan, pid int) bool {
	request := job.choices[*job.selected.Index].targets[0].Request
	return len(plans) > 0 && !slices.ContainsFunc(plans, func(p editPlan) bool {
		return p.Worker != pid || p.Supervisor != os.Getpid() || p.ID != job.selected.ID || p.Request != request
	})
}

func (job *workerJob) bind(pid int) (planResult, error) {
	result := planResult{Branch: job.branch, Status: "reassigned"}
	err := updatePlans(job.repo.common, func(plans []editPlan, now int64) ([]editPlan, bool) {
		if headOf(job.repo.gitDir, job.repo.common).branch != job.branch {
			return plans, false
		}
		i := slices.IndexFunc(plans, func(p editPlan) bool {
			return p.ID == job.selected.ID && p.Top == job.repo.top && p.Branch == job.branch && p.Supervisor == os.Getpid()
		})
		if i < 0 {
			return plans, false
		}
		if job.base != "" && plans[i].Worker == os.Getpid() {
			if headOf(job.repo.gitDir, job.repo.common).sha != job.base {
				return plans, false
			}
			if plans[i].Role == "explore" {
				plans[i].Revision = job.base
			}
		}
		prior := plans[i]
		index := *job.selected.Index
		selected := job.choices[index]
		selected.targets = slices.Clone(selected.targets)
		selected.targets[0].Worker = pid
		result = resumeWorker(job.repo.common, plans, prior, []editRequest{selected}, now)
		result.Index = &index
		result.Issues = job.selected.Issues
		first := prior.Worker == os.Getpid() && len(job.selected.Resumed) == 0
		if first {
			result.Resumed = nil
		}
		if result.Status == "reserved" && prior.Checkpoint != "" && job.repair == nil {
			for k := range plans {
				if plans[k].ID == prior.ID {
					plans[k].RetryBase = ""
					if first {
						plans[k].RetryBase = job.base
					}
				}
			}
		}
		return plans, result.Status == "reserved"
	})
	return result, err
}

func cleanWorkerHead(r *repoInfo) head {
	h := headOf(r.gitDir, r.common)
	if !isOid(h.sha) {
		return head{}
	}
	status, ok := TryGit("--no-optional-locks", "-C", r.top, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
	if !ok || status != "" || headOf(r.gitDir, r.common) != h {
		return head{}
	}
	return h
}

// Keep the worktree for recovery. Notify other workers only if the
// assignment still belongs to the process that actually exited.
func (job *workerJob) failed(pid, code int) error {
	return updatePlans(job.repo.common, func(plans []editPlan, now int64) ([]editPlan, bool) {
		changed := false
		for i, p := range plans {
			if p.Top == job.repo.top && p.Branch == job.branch && p.ID == job.selected.ID && p.Worker == pid && p.Supervisor == os.Getpid() {
				plans[i].ExitCode = code
				changed = true
			}
		}
		return plans, changed
	})
}

// Reuse only a clean work branch that can advance without rewriting
// history. Never fetch or push on behalf of a worker.
func (job *workerJob) prepare(target string) {
	prepared := false
	defer func() {
		if !prepared {
			_ = job.failed(os.Getpid(), 1)
		}
	}()
	r := job.repo
	h := cleanWorkerHead(r)
	base := tip(r.common, target)
	if h.branch != job.branch || !isOid(base) || !isAncestor(r.common, h.sha, base) || len(job.selected.Resumed) > 0 {
		die("the worker has unfinished work or its branch changed")
	}
	if h.sha != base {
		if _, ok := TryGit("-C", r.top, "merge", "--quiet", "--ff-only", "--no-overwrite-ignore", base); !ok || cleanWorkerHead(r) != (head{base, job.branch}) {
			die("could not advance the clean work branch")
		}
	}
	job.base = base
	if saved := job.selected.Checkpoint; saved != "" {
		if !isOid(saved) || !isCheckpoint(r.common, saved) {
			die("the saved task is missing")
		}
		tree, ok := TryGit("merge-tree", "--write-tree", "--no-messages", base, saved)
		if !ok || !isOid(tree) || cleanWorkerHead(r) != (head{base, job.branch}) {
			die("cannot merge checkpoint " + saved + " with the current branch")
		}
		if _, ok := TryGit("read-tree", "-m", "-u", base, tree); !ok || Git("write-tree") != tree {
			die("cannot stage checkpoint " + saved)
		}
	}
	prepared = true
}

const checkpointPrefix = "refs/kempt/checkpoints/"
const unfinishedCheckpoint = "this branch contains an unfinished checkpoint. Resume the task with worker --queue and --land"

func isCheckpoint(common, id string) bool {
	return refSha(common, checkpointPrefix+id) == id
}

// Check before a squash or rebase can disguise a saved commit.
func guardCheckpoints(common, base, head string) {
	if !isOid(head) || !isOid(base) || head == base {
		return
	}
	if !isReftable(common) && !exists(common+"/refs/kempt/checkpoints") && !exists(common+"/packed-refs") {
		return
	}
	for _, id := range lines(Git("rev-list", base+".."+head)) {
		if isCheckpoint(common, id) {
			die(unfinishedCheckpoint)
		}
	}
}

// Resolve against the whole queue, including tasks that haven't started.
// A live reservation alone would make the result depend on scheduling.
func (job *workerJob) providerFor(target string) (string, error) {
	file, part, split := strings.Cut(target, "#")
	if file == "" || split && part == "" {
		return "", fmt.Errorf("invalid Kempt-Uses target %q", target)
	}
	want := editPlan{File: file, Part: part}
	id := ""
	for _, choice := range job.choices {
		if !slices.ContainsFunc(choice.targets, want.overlaps) {
			continue
		}
		other := choice.targets[0].ID
		if other == "" || other == job.selected.ID || id != "" && id != other {
			return "", fmt.Errorf("Kempt-Uses %q needs one other owner. Specify the task with Kempt-After", target)
		}
		id = other
	}
	if id == "" {
		return "", fmt.Errorf("no queued task owns %q. Specify the task with Kempt-After", target)
	}
	return id, nil
}

// A worker may discover a prerequisite after writing code. Preserve the
// commit before releasing the claim, even when this is the only worker.
func (job *workerJob) park(pid int) {
	original := job.branch
	defer func() {
		if job.branch == original {
			_ = job.failed(pid, 76)
		}
	}()
	r := job.repo
	h := cleanWorkerHead(r)
	if h.branch != job.branch || h.sha == job.base || Git("show", "-s", "--format=%P", h.sha) != job.base {
		die("to pause, leave one checkpoint commit and a clean worktree")
	}
	plans, err := repairPlans(r.common, r.top, h.branch)
	must(err)
	if !job.owns(plans, pid) {
		die("a checkpoint needs its original assignment")
	}
	must(checkPlannedCommit(job.base, h.sha, plans, nil))
	// Even an unresolved prerequisite leaves an unfinished commit.
	// Protect it before any lookup can refuse the handoff.
	next := "codex/kempt-" + h.sha[:16]
	lock, _, ok := landingHere(r.gitDir)
	if !ok || lock == nil {
		die("the worktree is busy")
	}
	defer unlockLanding(lock)
	if cleanWorkerHead(r) != h || qread(h.branch) != nil {
		die("the checkpoint branch changed")
	}
	Git("update-ref", checkpointPrefix+h.sha, h.sha, "")
	deps := lines(Git("show", "-s", "--format=%(trailers:key=Kempt-After,valueonly)", h.sha))
	for _, target := range lines(Git("show", "-s", "--format=%(trailers:key=Kempt-Uses,valueonly)", h.sha)) {
		id, err := job.providerFor(target)
		must(err)
		if !slices.Contains(deps, id) {
			deps = append(deps, id)
		}
	}
	if len(deps) == 0 {
		die("a checkpoint needs a Kempt-After or Kempt-Uses trailer")
	}
	var scope []editPlan
	for _, p := range plans {
		scope = append(scope, editPlan{File: p.File, Part: p.Part, Role: p.Role, Interface: p.Interface, Contract: p.Contract, Test: p.Test, After: p.After, Hints: p.Hints, Scope: p.Scope})
	}
	for _, id := range deps {
		if id == job.selected.ID || !slices.ContainsFunc(job.choices, func(c editRequest) bool { return c.targets[0].ID == id }) || slices.ContainsFunc(scope, func(p editPlan) bool { return p.After == id }) {
			die("name a new prerequisite from this queue with Kempt-After")
		}
		scope = append(scope, editPlan{Role: "after", After: id})
	}
	must(updatePlans(r.common, func(all []editPlan, now int64) ([]editPlan, bool) {
		mine := func(p editPlan) bool { return p.Top == r.top && p.Branch == h.branch }
		var current []editPlan
		for _, p := range all {
			if mine(p) {
				current = append(current, p)
			}
		}
		if !sameAssignment(current, plans) || headOf(r.gitDir, r.common) != h {
			die("the checkpoint assignment changed")
		}
		all = slices.DeleteFunc(all, mine)
		return append(all, editPlan{Role: "deferred", ID: plans[0].ID, Task: plans[0].Task, Request: plans[0].Request, Scope: scope, Checkpoint: h.sha, At: now, Until: now + planLifetime.Milliseconds()}), true
	}))
	if _, ok := TryGit("checkout", "-q", "--no-overwrite-ignore", "-b", next, job.base); !ok || cleanWorkerHead(r) != (head{job.base, next}) {
		die("checkpoint " + h.sha + " saved. Start a clean work branch to continue")
	}
	job.branch = next
}

type workerRepair struct {
	Head     string          `json:"head"`
	Accepted string          `json:"accepted"`
	Failure  json.RawMessage `json:"failure"`
}

func (job *workerJob) landCommit(target string, repairArgs []string, timeout time.Duration) {
	// A rejected commit stays on its branch. Tell dependents immediately
	// instead of making them wait for the entire reservation to expire.
	complete := false
	defer func() {
		if !complete {
			_ = job.failed(job.pid, 1)
		}
	}()
	r := job.repo
	h := cleanWorkerHead(r)
	if h.branch != job.branch || h.sha == job.base {
		die("the worker must leave one new commit and a clean worktree")
	}
	if parents, ok := TryGit("show", "-s", "--format=%P", h.sha); !ok || parents != job.base {
		die("expected one commit on the assigned base")
	}
	plans, err := repairPlans(r.common, r.top, job.branch)
	must(err)
	if !job.owns(plans, job.pid) {
		die("the assignment changed before landing")
	}
	initial := job.choices[*job.selected.Index].targets
	for _, p := range plans {
		if p.Role == "explore" && len(p.Scope) > 0 {
			initial = p.Scope
			break
		}
	}
	must(checkPlannedCommit(job.base, h.sha, plans, initial))
	for {
		cmd := exec.Command(self(), "land", "--json")
		cmd.Env = append(os.Environ(), "KEMPT_LAND_HEAD="+h.sha, "KEMPT_LAND_BRANCH="+job.branch, "KEMPT_LAND_TARGET="+target, "KEMPT_LAND_ID="+job.selected.ID)
		cmd.Stderr = os.Stderr
		report, err := cmd.Output()
		if err == nil {
			_, err = os.Stdout.Write(report)
			must(err)
			break
		}
		parsed, _ := parseJSON(string(report))
		failure, ok := parsed.(*Obj)
		if repairArgs == nil || job.repair != nil || !ok || !workerCheck(failure) || str(failure, "branch") != job.branch || str(failure, "head") != h.sha || str(failure, "onto") != target {
			_, _ = os.Stdout.Write(report)
			must(err)
		}
		_, _ = os.Stderr.Write(report)
		job.repair = &workerRepair{h.sha, tip(r.common, target), json.RawMessage(stringify(failure, ""))}
		h = job.correct(repairArgs, timeout, plans, initial)
	}
	records, err := readPlans(r.common, time.Now().UnixMilli())
	must(err)
	if !slices.ContainsFunc(records, func(p editPlan) bool {
		return p.Role == "completed" && p.ID == job.selected.ID && p.Request == job.choices[*job.selected.Index].targets[0].Request && p.Task == job.selected.Task && p.Branch == target && isAncestor(r.common, p.Revision, tip(r.common, target))
	}) {
		die("could not confirm task completion on " + target)
	}
	complete = true
}

// Hold the worktree lock only during the correction. Other worktrees
// can land while the program studies the failure.
func (job *workerJob) correct(args []string, timeout time.Duration, plans, initial []editPlan) head {
	r := job.repo
	lock, _, ok := landingHere(r.gitDir)
	if !ok || lock == nil {
		die("the worktree is busy")
	}
	defer unlockLanding(lock)
	original := job.repair.Head
	if cleanWorkerHead(r) != (head{original, job.branch}) || !isOid(job.repair.Accepted) || !sameRepairPlan(r.common, r.top, job.branch, plans) || qread(job.branch) != nil {
		die("the rejected task changed before repair")
	}
	supervise(r, job.branch, args, timeout, job, false)
	h := cleanWorkerHead(r)
	for i := range plans {
		plans[i].Worker = job.pid
	}
	if h.branch != job.branch || !sameRepairPlan(r.common, r.top, job.branch, plans) {
		die("the assignment or worktree changed during repair")
	}
	if parents, ok := TryGit("show", "-s", "--format=%P", h.sha); !ok || parents != original {
		die("expected one fix on the rejected commit")
	}
	// Keep any test or supporting file added through --extend unchanged.
	if !slices.ContainsFunc(initial, func(p editPlan) bool { return p.File != "" }) {
		die("the repair needs a confirmed scope")
	}
	must(checkPlannedCommit(original, h.sha, initial, nil))
	must(checkPlannedCommit(job.base, h.sha, plans, initial))
	return job.combineRepair(h)
}

// Keep the rejected commit and fix reachable together. Only the corrected
// tree should enter the queue. The worker branch moves only if Git can
// save both attempts and its tip still matches the verified fix.
func (job *workerJob) combineRepair(fixed head) head {
	r := job.repo
	meta := strings.SplitN(Git("show", "-s", "--format=%an%x00%ae%x00%aI%x00%B", job.repair.Head), "\x00", 4)
	if len(meta) != 4 || fixed.branch == mainBranch(r.common) || cleanWorkerHead(r) != fixed {
		die("the branch changed before recording the repair")
	}
	tree := Git("rev-parse", fixed.sha+"^{tree}")
	env := append(os.Environ(), "GIT_AUTHOR_NAME="+meta[0], "GIT_AUTHOR_EMAIL="+meta[1], "GIT_AUTHOR_DATE="+meta[2])
	combined, err := gitIn("", []string{"commit-tree", tree, "-p", job.base, "-m", meta[3]}, env)
	must(err)
	if !isOid(combined) {
		die("could not record the corrected task")
	}
	cmd := exec.Command(gitBin(), "update-ref", "--no-deref", "--stdin", "-m", "kempt: keep both attempts and submit the corrected task")
	cmd.Stdin = strings.NewReader("create refs/kempt/repairs/" + fixed.sha + " " + fixed.sha + "\nupdate refs/heads/" + fixed.branch + " " + combined + " " + fixed.sha + "\n")
	cmd.Stderr = os.Stderr
	must(cmd.Run())
	h := head{combined, fixed.branch}
	if cleanWorkerHead(r) != h {
		die("the worker branch changed after recording the repair")
	}
	return h
}

const sharedTestFailure = "a test failed with these changes together"

// A single check run can report several independent failures. Send only
// the tests attributed exclusively to this exact submission.
func workerCheck(e *Obj) bool {
	if repairableCheck(e) {
		return true
	}
	steps, _ := e.vals["steps"].([]J)
	if str(e, "status") != "refused" || len(steps) != 1 || !isOid(str(e, "head")) {
		return false
	}
	step, ok := steps[0].(*Obj)
	if !ok || str(step, "step") != "checks" || step.vals["ok"] != false || str(step, "why") != sharedTestFailure {
		return false
	}
	links, _ := step.vals["related"].([]J)
	if len(links) == 0 {
		return false
	}
	var failures []string
	for _, raw := range links {
		link, ok := raw.(*Obj)
		if !ok || str(link, "test") == "" {
			return false
		}
		changes, _ := link.vals["changes"].([]J)
		if len(changes) != 1 {
			return false
		}
		change, ok := changes[0].(*Obj)
		if !ok || str(change, "branch") != str(e, "branch") || str(change, "head") != str(e, "head") {
			return false
		}
		failures = append(failures, str(link, "test"))
	}
	e.Set("details", links)
	step.Set("output", strings.Join(failures, "\n"))
	return true
}

// A restored task starts with staged changes. Require exactly the tree
// Kempt staged, no unstaged changes, and no new files before redelivery.
func (job *workerJob) unchangedCheckpoint() bool {
	r := job.repo
	saved := job.selected.Checkpoint
	want := head{job.base, job.branch}
	if !isOid(saved) || !isOid(job.base) || !isCheckpoint(r.common, saved) || headOf(r.gitDir, r.common) != want {
		return false
	}
	git := func(args ...string) (string, bool) {
		return TryGit(append([]string{"--no-optional-locks", "-C", r.top}, args...)...)
	}
	tree, ok := git("merge-tree", "--write-tree", "--no-messages", job.base, saved)
	if !ok || !isOid(tree) {
		return false
	}
	if index, ok := git("write-tree"); !ok || index != tree {
		return false
	}
	if _, ok := git("diff", "--quiet", "--no-ext-diff", "--ignore-submodules=none", "--"); !ok {
		return false
	}
	other, ok := git("ls-files", "-z", "--others", "--exclude-standard", "--")
	return ok && other == "" && headOf(r.gitDir, r.common) == want
}

// A spare worker can finish a stopped checkpoint in its original
// worktree. Never copy or discard uncommitted edits in another slot.
func recoverCheckpoint(r *repoInfo, choices []editRequest, plans []editPlan) (planResult, error) {
	var result planResult
	var err error
	seen := map[string]bool{}
	for _, p := range plans {
		if p.Checkpoint == "" || !isOid(p.RetryBase) || seen[p.ID] || p.Supervisor <= 1 || p.Worker <= 1 {
			continue
		}
		seen[p.ID] = true
		if alive(p.Supervisor) {
			if p.ExitCode == 1 {
				result.Status = "exiting"
			}
			continue
		}
		if alive(p.Worker) || alive(-p.Worker) || qread(p.Branch) != nil {
			continue
		}
		if !slices.ContainsFunc(choices, func(c editRequest) bool {
			return c.targets[0].ID == p.ID && c.targets[0].Request == p.Request && c.task == p.Task
		}) {
			continue
		}
		old := repoOf(p.Top)
		target := mainBranch(r.common)
		if old == nil || old.common != r.common || old.top != p.Top || old.gitDir == old.common || p.Branch == target || !isAncestor(r.common, p.RetryBase, tip(r.common, target)) {
			continue
		}
		lock, _, ok := landingHere(old.gitDir)
		if !ok || lock == nil {
			continue
		}
		job := workerJob{repo: old, branch: p.Branch, base: p.RetryBase, selected: planResult{Checkpoint: p.Checkpoint}}
		if job.unchangedCheckpoint() {
			err = updatePlans(r.common, func(all []editPlan, now int64) ([]editPlan, bool) {
				var before, current []editPlan
				for _, q := range plans {
					if q.ID == p.ID {
						before = append(before, q)
					}
				}
				for _, q := range all {
					if q.ID == p.ID {
						current = append(current, q)
					}
				}
				if !sameAssignment(current, before) || qread(p.Branch) != nil {
					return all, false
				}
				result = resumeWorker(r.common, all, p, choices, now)
				return all, result.Status == "reserved"
			})
		}
		unlockLanding(lock)
		if err != nil || result.Status == "reserved" {
			return result, err
		}
	}
	return result, nil
}

// Save both versions before one opt-in retry. A private index lets us
// include newly created files without changing the worker's staging area.
func (job *workerJob) saveEdits(pid int) string {
	r := job.repo
	want := head{job.base, job.branch}
	if job.base == "" || headOf(r.gitDir, r.common) != want {
		return ""
	}
	lock, _, ok := landingHere(r.gitDir)
	if !ok || lock == nil {
		return ""
	}
	defer unlockLanding(lock)
	plans, err := repairPlans(r.common, r.top, job.branch)
	if err != nil || !job.owns(plans, pid) {
		return ""
	}
	status, ok := TryGit("--no-optional-locks", "-C", r.top, "status", "--porcelain", "--no-renames", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if !ok || status == "" {
		return ""
	}
	var files []string
	for _, line := range names(status) {
		if len(line) < 4 || !slices.ContainsFunc(plans, func(p editPlan) bool { return p.File == line[3:] }) {
			return ""
		}
		files = append(files, line[3:])
	}
	staged, ok := TryGit("write-tree")
	if !ok || !isOid(staged) {
		return ""
	}
	dir, err := os.MkdirTemp(r.gitDir, "kempt-draft-")
	if err != nil {
		return ""
	}
	defer os.Remove(dir)
	index := filepath.Join(dir, "index")
	defer os.Remove(index)
	env := append(os.Environ(), "GIT_INDEX_FILE="+index)
	scratch := func(args ...string) (string, error) { return gitIn(r.top, args, env) }
	if _, err = scratch("read-tree", job.base); err != nil {
		return ""
	}
	if _, err = scratch(append([]string{"--literal-pathspecs", "add", "-A", "--"}, files...)...); err != nil {
		return ""
	}
	working, err := scratch("write-tree")
	if err != nil || !isOid(working) {
		return ""
	}
	base := Git("rev-parse", job.base+"^{tree}")
	for _, tree := range []string{staged, working} {
		if tree != base && checkPlannedCommit(job.base, tree, plans, nil) != nil {
			return ""
		}
	}
	if headOf(r.gitDir, r.common) != want || !sameRepairPlan(r.common, r.top, job.branch, plans) || qread(job.branch) != nil || Git("write-tree") != staged {
		return ""
	}
	if _, err = scratch("diff", "--quiet", "--ignore-submodules=none", "--"); err != nil {
		return ""
	}
	if others, err := scratch("ls-files", "--others", "--exclude-standard", "-z"); err != nil || others != "" {
		return ""
	}
	parent, ok := TryGit("commit-tree", staged, "-p", job.base, "-m", "Kempt: staged edits before retry")
	if !ok || !isOid(parent) {
		return ""
	}
	saved, ok := TryGit("commit-tree", working, "-p", parent, "-m", "Kempt: working files before retry")
	if !ok || !isOid(saved) {
		return ""
	}
	// Concurrent workers with no staged edits can share the same parent.
	for _, id := range []string{parent, saved} {
		if _, ok := TryGit("update-ref", "--no-deref", checkpointPrefix+id, id, ""); !ok && !isCheckpoint(r.common, id) {
			return ""
		}
	}
	return saved
}
