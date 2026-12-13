package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const planLifetime = 30 * time.Minute
const planLockLimit = 15 * time.Second
const editLifetime = 2 * time.Minute

// A worktree owns a task. A missing part means the whole file.
// Explicit plans expire after 30 minutes. The hook also covers the gap
// between checking for other editors and an editor's first write.
type editPlan struct {
	Evidence    *taskEvidence `json:"evidence,omitempty"`
	canRestore  bool
	RetryBase   string      `json:"retryBase,omitempty"`
	Checkpoint  string      `json:"checkpoint,omitempty"`
	Scope       []editPlan  `json:"scope,omitempty"`
	Hints       []string    `json:"hints,omitempty"`
	ExitCode    int         `json:"exitCode,omitempty"`
	SourceParts []string    `json:"sourceParts,omitempty"`
	Test        string      `json:"test,omitempty"`
	After       string      `json:"after,omitempty"`
	Supervisor  int         `json:"supervisor,omitempty"`
	Worker      int         `json:"worker,omitempty"`
	Request     string      `json:"request,omitempty"`
	ID          string      `json:"id,omitempty"`
	Branch      string      `json:"branch"`
	Top         string      `json:"worktree"`
	Task        string      `json:"task,omitempty"`
	File        string      `json:"file,omitempty"`
	Part        string      `json:"part,omitempty"`
	Role        string      `json:"role,omitempty"`
	Interface   string      `json:"interface,omitempty"`
	Contract    string      `json:"contract,omitempty"`
	At          int64       `json:"at"`
	Until       int64       `json:"until"`
	EditedAt    int64       `json:"editedAt,omitempty"`
	WaitingFor  []planOwner `json:"waitingFor,omitempty"`
	Revision    string      `json:"revision,omitempty"`
	Sources     []string    `json:"sources,omitempty"`
}

type planOwner struct {
	Branch    string `json:"branch"`
	File      string `json:"file,omitempty"`
	Part      string `json:"part,omitempty"`
	Interface string `json:"interface,omitempty"`
}

// Follow only reservations that still exist. Releasing a file breaks
// the chain even if its owner keeps working on a different part.
func planCycle(start string, plans []editPlan) []string {
	waits := map[string][]planOwner{}
	for _, p := range plans {
		if len(p.WaitingFor) > 0 {
			waits[p.Branch] = p.WaitingFor
		}
	}
	seen := map[string]bool{}
	var path []string
	var visit func(string) bool
	visit = func(name string) bool {
		if seen[name] {
			return name == start
		}
		seen[name] = true
		path = append(path, name)
		for _, owner := range waits[name] {
			if visit(owner.Branch) {
				return true
			}
		}
		path = path[:len(path)-1]
		return false
	}
	if visit(start) {
		return append(path, start)
	}
	return nil
}

func (p editPlan) overlaps(q editPlan) bool {
	return p.File != "" && p.File == q.File && (p.Part == "" || q.Part == "" || p.Part == q.Part || strings.HasPrefix(p.Part, q.Part+".") || strings.HasPrefix(q.Part, p.Part+"."))
}

type editRequest struct {
	task    string
	targets []editPlan
}

type queueIssue struct {
	ExitCode int    `json:"exitCode,omitempty"`
	Reason   string `json:"reason"`
	Requires string `json:"requires,omitempty"`
}

type planResult struct {
	candidates []editPlan
	Checkpoint string                `json:"checkpoint,omitempty"`
	Scope      []editPlan            `json:"scope,omitempty"`
	Hints      []string              `json:"hints,omitempty"`
	Issues     map[string]queueIssue `json:"issues,omitempty"`
	After      map[string]string     `json:"after,omitempty"`
	Resumed    []editPlan            `json:"resumed,omitempty"`
	ID         string                `json:"id,omitempty"`
	Index      *int                  `json:"index,omitempty"`
	Task       string                `json:"task,omitempty"`
	Blocked    map[string]int        `json:"blocked,omitempty"`
	Status     string                `json:"status"`
	Branch     string                `json:"branch"`
	Owners     []editPlan            `json:"owners,omitempty"`
	Providers  []editPlan            `json:"providers,omitempty"`
	Missing    []string              `json:"missing,omitempty"`
	Cycle      []string              `json:"cycle,omitempty"`
	Yielded    bool                  `json:"yielded,omitempty"`
	Retry      []string              `json:"retry,omitempty"`
	agreements []editPlan
}

