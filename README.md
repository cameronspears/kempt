# weft

**Git for many AI agents working on one repo at once.**

You give five coding agents five tasks. Each works in its own worktree. Then they all try to land, and git stops them one by one: *conflict, conflict, conflict*. Some "conflicts" are just two agents adding different functions next to each other. Worse, some merges go through cleanly and break the build, because one agent renamed a function another agent just started calling.

weft fixes the whole loop, not just the merge:

```
 warn before editing  →  merge by function  →  catch "breaks together"  →  land one at a time
   (Claude Code hook)      (git merge driver)      (before main sees it)      (checked, atomic)
```

It's plain git underneath. Agents keep using the git commands they already know; weft makes them work when many agents share a repo. No server, no account, no dependencies: about 750 lines of JavaScript.

---

## See it

Three agents edit the same big file and the same notes file at the same time, then land one after another. Same edits, two runs ([`bench/e2e.sh`](bench/e2e.sh) — run it yourself):

```
=== plain git                          === weft
agent A: landed                         agent A: landed
agent B: STUCK in NOTES.md game.ts      agent B: landed
agent C: STUCK in NOTES.md              agent C: landed
changes on main: 3 of 9                 changes on main: 9 of 9
```

Before agent B landed, `weft status` had already told it where the overlap was, down to the function:

```
game.ts  vs agent-A -> same part: check before landing ['Game.placeAt']
game.ts  vs agent-C -> same file, different parts: will merge cleanly
```

And the case git can't see at all. Agent D renames `placeAt` everywhere. Agent E adds a new call to `placeAt`. Each works alone ([`bench/e2e-land.sh`](bench/e2e-land.sh)):

```
plain git: merges D and E cleanly (the result calls a function that no longer exists)
D lands: True
E lands: True     ← weft carried the rename into E's new code: "weft: carry renames into new code (placeAt → placeAtCell)"
```

When the rename is exact (same body, new name), weft carries it over itself and lets your checks confirm. Anything else that breaks together (a removed function, a changed signature) is refused with a plain explanation.

---

## Install

Needs Node 20+ and git.

```bash
npm install -g github:cameronspears/weft
weft install
```

`weft install` turns weft on for every git repo on your machine. It only adds weft's own entries to your global git config and git's default global attributes file, and it runs from a frozen copy in `~/.local/share/weft`, so updating the source never changes what git runs until you `weft install` again.

```bash
weft off
```

puts everything back to plain git. Prefer one repo at a time? Run `weft setup` inside it instead.

### Tell your agents

For **Claude Code**, add the pre-edit warning hook to `~/.claude/settings.json`:

```json
{
  "hooks": {
    "PreToolUse": [
      { "matcher": "Edit|Write|MultiEdit",
        "hooks": [ { "type": "command", "command": "node \"$HOME/.local/share/weft/src/cli.mjs\" hook", "timeout": 10 } ] }
    ]
  }
}
```

(This repo is also a Claude Code plugin: see [`hooks/hooks.json`](hooks/hooks.json).)

Then tell your agents how to land. Paste this into your `CLAUDE.md` or `AGENTS.md`:

```markdown
## Git with several agents (weft)
- Before starting work in a worktree, and before landing: `weft sync`. If it's stuck, it names
  the function and what each side was doing: keep both intents.
- To put finished work on main: `weft land` (`--push` to push too). Don't merge or push to main
  by hand. If `land` refuses, fix what it names, commit, and land again.
- If a hook says another agent is changing the same function, change something else if you can,
  keep the edit small, and land soon.
```

Works with any agent that can run a shell command; the hook is Claude Code–specific today.

---

## Commands

| Command | What it does |
|---|---|
| `weft install` / `weft off` | Turn weft on or off for every repo on this machine |
| `weft setup` | Turn it on for the current repo only |
| `weft status` | Where am I, how far behind main, and which other worktrees are changing the **same functions** |
| `weft sync` | Catch up with main. If truly stuck: which function, plus what each side's commits say they were doing |
| `weft land [--push]` | Put my branch on main through a local merge queue: batch everyone waiting → breaks-together check → checks once → move main |
| `weft commit -m "…" [files]` | Commit, and fold in changes a pre-commit hook made after staging (a classic silent trap) |
| `weft diary` | Every merge weft made in this repo and how it went |
| `weft hook` | The Claude Code pre-edit hook (reads the tool call on stdin) |

