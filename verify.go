package main

import (
	"slices"
	"strings"
	"time"
)

// A batch shares a final revision. Keep each task's own range as well,
// including requirements discovered after the queue was drafted.
type taskEvidence struct {
	Base   string   `json:"base"`
	Commit string   `json:"commit"`
	After  []string `json:"after,omitempty"`
	Tests  []string `json:"tests,omitempty"`
}

type teamResult struct {
	OK            bool              `json:"ok"`
	Branch        string            `json:"branch"`
	Head          string            `json:"head"`
	Tasks         int               `json:"tasks"`
	Confirmed     int               `json:"confirmedChanges"`
	RequiredTests int               `json:"requiredTests"`
	Issues        map[string]string `json:"issues,omitempty"`
	Problem       string            `json:"problem,omitempty"`
	Output        string            `json:"output,omitempty"`
}

func verifyTeam(r *repoInfo, queue []editRequest) teamResult {
	main := mainBranch(r.common)
	tipID := tip(r.common, main)
	report := teamResult{Branch: main, Head: tipID, Tasks: len(queue), Issues: map[string]string{}}
	start := cleanWorkerHead(r)
	if !isOid(tipID) || start.sha != tipID {
		report.Problem = "verify from a clean checkout of " + main
		return report
	}
	plans, err := readPlans(r.common, time.Now().UnixMilli())
	must(err)
	current, _, claimed := scheduledQueue(queue, plans, nil)
	_, blocked := queueDependencies(current, claimed, plans)
	done := map[string]editPlan{}
	duplicate := map[string]bool{}
	for _, p := range plans {
		if p.Role == "completed" {
			if _, found := done[p.ID]; found {
				duplicate[p.ID] = true
			}
			done[p.ID] = p
		}
	}
	// Most queues lie on one short stretch of main. One walk answers all
	// of those ancestry queries, including the order of dependencies.
	depth := map[string]int{}
	for i, rev := range lines(Git("rev-list", "--first-parent", "--max-count=2048", tipID)) {
		depth[rev] = i
	}
	ancestor := func(a, b string) bool {
		if !isOid(a) || !isOid(b) {
			return false
		}
		x, ok := depth[a]
		y, known := depth[b]
		if ok && known {
			return x >= y
		}
		return isAncestor(r.common, a, b)
	}
	seen, commits := map[string]bool{}, map[string]string{}
	tests := map[string][]string{}
	var confirmed []editPlan
	for _, job := range queue {
		req := job.targets[0]
		id := req.ID
		if id == "" {
			report.Problem = "give each task an --id"
			return report
		}
		p, ok := done[id]
		e := p.Evidence
		switch {
		case seen[id] || duplicate[id]:
			report.Issues[id] = "duplicate task ID or receipt"
		case !ok:
			switch issue := blocked[id]; issue.Reason {
			case "failed":
				report.Issues[id] = "worker exited with code " + itoa(issue.ExitCode)
			case "dependent":
				report.Issues[id] = "blocked by " + issue.Requires
			case "cycle":
				report.Issues[id] = "dependency cycle with " + issue.Requires
			case "conflict":
				report.Issues[id] = "task description or scope changed"
			default:
				report.Issues[id] = "no completion receipt"
			}
		case p.Task != job.task || p.Request != req.Request:
			report.Issues[id] = "task description or scope changed"
		case e == nil || len(p.Sources) == 0 || len(p.Sources) != len(p.SourceParts):
			report.Issues[id] = "missing change details"
		case p.Branch != main || !ancestor(p.Revision, tipID) || !ancestor(e.Commit, p.Revision) || e.Base == e.Commit || !ancestor(e.Base, e.Commit):
			report.Issues[id] = "cannot confirm the change on " + main
		case !receiptCovers(p, job.targets):
			report.Issues[id] = "receipt omits part of the original assignment"
		default:
			if other := commits[e.Commit]; other != "" {
				report.Issues[id] = "same commit as " + other
				report.Issues[other] = "same commit as " + id
			}
			commits[e.Commit] = id
			for _, dep := range e.After {
				provider := done[dep]
				if duplicate[dep] || provider.Branch != main || !ancestor(provider.Revision, e.Base) {
					report.Issues[id] = "missing prerequisite " + dep
				}
			}
			for _, test := range e.Tests {
				tests[test] = append(tests[test], id)
			}
			confirmed = append(confirmed, p)
		}
		seen[id] = true
	}
	report.RequiredTests = len(tests)
	verifyChanges(tipID, confirmed, report.Issues)
	report.Confirmed = len(seen) - len(report.Issues)
	if len(report.Issues) > 0 {
		return report
	}
	check, _ := TryGit("config", "kempt.check")
	ck := newChecker(check, func() string { return tipID })
	if len(ck.steps) == 0 {
		report.Problem = "no project checks configured"
		return report
	}
	// Each verification needs fresh evidence. Never waive a failure just
	// because it was already present on main.
	ck.requirePass = true
	ck.retry = &retryTests{proof: map[string]map[string]bool{}}
	tree := Git("rev-parse", tipID+"^{tree}")
	result := ck.runUpTo("", -1)
	if !result.ok {
		report.Problem = "project checks failed"
		report.Output = result.output
		for _, name := range result.failedTests {
			for _, id := range tests[name] {
				report.Issues[id] = "required test failed: " + name
			}
		}
	} else {
		proof := ck.retry.proof[tree]
		for name, ids := range tests {
			if !testPassed(proof, name) {
				for _, id := range ids {
					report.Issues[id] = "no passing result for " + name
				}
			}
		}
	}
	if tip(r.common, main) != tipID || cleanWorkerHead(r) != start {
		report.Problem = "the checkout or " + main + " changed during verification"
	}
	report.OK = report.Problem == "" && len(report.Issues) == 0
	return report
}

