# weft

**Git for many AI agents working on one repo at once.**

weft is a small, free command-line tool that sits on top of git. It makes it practical to run many AI coding agents (Claude Code, Cursor, Codex and others) on the same codebase at the same time, without them tripping over each other, wasting your money, or breaking your main branch.

You keep using git exactly as before. weft plugs into it and handles the part git was never designed for: lots of agents changing the same code at once and all trying to put their work into main.

## The problem

The usual way to run agents in parallel is to give each one its own copy of the repo (a git *worktree*) and a task. Each agent works alone. The trouble starts when they finish and try to combine their work into main. Git was built for a few humans merging a few times a day. With many agents, it fails in three ways:

1. **It stops when it shouldn't.** Git compares files line by line. If two agents each add a new, unrelated function in the same spot, git sees two edits to the same lines, calls it a conflict and stops. Someone has to untangle it.
2. **It doesn't stop when it should.** If one agent renames a function while another agent adds a new call to the old name, both changes merge without a single conflict, and main no longer works. Each change was fine on its own; together they're broken.
3. **The untangling costs you.** Agents can usually sort conflicts out themselves: rebase, fix, re-run the checks, try again. Every one of those steps is a *turn* (an action the agent takes), and every turn costs time and money. Renames are worst of all: agents do them by hand, one call site at a time. The more agents you run, the more of their effort goes into untangling each other's work instead of doing yours.

## How weft works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/how-dark.svg">
  <img alt="Three agents, each working in its own copy, send their work through weft, which warns before clashes, renames safely, combines changes by function, checks the combined pieces fit, and puts everyone's work on main together. Main always works." src="docs/charts/how.svg" width="720">
</picture>

Think of a team of writers working on one book. Each writer takes a copy, writes their part, then hands it back to be stitched into the master copy. Git does the stitching by comparing the copies **line by line**. It has no idea what the lines mean. So it panics when two writers add new paragraphs on the same page, and it happily stitches in a scene about a character another writer just renamed.

weft is the editor who sits next to git and actually reads the book. It does five things:

1. **Warns before two writers clash.** Just before a writer starts on a chapter, weft checks whether someone else is already rewriting that same chapter, and says so. Most collisions never happen.
2. **Renames things everywhere, safely.** Renaming a character is the slowest, most error-prone job: every mention has to change, and none of the other people who happen to share the name. weft does it in one step, then re-reads the book to make sure nothing broke. If anything did, it puts every page back exactly as it was.
3. **Combines changes by meaning, not by line.** Two writers each added a new paragraph in the same place? weft keeps both. Two writers edited different paragraphs that happen to sit side by side? weft keeps both. Only when two writers changed the *same sentence* in different ways does it stop and ask, because nobody should guess which one is right.
4. **Checks the pieces still fit.** Before anything goes into the master copy, weft reads the combined result: is anyone still writing about a character who was renamed or written out? A simple rename it fixes itself. Anything else it sends back with a plain note saying what's wrong. Then your own checks run on the combined book.
5. **Stitches everyone in together.** When several writers finish at once, weft adds all their work in one go and checks it once, instead of making them queue and re-check one by one.

In code: the *book* is your repository, the *writers* are AI agents, the *master copy* is your main branch, *paragraphs and chapters* are functions and files, and *characters* are the names of functions, methods and constants.

### What weft never does

- **It never guesses.** When two agents genuinely disagree, it stops and says where.
- **It never second-guesses git.** If git can combine a file on its own, weft leaves git's result untouched.
- **It never puts unchecked work on main.** Everything is checked together first.
- **It never locks you in.** It's plain git underneath, and `weft off` removes it in one command.

### Each step, in git terms

| Step | What runs | |
|---|---|---|
| 1. Warn | a Claude Code hook before every edit | automatic |
| 2. Rename | `weft rename old new` | the agent runs it |
| 3. Combine | a git merge driver, used by every `merge`, `rebase` and `pull` | automatic |
| 4. Check | part of `weft land` (and `weft sync`) | the agent runs it |
| 5. Stitch in | `weft land`: a merge queue on your own machine | the agent runs it |

## Why it's worth it