// A consumer can adopt a published contract or ask for an exact match.
// Pin the result until the consumer releases it, even if the provider
// finishes first. A retry never drops a previous plan on failure.
func agreePlans(common, branch, top string, plans, wanted []editPlan) planResult {
	res := planResult{Status: "reserved", Branch: branch}
	for _, p := range plans {
		if p.Top == top && p.Branch == branch {
			continue
		}
		if slices.ContainsFunc(wanted, p.overlaps) {
			res.Status = "busy"
			res.Owners = append(res.Owners, p)
		}
	}
	if res.Status == "busy" {
		return res
	}
	for _, q := range wanted {
		if q.After != "" {
			i := slices.IndexFunc(plans, func(p editPlan) bool { return p.Role == "completed" && p.ID == q.After })
			if i < 0 || !isOid(plans[i].Revision) || plans[i].Branch != findMain(common) {
				res.Status = "waiting"
				res.Missing = append(res.Missing, q.After)
				continue
			}
			if res.After == nil {
				res.After = map[string]string{}
			}
			res.After[q.After] = plans[i].Revision
			continue
		}
		if q.Interface == "" {
			continue
		}
		found := false
		for _, p := range plans {
			if p.Interface != q.Interface || p.Top == top && p.Branch == branch {
				continue
			}
			if p.Role == "landed" {
				// An active replacement owns the decision, even before it
				// publishes a value. Never offer callers both versions.
				if q.Role != "needs" || slices.ContainsFunc(plans, func(x editPlan) bool {
					return x.Interface == p.Interface && x.Role == "provides" || x.Role == "deferred" && slices.ContainsFunc(x.Scope, func(target editPlan) bool {
						return target.Role == "provides" && target.Interface == p.Interface
					})
				}) {
					continue
				}
				p.Role = "provides"
			}
			if q.Role == "provides" && p.Role == "provides" {
				res.Status = "busy"
				res.Owners = []editPlan{p}
				return res
			}
			if q.Role == "needs" && p.Role == "provides" && p.ExitCode != 0 {
				res.Status = "failed"
				res.Owners = []editPlan{p}
				return res
			}
			if q.Role == "needs" && (p.Role != "provides" || p.Contract == "") {
				continue
			}
			if (q.Contract != "" || q.Role == "provides") && p.Contract != q.Contract {
				res.Status = "mismatch"
				res.Owners = []editPlan{p}
				return res
			}
			if q.Role == "needs" {
				found = true
				res.Providers = append(res.Providers, p)
			}
		}
		if q.Role == "needs" && !found {
			res.Status = "waiting"
			res.Missing = append(res.Missing, q.Interface)
		}
	}
	// A completion receipt can outlive a change to the main branch.
	// Never start dependent work if its prerequisite is no longer there.
	if res.Status == "reserved" && len(res.After) > 0 {
		head := tip(common, findMain(common))
		for id, revision := range res.After {
			if ok, err := ancestorResult(common, revision, head); err != nil || !ok {
				res.Status = "waiting"
				res.Missing = append(res.Missing, id)
			}
		}
		slices.Sort(res.Missing)
	}
	return res
}

func plansFile(common string) string { return filepath.Join(common, "kempt-plans.json") }

func activePlans(common string, now int64) ([]editPlan, error) {
	plans, err := readPlans(common, now)
	return slices.DeleteFunc(plans, func(p editPlan) bool { return p.Role == "completed" || p.Role == "deferred" }), err
}

func sameSourcePart(file, part string, versions []res) bool {
	before, after := versions[0], versions[1]
	a, b := namedPieces(file, before.out, before.ok), namedPieces(file, after.out, after.ok)
	if a == nil || b == nil || a.m[part] == "" || b.m[part] == "" {
		return false
	}
	source := editPlan{File: file, Part: part}
	for _, name := range changedPieces(file, before.out, true, after.out, true) {
		if strings.HasPrefix(name, "\"") || strings.HasPrefix(name, "<") || source.overlaps(editPlan{File: file, Part: name}) {
			return false
		}
	}
	return true
}