// The original queue sets a minimum. A worker can discover more
// requirements while editing, but none of the original ones can vanish.
func receiptCovers(p editPlan, targets []editPlan) bool {
	for _, t := range targets {
		if t.Test != "" && !slices.Contains(p.Evidence.Tests, t.Test) || t.After != "" && !slices.Contains(p.Evidence.After, t.After) {
			return false
		}
		if t.File != "" {
			found := false
			for i, file := range p.Sources {
				if file == t.File && p.SourceParts[i] == t.Part {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	return true
}

// Read the before, landed and final versions together. Another worker
// can change a different function in the same file without losing ours.
func verifyChanges(tipID string, records []editPlan, issues map[string]string) {
	type target struct{ id, file, part string }
	var targets []target
	var specs []string
	for _, p := range records {
		for i, file := range p.Sources {
			if strings.ContainsAny(file, "\r\n") {
				issues[p.ID] = "unsupported path"
				continue
			}
			targets = append(targets, target{p.ID, file, p.SourceParts[i]})
			for _, rev := range []string{p.Evidence.Base, p.Evidence.Commit, tipID} {
				specs = append(specs, rev+":"+file)
			}
		}
	}
	var versions [3]res
	if !visitObjects("", specs, func(i int, o rawObj) {
		versions[i%3] = res{o.body, o.typ == "blob"}
		if i%3 != 2 {
			return
		}
		t := targets[i/3]
		a, b, c := versions[0], versions[1], versions[2]
		name := t.file
		if t.part != "" {
			name += "#" + t.part
		}
		changed := a != b
		intact := b == c
		if t.part != "" {
			scope := editPlan{File: t.file, Part: t.part}
			changed = slices.ContainsFunc(changedPieces(t.file, a.out, a.ok, b.out, b.ok), func(part string) bool { return scope.overlaps(editPlan{File: t.file, Part: part}) })
			intact = intact || sameSourcePart(t.file, t.part, versions[1:])
		}
		if !changed {
			issues[t.id] = "no change to " + name
		} else if !intact {
			issues[t.id] = "changed after landing: " + name
		}
	}) {
		die("cannot read the landed files")
	}
}
