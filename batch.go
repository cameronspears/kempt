package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// A scheduler with one free slot can submit all finished work at once.
// Keep the submitted heads intact so the same list is safe to retry.
func landBatch(args []string) {
	var repair string
	if i := slices.Index(args, "--repair"); i >= 0 {
		repair = args[i+1]
		args = slices.Delete(args, i, i+2)
		info, err := os.Stat(repair)
		if !filepath.IsAbs(repair) || err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || contains(args, "--repair") {
			die("give --repair one absolute path to an executable")
		}
	}
	common := repo().common
	m := mainBranch(common)
	var requests []*Obj
	json := contains(args, "--json")
	if contains(args, "--stdin") {
		requests = streamBatch(common, m)
	} else {
		requests = submitBatch(common, m, args, namedBatch{})
		if repair != "" {
			repairBatch(common, m, requests, repair)
		}
	}
	results := make([]J, 0, len(requests))
	count := 0
	for _, e := range requests {
		name := str(e, "branch")
		results = append(results, e)
		failed := recordLanding(common, e)
		if str(e, "status") == "landed" {
			count++
		} else if !json {
			why := str(e, "status")
			var details []string
			if failed != nil {
				why, details = stepWhy(failed)
			}
			fmt.Println(name, why)
			if issue := str(e, "repairError"); issue != "" {
				fmt.Println("repair skipped or failed", issue)
			}
			for _, detail := range details {
				fmt.Println(detail)
			}
		}
	}
	if json {
		out(results)
	} else {
		fmt.Printf("%d of %d branches landed on %s\n", count, len(requests), m)
	}
	if count != len(requests) {
		exit(1)
	}
}

type namedBatch struct {
	repairs map[string][]editPlan
	heads   map[string]string
	input   <-chan string
	share   *streamShare
	groups  map[string]*submissionGroup
}

type submissionGroup struct {
	members   []string
	remaining int
}

// Group membership comes from the scheduler before any member arrives.
// Collect exact commits without taking a worktree or landing lock.
func (b namedBatch) declare(names []string) {
	if len(names) < 2 {
		die("kempt batch: --together needs at least two branch names")
	}
	g := &submissionGroup{members: names, remaining: len(names)}
	for _, name := range names {
		if strings.HasPrefix(name, "-") || b.heads[name] != "" || b.groups[name] != nil {
			die("kempt batch: declare " + name + " once, before submitting its commit")
		}
		b.groups[name] = g
	}
}

func (b namedBatch) ready(name string) []string {
	g := b.groups[name]
	if g == nil {
		return []string{name}
	}
	g.remaining--
	if g.remaining != 0 {
		return nil
	}
	return g.members
}

// A refused branch can still be an ancestor of a different submission.
// Check the exact stack that survived validation, including merge parents.
func (b *namedBatch) holdPartial(on []onEntry, owners map[string]*Obj) bool {
	if b == nil || len(b.groups) == 0 {
		return false
	}
	present := map[string]bool{}
	for _, x := range on {
		present[str(x.e, "branch")] = true
	}
	incomplete := map[string]string{}
	for name, g := range b.groups {
		if name != g.members[0] {
			continue
		}
		for _, member := range g.members {
			if !present[member] {
				for _, other := range g.members {
					if id := b.heads[other]; id != "" {
						incomplete[id] = member
					}
				}
				break
			}
		}
	}
	if len(incomplete) == 0 {
		return false
	}
	var mergeMissing string
	for id := range owners {
		if incomplete[id] != "" {
			mergeMissing = incomplete[id]
			break
		}
	}
	blocked := false
	for _, x := range on {
		missing := mergeMissing
		if missing == "" {
			missing = incomplete[str(x.e, "head")]
		}
		for _, id := range x.orig {
			if incomplete[id] != "" {
				missing = incomplete[id]
				break
			}
		}
		if missing != "" {
			step := obj("step", "checks", "ok", false, "why", "this change must land with "+missing)
			status := "refused"
			if b.input != nil && b.groups[missing].remaining > 0 {
				status = "recheck"
			}
			qwrite(x.e.copyWith("status", status, "steps", []J{step}, "next", "resubmit the group together"))
			blocked = true
		}
	}
	return blocked
}

// A waiting stream keeps its offers alive with an OS lock. Collectors
// read and publish them only while holding the target's landing lock.
type streamShare struct{ file *os.File }
type streamOffer struct {
	Branch, Head, Top string
	sink              *os.File
}

