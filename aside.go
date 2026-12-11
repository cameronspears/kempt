package main

// A leader stacks the batch in its own folder (the project's installed packages are there for
// the checks), and git writes over a file it doesn't track without a word: reset --hard over an
// untracked one, checkout over an ignored one. An agent's notes.txt, .env or build output was
// replaced by another agent's committed file of the same name and lost (hunt, Dec 2026), and a
// cherry-pick that refused because of one was reported as "same lines changed". So before
// stacking, the leader moves exactly those files (untracked or ignored, at a path the batch
// writes) into its git dir, and puts them back when it's done. Usually there are none.
//
// It also moves every file git doesn't track and doesn't ignore: the checks must see what lands
// and nothing else. A file the agent forgot to git add made its own check pass when it led the
// batch, and main broke (hunt, Dec 2026). Ignored files (node_modules, .env, builds) stay: they
// are the checks' surroundings, not the code.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

type asideList struct {
	Pid   int      `json:"pid"`
	Top   string   `json:"top"`
	Paths []string `json:"paths"` // Paths[i] is kept as kempt-aside/<i>
}

func asideDir(gitDir string) string { return filepath.Join(gitDir, "kempt-aside") }

// inTheWay: files in this folder that git doesn't track, at paths the batch writes: the commits
// of every head since start, and whatever start (main) has that this folder's HEAD doesn't.
func inTheWay(g *repoInfo, start string, heads []string) []string {
	logArgs := []string{"log", "--no-merges", "--no-renames", "--name-only", "-z", "--format="}
	logArgs = append(append(logArgs, heads...), "^"+start)
	rs := gitAll(g.top, [][]string{{"diff", "--no-renames", "--name-only", "-z", "HEAD", start}, logArgs})
	seen := map[string]bool{}
	var cands []string
	for _, r := range rs {
		for _, p := range strings.Split(r.out, "\x00") {
			if p = strings.Trim(p, "\n"); p == "" || seen[p] {
				continue
			}
			seen[p] = true
			// Something on disk there (a file, or a folder where a file goes), or a file where
			// the batch needs a folder (notes, when the batch adds notes/a.md).
			for q := p; q != "." && q != "/"; q = filepath.Dir(q) {
				_, err := os.Lstat(filepath.Join(g.top, q))
				if err == nil {
					if !seen["\x00"+q] {
						seen["\x00"+q] = true
						cands = append(cands, q)
					}
					break
				}
				if !errors.Is(err, syscall.ENOTDIR) {
					break
				}
			}
		}
	}
	// Of those, the ones git doesn't track, ignored ones too (a whole untracked folder as one);
	// and every untracked file that isn't ignored, wherever it is.
	calls := [][]string{{"ls-files", "-z", "--others", "--exclude-standard", "--directory"}}
	if len(cands) > 0 {
		calls = append(calls, append([]string{"--literal-pathspecs", "ls-files", "-z", "--others", "--directory", "--"}, cands...))
	}
	var way []string
	have := map[string]bool{}
	for _, r := range gitAll(g.top, calls) {
		for _, p := range strings.Split(r.out, "\x00") {
			if p = strings.TrimSuffix(strings.Trim(p, "\n"), "/"); p != "" && !have[p] {
				have[p] = true
				way = append(way, p)
			}
		}
	}
	// a path inside a folder that goes as a whole goes with it
	keep := way[:0]
	for _, p := range way {
		inside := false
		for q := filepath.Dir(p); q != "." && q != "/"; q = filepath.Dir(q) {
			inside = inside || have[q]
		}
		if !inside {
			keep = append(keep, p)
		}
	}
	sort.Strings(keep)
	return keep
}

// moveAside moves paths (relative to g.top) into the git dir. All or nothing.
func moveAside(g *repoInfo, paths []string) error {
	d := asideDir(g.gitDir)
	if exists(filepath.Join(d, "list")) { // an earlier landing's, that couldn't all go back: never write over it
		return errors.New("files an earlier landing moved aside are still in " + d)
	}
	if err := os.MkdirAll(d, 0o755); err != nil {
		return err
	}
	j, _ := json.Marshal(asideList{os.Getpid(), g.top, paths})
	t := filepath.Join(d, "list."+itoa(os.Getpid())) // whole or not at all: others read it
	if err := os.WriteFile(t, j, 0o644); err != nil {
		return err
	}
	if err := os.Rename(t, filepath.Join(d, "list")); err != nil {
		return err
	}
	for i, p := range paths {
		if err := os.Rename(filepath.Join(g.top, p), filepath.Join(d, itoa(i))); err != nil {
			putBack(g.gitDir)
			return err
		}
	}
	return nil
}

// putBack returns what moveAside kept, where nothing is in its place now. A file whose path the
// landing made tracked (main has its own notes.txt now) can't go back without writing over that:
// it is kept in kempt-kept and the agent is told where. Returns what to tell them.
func putBack(gitDir string) []string {
	d := asideDir(gitDir)
	s, ok := read(filepath.Join(d, "list"))
	if !ok {
		return nil
	}
	var l asideList
	if json.Unmarshal([]byte(s), &l) != nil || l.Top == "" {
		return []string{"kempt: an interrupted landing left files of this folder in " + d + ", and kempt can't tell where they go: look there, put back what you need, then delete it"}
	}
	if l.Pid != os.Getpid() && alive(l.Pid) {
		return nil // still landing
	}
	restoring.Lock() // a stop can arrive while the landing puts them back itself
	defer restoring.Unlock()
	var notes []string
	for i, p := range l.Paths {
		src, dst := filepath.Join(d, itoa(i)), filepath.Join(l.Top, p)
		if _, err := os.Lstat(src); err != nil {
			continue
		}
		if _, err := os.Lstat(dst); err != nil && os.MkdirAll(filepath.Dir(dst), 0o755) == nil && os.Rename(src, dst) == nil {
			continue
		}
		keep := filepath.Join(gitDir, "kempt-kept", p)
		for n := 2; exists(keep); n++ {
			keep = filepath.Join(gitDir, "kempt-kept", p+"."+itoa(n))
		}
		if os.MkdirAll(filepath.Dir(keep), 0o755) != nil || os.Rename(src, keep) != nil {
			notes = append(notes, "kempt: your untracked "+p+" was in the way of a landing and can't go back (something is in its place now). It is safe at "+src+"; move it back yourself.")
			continue
		}
		notes = append(notes, "kempt: your untracked "+p+" was in the way of work that landed (main has its own "+p+" now), so kempt kept it out of the way: your copy is safe at "+keep)
	}
	if len(notes) == 0 || !strings.Contains(strings.Join(notes, ""), d) {
		_ = os.RemoveAll(d)
	}
	return notes
}

// asideNow: the files moveAside is holding for this folder right now (path → where it is kept);
// a file inside a folder that went as a whole is listed by its own path.
func asideNow(gitDir string) map[string]string {
	d := asideDir(gitDir)
	s, ok := read(filepath.Join(d, "list"))
	if !ok {
		return nil
	}
	var l asideList
	if json.Unmarshal([]byte(s), &l) != nil {
		return nil
	}
	out := map[string]string{}
	for i, p := range l.Paths {
		src := filepath.Join(d, itoa(i))
		_ = filepath.WalkDir(src, func(at string, e os.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				rel, _ := filepath.Rel(src, at)
				out[filepath.ToSlash(filepath.Join(p, rel))] = at
			}
			return nil
		})
	}
	return out
}
