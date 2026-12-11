# How kempt works

[← Back to the README](../README.md)

## The problem

The usual way to run agents in parallel is to give each one its own copy of the repo (a git *worktree*) and a task. The trouble starts when they all try to put their work into main. Git was built for a few people merging a few times a day. With many agents, it fails in three ways:

1. **It stops when it shouldn't.** Git compares files line by line. If two agents each add a new, unrelated function in the same spot, git calls it a conflict and stops.
2. **It doesn't stop when it should.** If one agent renames a function while another adds a new call to the old name, both changes merge without a conflict, and main no longer works.
3. **The untangling costs you.** Agents can sort conflicts out themselves: rebase, fix, re-run the checks, try again. Every step is a turn, and every turn costs time and money. Renames are worst: agents do them by hand, one call site at a time.

## Each step, in git terms

| Step | What runs | Who starts it |
|---|---|---|
| 1. Warn | a Claude Code hook before every edit | automatic |
| 2. Rename | `kempt rename old new` | the agent |
| 3. Combine | a git merge driver, used by every `merge`, `rebase`, `pull` and `cherry-pick` | automatic |
| 4. Check | part of `kempt land` (and `kempt sync`) | the agent |
| 5. Land | `kempt land`: a merge queue on your own machine | the agent |

**Combine: by function, git first.** kempt is a [git merge driver](https://git-scm.com/docs/gitattributes#_defining_a_custom_merge_driver) for `*.ts *.tsx *.js *.jsx *.mjs *.cjs *.css *.scss *.md *.json`. Git's own merge runs first, straight from the shell, so most merges never start kempt at all. Only where git stops does kempt try resolutions it can check: complete blocks added at the same spot (keep both), separate edits to neighbouring lines (apply both), renames of different names on one line (apply both), and merging by named piece (functions, classes, each method, CSS rules, Markdown sections, JSON settings). A result is only used if every piece keeps its order, the brackets balance, no name is defined twice, and counting lines shows nothing either side added or removed was lost or doubled. Otherwise it stops, with function-sized conflicts. If kempt itself crashes, git's plain merge takes over.

**Check: "passes alone, breaks together".** Before main moves, kempt compares what main changed with what your branch changed: a removed or renamed name your new code still uses, a changed signature you call, a function main deleted that you edited. An exact rename meeting the other side's new code is carried over automatically. Anything else is refused with a plain explanation. Then your own checks run on the combined code (`git config kempt.check "npm test"`, or your `check`, `typecheck` or `lint` script). If main already fails that check, the bar is "no new errors".

**Land: in batches.** Every agent says it's coming as soon as it runs `kempt land`. Whoever holds the lock waits for those on their way (at most 2 seconds), then lands everyone waiting: stacks each branch, runs the checks once, and moves main once (only if nobody moved it meanwhile). It stacks in its own folder, so first it moves any of its files git doesn't track out of the way of the batch's, along with every untracked file that isn't ignored (so the checks see exactly what lands, not a file someone forgot to commit), and puts them back after; one whose name main now uses is kept in the folder's git dir, and the agent is told where.

**Checks: once, and never twice on the same code.** Agents don't need to run the slow checks before landing: `land` runs them once for the whole batch and tells each agent exactly what failed. A check written as `a && b && c` (directly, or as an npm script) runs as separate steps, in your order, stopping at the first failure (as one step if a part changes the shell for the next, like `cd` or `export`). Checks run at the top of the repo, wherever `land` was run from. kempt remembers every step that passed on an exact tree of files, so the same code is never checked twice; main's own code is the usual repeat. When a batch fails, kempt finds the bad change by splitting the batch in half and testing each half, the way [bors](https://bors.tech) and [Trunk](https://docs.trunk.io/merge-queue/batching) do, but it runs only the steps up to the one that failed. That is often a type check of a second or two. The slow steps then run once more, for the batch that lands. One broken change costs a few type checks instead of a full check per change.

**Guard: by result, not by command.** Agents lose each other's work in ways no command check can see: squashing with `git reset --soft main` a second after main moved, or rewriting a whole file from a copy read an hour ago. So before main moves, kempt looks at the result. For each commit another branch landed in the last 6 hours, it counts how many of the lines that commit added are on main just before this landing and gone just after. If most are gone (overall, or in one file), the landing is refused with the commit, its branch and how long ago it landed, and that agent's worktree is told on its next kempt hook. It lets through real `git revert` commits, a branch undoing its own earlier work, changes that only add, and moved code (a line removed here but added elsewhere still counts as there). `kempt land --replaces <commit>` records a `Kempt-Replaces:` trailer and lands it on purpose, telling the owner. The Claude Code hook also stops `git reset --soft main` when main has moved past the branch, and points to `kempt land --squash`, which folds from where the branch left main instead.

**Rename: only real uses.** `kempt rename` works out what a name is (a method of one class, or a top-level function, class, type or constant) and changes only real uses of it: not strings, comments, JSX text, or a same-named field on another object. It follows imports, re-exports, path aliases and whole-module imports. When unsure it refuses and suggests the exact command. Afterwards it runs your check. Where the type checker points at a spot kempt got wrong, it fixes that spot and checks again; otherwise every file goes back exactly as it was.

**Warn: before the collision.** The Claude Code hook runs before every edit, works out which function the edit touches, and tells the agent if another worktree is changing that same function. The warning names the function and its lines, and says whether the other agent is still typing, has committed, or has already landed. It reads functions in inline `<script>` blocks too, so a one-file HTML app gets the same detail. It stays quiet about files git ignores, and it never blocks the edit.

## Fast because it rarely asks git

kempt is a compiled Go program and starts in a few milliseconds, which matters for a hook that runs before every edit (<!--n:speed.hook-->6 ms<!--/n--> with 24 agents). Each git call costs 3 to 4 ms just to start, more than the work kempt usually asks of it. So kempt:

- reads git's small files (branch tips, the worktree list) directly;
- starts the git calls it does need side by side, and fetches many file versions through one process;
- remembers answers in `.git/kempt-cache.json` until the file or branch they came from changes;
- knows a file hasn't changed from its size and modification time, like git's own index, so the hook doesn't re-read every agent's copy on every edit;
- fetches from the remote at most once every 30 seconds for all agents on the machine, since other agents' work lands on local main;
- stacks a landing batch on git objects alone (`git merge-tree`, the merge cherry-pick uses, writing the same commits), so the leader's folder moves once per batch instead of once per commit;
- on Linux, lets waiting agents sleep until their place in the queue changes (inotify) instead of looking every few milliseconds, which leaves the CPU to the agent doing the landing.

## Commands

| Command | What it does |
|---|---|
| `kempt install` / `kempt off` | Turn kempt on or off for every repo on this machine (git, Claude Code hook, agent notes) |
| `kempt status` | Where am I, and which other worktrees are changing the **same functions** |
| `kempt sync [--squash]` | Catch up with main; carries renames; if truly stuck, lists the files and the next command first, then each conflict with the function it's in and the main commit it collides with. Says what it's doing if it runs past 5 seconds. `--squash` folds your commits first, so a conflict is resolved once |
| `kempt land [--push] [--squash] [--replaces <commit>]` | Put my branch on main through the local merge queue: batch everyone waiting, check once (never twice on the same code), move main; refuses a change that wipes out most of another agent's recent commit |
| `kempt rename <old> <new>` | Rename a function, method, class, type or constant everywhere it's used, and nothing else; checked, all or nothing |
| `kempt commit -m "…" [files]` | Commit, and fold in changes a pre-commit hook made after staging |
| `kempt notes` | Print the agent instructions, for `AGENTS.md` |
| `kempt setup` | Turn it on for one repo only |
| `kempt report` | Is kempt helping? Merges git couldn't finish and how many kempt did, landings and what stopped them, from kempt's own diaries. `--all` for every repo on this Mac |
| `kempt version` | Which kempt this is |
| `kempt rollback` | Go back to the kempt installed before the last update; run it again to return |

`land` prints one plain line first (what landed, on top of what, what it was rebased over), then the details; `--json` gives the full report. The other commands print JSON, because the main reader is an agent.

"main" here means the branch work lands on: `main`, else `master`, else the one `git config kempt.main`, the remote's default branch or `init.defaultBranch` names (for a repo whose main is called `trunk` or `develop`).