func readPlans(common string, now int64) ([]editPlan, error) {
	data, err := os.ReadFile(plansFile(common))
	if os.IsNotExist(err) {
		return []editPlan{}, nil
	}
	if err != nil {
		return nil, err
	}
	var plans []editPlan
	if err = json.Unmarshal(data, &plans); err != nil {
		return nil, err
	}
	// A long task still owns its files. Its supervisor bridges the gap
	// between a failed process exiting and its replacement starting.
	plans = slices.DeleteFunc(plans, func(p editPlan) bool {
		return p.Checkpoint == "" && p.Until <= now && !(p.Worker > 1 && alive(p.Worker) || p.Supervisor > 1 && alive(p.Supervisor))
	})
	// Whole-file handoffs expire on any edit. A named handoff may
	// survive edits to other functions in the same file.
	if slices.ContainsFunc(plans, func(p editPlan) bool { return p.Role == "landed" }) {
		main := findMain(common)
		head := tip(common, main)
		diffs := map[string]map[string]bool{}
		pieces := map[string][]res{}
		plans = slices.DeleteFunc(plans, func(p editPlan) bool {
			if p.Role != "landed" {
				return false
			}
			if p.Branch != main || !isOid(head) || !isOid(p.Revision) || len(p.Sources) == 0 {
				return true
			}
			if p.Revision == head {
				return false
			}
			changed, seen := diffs[p.Revision]
			if !seen {
				names, ok := TryGit("--git-dir", common, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", p.Revision, head, "--")
				if ok {
					changed = map[string]bool{}
					for _, file := range strings.Split(names, "\x00") {
						changed[file] = true
					}
				}
				diffs[p.Revision] = changed
			}
			if changed == nil {
				return true
			}
			for i, file := range p.Sources {
				if !changed[file] {
					continue
				}
				if i >= len(p.SourceParts) || p.SourceParts[i] == "" || strings.ContainsAny(file, "\r\n") {
					return true
				}
				key := p.Revision + ":" + file
				if pieces[key] == nil {
					pieces[key] = show(common, []string{key, head + ":" + file})
				}
				if !sameSourcePart(file, p.SourceParts[i], pieces[key]) {
					return true
				}
			}
			return false
		})
		for i := range plans {
			if plans[i].Role == "landed" {
				plans[i].Revision = head
			}
		}
	}
	if slices.ContainsFunc(plans, func(p editPlan) bool { return len(p.WaitingFor) > 0 }) {
		active := map[planOwner]bool{}
		for _, p := range plans {
			if p.Role != "needs" && p.Role != "landed" {
				active[planOwner{p.Branch, p.File, p.Part, p.Interface}] = true
			}
		}
		for i := range plans {
			plans[i].WaitingFor = slices.DeleteFunc(plans[i].WaitingFor, func(p planOwner) bool { return !active[p] })
		}
	}
	return plans, nil
}

// Multiple failures can name functions in a shared file. Test the other
// changes together first. A match only changes the order of diagnosis.
func plannedSplit(plans []editPlan, entries []*Obj, output string) ([]*Obj, int) {
	if len(plans) == 0 || len(entries) < 4 || output == "" {
		return nil, 0
	}
	mentioned := map[string]bool{}
	for _, word := range jsre(`[A-Za-z_$][\w$]{2,}`).FindAllString(output, -1) {
		mentioned[word] = true
	}
	owners := map[string]*Obj{}
	for _, e := range entries {
		owners[str(e, "branch")] = e
	}
	matches := map[*Obj]bool{}
	for _, p := range plans {
		e := owners[p.Branch]
		if e != nil && p.Top == str(e, "top") && mentioned[p.Part] && p.At <= int64(num(e, "at")) {
			matches[e] = true
		}
	}
	if len(matches) < 2 || len(matches) > len(entries)/2 {
		return nil, 0
	}
	var rest, named []*Obj
	for _, e := range entries {
		if matches[e] {
			named = append(named, e)
		} else {
			rest = append(rest, e)
		}
	}
	return append(rest, named...), len(rest)
}

type planAction int

const (
	replacePlan planAction = iota
	nextPlan
	extendPlan
	scopePlan
	resumePlan
	hookPlan
)

func reserveEdits(r *repoInfo, branch, task string, wanted []editPlan) (planResult, error) {
	action := replacePlan
	if task == "" && len(wanted) > 0 {
		action = hookPlan
	}
	return choosePlan(r, branch, []editRequest{{task, wanted}}, action)
}

// Only a direct worker can take over the same job in the same worktree.
// A stopped or slow process still owns its work. Check the old agreements
// before giving a replacement permission to continue.
func resumeWorker(common string, plans []editPlan, prior editPlan, choices []editRequest, now int64) planResult {
	assigned := planResult{Branch: prior.Branch, Status: "assigned", Task: prior.Task, ID: prior.ID}
	launching := prior.Worker == os.Getpid() && prior.Supervisor == os.Getpid()
	if prior.ID == "" || prior.Worker <= 1 || !launching && syscall.Kill(prior.Worker, 0) != syscall.ESRCH {
		return assigned
	}
	i := slices.IndexFunc(choices, func(c editRequest) bool {
		if len(c.targets) == 0 {
			return false
		}
		job := c.targets[0]
		if prior.Supervisor > 1 && prior.Supervisor != job.Supervisor && alive(prior.Supervisor) {
			return false
		}
		return job.Worker > 1 && job.ID == prior.ID && c.task == prior.Task && job.Request == prior.Request
	})
	if i < 0 {
		return assigned
	}
	var needs []editPlan
	for _, p := range plans {
		if p.ID != prior.ID {
			continue
		}
		if p.Top != prior.Top || p.Branch != prior.Branch || p.Worker != prior.Worker {
			return assigned
		}
		if p.Role == "needs" || p.Role == "after" {
			needs = append(needs, p)
		}
	}
	result := agreePlans(common, prior.Branch, prior.Top, plans, needs)
	result.ID, result.Task = prior.ID, prior.Task
	result.Checkpoint = prior.Checkpoint
	result.Hints = prior.Hints
	result.Scope = prior.Scope
	if result.Status != "reserved" {
		return result
	}
	result.Index = &i
	for j, p := range plans {
		if p.ID != prior.ID {
			continue
		}
		plans[j].ExitCode = 0
		plans[j].Worker = choices[i].targets[0].Worker
		plans[j].Supervisor = choices[i].targets[0].Supervisor
		plans[j].At, plans[j].Until = now, now+planLifetime.Milliseconds()
		result.Resumed = append(result.Resumed, plans[j])
	}
	return result
}

// Workers can discover prerequisites after the original plan was saved.
// Keep the original requests intact for retries and verification.
func scheduledQueue(choices []editRequest, plans []editPlan, mine func(editPlan) bool) ([]editRequest, map[string]editPlan, map[string]editPlan) {
	claimed := map[string]editPlan{}
	deferred := map[string]editPlan{}
	for _, p := range plans {
		if p.Role == "deferred" {
			deferred[p.ID] = p
		} else if p.ID != "" && (mine == nil || !mine(p)) {
			claimed[p.ID] = p
		}
	}
	if len(deferred) > 0 {
		choices = slices.Clone(choices)
		for i, c := range choices {
			if len(c.targets) == 0 {
				continue
			}
			first := c.targets[0]
			if p, ok := deferred[first.ID]; ok && p.Task == c.task && p.Request == first.Request {
				targets := append(slices.Clone(c.targets), p.Scope...)
				if p.Checkpoint != "" {
					targets = slices.Clone(p.Scope)
					targets[0].ID, targets[0].Request = first.ID, first.Request
					targets[0].Worker, targets[0].Supervisor = first.Worker, first.Supervisor
					targets[0].Checkpoint = p.Checkpoint
					targets[0].canRestore = first.canRestore
				} else {
					targets[0].Scope = p.Scope
				}
				choices[i].targets = targets
			}
		}
	}
	return choices, deferred, claimed
}

// Look only at unclaimed work. An active provider can publish at any
// time, and a finished job must not reintroduce its old dependencies.
func queueDependencies(choices []editRequest, claimed map[string]editPlan, plans []editPlan) (map[string]string, map[string]queueIssue) {
	jobs := map[string]editRequest{}
	pending := map[string]string{}
	issues := map[string]queueIssue{}
	for _, p := range plans {
		if p.Role == "deferred" {
			for _, target := range p.Scope {
				if target.Role == "provides" {
					pending[target.Interface] = p.ID
				}
			}
		}
		if p.ExitCode != 0 {
			issues[p.ID] = queueIssue{Reason: "failed", ExitCode: p.ExitCode}
			if p.Role == "provides" {
				pending[p.Interface] = p.ID
			}
		}
	}
	for _, c := range choices {
		if len(c.targets) == 0 || c.targets[0].ID == "" {
			continue
		}
		job := c.targets[0]
		id := job.ID
		if prior, ok := claimed[id]; ok {
			if prior.Task == c.task && prior.Request == job.Request {
				continue
			}
			issues[id] = queueIssue{Reason: "conflict"}
		}
		if prev, ok := jobs[id]; ok && (prev.task != c.task || prev.targets[0].Request != job.Request) {
			issues[id] = queueIssue{Reason: "conflict"}
		}
		jobs[id] = c
		for _, p := range c.targets {
			if p.Role == "provides" {
				pending[p.Interface] = id
			}
		}
	}
	// Follow one blocking edge per task, so a long loop takes linear
	// space and the caller can trace it without a repeated path per job.
	var path []string
	seen := map[string]int{}
	var visit func(string) bool
	visit = func(id string) bool {
		if i, ok := seen[id]; ok {
			if i >= 0 {
				for j := i; j < len(path); j++ {
					next := id
					if j+1 < len(path) {
						next = path[j+1]
					}
					issues[path[j]] = queueIssue{Reason: "cycle", Requires: next}
				}
			}
			return issues[id].Reason != ""
		}
		if issues[id].Reason != "" {
			return true
		}
		seen[id] = len(path)
		path = append(path, id)
		for _, p := range jobs[id].targets {
			dep := p.After
			if p.Role == "needs" {
				dep = pending[p.Interface]
			}
			if dep != "" && visit(dep) {
				if issues[id].Reason == "" {
					issues[id] = queueIssue{Reason: "dependent", Requires: dep}
				}
				break
			}
		}
		path = path[:len(path)-1]
		seen[id] = -1
		return issues[id].Reason != ""
	}
	for _, c := range choices {
		if len(c.targets) > 0 && c.targets[0].ID != "" {
			visit(c.targets[0].ID)
		}
	}
	return pending, issues
}

// Check the complete request before publishing any target. A worker
// that cannot extend a task keeps its old files and agreements.
func choosePlan(r *repoInfo, branch string, choices []editRequest, action planAction) (planResult, error) {
	return choosePlanWithin(r, branch, choices, action, planLockLimit)
}

func choosePlanWithin(r *repoInfo, branch string, choices []editRequest, action planAction, limit time.Duration) (planResult, error) {
	var result planResult
	var scopeHead head
	if action == scopePlan {
		scopeHead = cleanWorkerHead(r)
		if scopeHead.branch != branch {
			return planResult{Branch: branch, Status: "changed"}, nil
		}
	}
	err := updatePlansWithin(r.common, limit, func(plans []editPlan, now int64) ([]editPlan, bool) {
		mine := func(p editPlan) bool { return p.Top == r.top && p.Branch == branch }
		current := ""
		owner := -1
		for j, p := range plans {
			if mine(p) && p.Task != "" {
				current = p.Task
				owner = j
				break
			}
		}
		if retry := os.Getenv("KEMPT_RETRY_PID"); action == nextPlan && retry != "" {
			if owner < 0 || itoa(plans[owner].Worker) != retry || plans[owner].ID != os.Getenv("KEMPT_RETRY_ID") {
				result = planResult{Branch: branch, Status: "reassigned"}
				return plans, false
			}
		}
		if current != "" && action == nextPlan {
			if plans[owner].Checkpoint != "" {
				result = planResult{Branch: branch, Status: "assigned", ID: plans[owner].ID}
				return plans, false
			}
			result = resumeWorker(r.common, plans, plans[owner], choices, now)
			return plans, result.Status == "reserved"
		}
		if action == resumePlan && slices.ContainsFunc(plans, mine) {
			result = planResult{Branch: branch, Status: "assigned", Task: current}
			return plans, false
		}
		if action == scopePlan {
			if owner < 0 || plans[owner].Role != "explore" || plans[owner].ID != choices[0].task || plans[owner].Revision != scopeHead.sha || headOf(r.gitDir, r.common) != scopeHead || slices.ContainsFunc(plans, func(p editPlan) bool { return mine(p) && p.Role != "explore" }) {
				result = planResult{Branch: branch, Status: "changed"}
				return plans, false
			}
			action = extendPlan
			choices = []editRequest{{current, choices[0].targets}}
		}
		if current == "" && action == extendPlan {
			result = planResult{Branch: branch, Status: "unassigned"}
			return plans, false
		}
		blocked := map[string]int{}
		scheduled, deferred, claimed := scheduledQueue(choices, plans, mine)
		if action == nextPlan {
			choices = scheduled
		}
		// A pending change in this queue supersedes an older agreement.
		// Otherwise the first caller can pin yesterday's value and prevent
		// its own provider from publishing the replacement.
		var pending map[string]string
		var issues map[string]queueIssue
		var waiting map[string]string
		if action == nextPlan {
			pending, issues = queueDependencies(choices, claimed, plans)
			waiting = map[string]string{}
		}
		var order []int
		if action == nextPlan {
			order = explorationOrder(choices, plans)
		}
		for pos := range choices {
			i := pos
			if order != nil {
				i = order[pos]
			}
			choice := choices[i]
			id, request := "", ""
			worker, supervisor := 0, 0
			if len(choice.targets) > 0 {
				worker, supervisor = choice.targets[0].Worker, choice.targets[0].Supervisor
				id, request = choice.targets[0].ID, choice.targets[0].Request
			}
			if owner >= 0 && (action == extendPlan || action == hookPlan) {
				worker, supervisor = plans[owner].Worker, plans[owner].Supervisor
				id, request = plans[owner].ID, plans[owner].Request
			}
			if p, ok := deferred[id]; ok {
				if action != nextPlan || p.Task != choice.task || p.Request != request || p.Checkpoint != "" && !choice.targets[0].canRestore {
					result = planResult{Branch: branch, Status: "mismatch", ID: id}
					blocked["mismatch"]++
					continue
				}
			}
			if prior, ok := claimed[id]; ok {
				status := "busy"
				if prior.ExitCode != 0 {
					status = "failed"
				}
				if prior.Role == "completed" {
					status = "completed"
				}
				if prior.Role == "completed" && (prior.Task != choice.task || prior.Request != request) {
					status = "mismatch"
				}
				result = planResult{ID: id, Branch: branch, Status: status, Owners: []editPlan{prior}}
				blocked[status]++
				continue
			}
			if issue, ok := issues[id]; ok {
				blocked[issue.Reason]++
				continue
			}
			if len(pending) > 0 {
				if j := slices.IndexFunc(choice.targets, func(p editPlan) bool { return p.Role == "needs" && pending[p.Interface] != "" }); j >= 0 {
					if id != "" {
						waiting[id] = pending[choice.targets[j].Interface]
					}
					blocked["waiting"]++
					continue
				}
			}
			if action == extendPlan && choice.task != "" && choice.task != current {
				result = planResult{Branch: branch, Status: "assigned", Task: current}
				return plans, false
			}
			result = agreePlans(r.common, branch, r.top, plans, choice.targets)
			if action == extendPlan {
				result.Task = current
				if (result.Status == "busy" || result.Status == "waiting") && scopeHead.branch != "" {
					plans[owner] = editPlan{Role: "deferred", Task: current, ID: id, Request: request, Scope: choice.targets, At: now, Until: now + planLifetime.Milliseconds()}
					result.Status = "deferred"
					result.ID = id
					return plans, true
				}
				if result.Status != "reserved" && result.Status != "busy" {
					return plans, false
				}
				prior := plans[owner].WaitingFor
				plans[owner].WaitingFor = nil
				if result.Status == "busy" {
					for _, p := range result.Owners {
						plans[owner].WaitingFor = append(plans[owner].WaitingFor, planOwner{p.Branch, p.File, p.Part, p.Interface})
					}
					result.Cycle = planCycle(branch, plans)
					if len(result.Cycle) > 0 {
						result.Status = "cycle"
					}
					return plans, !slices.Equal(prior, plans[owner].WaitingFor)
				}
			}
			if result.Status != "reserved" {
				if action == nextPlan && id != "" && len(result.Owners) > 0 && result.Owners[0].ExitCode != 0 {
					result.Status = "dependent"
					issues[id] = queueIssue{Reason: "dependent", Requires: result.Owners[0].ID}
				}
				if action == nextPlan && id != "" && len(result.Missing) > 0 {
					waiting[id] = result.Missing[0]
				}
				blocked[result.Status]++
				continue
			}
			// A failed attempt may have seen only some of the providers.
			// Adopt their contracts together, only on a successful claim.
			if len(result.Providers) > 0 {
				choice.targets = slices.Clone(choice.targets)
				for j, q := range choice.targets {
					if q.Role == "needs" {
						for _, p := range result.Providers {
							if q.Interface == p.Interface {
								choice.targets[j].Contract = p.Contract
							}
						}
					}
				}
			}
			task := choice.task
			if scopeHead.branch != "" {
				plans[owner].Scope = choice.targets
				result.Scope = choice.targets
			}
			if action == nextPlan {
				result.Issues = issues
				if len(choice.targets) > 0 {
					result.Checkpoint = choice.targets[0].Checkpoint
					result.Hints = choice.targets[0].Hints
					result.Scope = choice.targets[0].Scope
				}
				result.Index = &i
			}
			if action == hookPlan || action == extendPlan {
				task = current
				for j, p := range plans {
					if !mine(p) || p.Task == "" {
						continue
					}
					if p.Interface != "" {
						// Only a new plan can replace an agreement. An extension can
						// publish a pending provider or repeat an existing agreement.
						for _, q := range choice.targets {
							if p.Interface == q.Interface && (q.Role != p.Role || p.Contract != "" && p.Contract != q.Contract) {
								result = planResult{Branch: branch, Status: "mismatch", Owners: []editPlan{p}}
								return plans, false
							}
						}
						if p.Contract != "" {
							result.agreements = append(result.agreements, p)
						}
					}
					plans[j].At, plans[j].Until = now, now+planLifetime.Milliseconds()
				}
			} else {
				plans = slices.DeleteFunc(plans, func(p editPlan) bool { return mine(p) || p.Role == "deferred" && p.ID == id })
			}
			result.Task = task
			result.ID = id
			lifetime := planLifetime
			if task == "" {
				lifetime = editLifetime
			}
			for _, q := range choice.targets {
				if q.Role == "explore" {
					q.Revision = headOf(r.gitDir, r.common).sha
				}
				q.Checkpoint = result.Checkpoint
				if owner >= 0 && (action == extendPlan || action == hookPlan) {
					q.Checkpoint = plans[owner].Checkpoint
					q.RetryBase = plans[owner].RetryBase
				}
				q.Worker, q.Supervisor = worker, supervisor
				q.ID, q.Request = id, request
				q.Branch, q.Top, q.Task = branch, r.top, task
				q.At, q.Until = now, now+lifetime.Milliseconds()
				if action == hookPlan {
					q.EditedAt = now
				}
				j := slices.IndexFunc(plans, func(p editPlan) bool {
					return mine(p) && p.File == q.File && p.Part == q.Part && p.Interface == q.Interface && p.After == q.After && p.Test == q.Test
				})
				if j < 0 {
					plans = append(plans, q)
				} else {
					q.WaitingFor = plans[j].WaitingFor
					q.EditedAt = max(q.EditedAt, plans[j].EditedAt)
					plans[j] = q
				}
			}
			return plans, true
		}
		if action == nextPlan {
			for id, dep := range waiting {
				issues[id] = queueIssue{Reason: "waiting", Requires: dep}
			}
			result = planResult{Branch: branch, Status: "unavailable", Blocked: blocked, Issues: issues}
			for _, p := range plans {
				if p.RetryBase != "" && p.Top != r.top && (p.ExitCode == 0 || p.ExitCode == 1) {
					result.candidates = append(result.candidates, p)
				}
			}
		}
		return plans, false
	})
	return result, err
}

// Only the owner may yield, and only before editing. A stopped process
// can leave no lock behind. No Git operations change the working files.
func yieldPlan(r *repoInfo, branch string, extra editRequest) (editRequest, error) {
	if slices.ContainsFunc(extra.targets, func(p editPlan) bool { return p.Interface != "" }) {
		return editRequest{}, nil
	}
	h := headOf(r.gitDir, r.common)
	main := findMain(r.common)
	if main == "" || branch == main || h.branch != branch || h.sha == "" || h.sha != tip(r.common, main) {
		return editRequest{}, nil
	}
	clean, ok := TryGit("-C", r.top, "status", "--porcelain", "--untracked-files=normal")
	if !ok || clean != "" {
		return editRequest{}, nil
	}
	var retry editRequest
	err := updatePlans(r.common, func(plans []editPlan, now int64) ([]editPlan, bool) {
		if len(planCycle(branch, plans)) == 0 || headOf(r.gitDir, r.common) != h {
			return plans, false
		}
		mine := func(p editPlan) bool { return p.Top == r.top && p.Branch == branch }
		var files []editPlan
		for _, p := range plans {
			if !mine(p) {
				continue
			}
			if p.EditedAt != 0 || p.File == "" || p.Task == "" || p.Task != extra.task {
				return plans, false
			}
			files = append(files, editPlan{Worker: p.Worker, Supervisor: p.Supervisor, ID: p.ID, Request: p.Request, File: p.File, Part: p.Part, Task: p.Task})
		}
		if len(files) == 0 {
			return plans, false
		}
		retry = editRequest{files[0].Task, append(files, extra.targets...)}
		return slices.DeleteFunc(plans, mine), true
	})
	return retry, err
}

func waitForEdits(r *repoInfo, branch string, choice editRequest, limit time.Duration) (planResult, error) {
	deadline := time.Now().Add(limit)
	action := extendPlan
	for {
		if headOf(r.gitDir, r.common).branch != branch {
			return planResult{Status: "branch changed", Yielded: action == resumePlan}, nil
		}
		result, err := choosePlanWithin(r, branch, []editRequest{choice}, action, time.Until(deadline))
		result.Yielded = action == resumePlan
		if action == extendPlan {
			choice.task = result.Task
		} else if result.Status == "busy" {
			result.Task = choice.task
			for _, p := range choice.targets {
				target := p.File
				if p.Part != "" {
					target += "#" + p.Part
				}
				result.Retry = append(result.Retry, target)
			}
		}
		if err != nil || time.Now().After(deadline) {
			return result, err
		}
		switch result.Status {
		case "cycle":
			retry, err := yieldPlan(r, branch, choice)
			if err != nil {
				return result, err
			}
			if retry.task != "" {
				action, choice = resumePlan, retry
			}
		case "busy", "waiting":
		default:
			return result, nil
		}
		time.Sleep(min(time.Until(deadline), 50*time.Millisecond))
	}
}

// A worker waiting for the next job owns nothing. Recheck the full list
// after a publication. Also revisit expired claims when nobody writes.
func waitNextPlan(r *repoInfo, branch string, choices []editRequest, limit time.Duration, recoverSaved bool) (planResult, error) {
	deadline := time.Now().Add(limit)
	path := plansFile(r.common)
	for {
		if headOf(r.gitDir, r.common).branch != branch {
			return planResult{Branch: branch, Status: "branch changed"}, nil
		}
		before, _ := os.Stat(path)
		result, err := choosePlanWithin(r, branch, choices, nextPlan, time.Until(deadline))
		if err != nil || result.Status != "unavailable" {
			return result, err
		}
		waiting := result.Blocked["waiting"]+result.Blocked["busy"] > 0
		if recoverSaved && len(result.candidates) > 0 {
			saved, err := recoverCheckpoint(r, choices, result.candidates)
			if err != nil || saved.Status == "reserved" {
				return saved, err
			}
			waiting = waiting || saved.Status == "exiting"
		}
		if !waiting || time.Until(deadline) <= 0 {
			return result, nil
		}
		// Writers publish by atomic rename. Compare against the snapshot
		// from before the attempt to avoid missing a concurrent release.
		next := min(500*time.Millisecond, time.Until(deadline))
		for until := time.Now().Add(next); time.Until(until) > 0; {
			time.Sleep(min(25*time.Millisecond, time.Until(until)))
			after, _ := os.Stat(path)
			if (before == nil) != (after == nil) || before != nil && !os.SameFile(before, after) {
				break
			}
		}
	}
}

func releaseLandedPlans(common string, landed []*Obj) error {
	if _, err := os.Stat(plansFile(common)); os.IsNotExist(err) || len(landed) == 0 {
		return nil
	} else if err != nil {
		return err
	}
	// Keep reservations made while the previous submission waited.
	return updatePlans(common, func(plans []editPlan, now int64) ([]editPlan, bool) {
		changed := false
		// Check the final tree once per batch. A declaration without a
		// file in the product cannot supply a later worker.
		var present map[string]bool
		var checked string
		for _, e := range landed {
			match := func(p editPlan) bool {
				return p.Role != "landed" && p.Top == str(e, "top") && p.Branch == str(e, "branch") && p.At < int64(num(e, "at"))
			}
			var files, parts []string
			var offers []editPlan
			var id, task, request string
			evidence := taskEvidence{Base: str(e, "onTopOf"), Commit: str(e, "landedAs")}
			for _, p := range plans {
				if !match(p) {
					continue
				}
				changed = true
				if p.ID != "" {
					id, task, request = p.ID, p.Task, p.Request
				}
				if p.Test != "" {
					evidence.Tests = append(evidence.Tests, p.Test)
				}
				if p.After != "" {
					evidence.After = append(evidence.After, p.After)
				}
				if p.File != "" {
					files = append(files, p.File)
					parts = append(parts, p.Part)
				}
				if p.Role == "provides" && p.Contract != "" {
					offers = append(offers, p)
				}
			}
			plans = slices.DeleteFunc(plans, match)
			rev := str(e, "main")
			if id != "" && isOid(rev) && str(e, "landedAs") != str(e, "onTopOf") {
				plans = append(plans, editPlan{Role: "completed", Evidence: &evidence, Sources: files, SourceParts: parts, ID: id, Request: request, Task: task, Revision: rev, Branch: findMain(common), At: now, Until: now + (7 * 24 * time.Hour).Milliseconds()})
			}
			if len(files) == 0 || len(offers) == 0 || !isOid(rev) {
				continue
			}
			main := findMain(common)
			if checked != rev {
				checked, present = rev, map[string]bool{}
				args := []string{"--git-dir", common, "--literal-pathspecs", "ls-tree", "--full-tree", "-r", "--name-only", "-z", rev, "--"}
				for _, p := range plans {
					if p.File != "" {
						args = append(args, p.File)
					}
				}
				if names, ok := TryGit(append(args, files...)...); ok {
					for _, file := range strings.Split(names, "\x00") {
						present[file] = true
					}
				}
			}
			if slices.ContainsFunc(files, func(file string) bool { return !present[file] }) {
				continue
			}
			for _, p := range offers {
				plans = slices.DeleteFunc(plans, func(q editPlan) bool { return q.Role == "landed" && q.Interface == p.Interface })
				plans = append(plans, editPlan{Role: "landed", Branch: main, Revision: rev, Sources: files, SourceParts: parts, Interface: p.Interface, Contract: p.Contract, At: now, Until: now + planLifetime.Milliseconds()})
			}
		}
		return plans, changed
	})
}

// Serialize only the read/compare/publish operation. Readers see either
// the old snapshot or the new snapshot, even if the writer is killed.
func updatePlans(common string, change func([]editPlan, int64) ([]editPlan, bool)) error {
	return updatePlansWithin(common, planLockLimit, change)
}

func updatePlansWithin(common string, limit time.Duration, change func([]editPlan, int64) ([]editPlan, bool)) error {
	file := plansFile(common)
	lock, err := os.OpenFile(file+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	deadline := time.Now().Add(limit)
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for the task list: %w", err)
		}
		time.Sleep(time.Millisecond)
	}
	now := time.Now().UnixMilli()
	plans, err := readPlans(common, now)
	if err != nil {
		return err
	}
	plans, save := change(plans, now)
	if !save {
		return nil
	}
	data, err := json.Marshal(plans)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(common, "kempt-plans-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(data)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temp.Name(), file)
	}
	return err
}

