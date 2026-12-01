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

We tested it with real Claude Code agents working on a real TypeScript project, from 6 up to 36 agents at once, with and without weft. Every task got done either way. The difference is how much effort it took:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/turns-dark.svg">
  <img alt="Agent turns to land every task, by number of agents working at once: plain git 62, 112, 336, 639; weft 25, 51, 114, 165." src="docs/charts/turns.svg" width="720">
</picture>

At 36 agents, weft cut the agents' work by **74%**, the cost by **43%** and the time by **40%**. Without weft, the wasted effort grows faster than the team; with weft it grows in step with the work. All the measurements, and how to repeat them, are in [The proof](#the-proof) below.

It's plain git underneath: agents keep using the git commands they already know, and nothing changes for you unless several agents are actually touching the same code. No server, no account, no dependencies, about 1,300 lines of JavaScript. One command sets it up and one takes it out.

## Install

Needs Node 20+ and git.

```bash
npm install -g github:cameronspears/weft
weft install
```

`weft install` turns weft on for every git repo on your machine, adds a pre-edit warning hook to Claude Code, and tells your agents how to use it (a marked section of `~/.claude/CLAUDE.md`). `weft off` takes all of it out again. For other agents (Cursor, Codex, Aider), `weft notes >> AGENTS.md` adds the same instructions to your repo.

**Day to day, you don't do anything differently.** Start your agents as usual, each in its own worktree. They use three commands, and weft does the rest:

- `weft sync` to catch up with what the other agents have finished,
- `weft rename old new` instead of renaming by hand,
- `weft land` to put their finished work on main.

Merges that git used to stop on just happen, the warning hook nudges agents away from each other's code, and main only ever receives work that has been checked together.

---

## The proof

Every number below comes from a script in [`bench/`](bench), and every chart is drawn from a data file in [`bench/results/`](bench/results) by [`bench/charts.mjs`](bench/charts.mjs). Run them yourself.

### Real agents, from 6 to 36 at once

Real Claude Code agents (Sonnet), each in its own worktree, all started at the same moment on a copy of a real TypeScript game with one 7,700-line file everyone touches. The tasks are built to collide the way real work does: agents adding methods at the same spot, three renames each paired with an agent that starts calling the old name (one renames a method used 49 times), agents appending to the same list, editing the same stylesheet. Same tasks, model and instructions in both arms, apart from how to land. Two rounds per arm per size, arms alternated. The project's own type check must pass on main at the end. ([`bench/scaling.sh`](bench/scaling.sh))

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/cost-dark.svg">
  <img alt="Cost to land every task: plain git $0.89, $1.73, $4.23, $7.01; weft $0.65, $1.29, $2.68, $3.97 at 6, 12, 24, 36 agents." src="docs/charts/cost.svg" width="720">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/time-dark.svg">
  <img alt="Seconds until every task is on main: plain git 52, 56, 84, 125; weft 23, 23, 56, 76." src="docs/charts/time.svg" width="720">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/slowest-dark.svg">
  <img alt="Turns taken by the slowest agent: plain git 22, 20, 33, 54; weft 6, 7, 10, 13." src="docs/charts/slowest.svg" width="720">
</picture>

| Agents at once | Tasks landed | Turns (git → weft) | Cost (git → weft) | Time (git → weft) | Slowest agent |
|---|---|---|---|---|---|
| 6 | all, both | 62 → **25** (−60%) | $0.89 → **$0.65** (−28%) | 52 s → **23 s** | 22 → **6** turns |
| 12 | all, both | 112 → **51** (−55%) | $1.73 → **$1.29** (−25%) | 56 s → **23 s** | 20 → **7** turns |
| 24 | all, both | 336 → **114** (−66%) | $4.23 → **$2.68** (−37%) | 84 s → **56 s** | 33 → **10** turns |
| 36 | all, both | 639 → **165** (−74%) | $7.01 → **$3.97** (−43%) | 125 s → **76 s** | 54 → **13** turns |

What the numbers say:

- **Plain git's waste grows faster than the team.** From 6 to 36 agents (6×), plain git's turns grew 10×; weft's grew 6.7×, in line with the extra work.
- **The tail is where git hurts.** A round ends when its slowest agent does. With plain git someone is always stuck in a rebase-fix-retry loop (54 turns at 36 agents). With weft the slowest agent took 13.
- **Wall time** includes one laptop running every agent and every type check, so it's the noisiest measure. weft was faster at every size anyway.

### Landing 6 to 96 agents at the same instant

N branches all run `weft land` at the same instant, with a one-second project check. One at a time, the queue grows by a check per agent. In batches, whoever holds the lock lands everyone waiting at once, so the queue barely grows. No AI involved. ([`bench/landing.sh`](bench/landing.sh))

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/landing-dark.svg">
  <img alt="Seconds until all are on main: one at a time 9, 18, 36, 64, 130; weft batches 2.5, 3.2, 5.4, 10.5, 18.7 at 6, 12, 24, 48, 96 agents." src="docs/charts/landing.svg" width="720">
</picture>

96 agents land in **19 seconds instead of 130**, 7× faster, and every change ends up on main both ways.

### Merges, scored against the right answer

Most merge benchmarks count "did it finish". A merge that finishes *wrong* is worse than one that stops, so weft is scored against exact right answers. Take a real commit, give part of it to one "agent" and part to another, both starting from the commit's parent: the real commit is the right answer. 20,503 cases from 604 real commits in three repos (TypeScript, React, JavaScript, CSS, Markdown, JSON). ([`bench/split.mjs`](bench/split.mjs), [`bench/stuck.mjs`](bench/stuck.mjs))

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/merge-dark.svg">
  <img alt="Merges scored against the right answer, for plain git and weft, in four scenarios; see the table below." src="docs/charts/merge.svg" width="720">
