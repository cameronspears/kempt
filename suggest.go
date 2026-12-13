package main

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type suggestionOwner struct {
	Branch string `json:"branch"`
	Part   string `json:"part,omitempty"`
	Task   string `json:"task,omitempty"`
}

type fileSuggestion struct {
	Owners  []suggestionOwner `json:"owners,omitempty"`
	Planned bool              `json:"planned,omitempty"`
	Named   bool              `json:"named,omitempty"`
	File    string            `json:"file"`
	Terms   []string          `json:"terms"`
	score   float64
}
type taskSuggestion struct {
	Task        string           `json:"task"`
	Suggestions []fileSuggestion `json:"suggestions"`
}

var taskNoise = setOf(strings.Fields("a an and are as at be before by can ci chore do does feat fix for from has have in into is it no of on or out perf refactor so still that the their then they this to up use using was when which while with without"))

// Split camelCase as well as punctuation. Pairs distinguish "price feed"
// from an unrelated file that happens to mention a price.
func taskTerms(text string, add func(string)) int {
	start, count := 0, 0
	prev := ""
	word := func(end int) {
		if end-start < 2 || end-start > 80 {
			return
		}
		w := strings.ToLower(text[start:end])
		if len(w) > 4 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
			w = w[:len(w)-1]
		}
		if taskNoise[w] {
			prev = ""
			return
		}
		add(w)
		if prev != "" {
			add(prev + " " + w)
		}
		prev = w
		count++
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c >= 'A' && c <= 'Z':
			if i > start && text[i-1] >= 'a' && text[i-1] <= 'z' {
				word(i)
				start = i
			}
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
		default:
			word(i)
			start = i + 1
			if c == '\n' {
				prev = ""
			}
		}
	}
	word(len(text))
	return count
}

// Score a batch against one commit. Only count words in the questions,
// so a large codebase need not turn into a persistent search index.
func suggestTasks(r *repoInfo, tasks []string) []taskSuggestion {
	return scoreTasks(r, tasks, nil)
}