func readQueue() [][]string {
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(os.Stdin, limit+1))
	must(err)
	if len(data) > limit {
		die("the task list exceeds 8 MiB")
	}
	var options [][]string
	if json.Unmarshal(data, &options) != nil || len(options) == 0 {
		die("send a JSON array of task argument lists")
	}
	return options
}

func parseChoices(r *repoInfo, options [][]string, action planAction, worker, supervisor int) []editRequest {
	choices := make([]editRequest, len(options))
	for i, args := range options {
		choices[i] = parsePlan(r, args, action)
		if worker != 0 {
			job := &choices[i].targets[0]
			if job.ID == "" {
				die("give each worker task an --id")
			}
			job.Worker, job.Supervisor = worker, supervisor
		}
	}
	return choices
}

func planEdits(args []string) {
	r := repo()
	enc := json.NewEncoder(os.Stdout)
	if len(args) == 0 {
		plans, err := activePlans(r.common, time.Now().UnixMilli())
		must(err)
		must(enc.Encode(plans))
		return
	}
	if args[0] == "--verify" {
		if len(args) != 1 {
			die("kempt plan --verify reads the original task list from standard input")
		}
		result := verifyTeam(r, parseChoices(r, readQueue(), nextPlan, 0, 0))
		must(enc.Encode(result))
		if !result.OK {
			exit(3)
		}
		return
	}
	if args[0] == "--suggest" || args[0] == "--draft" {
		tasks := args[1:]
		mode := ""
		if args[0] == "--draft" && len(tasks) > 0 && (tasks[0] == "--calls" || tasks[0] == "--tests") {
			mode = tasks[0]
			tasks = tasks[1:]
		}
		if len(tasks) == 0 {
			must(json.NewDecoder(os.Stdin).Decode(&tasks))
		}
		if args[0] == "--draft" {
			must(enc.Encode(draftQueue(r, tasks, mode)))
		} else {
			must(enc.Encode(suggestTasks(r, tasks)))
		}
		return
	}
	branch := headOf(r.gitDir, r.common).branch
	if branch == "" {
		die("kempt plan needs a branch")
	}
	task := strings.TrimSpace(args[0])
	if task == "--done" && len(args) == 1 {
		_, err := reserveEdits(r, branch, "", nil)
		must(err)
		must(enc.Encode(map[string]string{"status": "released"}))
		return
	}
	if task == "--scope" {
		if len(args) < 3 {
			die("use kempt plan --scope taskID file[#function] ...")
		}
		c := parsePlan(r, args[1:], scopePlan)
		res, err := choosePlan(r, branch, []editRequest{c}, scopePlan)
		must(err)
		must(enc.Encode(res))
		if res.Status != "reserved" {
			exit(3)
		}
		return
	}
	action := replacePlan
	if task == "--next" {
		action = nextPlan
	}
	if task == "--extend" {
		action = extendPlan
	}
	worker := 0
	if action == nextPlan && len(args) > 1 && args[1] == "--worker" {
		worker = os.Getppid()
		if worker <= 1 {
			die("start kempt directly from the worker")
		}
		args = slices.Delete(args, 1, 2)
	}
	var wait time.Duration
	if (action == extendPlan || action == nextPlan) && len(args) > 2 && args[1] == "--wait" {
		d, err := time.ParseDuration(args[2])
		if err != nil || d < time.Millisecond || d > planLifetime {
			die("use a wait between 1ms and 30m, such as --wait 10s")
		}
		wait = d
		args = append(args[:1], args[3:]...)
	}
	options := [][]string{args}
	if action == nextPlan {
		if len(args) != 1 {
			die("kempt plan --next reads its task list from standard input")
		}
		options = readQueue()
	}
	supervisor, _ := strconv.Atoi(os.Getenv("KEMPT_SUPERVISOR_PID"))
	choices := parseChoices(r, options, action, worker, supervisor)
	var result planResult
	var err error
	if wait > 0 && action == nextPlan {
		result, err = waitNextPlan(r, branch, choices, wait, false)
	} else if wait > 0 {
		result, err = waitForEdits(r, branch, choices[0], wait)
	} else {
		result, err = choosePlan(r, branch, choices, action)
	}

	must(err)
	must(enc.Encode(result))
	if result.Status != "reserved" {
		exit(3)
	}
}

