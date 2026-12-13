package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Keep one reusable pool per clone. A slot is only a place to run a
// worker. Task IDs and completion receipts belong to the whole queue.
func teamArgs(args []string) (int, bool, []string, string) {
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		return 0, false, nil, "help"
	}
	if len(args) < 4 || args[0] != "--jobs" {
		return 0, false, nil, "use kempt team --jobs N -- program [args]"
	}
	n, err := strconv.Atoi(args[1])
	if err != nil || n < 1 {
		return 0, false, nil, "give a positive worker count"
	}
	args = args[2:]
	tests := args[0] == "--tests"
	if tests {
		args = args[1:]
	}
	w := append([]string{"--queue", "2m", "--land"}, args...)
	if why := checkArgs("worker", w); why != "" {
		end := slices.Index(args, "--")
		if end < 0 || end+1 == len(args) || args[end+1] == "" || strings.HasPrefix(args[end+1], "-") {
			return 0, false, nil, "use kempt team --jobs N -- program [args]"
		}
		if slices.Contains(args[:end], "--push") {
			return 0, false, nil, "kempt team only lands locally. Remove --push"
		}
		return 0, false, nil, why
	}
	for _, arg := range args {
		if strings.ContainsAny(arg, "\r\n") {
			return 0, false, nil, "use single-line worker arguments"
		}
	}
	return n, tests, w, ""
}

// Workers can add tests and change the call graph. A retry must use
// the original requests, even if drafting on the new main would differ.
func teamQueue(r *repoInfo, home string, tests bool, input io.Reader) ([][]string, string, []byte) {
	const limit = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(input, limit+1))
	must(err)
	if len(raw) > limit {
		die("the task list exceeds 8 MiB")
	}
	var options [][]string
	var titles []string
	mode := "planned"
	if json.Unmarshal(raw, &titles) == nil && len(titles) > 0 {
		mode = "--calls"
		if tests {
			mode = "--tests"
		}
		for i := range titles {
			titles[i] = strings.TrimSpace(titles[i])
		}
		raw, err = json.Marshal(titles)
		must(err)
	} else if tests || json.Unmarshal(raw, &options) != nil || len(options) == 0 {
		die("send task descriptions or a planned queue on standard input. Use --tests only with descriptions")
	} else {
		raw, err = json.Marshal(options)
		must(err)
	}
	path := filepath.Join(home, fmt.Sprintf("tasks-%x.json", sha256.Sum256(append([]byte(mode), raw...))))
	if cached, err := os.ReadFile(path); err == nil {
		var prior [][]string
		must(json.Unmarshal(cached, &prior))
		if mode == "planned" {
			if !bytes.Equal(raw, cached) {
				die("saved queue changed")
			}
		} else {
			if len(prior) != len(titles) {
				die("saved task count changed")
			}
			for i, t := range prior {
				if len(t) == 0 || t[0] != titles[i] {
					die("saved task description changed")
				}
			}
		}
		return prior, path, cached
	} else if !os.IsNotExist(err) {
		must(err)
	}
	if mode != "planned" {
		options = draftQueue(r, titles, mode)
	}
	data, err := json.Marshal(options)
	must(err)
	if len(data) > limit {
		die("the planned queue exceeds 8 MiB")
	}
	tmp, err := os.CreateTemp(home, "queue-")
	must(err)
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	closeErr := tmp.Close()
	must(err)
	must(closeErr)
	must(os.Rename(tmp.Name(), path))
	return options, path, data
}

func teamQuote(arg string) string {
	if strings.ContainsAny(arg, "\r\n") {
		die("use single-line worker arguments")
	}
	return "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
}