Everything prints JSON, because the main reader is an agent.

---

## How it works

### 1. Git first, then weft where git gives up
weft is a [git merge driver](https://git-scm.com/docs/gitattributes#_defining_a_custom_merge_driver): every `merge`, `rebase`, `pull` and `cherry-pick` goes through it for `*.ts *.tsx *.js *.jsx *.mjs *.cjs *.css *.scss *.md *.json`. It runs in a strict order:

1. **Git's own merge first.** If git merges a file cleanly, that result is used untouched. So weft can't change a merge git already gets right.
2. **Only where git stops**, weft tries resolutions it can check:
   - **Both sides added new, complete blocks at the same spot** (two agents adding a method next to the same anchor, two rules appended to the same list): keep both, in place.
   - **Each side changed different lines that merely touch**: apply both, the same rule as JetBrains' "resolve simple conflicts". Two edits to the same line, or two insertions at the same point, still stop.
   - **Merge by named piece**: code is split into functions, classes, types and each method inside a class (a small dependency-free scanner that understands strings, template literals, regexes, comments and JSX). CSS splits by rule (and inside `@media` blocks). Markdown splits by section. A piece renamed on one side keeps its identity, so two edits to it are a clash, not a duplicate. The result is only used if it keeps every piece from both sides in that side's order and its brackets still balance.
   - **JSON** merges setting by setting (two agents adding different dependencies). Lock files are left to git.
3. **Otherwise it stops** and hands back the conflict, with smaller, function-sized conflict blocks when it has them.

If weft itself crashes, the driver falls back to `git merge-file`, so a bug can't leave a half-merged file.

### 2. Catch "passes alone, breaks together"
The bug that worries people most about parallel agents is the one git calls a clean merge. Before `weft land` moves main, it compares what main changed with what your branch changed:

- main **removed or renamed** something your new code uses (and it now appears nowhere on main),
- you removed something main's new code uses,
- main **changed a function's parameters** and you added calls to it (only for names defined once, so `render` in a React app doesn't cry wolf),
- main **deleted** a function your branch edited.

If the only problems are **exact renames** meeting the other side's new code (the function's body is unchanged apart from its name, ignoring spacing), weft rewrites just those new lines to the new name and commits that as its own step. Anything else is refused with a plain explanation.

Then it runs the project's own checks on the combined code: `git config weft.check "npm test"`, or by default the first of the `check`, `typecheck`, `type-check` and `lint` scripts that `package.json` defines.

### 3. Land in batches
`weft land` is a local merge queue. Every agent that runs it joins the queue; whoever holds the lock (shared by all worktrees, stale locks cleared) takes **everyone waiting**, stacks each branch on main in turn (code-aware merge, breaks-together check, rename carry), runs your checks **once** on the result, and moves main once, only if it hasn't moved since. If a batch fails its checks, it falls back to one branch at a time so one bad change can't block the rest. Main never gets a combination nobody tested. No server, no PRs required.

With a one-second check, 48 agents landing at the same instant take 12.4 s with batches against 62.8 s one at a time ([`bench/landrush.sh`](bench/landrush.sh)). Two renames on one line, and a rename next to another agent's new code, now merge too.

### 4. Warn before the collision
The Claude Code hook runs before every edit. It works out which function the edit touches and whether any other worktree has unlanded changes to that same function, then hands the agent a note (it never blocks the edit):

> Heads up from weft: another agent is changing the same part of game.ts. agent-A (worktree …/A) has unlanded changes to Game.placeAt. Edits to different functions merge cleanly; edits to the same lines will clash…

It's fast enough to run on every edit. A worktree whose copy of the file matches any version main has ever had is skipped without starting git; worktrees untouched for 3 days count as abandoned; results are cached by commit and content. With 49 worktrees it takes about a second.

---

## Results