func parsePlan(r *repoInfo, args []string, action planAction) editRequest {
	if len(args) < 2 || (action != extendPlan && strings.HasPrefix(args[0], "--")) || strings.TrimSpace(args[0]) == "" {
		die("use kempt plan \"task\" file[#function] ... or kempt plan --done")
	}
	var wanted []editPlan
	var hints []string
	var id string
	interfaces := map[string]bool{}
	after := map[string]bool{}
	tests := map[string]bool{}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if action == nextPlan && arg == "--explore" && i == 1 {
			wanted = append(wanted, editPlan{Role: "explore"})
			continue
		}
		if arg == "--hint" && len(wanted) > 0 && wanted[0].Role == "explore" {
			i++
			if i >= len(args) || !filepath.IsLocal(args[i]) || filepath.Clean(args[i]) != args[i] || len(hints) >= 5 {
				die("use up to five repository paths as hints")
			}
			hints = append(hints, args[i])
			continue
		}
		if arg == "--passes" {
			i++
			if action == extendPlan || i >= len(args) || !jsre(`^[^\s-]\S*/Test[\pL\pN_]*$`).MatchString(args[i]) || tests[args[i]] {
				die("give each required Go test once with --passes package/path/TestName")
			}
			if len(wanted) > 0 && wanted[0].Role == "explore" {
				die("add --passes when confirming the scope")
			}
			tests[args[i]] = true
			wanted = append(wanted, editPlan{Role: "passes", Test: args[i]})
			continue
		}
		if arg == "--after" {
			i++
			if action == extendPlan || i >= len(args) || strings.TrimSpace(args[i]) == "" || strings.HasPrefix(args[i], "--") || after[args[i]] {
				die("give each prerequisite once with --after and its task ID when starting a task")
			}
			after[args[i]] = true
			wanted = append(wanted, editPlan{Role: "after", After: args[i]})
			continue
		}
		if arg == "--id" {
			i++
			if action == extendPlan || action == scopePlan || id != "" || i >= len(args) || strings.TrimSpace(args[i]) == "" || strings.HasPrefix(args[i], "--") {
				die("set one --id when starting a task")
			}
			id = args[i]
			continue
		}
		if arg == "--provides" || arg == "--needs" {
			i++
			if i >= len(args) || strings.HasPrefix(args[i], "--") {
				die(arg + " needs an interface name")
			}
			name, contract, provided := strings.Cut(args[i], "=")
			name, contract = strings.TrimSpace(name), strings.TrimSpace(contract)
			if name == "" || interfaces[name] || contract == "" && (provided || arg == "--provides" && action != nextPlan && action != scopePlan) {
				die("specify each interface once. Use --provides name=value or --needs name[=value]")
			}
			interfaces[name] = true
			wanted = append(wanted, editPlan{Role: arg[2:], Interface: name, Contract: contract})
			continue
		}
		file, part, split := strings.Cut(arg, "#")
		abs, err := filepath.Abs(file)
		must(err)
		rel, in := relIn(r.top, abs)
		if strings.HasPrefix(arg, "--") || file == "" || !in || rel == ".git" || strings.HasPrefix(rel, ".git/") || split && part == "" {
			die("invalid edit target " + arg)
		}
		wanted = append(wanted, editPlan{File: rel, Part: part})
	}
	if action != extendPlan && len(wanted) == len(interfaces)+len(after)+len(tests) {
		die("kempt plan needs at least one file to edit")
	}
	if action == extendPlan {
		return editRequest{targets: wanted}
	}
	if after[id] || action == scopePlan && after[strings.TrimSpace(args[0])] {
		die("a task cannot depend on itself")
	}
	if id != "" {
		// Compare the original request. Later extensions belong to this
		// job and do not change what a scheduler will send on a retry.
		parts := make([]string, len(wanted))
		for i, p := range wanted {
			b, _ := json.Marshal(p)
			parts[i] = string(b)
		}
		slices.Sort(parts)
		wanted[0].ID = id
		wanted[0].Request = fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\n"))))
	}
	if wanted[0].Role == "explore" {
		if id == "" {
			die("give each exploration task an --id")
		}
		wanted[0].Hints = hints
	}
	return editRequest{strings.TrimSpace(args[0]), wanted}
}

func beforeEdit(r *repoInfo, file string, parts []string) string {
	branch := headOf(r.gitDir, r.common).branch
	if branch == "" {
		return ""
	}
	if len(parts) == 0 {
		parts = []string{""}
	}
	var wanted []editPlan
	for _, part := range parts {
		wanted = append(wanted, editPlan{File: file, Part: part})
	}
	result, err := reserveEdits(r, branch, "", wanted)
	if err != nil {
		return ""
	}
	if len(result.Owners) == 0 {
		var notes []string
		for _, p := range result.agreements {
			notes = append(notes, fmt.Sprintf("kempt: your task %s %q as %q.", p.Role, p.Interface, p.Contract))
		}
		return strings.Join(notes, "\n")
	}
	p := result.Owners[0]
	target := file
	if p.Part != "" {
		target += "#" + p.Part
	}
	note := fmt.Sprintf("kempt: %q reserved %q", p.Branch, target)
	if p.Task != "" {
		note += fmt.Sprintf(" for %q", p.Task)
	}
	return note + ". Work on another part first, then check kempt plan before retrying."
}