const shareVersion = "kempt stream 1"

func (s *streamShare) close() {
	if s != nil && s.file != nil {
		_ = os.Remove(s.file.Name())
		s.file.Close()
		s.file = nil
	}
}

func (s *streamShare) publish(common, target string, results []*Obj, groups map[string]*submissionGroup) {
	if s == nil {
		return
	}
	s.close()
	// A different stream cannot enforce this stream's declarations
	// on a child that happens to include a group member.
	if len(groups) != 0 {
		return
	}
	var pending []streamOffer
	for _, e := range results {
		if str(e, "status") == "recheck" {
			pending = append(pending, streamOffer{Branch: str(e, "branch"), Head: str(e, "head"), Top: str(e, "top")})
		}
	}
	if len(pending) == 0 {
		return
	}
	f, err := os.CreateTemp(common, "kempt-stream-")
	must(err)
	s.file = f
	must(syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	enc := json.NewEncoder(f)
	must(enc.Encode(shareVersion))
	must(enc.Encode(target))
	must(enc.Encode(pending))
}

// Other collectors append the actual receipts. A zero-commit retry
// would misidentify the last commit of the batch as every worker's.
func readShare(f *os.File, target string) ([]streamOffer, map[string]*Obj) {
	dec := json.NewDecoder(io.NewSectionReader(f, 0, 64<<20))
	var version, branch string
	var pending []streamOffer
	if dec.Decode(&version) != nil || version != shareVersion || dec.Decode(&branch) != nil || branch != target || dec.Decode(&pending) != nil {
		return nil, nil
	}
	done := map[string]*Obj{}
	var raw string
	for dec.Decode(&raw) == nil {
		if e := qparse(raw, true); e != nil && str(e, "target") == target {
			done[str(e, "branch")] = e
		}
	}
	return pending, done
}

func (s *streamShare) collect(common, target string) map[string]*Obj {
	if s == nil || s.file == nil {
		return nil
	}
	defer s.close()
	pending, done := readShare(s.file, target)
	if len(done) == 0 {
		return nil
	}
	landed := landedOrig(common)
	current := tip(common, target)
	verified := map[string]*Obj{}
	for _, offer := range pending {
		e := done[offer.Branch]
		if e == nil || str(e, "head") != offer.Head {
			continue
		}
		switch str(e, "status") {
		case "landed":
			if landed(offer.Head, current) == nil {
				continue
			}
		case "recheck":
			if str(e, "checkedOn") != current {
				continue
			}
		default:
			continue
		}
		verified[offer.Branch] = e
	}
	return verified
}

func (s *streamShare) offers(common, target string, args []string) (map[string]streamOffer, func()) {
	offers := map[string]streamOffer{}
	var open []*os.File
	closeFiles := func() {
		for _, f := range open {
			f.Close()
		}
	}
	if s == nil {
		return offers, closeFiles
	}
	files, err := os.ReadDir(common)
	must(err)
	for _, entry := range files {
		if !strings.HasPrefix(entry.Name(), "kempt-stream-") || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(common, entry.Name())
		if s.file != nil && path == s.file.Name() {
			continue
		}
		f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|syscall.O_NOFOLLOW, 0)
		if err != nil {
			continue
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != syscall.EWOULDBLOCK {
			if err == nil {
				var version string
				if json.NewDecoder(io.LimitReader(f, 128)).Decode(&version) == nil && version == shareVersion {
					_ = os.Remove(path)
				}
			}
			f.Close()
			continue
		}
		open = append(open, f)
		pending, done := readShare(f, target)
		for _, offer := range pending {
			prior := done[offer.Branch]
			if isOid(offer.Head) && (prior == nil || str(prior, "status") != "landed") && !slices.Contains(args, offer.Branch) {
				offer.sink = f
				offers[offer.Branch] = offer
			}
		}
	}
	return offers, closeFiles
}

// The input owns the pending requests. Do not hold any worktree
// locks while waiting for the next submission.
func streamBatch(common, m string) []*Obj {
	var share streamShare
	defer share.close()
	scanner := bufio.NewScanner(os.Stdin)
	input := make(chan string, 128)
	go func() {
		defer close(input)
		for scanner.Scan() {
			input <- scanner.Text()
		}
	}()
	heads := map[string]string{}
	source := namedBatch{heads: heads, input: input, share: &share, groups: map[string]*submissionGroup{}}
	results := map[string]*Obj{}
	var order []string
	waiting := map[string]string{}
	readGroup := func(line string) (group, ids []string) {
		timer := time.NewTimer(200 * time.Millisecond)
	gather:
		for {
			// Git allows non-ASCII spaces inside branch names.
			fields := strings.FieldsFunc(line, func(c rune) bool { return c == ' ' || c == '\t' })
			if len(fields) > 0 && fields[0] == "--together" {
				source.declare(fields[1:])
			} else {
				pinned := len(fields) == 3 && strings.HasPrefix(fields[2], "refs/heads/")
				if (len(fields) != 2 && !pinned) || strings.HasPrefix(fields[0], "-") || !isOid(fields[1]) {
					die("kempt batch --stdin needs a branch name and full commit ID on each line")
				}
				name, id := fields[0], fields[1]
				refuse := func(why string) {
					key := strings.Join(fields, " ")
					if results[key] == nil {
						order = append(order, key)
						results[key] = batchRefusal(name, id, "", why)
					}
				}
				switch {
				case pinned && fields[2] != "refs/heads/"+m:
					refuse("this retry targets " + fields[2] + " but the current target is " + m)
				case heads[name] == "":
					heads[name] = id
					order = append(order, name)
					for _, member := range source.ready(name) {
						group = append(group, member)
						ids = append(ids, heads[member])
					}
				case heads[name] != id:
					refuse("this batch already has a different commit for " + name)
				}
			}
			select {
			case next, ok := <-input:
				if !ok {
					break gather
				}
				line = next
			case <-timer.C:
				break gather
			}
		}
		timer.Stop()
		return group, ids
	}
	var observed, checked string
	var retry []string
	var recheck []string
receive:
	for {
		var group, ids []string
		var wake <-chan time.Time
		if len(waiting) > 0 || len(recheck) > 0 {
			wake = time.After(250 * time.Millisecond)
		}
		select {
		case line, ok := <-input:
			if !ok {
				break receive
			}
			group, ids = readGroup(line)
			if len(retry) != 0 {
				group = append(retry, group...)
				retry = nil
			}
		case <-wake:
			// Another worker can land a helper without writing to this stream.
		}
		current := tip(common, m)
		// An existing helper can still be incomplete. Retry failed
		// tests on new submissions or another collector's landing,
		// never on our own move or a timer tick alone.
		if len(ids) > 0 || current != checked && isOid(current) {
			group = append(group, recheck...)
			recheck = nil
		}
		if current != observed && isOid(current) && isOid(observed) {
			ids = append(ids, current)
		}
		for len(ids) > 0 && len(waiting) > 0 && isOid(observed) {
			offers := batchOffers(ids, observed, waiting)
			ids = nil
			for _, name := range order {
				if offers[waiting[name]] {
					group = append(group, name)
					ids = append(ids, heads[name])
					delete(waiting, name)
				}
			}
		}
		if isOid(current) {
			observed = current
		}
		if len(group) == 0 {
			continue
		}
		checked = current
		for _, e := range submitBatch(common, m, group, source) {
			name := str(e, "branch")
			switch str(e, "status") {
			case "landed":
				checked = str(e, "main")
			case "regroup":
				retry = append(retry, name)
				continue
			case "recheck":
				e.Set("status", "refused")
				recheck = append(recheck, name)
				results[name] = e
				continue
			}
			results[name] = e
			if want := batchNeeds(e); want != "" {
				waiting[name] = want
			}
		}
	}
	must(scanner.Err())
	if share.file != nil {
		lock, _ := waitLandingLock(filepath.Join(common, "kempt-land.lock"), "batch", "")
		done := share.collect(common, m)
		recheck = slices.DeleteFunc(recheck, func(name string) bool {
			if e := done[name]; e != nil {
				if str(e, "status") == "recheck" {
					e.Set("status", "refused")
				}
				results[name] = e
				return true
			}
			return false
		})
		unlockLanding(lock)
	}
	// Give the remaining callers a final check together on the latest main.
	if len(waiting) > 0 || len(recheck) > 0 && tip(common, m) != checked {
		last := recheck
		for _, name := range order {
			if waiting[name] != "" {
				last = append(last, name)
			}
		}
		for _, e := range submitBatch(common, m, last, namedBatch{heads: heads, groups: source.groups}) {
			if str(e, "status") == "needs" {
				e.Set("status", "refused")
			}
			results[str(e, "branch")] = e
		}
	}
	var requests []*Obj
	for _, name := range order {
		if g := source.groups[name]; g != nil && g.remaining > 0 {
			var missing []string
			for _, member := range g.members {
				if heads[member] == "" {
					missing = append(missing, member)
				}
			}
			results[name] = batchRefusal(name, heads[name], "", "missing branches: "+strings.Join(missing, ", "))
		}
		requests = append(requests, results[name])
	}
	return requests
}

// Names only decide when to retry. The pinned commits still have to pass checks.
func batchOffers(ids []string, start string, waiting map[string]string) map[string]bool {
	offers := map[string]bool{}
	var modules, symbols bool
	for _, want := range waiting {
		if strings.HasPrefix(want, "/") {
			modules = true
		} else if want != "*" {
			symbols = true
		}
	}
	if symbols {
		decl := jsre(providerPattern)
		use := jsre(`\b([a-zA-Z_]\w*)\s*[(\{]`)
		for _, line := range strings.Split(queuedDefinitions(ids, start), "\n") {
			if name := definedName(line, decl); name != "" {
				offers[name] = true
			}
			// A declaration can arrive first. A later change to a call or
			// struct literal can fix the error without changing the definition.
			if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
				for _, hit := range use.FindAllStringSubmatch(stripStrings(line), -1) {
					offers[hit[1]] = true
				}
			}
		}
	}
	if modules {
		args := append([]string{"log", "--format=", "--name-only", "-z"}, ids...)
		files, _ := sgit(".", append(args, "^"+start, "--")...)
		for _, path := range strings.Split(files, "\x00") {
			name := filepath.Base(path)
			offers["/"+name] = true
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			offers["/"+stem] = true
			if stem == "index" {
				offers["/"+filepath.Base(filepath.Dir(path))] = true
			}
		}
	}
	return offers
}