</picture>

- **Where git already works, weft changes nothing.** Git's own merge runs first and a clean git result is used untouched, so weft can't spoil a merge git gets right.
- **Where git stops for no good reason, weft gets it right:** two agents adding code at the same spot (97%, from git's 0.2%) and two agents changing neighbouring lines (99%, from 0%).
- **Where two agents genuinely disagree, both stop.** That's correct: no merger should guess between two different edits to the same line.
- **Silently wrong merges:** 19 of weft's 20 in the same-spot row are git's own (git merges cleanly but differently from the real commit, and weft passes git's clean result through). weft's own: 3 in 20,503.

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

The benchmarks earned their keep by finding weft's own bugs, all fixed and re-measured before the numbers above: statements reordered in a script, duplicated functions when both sides renamed one, blank lines lost, a rename next to another agent's new method, two renames on one line, a false "main deleted this" when main had only renamed it, `sync` catching up with a stale remote main. That's why git runs first and why every automatic step is checked.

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
| `weft diary` | Every merge weft made in this repo and how it went |

Everything prints JSON, because the main reader is an agent.

## Under the hood

**Merge by function, git first.** weft is a [git merge driver](https://git-scm.com/docs/gitattributes#_defining_a_custom_merge_driver) for `*.ts *.tsx *.js *.jsx *.mjs *.cjs *.css *.scss *.md *.json`, so every `merge`, `rebase`, `pull` and `cherry-pick` goes through it. Git's own merge runs first. Only where git stops does weft try resolutions it can check: complete blocks added at the same spot (keep both), separate edits to neighbouring lines (apply both), renames of different names on one line (apply both), and merging by named piece (functions, classes, each method, CSS rules, Markdown sections, JSON settings). A result is only used if every piece keeps its order and the brackets balance. Otherwise it stops, with function-sized conflicts. If weft itself crashes, git's plain merge takes over.

**Catch "passes alone, breaks together".** Before main moves, weft compares what main changed with what your branch changed: a removed or renamed name your new code still uses, a changed signature you call, a function main deleted that you edited. An exact rename meeting the other side's new code is carried over automatically. Anything else is refused with a plain explanation. Then your own checks run on the combined code (`git config weft.check "npm test"`, or your `check`/`typecheck`/`lint` script). If main already fails that check, the bar is "no new errors".

**Land in batches.** `weft land` is a local merge queue. Whoever holds the lock lands everyone waiting: stacks each branch, runs the checks once, moves main once (only if nobody moved it meanwhile). A failing batch falls back to one at a time so one bad change can't block the rest.

**Rename safely.** `weft rename` works out what a name is (a method of one class, or a top-level function, class, type or constant) and changes only real uses of it: not strings, comments, JSX text, or a same-named field on another object. It follows imports, re-exports, path aliases and whole-module imports. When unsure it refuses and suggests the exact command. Afterwards it runs your check; where the type checker points at a spot weft got wrong, it fixes that spot and checks again; otherwise every file goes back exactly as it was.

**Warn before the collision.** The Claude Code hook runs before every edit, works out which function the edit touches, and tells the agent if another worktree is changing that same function. It never blocks the edit.

## How it compares

| | Function-level merge | Pre-edit warnings | Catches "breaks together" | Safe rename | Local landing queue |
|---|---|---|---|---|---|
| **weft** | ✓ JS/TS/JSX, CSS, Markdown, JSON | ✓ function level | ✓ static check + your checks | ✓ checked, all or nothing | ✓ batches across worktrees |
| [Mergiraf](https://codeberg.org/mergiraf/mergiraf) | ✓ 33 languages (tree-sitter) | – | – | – | – |
| [Weave](https://github.com/Ataraxy-Labs/weave) | ✓ entity level | claims/locks via MCP | – | – | – |
| Merge queues (GitHub, Mergify, Graphite) | – | – | ✓ by running CI | – | server-side, per PR |
| Worktree managers (Conductor, Vibe Kanban) | – | – | – | – | – |

If you only need a better merge across many languages, Mergiraf is excellent. weft is for the whole loop when many agents share one repo.

## Limitations

- **Languages:** code-aware merge and rename cover JavaScript/TypeScript (including JSX), plus CSS, Markdown and JSON for merging. Everything else uses git's normal merge.
- **The breaks-together check is static and name-based.** It catches the common shapes, not every semantic conflict, which is why `land` also runs your checks.
- **Renames need a type check to be fully safe.** Without one, `weft rename` refuses ambiguous names and can't catch its own misses.
- **The pre-edit hook is Claude Code only** for now. Every other command works with any agent or human.
- **The live trials** ran on one laptop and one project, two rounds per arm per size. Treat exact numbers as indicative; the direction held in every round.
- Early software (v0.1). It runs on the author's machine across every repo.

## Reproduce it

```bash
bench/e2e.sh /tmp/w-git && bench/e2e.sh /tmp/w-weft weft   # three agents, plain git vs weft
bench/e2e-land.sh /tmp/w-land                              # breaks-together + simultaneous landing
bench/scaling.sh ~/code/your-ts-repo "6 12 24"            # real agents, both arms (rewrite the tasks in bench/live-big.sh)
bench/landing.sh "6 12 24 48 96"                           # simultaneous landings, no AI
node bench/split.mjs ~/code/repo 300                       # two agents, exact right answers
node bench/stuck.mjs ~/code/repo 300                       # where git gets stuck, and true clashes
node bench/renames.mjs ~/copy-of-repo 60                   # random renames on a copy with weft.check set
node bench/charts.mjs                                      # redraw the charts from bench/results/
```

## License

[MIT](LICENSE)