func scoreTasks(r *repoInfo, tasks []string, calls *draftCalls) []taskSuggestion {
	type frequency struct{ total, context int }
	type doc struct {
		path    string
		size    int
		hits    map[string]frequency
		related map[int]float64
	}
	var docs []doc
	byPath := map[string]int{}
	current := headOf(r.gitDir, r.common)
	head := current.sha
	if calls != nil {
		calls.tip = head
	}
	var tree, history string
	if isOid(head) {
		tree = Git("ls-tree", "-rlz", "--full-tree", head)
		history, _ = TryGit("log", "-500", "--no-merges", "--no-renames", "--name-only", "-z", "--format=%x00%s", head)
	} else if current.branch == "" || head != "" {
		die("cannot read HEAD")
	}
	addFile := func(path string) {
		byPath[path] = len(docs)
		docs = append(docs, doc{path: path, hits: map[string]frequency{}, related: map[int]float64{}})
	}
	var ids []string
	var readable []int
	for _, row := range names(tree) {
		meta, path, ok := strings.Cut(row, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 || !strings.HasPrefix(fields[0], "100") || !isOid(fields[2]) {
			continue
		}
		size, err := strconv.Atoi(fields[3])
		if err != nil || strings.Contains(path, "/node_modules/") || strings.HasPrefix(path, "node_modules/") {
			continue
		}
		if size <= 256*1024 || size <= 1024*1024 && matchesCode(path) {
			readable = append(readable, len(docs))
			ids = append(ids, fields[2])
		}
		addFile(path)
	}
	tracked := len(docs)
	owners := map[string][]suggestionOwner{}
	plans, err := activePlans(r.common, time.Now().UnixMilli())
	must(err)
	branch := current.branch
	for _, p := range plans {
		if p.File == "" || p.Top == r.top && p.Branch == branch {
			continue
		}
		if _, ok := byPath[p.File]; !ok {
			addFile(p.File)
		}
		owners[p.File] = append(owners[p.File], suggestionOwner{p.Branch, p.Part, p.Task})
	}
	named := map[string][]int{}
	queries := map[string][]int{}
	results := make([]taskSuggestion, len(tasks))
	wantsDocs := make([]bool, len(tasks))
	for i, task := range tasks {
		results[i] = taskSuggestion{task, []fileSuggestion{}}
		// A named path is stronger evidence than a word match. Look up
		// complete tokens so e.g. auth.ts won't also match oauth.ts.
		for _, token := range strings.Fields(task) {
			path, _, _ := strings.Cut(strings.TrimRight(strings.Trim(token, "\"`'(),;:"), "."), "#")
			path = strings.TrimPrefix(path, "./")
			if _, exists := byPath[path]; exists && (strings.Contains(path, "/") || filepath.Ext(path) != "") {
				named[path] = append(named[path], i)
			}
		}
		seen := map[string]bool{}
		taskTerms(task, func(term string) {
			if term == "doc" || term == "docs" || term == "documentation" || term == "readme" || term == "markdown" || term == "agent" || term == "handbook" {
				wantsDocs[i] = true
			}
			if !seen[term] {
				queries[term] = append(queries[term], i)
				seen[term] = true
			}
		})
	}
	total := 0
	count := func(d *doc, text string, weight int) int {
		return taskTerms(text, func(w string) {
			if queries[w] != nil {
				f := d.hits[w]
				if weight > 1 {
					f.context += weight
				}
				f.total += weight
				d.hits[w] = f
			}
		})
	}
	for i := range docs {
		d := &docs[i]
		count(d, d.path, 6)
		count(d, filepath.Base(d.path), 8)
		for _, owner := range owners[d.path] {
			count(d, owner.Part, 8)
		}
	}
	if !visitObjects("", ids, func(i int, o rawObj) {
		d := &docs[readable[i]]
		if o.typ != "blob" || strings.IndexByte(o.body, 0) >= 0 {
			return
		}
		if calls != nil && strings.HasSuffix(d.path, ".go") {
			calls.index(d.path, o.body)
		}
		d.size = count(d, o.body, 1)
		total += d.size
	}) {
		die("could not read the files at " + head)
	}
	df := map[string]int{}
	for _, d := range docs {
		for term := range d.hits {
			df[term]++
		}
	}
	idf := func(term string) float64 { return math.Log((float64(len(docs)) + 1) / (float64(df[term]) + .5)) }
	for rank, entry := range strings.Split(history, "\x00\x00") {
		title, paths, ok := strings.Cut(strings.TrimPrefix(entry, "\x00"), "\x00\n")
		if !ok {
			continue
		}
		files := names(paths)
		if len(files) > 25 {
			continue
		}
		// A title is evidence about the entire task. Count a match once
		// per term and favor focused changes over sweeping rewrites.
		match := map[int]float64{}
		seen := map[string]bool{}
		n := taskTerms(title, func(term string) {
			if seen[term] || queries[term] == nil {
				return
			}
			seen[term] = true
			for _, i := range queries[term] {
				match[i] += idf(term)
			}
		})
		weight := 1 / (math.Sqrt(float64(n+2)) * math.Sqrt(float64(len(files)+1)) * (1 + float64(rank)/500))
		for _, f := range files {
			if i, ok := byPath[f]; ok {
				for j, v := range match {
					docs[i].related[j] += weight * v * v
				}
				for term := range seen {
					if _, exists := docs[i].hits[term]; !exists {
						docs[i].hits[term] = frequency{}
					}
				}
			}
		}
	}
	avg := float64(max(total, 1)) / float64(max(len(docs), 1))
	for _, d := range docs {
		scores := map[int]*fileSuggestion{}
		var keys []string
		for term := range d.hits {
			keys = append(keys, term)
		}
		slices.Sort(keys)
		for _, term := range keys {
			freq := float64(d.hits[term].total)
			rarity := idf(term)
			// A direct match in a path or a previous task still matters
			// when the source file is large.
			context := float64(d.hits[term].context)
			score := rarity * (freq/(freq+1.2*(.5+.5*float64(d.size)/avg)) + 1.5*context/(context+6))
			if strings.Contains(term, " ") {
				score *= 1.6
			}
			for _, i := range queries[term] {
				if scores[i] == nil {
					scores[i] = &fileSuggestion{File: d.path}
				}
				hit := scores[i]
				hit.score += score
				hit.Terms = append(hit.Terms, term)
			}
		}
		for _, i := range named[d.path] {
			if scores[i] == nil {
				scores[i] = &fileSuggestion{File: d.path, Terms: []string{}}
			}
			scores[i].Named = true
		}
		for i, hit := range scores {
			hit.Owners, hit.Planned = owners[d.path], byPath[d.path] >= tracked
			hit.score += .35 * d.related[i]
			if strings.HasSuffix(d.path, ".md") || strings.HasPrefix(d.path, "docs/") {
				if wantsDocs[i] {
					hit.score *= 2
				} else {
					hit.score *= .25
				}
			}
			best := results[i].Suggestions
			at, _ := slices.BinarySearchFunc(best, *hit, func(x, y fileSuggestion) int {
				if x.Named != y.Named {
					if x.Named {
						return -1
					}
					return 1
				}
				if c := cmp.Compare(y.score, x.score); c != 0 {
					return c
				}
				return cmp.Compare(x.File, y.File)
			})
			if at < 5 {
				best = slices.Insert(best, at, *hit)
				results[i].Suggestions = best[:min(5, len(best))]
			}
		}
	}
	return results
}

// Compile descriptions once for the whole team. A refreshed guess must
// never turn a retry into a new task or a different request.
func draftQueue(r *repoInfo, tasks []string, mode string) [][]string {
	if len(tasks) == 0 {
		die("give kempt plan --draft at least one task")
	}
	seen := map[string]bool{}
	for i, title := range tasks {
		title = strings.TrimSpace(title)
		if title == "" || strings.HasPrefix(title, "--") || seen[title] {
			die("give each task a distinct description")
		}
		seen[title] = true
		tasks[i] = title
	}
	queue := make([][]string, len(tasks))
	var calls *draftCalls
	if mode != "" {
		calls = newDraftCalls(tasks)
		if mode == "--tests" {
			calls.tests = map[string]bool{}
		}
	}
	for i, row := range scoreTasks(r, tasks, calls) {
		id := sha256.Sum256([]byte(row.Task))
		args := []string{row.Task, "--explore", "--id", fmt.Sprintf("draft-%x", id[:16])}
		for _, hit := range row.Suggestions {
			args = append(args, "--hint", hit.File)
		}
		queue[i] = args
	}
	if calls != nil {
		calls.order(queue)
	}
	return queue
}

// Prefer unrelated work when there is a choice. Hints reserve nothing.
// Leave explicit jobs in their original slots and retain queue order on ties.
func explorationOrder(choices []editRequest, plans []editPlan) []int {
	var slots []int
	for i, c := range choices {
		if len(c.targets) > 0 && c.targets[0].Role == "explore" {
			slots = append(slots, i)
		}
	}
	if len(slots) < 2 {
		return nil
	}
	load := map[string]int{}
	for _, p := range plans {
		if p.File != "" {
			load[p.File] += 60
		}
		for rank, f := range p.Hints {
			load[f] += 60 / (rank + 1)
		}
	}
	if len(load) == 0 {
		return nil
	}
	risk := make([]int, len(choices))
	for _, i := range slots {
		for rank, f := range choices[i].targets[0].Hints {
			risk[i] += load[f] * (60 / (rank + 1))
		}
	}
	ranked := slices.Clone(slots)
	slices.SortStableFunc(ranked, func(a, b int) int { return cmp.Compare(risk[a], risk[b]) })
	order := make([]int, len(choices))
	for i := range order {
		order[i] = i
	}
	for i, slot := range slots {
		order[slot] = ranked[i]
	}
	return order
}