func batchNeeds(e *Obj) string {
	if str(e, "status") == "needs" {
		return str(e, "needs")
	}
	steps, _ := e.vals["steps"].([]J)
	if str(e, "status") == "refused" && len(steps) == 1 {
		if step, ok := steps[0].(*Obj); ok && str(step, "step") == "checks" && str(step, "why") == "" {
			output := str(step, "output")
			if name := missingName(output); name != "" {
				return name
			}
			if name := goDependency(output); name != "" {
				return name
			}
			if match := jsre(`(?i)cannot find module ['"]([^'"]+)['"]`).FindStringSubmatch(output); match != nil {
				return "/" + filepath.Base(match[1])
			}
			if jsre(`(?i)cannot find module|module_not_found`).MatchString(output) {
				return "*"
			}
		}
	}
	return ""
}

func batchRefusal(name, id, top, why string) *Obj {
	return obj("branch", name, "head", id, "top", top,
		"at", float64(time.Now().UnixMilli()), "status", "refused",
		"steps", []J{obj("step", "prepare", "ok", false, "why", why)})
}

func submitBatch(common, m string, args []string, source namedBatch) []*Obj {
	expected := source.heads
	// Reserve the next turn while another batch runs. Otherwise its final
	// retry can take the lock again before a waiting helper gets a turn.
	next, _ := waitLandingLock(filepath.Join(common, "kempt-batch.lock"), "batch", "")
	landing, _ := waitLandingLock(filepath.Join(common, "kempt-land.lock"), "batch", "")
	unlockLanding(next)
	defer unlockLanding(landing)
	// A killed collector may have moved main before writing the log.
	// Recover even when every request is already on the target.
	qsweep()
	must(finishMove(common))
	done := source.share.collect(common, m)
	var receipts []*Obj
	if len(done) > 0 {
		newWork := slices.ContainsFunc(args, func(name string) bool { return done[name] == nil })
		args = slices.DeleteFunc(slices.Clone(args), func(name string) bool {
			if e := done[name]; e != nil && (!newWork || str(e, "status") == "landed") {
				receipts = append(receipts, e)
				return true
			}
			return false
		})
		if len(args) == 0 {
			source.share.publish(common, m, receipts, source.groups)
			return receipts
		}
	}
	trees := map[string]wtree{}
	if len(source.groups) > 0 {
		// Use current worktree tips only to detect inherited work.
		// Never add them to the stream's submitted commits.
		source.heads = maps.Clone(expected)
	}
	for _, w := range worktrees(common) {
		h := headOf(w.gitDir, common)
		name := h.branch
		if source.groups[name] != nil && expected[name] == "" {
			source.heads[name] = h.sha
		}
		if name == "" {
			// A killed leader may be detached until we recover its folder.
			if b, ok := busyRead(w.gitDir); ok && b.Doing == "land" {
				name = b.Branch
			}
		}
		if _, dup := trees[name]; dup {
			trees[name] = wtree{}
		} else {
			trees[name] = w
		}
	}
	var requests []*Obj
	var heads []string
	blocked := map[string]string{}
	untracked := map[string]bool{}
	start := tip(common, m)
	var previous func(string, string) *landRec
	if expected != nil {
		previous = landedOrig(common)
	}
	offers, closeOffers := source.share.offers(common, m, args)
	defer closeOffers()
	var extra []string
	for name, offer := range offers {
		if w := trees[name]; name != m && w.top != "" && w.top == offer.Top && qread(name) == nil {
			extra = append(extra, name)
		}
	}
	slices.Sort(extra)
	args = slices.Concat(args, extra)
	for _, name := range args {
		if name == "--json" {
			continue
		}
		w := trees[name]
		delete(trees, name)
		offer, borrowed := offers[name]
		// A pinned request asks about this exact commit. A worker may
		// have moved on, or removed its worktree, since it landed.
		var prior *landRec
		if !borrowed && previous != nil && name != m {
			if rec := previous(expected[name], start); rec != nil && rec.Branch == name && rec.Onto != "" {
				prior = rec
				e := obj("branch", name, "head", expected[name], "top", w.top, "target", m,
					"at", float64(time.Now().UnixMilli()), "status", "landed", "main", start,
					"commits", 0, "steps", []J{obj("step", "confirm previous landing", "ok", true)})
				receipts = append(receipts, prior.replay(e, common, start))
				if w.top == "" || !exists(busyFile(w.gitDir)) {
					continue
				}
			}
		}
		refuse := func(why string) {
			requests = append(requests, batchRefusal(name, expected[name], w.top, why))
		}
		if expected != nil && (name == m || w.top == "") {
			refuse("this work branch needs its own worktree")
			continue
		}
		if name == "" || name == m || w.top == "" {
			die("name each work branch once, in its own worktree: " + name)
		}
		r := repoOf(w.top)
		if r == nil || r.gitDir != w.gitDir || r.common != common {
			die("cannot verify the worktree for " + name)
		}
		fh, _, ok := landingHere(w.gitDir)
		if !ok || fh == nil {
			if borrowed || prior != nil {
				continue
			}
			die("cannot lock the worktree for " + name)
		}
		defer fh.Close()
		for _, note := range recoverInterrupted(r) {
			fmt.Fprintln(os.Stderr, note)
		}
		if prior != nil {
			continue
		}
		h := headOf(w.gitDir, common)
		if h.branch != name || !isOid(h.sha) {
			die("the worktree changed for " + name)
		}
		if borrowed && h.sha != offer.Head {
			continue
		}
		if !borrowed && expected != nil && h.sha != expected[name] {
			refuse("the branch moved after submission")
			continue
		}
		at := time.Now().UnixMilli()
		if assignment, repair := source.repairs[name]; repair && !sameRepairPlan(common, w.top, name, assignment) {
			refuse("the assignment changed during repair")
			continue
		}
		heads = append(heads, h.sha)
		if len(asideNow(w.gitDir)) != 0 {
			untracked[name] = true
		}
		requests = append(requests, obj("branch", name, "head", h.sha, "top", w.top,
			"target", m, "canWait", expected != nil, "pid", float64(os.Getpid()), "at", float64(at), "status", "waiting"))
	}
	// One ancestry walk covers all the branches that started at main.
	// A descendant could otherwise bring a refused commit back with it.
	if len(heads) == 0 {
		return append(receipts, requests...)
	}
	// All worktrees are locked and recovered. Inspect them in parallel
	// but apply refusals in request order, including shared commits.
	type state int
	const (
		clean state = iota
		newFiles
		dirty
	)
	states := make([]state, len(requests))
	each(len(requests), func(i int) {
		e := requests[i]
		if str(e, "status") != "waiting" {
			return
		}
		status := Git("-C", str(e, "top"), "status", "--porcelain", "-z", "--untracked-files=normal")
		for _, line := range names(status) {
			if !strings.HasPrefix(line, "?? ") {
				states[i] = dirty
				return
			}
			states[i] = newFiles
		}
	})
	for i, st := range states {
		e := requests[i]
		name := str(e, "branch")
		switch st {
		case newFiles:
			untracked[name] = true
		case dirty:
			blocked[str(e, "head")] = "commit the changes on " + name + " first"
		}
	}
	graph := readLandingGraph(start, heads)
	// In parent-first order a linear branch inherits its parent's
	// common base. An absent parent is already reachable from main.
	bases := map[string]string{}
	for _, id := range graph.order {
		if ps := graph.parents[id]; len(ps) == 1 {
			if _, pending := graph.parents[ps[0]]; pending {
				bases[id] = bases[ps[0]]
			} else {
				bases[id] = ps[0]
			}
		}
	}
	for _, e := range requests {
		if str(e, "status") == "refused" {
			continue
		}
		id := str(e, "head")
		if blocked[id] != "" || id == start {
			continue
		}
		base := bases[id]
		if _, pending := graph.parents[id]; !pending {
			base = id
		} else if base == "" {
			var ok bool
			base, ok = TryGit("merge-base", id, start)
			if !ok {
				die(noSharedHistory(common, m))
			}
		}
		if untracked[str(e, "branch")] {
			if why := newFileClash(str(e, "top"), base, start, "land"); why != "" {
				blocked[id] = why
			}
		}
	}
	for _, id := range graph.order {
		if isCheckpoint(common, id) {
			blocked[id] = unfinishedCheckpoint
		}
		for _, parent := range graph.parents[id] {
			if _, pending := graph.parents[parent]; pending && blocked[parent] != "" {
				blocked[id] = blocked[parent]
			}
		}
	}
	var ready []*Obj
	for _, e := range requests {
		if str(e, "status") == "refused" {
			continue
		}
		if why := blocked[str(e, "head")]; why != "" {
			e.Set("status", "refused")
			e.Set("steps", []J{obj("step", "prepare", "ok", false, "why", why)})
		} else {
			ready = append(ready, e)
		}
	}
	if len(ready) > 0 {
		cwd, err := os.Getwd()
		must(err)
		runNamedBatch(common, m, start, ready, source)
		must(os.Chdir(cwd))
	}
	var checkedOn string
	own := slices.DeleteFunc(requests, func(e *Obj) bool {
		offer, borrowed := offers[str(e, "branch")]
		if borrowed && (str(e, "status") == "landed" || str(e, "status") == "recheck") {
			if str(e, "status") == "recheck" {
				if checkedOn == "" {
					checkedOn = tip(common, m)
				}
				e.Set("checkedOn", checkedOn)
			}
			must(json.NewEncoder(offer.sink).Encode(stringify(e, "")))
		}
		return borrowed
	})
	source.share.publish(common, m, own, source.groups)
	return append(receipts, own...)
}