func runTeam(args []string) {
	started := time.Now()
	n, tests, worker, _ := teamArgs(args)
	r := repo()
	main := mainBranch(r.common)
	base := tip(r.common, main)
	if !isOid(base) || cleanWorkerHead(r) != (head{base, main}) {
		die("start the team in a clean checkout of " + main)
	}
	must(os.Chdir(r.top))
	check, _ := TryGit("config", "kempt.check")
	if len(newChecker(check, func() string { return base }).steps) == 0 {
		die("configure project checks before starting the team")
	}
	home := filepath.Join(r.common, "kempt-team")
	must(os.MkdirAll(home, 0700))
	if realPath(home) != home {
		die("the team directory moved")
	}
	owner, _ := lock(filepath.Join(home, "lock"), "team")
	if owner == nil {
		die("a team is already using these worktrees")
	}
	defer owner.Close()
	options, path, data := teamQueue(r, home, tests, os.Stdin)
	choices := parseChoices(r, options, nextPlan, os.Getpid(), os.Getpid())
	ids := map[string]bool{}
	for _, c := range choices {
		id := c.targets[0].ID
		if ids[id] {
			die("duplicate task ID " + id)
		}
		ids[id] = true
	}
	report := struct {
		teamResult
		Slots     int               `json:"slots"`
		Queue     string            `json:"queue"`
		Runner    string            `json:"runnerError,omitempty"`
		Preserved map[string]string `json:"preserved,omitempty"`
	}{Queue: path, Preserved: map[string]string{}}
	// Only launch another wave if the previous one claimed more tasks.
	// A broken program or a blocked queue must not allocate slots forever.
	previous := len(choices) + 1
	for {
		plans, err := readPlans(r.common, time.Now().UnixMilli())
		must(err)
		current, _, claimed := scheduledQueue(choices, plans, nil)
		occupied := map[string]bool{}
		for _, p := range plans {
			if p.Top != "" {
				occupied[p.Top] = true
			}
		}
		_, issues := queueDependencies(current, claimed, plans)
		remaining := 0
		retry := slices.Contains(worker[:slices.Index(worker, "--")], "--retry-clean")
		for id := range ids {
			p, held := claimed[id]
			if !held && issues[id].Reason == "" || retry && p.RetryBase != "" && p.ExitCode <= 1 {
				remaining++
			}
		}
		if remaining == 0 || remaining >= previous {
			break
		}
		previous = remaining
		count := min(n, remaining)
		base = tip(r.common, main)
		if cleanWorkerHead(r) != (head{base, main}) {
			break
		}
		runner, err := exec.LookPath("headroom")
		if count > 1 && err != nil {
			die("parallel workers need Headroom. Use --jobs 1 for a single worker")
		}
		var commands strings.Builder
		quoted := make([]string, len(worker))
		for i, arg := range worker {
			quoted[i] = teamQuote(arg)
		}
		command := strings.Join(quoted, " ")
		var path string
		var index int
		for i, ready := 0, 0; ready < count; i++ {
			path = filepath.Join(home, "w"+itoa(i))
			if why := prepareSlot(r.common, path, i, base, occupied[path]); why != "" {
				report.Preserved[path] = why
				continue
			}
			index = i
			// Give each worker a share of the queue. A scheduler that
			// measures the first job alone must not serialize the entire run.
			limit := remaining / count
			if ready < remaining%count {
				limit++
			}
			ready++
			fmt.Fprintf(&commands, "cd %s && env KEMPT_SLOT=%d %s worker --limit %d %s < %s\n", teamQuote(path), i, teamQuote(self()), limit, command, teamQuote(report.Queue))
		}
		report.Slots += count
		var cmd *exec.Cmd
		if count == 1 {
			cmd = exec.Command(self(), append([]string{"worker"}, worker...)...)
			cmd.Dir = path
			cmd.Env = append(os.Environ(), "KEMPT_SLOT="+itoa(index))
			cmd.Stdin = bytes.NewReader(data)
		} else {
			cmd = exec.Command(runner, "run")
			cmd.Stdin = strings.NewReader(commands.String())
		}
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			report.Runner = err.Error()
		} else {
			break
		}
	}
	report.teamResult = verifyTeam(r, choices)
	appendDiary(r.common, "kempt-teams.log", teamRun{At: time.Now().UnixMilli(), Version: version, OK: report.OK, Slots: report.Slots, Ms: time.Since(started).Milliseconds()})
	must(json.NewEncoder(os.Stdout).Encode(report))
	if !report.OK {
		exit(3)
	}
}

// A slot with unfinished work stays exactly where its owner left it.
// The worker checks the branch and files again before its first claim.
func prepareSlot(common, path string, i int, base string, occupied bool) string {
	if occupied {
		return "reserved"
	}
	branch := "codex/kempt-team-" + itoa(i)
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		if tip(common, branch) != "" {
			return "branch already exists"
		}
		Git("worktree", "add", "-q", "-b", branch, path, base)
		return ""
	} else if err != nil {
		must(err)
	}
	slot := repoOf(path)
	if slot == nil || slot.top != path || slot.common != common || slot.gitDir == common {
		return "not a team worktree"
	}
	h := headOf(slot.gitDir, common)
	if h.branch != branch && !jsre(`^codex/kempt-[0-9a-f]{16}$`).MatchString(h.branch) {
		return "different branch"
	}
	if !isOid(h.sha) || !isAncestor(common, h.sha, base) {
		return "unlanded commits"
	}
	if qread(h.branch) != nil || cleanWorkerHead(slot) != h {
		return "work in progress"
	}
	return ""
}