### Real agents, head to head
Six real Claude Code agents (Sonnet) got six overlapping tasks on one small project, all at once, each in its own worktree: two add a method at the same spot, one renames a method another starts calling, two append to the same notes list and edit the same stylesheet. Same tasks, same model, same instructions apart from how to land. Run it yourself: [`bench/live.sh`](bench/live.sh).

| Average per round | plain git (4 rounds) | weft (3 rounds) |
|---|---|---|
| Tasks on main, tests passing | 6 of 6 | 6 of 6 |
| Wall time | 42 s | **24 s** |
| Cost | $1.24 | **$0.90** |
| Agent turns | 111 | **58** |

Agents are good enough to untangle git conflicts themselves, so plain git still got everything landed. The cost is the untangling: with plain git, every agent hit conflicts and some looped through rebase, fix, retry for 30+ turns. With weft the merges just happened, and in 2 of 3 rounds `weft land` refused the rename because another agent's new method still called the old name; the agent fixed it and landed. weft's worst round beat plain git's best on time and cost.

One more difference showed up: plain git's landing step reaches into the main checkout, which sandboxed agents may not be allowed to touch (one agent was blocked by its own permissions). `weft land` runs from the agent's own worktree.

**Twelve agents on a real project.** The same setup on a copy of a real TypeScript game (one 7,700-line file everyone touches), 12 tasks at once: four agents adding code at the same two spots, two renames each paired with an agent that starts calling the old name, two agents appending to the same list, two editing other docs. Checked by the project's own type check. ([`bench/live-big.sh`](bench/live-big.sh))

| Average per round, 12 agents | plain git (2 rounds) | weft (2 rounds) |
|---|---|---|
| Tasks on main, type check passing | 12 of 12 | 12 of 12 |
| Wall time | 41 s | **26 s** |
| Cost | $2.27 | **$1.61** |
| Agent turns | 176 | **76** |

The first weft rounds here (29 s, $1.67, 94 turns) showed where agents still lost time: a rename agent refused at landing, going back to fix another agent's new call. weft now carries exact renames over itself; in the two rounds above it did so for both renames, every time.