func runNamedBatch(common, m, start string, requests []*Obj, source namedBatch) {
	leader := repoOf(str(requests[0], "top"))
	if leader == nil || leader.common != common {
		die("the first worktree moved")
	}
	must(os.Chdir(leader.top))
	first := str(requests[0], "branch")
	if tip(common, m) != start {
		die(m + " changed while preparing this batch. Retry the batch")
	}
	for _, e := range requests {
		name := str(e, "branch")
		if qread(name) != nil || tip(common, name) != str(e, "head") {
			die(name + " changed or joined another landing. Retry the batch")
		}
	}
	if headOf(leader.gitDir, common).branch != first || Git("status", "--porcelain", "--untracked-files=no") != "" {
		die("the worktree changed for " + first)
	}
	onStop = func() string {
		if b, ok := busyRead(leader.gitDir); ok && b.Pid == os.Getpid() {
			backOnBranch(leader.top, leader.gitDir, first)
		}
		putBack(leader.gitDir)
		return ""
	}
	for _, e := range requests {
		qwrite(e)
		defer os.Remove(qfile(str(e, "branch")))
	}
	pending := requests
	for len(pending) > 0 {
		if !leadBatch(pending, m, first, &source) || exists(movingFile(common)) {
			break
		}
		var next []*Obj
		for _, e := range pending {
			if waitingFor(qread(str(e, "branch")), m) {
				next = append(next, e)
			}
		}
		if len(next) == len(pending) {
			break
		}
		pending = next
	}
	for _, request := range requests {
		name := str(request, "branch")
		e := qread(name)
		if e == nil || str(e, "head") != str(request, "head") {
			die("missing batch result for " + name)
		}
		*request = *e
	}
}
