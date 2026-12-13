package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Only an isolated check failure belongs to the worker. A missing
// provider or a check that also fails on main needs a different response.
func repairableCheck(e *Obj) bool {
	steps, _ := e.vals["steps"].([]J)
	if str(e, "status") != "refused" || len(steps) != 1 || batchNeeds(e) != "" {
		return false
	}
	step, ok := steps[0].(*Obj)
	return ok && str(step, "step") == "checks" && step.vals["ok"] == false && str(step, "why") == "" && str(step, "output") != ""
}

// The first batch has released its locks. Keep the successful receipts
// and check all proposed fixes together against the current main.
func repairBatch(common, main string, requests []*Obj, program string) {
	// Give all repair workers the same reference, including the changes
	// that just passed together. Their own worktrees can predate those.
	accepted := tip(common, main)
	var branches []string
	heads := map[string]string{}
	assignments := map[string][]editPlan{}
	positions := map[string]int{}
	for i, e := range requests {
		if !repairableCheck(e) {
			continue
		}
		plans, err := repairPlans(common, str(e, "top"), str(e, "branch"))
		if err != nil {
			e.Set("repairError", err.Error())
			continue
		}
		head, err := repairTask(common, program, accepted, e, plans)
		if err != nil {
			e.Set("repairError", err.Error())
			continue
		}
		branch := str(e, "branch")
		positions[branch] = i
		branches = append(branches, branch)
		heads[branch] = head
		assignments[branch] = plans
	}
	if len(branches) == 0 {
		return
	}
	for _, result := range submitBatch(common, main, branches, namedBatch{heads: heads, repairs: assignments}) {
		i := positions[str(result, "branch")]
		result.Set("repair", requests[i])
		requests[i] = result
	}
}

func repairPlans(common, top, branch string) ([]editPlan, error) {
	plans, err := activePlans(common, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(plans, func(p editPlan) bool { return p.Top != top || p.Branch != branch }), nil
}

// A hook may refresh the timestamps while the repair runs. It cannot
// change the task, the owner, the planned files or the agreed interfaces.
func sameRepairPlan(common, top, branch string, expected []editPlan) bool {
	current, err := repairPlans(common, top, branch)
	return err == nil && sameAssignment(current, expected)
}
func sameAssignment(current, expected []editPlan) bool {
	return len(expected) > 0 && slices.EqualFunc(expected, current, func(a, b editPlan) bool {
		return a.Top == b.Top && a.Branch == b.Branch && a.RetryBase == b.RetryBase && a.Checkpoint == b.Checkpoint && a.Test == b.Test && a.After == b.After && a.ID == b.ID && a.Request == b.Request && a.Task == b.Task && a.Worker == b.Worker && a.Supervisor == b.Supervisor && a.File == b.File && a.Part == b.Part && a.Role == b.Role && a.Interface == b.Interface && a.Contract == b.Contract
	})
}

func repairTask(common, program, accepted string, failure *Obj, plans []editPlan) (string, error) {
	top, branch, original := str(failure, "top"), str(failure, "branch"), str(failure, "head")
	r := repoOf(top)
	if r == nil || r.common != common || r.top != top {
		return "", fmt.Errorf("worktree moved")
	}
	lock, _, ok := landingHere(r.gitDir)
	if !ok || lock == nil {
		return "", fmt.Errorf("worktree busy")
	}
	defer unlockLanding(lock)
	ready := func(id string) bool {
		h := headOf(r.gitDir, common)
		if h.branch != branch || h.sha != id || qread(branch) != nil {
			return false
		}
		status, ok := TryGit("-C", top, "status", "--porcelain", "--untracked-files=normal")
		return ok && status == ""
	}
	if !ready(original) {
		return "", fmt.Errorf("branch or working files changed")
	}
	if len(plans) == 0 {
		return "", fmt.Errorf("no active plan")
	}
	for _, p := range plans {
		if p.ID == "" || p.ID != plans[0].ID || p.At > int64(num(failure, "at")) || p.Worker > 1 && alive(p.Worker) || p.Supervisor > 1 && alive(p.Supervisor) {
			return "", fmt.Errorf("task is active, changed or has no ID")
		}
	}
	data, err := json.Marshal(plans)
	if err != nil {
		return "", err
	}
	cmd := exec.Command(program)
	cmd.Dir = top
	cmd.Stdin = strings.NewReader(stringify(obj("failure", failure, "plans", rawJSON(data), "accepted", accepted), ""))
	cmd.Stderr = os.Stderr
	var output strings.Builder
	cmd.Stdout = &output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	gate()
	if err := cmd.Start(); err != nil {
		return "", err
	}
	checkStarted(cmd)
	err = cmd.Wait()
	checkEnded(cmd)
	gate()
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(output.String())
	if !isOid(id) || !ready(id) || syscall.Kill(-cmd.Process.Pid, 0) != syscall.ESRCH {
		return "", fmt.Errorf("expected a clean branch at the returned commit")
	}
	if parents, ok := TryGit("show", "-s", "--format=%P", id); !ok || parents != original {
		return "", fmt.Errorf("expected one commit on the submitted head")
	}
	return id, checkPlannedCommit(original, id, plans, nil)
}

// A retry can touch only part of the assignment. A new task must
// contribute to its stated scope, even if it also added tests.
func checkPlannedCommit(original, id string, plans, initial []editPlan) error {
	files, ok := TryGit("diff", "--name-only", "--no-renames", "-z", original, id, "--")
	if !ok || files == "" {
		return fmt.Errorf("no changed files")
	}
	changed := names(files)
	for _, file := range changed {
		owns := func(part string) bool {
			return slices.ContainsFunc(plans, func(p editPlan) bool {
				return p.File == file && (p.Part == "" || p.Part == part || strings.HasPrefix(part, p.Part+"."))
			})
		}
		if owns("") && !slices.ContainsFunc(initial, func(p editPlan) bool { return p.File == file && p.Part != "" }) {
			continue
		}
		if strings.ContainsAny(file, "\r\n") {
			return fmt.Errorf("cannot verify functions in %q", file)
		}
		blobs := show("", []string{original + ":" + file, id + ":" + file})
		if !blobs[0].ok || !blobs[1].ok {
			return fmt.Errorf("cannot verify functions in %s", file)
		}
		parts := changedPieces(file, blobs[0].out, true, blobs[1].out, true)
		if len(parts) == 0 || slices.ContainsFunc(parts, func(part string) bool { return !owns(part) }) {
			return fmt.Errorf("change outside the plan in %s", file)
		}
		for _, p := range initial {
			if p.File == file && p.Part != "" && !slices.ContainsFunc(parts, func(part string) bool { return part == p.Part || strings.HasPrefix(part, p.Part+".") }) {
				return fmt.Errorf("no change to assigned function %s#%s", file, p.Part)
			}
		}
	}
	for _, p := range initial {
		if p.File != "" && !slices.Contains(changed, p.File) {
			return fmt.Errorf("no change to assigned file %s", p.File)
		}
	}
	return nil
}