**Twenty-four agents.** The same project with twice the tasks: four agents adding code at the same two spots of the big class, two more adding to another class, three renames (one of a name that's also an everyday word all over the comments) each paired with an agent that starts calling the old name, four agents appending to the same list, and so on.

| Average per round, 24 agents | plain git (2 rounds) | weft (2 rounds) |
|---|---|---|
| Tasks on main, type check passing | 24 of 24 | 24 of 24 |
| Wall time | 58.5 s | **45 s** |
| Cost | $5.00 | **$3.18** |
| Agent turns | 422 | **170** |

Turns saved grow with the number of agents: 48% at 6, 57% at 12, 60% at 24. Each trial round also turned up something to fix, fixed before the rounds above: a rename next to another agent's new method, two renames on one line, a false "main deleted this" when main had only renamed it.

Few rounds on one project: treat the exact numbers as indicative, not as a guarantee.

### Merging, scored against the right answer
Most merge benchmarks only count "did it finish". A merge that finishes *wrong* is worse than one that stops, so weft is measured against exact right answers built from real history ([`bench/split.mjs`](bench/split.mjs), [`bench/stuck.mjs`](bench/stuck.mjs)). Take a real commit and give part of it to one "agent" and part to another, both starting from the commit's parent. The real commit is the right answer. 20,427 cases from 604 real commits in three repos (TypeScript, React, JavaScript, CSS, Markdown, JSON):

| Two agents… | Cases | plain git right | weft right | weft stuck | weft wrong |
|---|---|---|---|---|---|
| edit different spots of a file | 3,449 | 99.9% | **100.0%** | 0.0% | 0 |
| each add a new block at the same spot | 1,753 | 0.2% | **97.2%** | 1.7% | 20 ¹ |
| change neighbouring lines | 1,863 | 0.0% | **99.5%** | 0.5% | 0 |
| change the same lines differently (must stop) | 13,362 | 100% stopped | **100.0% stopped** | – | 2 ² |

¹ 19 of these are cases where git itself merges cleanly but differently from the real commit; weft passes git's clean result through unchanged, so plain git gets the same 19 wrong. One is weft's own (CSS, where the added block began mid-rule).
² Both are edge cases: two sides replacing the same blank line with different text, and one test case that wasn't valid CSS.

So weft made **3 wrong merges of its own in 20,427** cases.

The benchmark found real bugs in earlier versions of weft: statements reordered in a script, duplicated functions when both sides renamed one, blank lines lost. All three were fixed and re-measured. That's why git now runs first.

On real agent branches, most remaining conflicts are genuine: two agents renaming the same design token differently, or one adding an argument another removed. No merger should guess those. weft stops on them and its pre-edit warning exists to stop them happening.

### Real agent branches
On real agent branches from seven private repos (TypeScript/React apps and a 7,700-line game file), re-merged read-only with [`bench/branches.mjs`](bench/branches.mjs), plain git and weft both stopped on 33 of 71 recent merges. Every remaining conflict there was a genuine disagreement (above), so stopping was right. The splitter reads 2,294 of 2,299 JS/TS files and all 98 CSS files losslessly; the rest fall back to git.

The breaks-together check ([`bench/semantic.mjs`](bench/semantic.mjs)) flagged 3 of 50 recent real branches. The flags checked by hand were real bugs: for example, a branch still using a component that main had deleted, which would have broken the page.

Honest notes: function-level merge helps most on fresh parallel work. Long-abandoned branches (hundreds of commits behind, files deleted on one side) barely improve; for those the answer is landing sooner, which is what `weft land` is for.

---

## How it compares

| | Function-level merge | Pre-edit warnings | Catches "breaks together" | Local landing queue |
|---|---|---|---|---|
| **weft** | ✓ JS/TS/JSX, CSS, Markdown, JSON | ✓ function level | ✓ static check + your checks | ✓ across worktrees |
| [Mergiraf](https://codeberg.org/mergiraf/mergiraf) | ✓ 33 languages (tree-sitter) | – | – | – |
| [Weave](https://github.com/Ataraxy-Labs/weave) | ✓ entity level | claims/locks via MCP | – | – |
| Merge queues (GitHub, Mergify, Graphite…) | – | – | ✓ by running CI | server-side, per PR |
| Worktree managers (Conductor, Vibe Kanban…) | – | – | – | – |

If you only need a better merge for many languages, Mergiraf is excellent. weft is for the whole loop when many agents share one repo on one machine.

---

## Limitations

- **Languages**: code-aware merge covers JavaScript/TypeScript (incl. JSX), CSS, Markdown and JSON. Everything else uses git's normal merge.
- **The breaks-together check is static and name-based.** It catches the common shapes, not every semantic conflict. That's why `land` also runs your checks.
- **Clean ≠ correct**: an automatic merge is only as right as its inputs. weft keeps a diary (`weft diary`) so every merge it made can be traced.
- **The pre-edit hook is Claude Code only** for now. Every other command works with any agent or human.
- Early software (v0.1). It runs on the author's machine across every repo; expect rough edges.

## Tests

```bash
bench/e2e.sh /tmp/w-git            # three agents, plain git
bench/e2e.sh /tmp/w-weft weft      # same edits with weft
bench/e2e-land.sh /tmp/w-land      # breaks-together + simultaneous landing
bench/live.sh /tmp/live-plain plain # six real Claude Code agents (costs about $1 a run)
bench/live.sh /tmp/live-weft weft
AGENTS=24 bench/live-big.sh /tmp/big weft ~/code/your-ts-repo   # up to 24 agents on a copy of your repo
bench/landrush.sh /tmp/rush 48 1   # 48 simultaneous landings, no AI
```

Point the others at your own repos (read-only):

```bash
MAIN_ONLY=1 MAX_BEHIND=50 node bench/branches.mjs ~/code/repo-a ~/code/repo-b
MAX_BEHIND=50 node bench/semantic.mjs ~/code/repo-a
node bench/split.mjs ~/code/repo-a 300      # two agents, exact right answers: weft must never be worse than git
node bench/stuck.mjs ~/code/repo-a 300      # where git gets stuck: same-spot, neighbouring lines, true clashes
node bench/roundtrip.mjs ~/code/repo-a HEAD
node bench/diff3check.mjs ~/code/repo-a src/big-file.ts 200
```

## License

[MIT](LICENSE)