We tested it with real Claude Code agents working on a real TypeScript project, from 6 up to 48 agents at once, with and without weft. Every task got done either way. The difference is how much effort it took:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/turns-dark.svg">
  <img alt="Agent turns to land every task, by number of agents working at once: plain git 62, 112, 353, 639, 969; weft 25, 51, 105, 165, 228 at 6, 12, 24, 36 and 48 agents." src="docs/charts/turns.svg" width="720">
</picture>

At 48 agents, weft cut the agents' work by **76%**, the cost by **50%** and the time by **26%**. Without weft, the wasted effort grows faster than the team; with weft it grows in step with the work. All the measurements, and how to repeat them, are in [The proof](#the-proof) below.

It's plain git underneath: agents keep using the git commands they already know, and nothing changes for you unless several agents are actually touching the same code. No server, no account, no dependencies: one small program, written in Go. One command sets it up and one takes it out.

## Install

Needs git. On a Mac or Linux:

```bash
curl -fsSL https://raw.githubusercontent.com/cameronspears/weft/main/install.sh | sh
```

That downloads the weft program into `~/.local/bin` and runs `weft install`. If you have Go, `go install github.com/cameronspears/weft@latest && weft install` does the same.

`weft install` turns weft on for every git repo on your machine, adds a pre-edit warning hook to Claude Code, and tells your agents how to use it (a marked section of `~/.claude/CLAUDE.md`). `weft off` takes all of it out again. For other agents (Cursor, Codex, Aider), `weft notes >> AGENTS.md` adds the same instructions to your repo.

**Day to day, you don't do anything differently.** Start your agents as usual, each in its own worktree. They use three commands, and weft does the rest:

- `weft sync` to catch up with what the other agents have finished,
- `weft rename old new` instead of renaming by hand,
- `weft land` to put their finished work on main.

Merges that git used to stop on just happen, the warning hook nudges agents away from each other's code, and main only ever receives work that has been checked together.

---

## The proof

Every number below comes from a script in [`bench/`](bench), and every chart is drawn from a data file in [`bench/results/`](bench/results) by [`bench/charts.mjs`](bench/charts.mjs). Run them yourself.

### Real agents, from 6 to 48 at once

Real Claude Code agents (Sonnet), each in its own worktree, all started at the same moment on a copy of a real TypeScript game with one 7,700-line file everyone touches. The tasks are built to collide the way real work does: agents adding methods at the same spot, three renames each paired with an agent that starts calling the old name (one renames a method used 49 times), agents appending to the same list, editing the same stylesheet. Same tasks, model and instructions in both arms, apart from how to land. Two rounds per arm per size, arms alternated. The project's own type check must pass on main at the end. ([`bench/scaling.sh`](bench/scaling.sh))

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/cost-dark.svg">
  <img alt="Cost to land every task: plain git $0.89, $1.73, $4.25, $7.01, $10.34; weft $0.65, $1.29, $2.64, $3.96, $5.20 at 6, 12, 24, 36, 48 agents." src="docs/charts/cost.svg" width="720">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/time-dark.svg">
  <img alt="Seconds until every task is on main: plain git 52, 56, 118, 125, 205; weft 23, 23, 56, 76, 151." src="docs/charts/time.svg" width="720">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/slowest-dark.svg">
  <img alt="Turns taken by the slowest agent: plain git 22, 20, 40, 54, 53; weft 6, 7, 10, 13, 22." src="docs/charts/slowest.svg" width="720">
</picture>

| Agents at once | Tasks landed | Turns (git → weft) | Cost (git → weft) | Time (git → weft) | Slowest agent |
|---|---|---|---|---|---|
| 6 | all, both | 62 → **25** (−60%) | $0.89 → **$0.65** (−28%) | 52 s → **23 s** | 22 → **6** turns |
| 12 | all, both | 112 → **51** (−55%) | $1.73 → **$1.29** (−25%) | 56 s → **23 s** | 20 → **7** turns |
| 24 | all, both | 353 → **105** (−70%) | $4.25 → **$2.64** (−38%) | 118 s → **56 s** | 40 → **10** turns |
| 36 | all, both | 639 → **165** (−74%) | $7.01 → **$3.96** (−44%) | 125 s → **76 s** | 54 → **13** turns |
| 48 | all, both | 969 → **228** (−76%) | $10.34 → **$5.20** (−50%) | 205 s → **151 s** | 53 → **22** turns |

What the numbers say:

- **Plain git's waste grows faster than the team.** From 6 to 48 agents (8×), plain git's turns grew 16×; weft's grew 9×, close to the extra work.
- **The tail is where git hurts.** A round ends when its slowest agent does. With plain git someone is always stuck in a rebase-fix-retry loop (53 turns at 48 agents). With weft the slowest agent took 22.
- **Wall time** includes one laptop running every agent and every type check, so it's the noisiest measure. weft was faster at every size anyway.

### Landing 6 to 96 agents at the same instant

N branches all run `weft land` at the same instant, with a one-second project check. One at a time, the queue grows by a check per agent. In batches, whoever holds the lock lands everyone waiting at once, so the queue barely grows. No AI involved. "One at a time" is weft's last one-at-a-time version (from git history, measured 1 December); "weft batches" is the current version, the median of 5 runs. ([`bench/landing.sh`](bench/landing.sh))

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/landing-dark.svg">
  <img alt="Seconds until all are on main: one at a time 9, 18, 36, 64, 130; weft batches 1.3, 1.4, 1.7, 2.4, 3.7 at 6, 12, 24, 48, 96 agents." src="docs/charts/landing.svg" width="720">
</picture>

96 agents land in **3.7 seconds instead of 130**, 35× faster, and every change ends up on main both ways. Agents say they're coming the moment they run , so the first leader waits for them and everyone lands in one batch with one run of the checks (all 25 runs here). With a 5-second check, that took 24 agents from 11.8 to 7.2 seconds (median of 6 runs each, old and new interleaved).

### How fast each command is

24 agents in worktrees of a real TypeScript project, each with its own edits to the 7,700-line file everyone touches (half committed, half not). Each command runs 5 times; the table shows the best of the repeat runs. ([`bench/speed.mjs`](bench/speed.mjs))

| Command | Before (Node) | Faster Node | Go | Go, tuned |
|---|---|---|---|---|
| `weft status` | 2.5 s | 98 ms | 44 ms | 23 ms |
| Edit hook (before every edit) | 222 ms | 59 ms | 17 ms | 7 ms |
| `weft rename --dry-run` | 160 ms | 139 ms | 22 ms | 17 ms |
| Merge, one file git can't do | 88 ms | 68 ms | 17 ms | 7.5 ms |
| `weft sync` (already up to date) | 173 ms | 64 ms | 32 ms | 11 ms |
| 24 agents run `weft land` at once | 26 s | 9.3 s | 1.7 s | 1.5 s |

All four give identical output. The Go version gave the same answer as the Node version on all 20,040 merge cases from four real projects, and on 220 renames; the tuned version gives the same split as the first Go version on 58,289 real files and the same answer on 800 renames. The Node columns were measured together in one run, the two Go columns together in a later one. The merge row is a file git gets stuck on, run the way git runs it. With many agents, `land` mostly waits on git and on the project's own check (this test skips the check).

### Merges, scored against the right answer

Most merge benchmarks count "did it finish". A merge that finishes *wrong* is worse than one that stops, so weft is scored against exact right answers. Take a real commit, give part of it to one "agent" and part to another, both starting from the commit's parent: the real commit is the right answer. 19,903 cases from 614 real commits in three repos (TypeScript, React, JavaScript, CSS, Markdown, JSON), run on the current version. ([`bench/split.mjs`](bench/split.mjs), [`bench/stuck.mjs`](bench/stuck.mjs))

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/merge-dark.svg">
  <img alt="Merges scored against the right answer. Edits to different spots: git 99.9% right, weft 99.97%. Same-spot additions: git 1.2%, weft 97.7%. Neighbouring lines: git 0%, weft 99.3%. Real disagreements: both always stop. Quiet wrong merges: git 0, weft 1 of 19,903." src="docs/charts/merge.svg" width="720">
</picture>

- **Where git already works, weft changes nothing.** Git's own merge runs first and a clean git result is used untouched, so weft can't spoil a merge git gets right.
- **Where git stops for no good reason, weft gets it right:** two agents adding code at the same spot (97.7%, from git's 1.2%) and two agents changing neighbouring lines (99.3%, from 0%).
- **Where two agents genuinely disagree, both stop.** That's correct: no merger should guess between two different edits to the same line.
- **Silently wrong merges:** 1 in 19,903, and none on a real disagreement. Everywhere else weft either got the right answer or stopped.

### Safe renames

Renaming is the slowest thing agents do, one edit per call site, and it's where parallel agents break each other. `weft rename` does it in one step, checked. Random functions, methods, classes and constants, each renamed on a clean copy and type-checked. ([`bench/renames.mjs`](bench/renames.mjs))

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/renames-dark.svg">
  <img alt="weft rename on random names: TypeScript game 178 of 180 renamed, 2 undone, 0 broken; React app 40 of 40 renamed, 0 broken." src="docs/charts/renames.svg" width="720">
</picture>

220 random renames, **none left a project broken**. In the live trials, agents took 7 to 40 turns per rename by hand; with `weft rename` they took 3 to 6.

### "Passes alone, breaks together", on real branches

Run on every recent unmerged agent branch in seven real repos, the breaks-together check flagged 3 of 50. The flags checked by hand were real bugs: a branch still using a component main had deleted, which would have broken the page; a branch adding uses of constants main had just removed. ([`bench/semantic.mjs`](bench/semantic.mjs))

### What testing found and fixed

The benchmarks earned their keep by finding weft's own bugs, all fixed and re-measured before the numbers above: statements reordered in a script, duplicated functions when both sides renamed one, blank lines lost, a rename next to another agent's new method, two renames on one line, a false "main deleted this" when main had only renamed it, `sync` catching up with a stale remote main, and (found by Go's race detector) two git calls started at once both looking up where git lives. That's why git runs first and why every automatic step is checked.

---

## Commands

| Command | What it does |
|---|---|
| `weft install` / `weft off` | Turn weft on or off for every repo on this machine (git, Claude Code hook, agent notes) |
| `weft status` | Where am I, and which other worktrees are changing the **same functions** (instant, even with dozens of worktrees) |
| `weft sync` | Catch up with main; carries renames; if truly stuck, names the function and what each side was doing |
| `weft land [--push]` | Put my branch on main through a local merge queue: batch everyone waiting → breaks-together check → checks once → move main |
| `weft rename <old> <new>` | Rename a function, method, class, type or constant everywhere it's used, and nothing else; checked, all or nothing |
| `weft commit -m "…" [files]` | Commit, and fold in changes a pre-commit hook made after staging |
| `weft notes` | Print the agent instructions, for `AGENTS.md` |
| `weft setup` | Turn it on for one repo only |
| `weft diary` | Every merge git couldn't finish on its own in this repo, and how weft handled it |

Everything prints JSON, because the main reader is an agent.

## Under the hood

**Merge by function, git first.** weft is a [git merge driver](https://git-scm.com/docs/gitattributes#_defining_a_custom_merge_driver) for `*.ts *.tsx *.js *.jsx *.mjs *.cjs *.css *.scss *.md *.json`, so every `merge`, `rebase`, `pull` and `cherry-pick` goes through it. Git's own merge runs first, straight from the shell, so most merges never start weft at all. Only where git stops does weft try resolutions it can check: complete blocks added at the same spot (keep both), separate edits to neighbouring lines (apply both), renames of different names on one line (apply both), and merging by named piece (functions, classes, each method, CSS rules, Markdown sections, JSON settings). A result is only used if every piece keeps its order and the brackets balance. Otherwise it stops, with function-sized conflicts. If weft itself crashes, git's plain merge takes over.

**Catch "passes alone, breaks together".** Before main moves, weft compares what main changed with what your branch changed: a removed or renamed name your new code still uses, a changed signature you call, a function main deleted that you edited. An exact rename meeting the other side's new code is carried over automatically. Anything else is refused with a plain explanation. Then your own checks run on the combined code (`git config weft.check "npm test"`, or your `check`/`typecheck`/`lint` script). If main already fails that check, the bar is "no new errors".

**Land in batches.** `weft land` is a local merge queue. Every agent says it's coming as soon as it starts, and whoever holds the lock waits for those on their way (at most 2 seconds), then lands everyone waiting: stacks each branch, runs the checks once, moves main once (only if nobody moved it meanwhile). A failing batch falls back to one at a time so one bad change can't block the rest.

**Rename safely.** `weft rename` works out what a name is (a method of one class, or a top-level function, class, type or constant) and changes only real uses of it: not strings, comments, JSX text, or a same-named field on another object. It follows imports, re-exports, path aliases and whole-module imports. When unsure it refuses and suggests the exact command. Afterwards it runs your check; where the type checker points at a spot weft got wrong, it fixes that spot and checks again; otherwise every file goes back exactly as it was.

**Warn before the collision.** The Claude Code hook runs before every edit, works out which function the edit touches, and tells the agent if another worktree is changing that same function. It never blocks the edit.

**Fast because it rarely asks git.** weft is a compiled Go program, so it starts in a few milliseconds, which matters for a hook that runs before every edit. Each git call costs 3 to 4 ms just to start (7 ms through macOS's `/usr/bin/git` launcher, which weft skips), more than the work weft usually asks of it, so weft reads git's small files (branch tips, the worktree list) directly, starts the git calls it does need side by side, fetches many file versions through one process, and remembers answers in `.git/weft-cache.json` until the file or branch they came from changes. Like git's own index, it knows a file hasn't changed from its size and modification time, so the hook doesn't re-read every agent's copy on every edit. Other agents' work lands on local main, so `weft sync` fetches from the remote at most once every 30 seconds for all agents on the machine.

## How it compares, measured

Two other tools tackle merging for parallel agents: [Mergiraf](https://mergiraf.org) (syntax-aware merging for 30 programming languages and 11 file formats) and [Weave](https://github.com/Ataraxy-Labs/weave) (entity-level merging for agents, with its own `weave land`). Rather than compare feature lists, we ran both through the same tests as weft, each used the way its own documentation says. Versions tested: Mergiraf 0.20.0 and Weave 0.7.1, the current releases on 1 December 2026.

### Real agents, every tool its own way

24 real Claude Code agents, the same 24 tasks on the same project, all four set-ups interleaved in one batch, two rounds each: plain git; plain git with Mergiraf as the merge driver; Weave set up for the repo and landing with `weave land --onto origin/main --verify-cmd <type check>`; and weft. Every set-up landed all 24 tasks in both rounds with the type check passing. ([`bench/scaling.sh`](bench/scaling.sh), `ARMS="plain mergiraf weave weft …"`)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/peers-turns-dark.svg">
  <img alt="Agent turns per round at 24 agents: plain git 353, git plus Mergiraf 353, Weave 211, weft 105." src="docs/charts/peers-turns.svg" width="720">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/peers-cost-dark.svg">
  <img alt="Cost per round at 24 agents: plain git $4.25, git plus Mergiraf $4.40, Weave $3.62, weft $2.64." src="docs/charts/peers-cost.svg" width="720">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/peers-time-dark.svg">
  <img alt="Seconds per round at 24 agents: plain git 118, git plus Mergiraf 109, Weave 278, weft 56." src="docs/charts/peers-time.svg" width="720">
</picture>

- **A better merge alone doesn't change much.** With Mergiraf, agents still go round the same rebase-fix-retry loop to get onto main, so turns and cost match plain git.
- **Weave cuts turns by 40%**, because its landing step does more of the work. But it lands one agent at a time and retries whenever main has moved, so with 24 agents finishing close together, agents waited minutes, some refused three times. Its rounds took more than twice as long as plain git's.
- **weft cut turns by 70%, cost by 38% and time by 53%.** Most of the difference is batch landing (no queue of retries) and merges that never stop for no reason.

### Merges, every tool on the same cases

The same right-answer benchmark as above, with each tool run exactly as git runs a merge driver (on real file contents, with the real file name so each tool picks its parser). Verified by replaying a sample inside real `git merge` runs: each tool behaves the same there.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/peers-merge-dark.svg">
  <img alt="Merges scored against the right answer for plain git, weft, Mergiraf and Weave; see the notes below." src="docs/charts/peers-merge.svg" width="720">
</picture>

14,864 cases from real commits in three projects (TypeScript, React, JavaScript, CSS, Markdown, JSON). "Wrong" means the tool finished the merge quietly and the result is not the right answer: the dangerous outcome, because nobody is told.

| Two agents… | Cases | plain git | weft | Mergiraf | Weave |
|---|---|---|---|---|---|
| edit different spots of a file | 3,468 | 99.9% right | **99.97% right** | 99.9% right, 1 wrong | 90.1% right, 23 wrong |
| each add new code at the same spot | 1,211 | 1.8% right | **97.9% right**, 1 wrong | 34.8% right, 22 wrong | 29.7% right, 145 wrong |
| change neighbouring lines | 1,467 | 0% right | **99.3% right** | 29.1% right, 15 wrong | 16.5% right, 17 wrong |
| change the same lines differently (right answer: stop) | 8,718 | always stops | **always stops** | 36 merged anyway | 80 merged anyway |

- **weft resolves almost everything git gives up on, and almost never guesses wrong:** 1 quiet wrong merge in 14,864 (re-run on 2 December with the current weft on the same three projects: same rates, still 1 quiet wrong merge, now in 19,903 cases) (a test case that splits a CSS rule in half; every tool got the same case).
- **Mergiraf is careful but resolves about a third** of the cases git stops on. It made 74 quiet wrong merges, half of them on real disagreements it should have stopped on.
- **Weave resolves less than a third and makes the most quiet mistakes** (265). It also stops on 9% of edits to different spots that plain git merges without trouble.
- **This test found a weft bug, now fixed:** when a stylesheet has two rules with the same selector and two agents rename one of them differently, weft kept both instead of stopping. That case now stops, and the numbers above are from the fixed version.
- One more clash run, on the biggest file (7,700 lines), was left out: Weave took about 10 seconds per merge on it, so the run would have taken most of a day. The split runs on that project are included.

To keep this fair, the benchmark counts both new blocks in either order as right (two independent additions), and only counts a clash as genuine when both agents replace the same text with different text. Both rules were added after checking the peers' "wrong" answers by hand; the earlier, stricter versions favoured weft.

### Feature by feature

| | Merge that understands code | Warns before a clash | Catches "breaks together" | Safe rename | Landing |
|---|---|---|---|---|---|
| **weft** | ✓ JS/TS/JSX, CSS, Markdown, JSON; git first | ✓ function level, before every edit | ✓ across files + your checks | ✓ checked, all or nothing | ✓ batches everyone waiting, on your machine |
| [Weave](https://github.com/Ataraxy-Labs/weave) | ✓ 38 languages; replaces git's merge | advisory claims (experimental, off by default) | per-file gate (lost changes, duplicates, syntax), `weave check` for names left dangling in other files, + your verify command | – | ✓ one at a time, retries, publishes to a remote (a queue is experimental) |
| [Mergiraf](https://mergiraf.org) | ✓ 30 languages + 11 file formats | – | – | – | – |
| Merge queues (GitHub, Mergify, Graphite) | – | – | ✓ by running CI | – | server-side, per pull request |
| Worktree managers (Conductor, Vibe Kanban) | – | – | – | – | – (each agent gets a copy; merging is plain git, the "plain git" arm above) |

If you only need better merging across many languages, Mergiraf and Weave cover far more languages than weft. weft is for the whole loop when many agents share one JavaScript/TypeScript repo, and that's where the measurements above come from.

## Limitations

- **Languages:** code-aware merge and rename cover JavaScript/TypeScript (including JSX), plus CSS, Markdown and JSON for merging. Everything else uses git's normal merge.
- **The breaks-together check is static and name-based.** It catches the common shapes, not every semantic conflict, which is why `land` also runs your checks.
- **Renames need a type check to be fully safe.** Without one, `weft rename` refuses ambiguous names and can't catch its own misses.
- **The pre-edit hook is Claude Code only** for now. Every other command works with any agent or human.
- **The live trials** ran on one laptop and one project, two rounds per arm per size. Treat exact numbers as indicative; the direction held in every round.
- Early software (v0.2). It runs on the author's machine across every repo.

## Reproduce it

```bash
go build                                                   # the benchmarks run ./weft
bench/e2e.sh /tmp/w-git && bench/e2e.sh /tmp/w-weft weft   # three agents, plain git vs weft
bench/e2e-land.sh /tmp/w-land                              # breaks-together + simultaneous landing
bench/scaling.sh ~/code/your-ts-repo "6 12 24"            # real agents, both arms (rewrite the tasks in bench/live-big.sh)
bench/landing.sh "6 12 24 48 96"                           # simultaneous landings, no AI
node bench/split.mjs ~/code/repo 300                       # two agents, exact right answers
node bench/stuck.mjs ~/code/repo 300                       # where git gets stuck, and true clashes
node bench/renames.mjs ~/copy-of-repo 60                   # random renames on a copy with weft.check set
node bench/speed.mjs ~/code/your-ts-repo 24                # how fast each command is, with 24 agents
node bench/charts.mjs                                      # redraw the charts from bench/results/
```

## License

[MIT](LICENSE)
