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
E lands: False
  refused at: breaks-together check - main removed or renamed `placeAt`, and your new code still uses it
```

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
| `weft land [--push]` | Put my branch on main: lock → catch up → breaks-together check → project checks → move main → unlock |
| `weft commit -m "…" [files]` | Commit, and fold in changes a pre-commit hook made after staging (a classic silent trap) |
| `weft diary` | Every merge weft made in this repo and how it went |
| `weft hook` | The Claude Code pre-edit hook (reads the tool call on stdin) |

Everything prints JSON, because the main reader is an agent.

---

## How it works

### 1. Merge by function, not by line
Git merges line by line, so two agents adding different methods at the same spot "conflict". weft is a [git merge driver](https://git-scm.com/docs/gitattributes#_defining_a_custom_merge_driver): every `merge`, `rebase`, `pull` and `cherry-pick` goes through it for `*.ts *.tsx *.js *.jsx *.mjs *.cjs *.md *.json`.

- **Code** is split into named pieces: top-level functions, classes, types, and each method inside a class. A small dependency-free scanner handles strings, template literals, regexes, comments and JSX.
- Pieces merge **by name**. Different pieces never conflict. A piece moved by one side and edited by the other still merges.
- Only two edits to the *same* piece fall back to a three-way line merge, run in-process (it agrees with `git merge-file` on 597 of 600 real cases and is 2–50× faster).
- **Markdown** merges by section; when both sides only *added* lines to a section, both are kept.
- **JSON** merges setting by setting, so two agents adding different dependencies to `package.json` is fine. Lock files are left to git.

Safety nets: if a file can't be read cleanly, or the merged code comes out with unbalanced brackets, weft hands the file to git's normal merge. If weft itself crashes, the driver falls back to `git merge-file`. **It is never worse than plain git** at finishing a merge.

### 2. Catch "passes alone, breaks together"
The bug that worries people most about parallel agents is the one git calls a clean merge. Before `weft land` moves main, it compares what main changed with what your branch changed:

- main **removed or renamed** something your new code uses (and it now appears nowhere on main),
- you removed something main's new code uses,
- main **changed a function's parameters** and you added calls to it (only for names defined once, so `render` in a React app doesn't cry wolf),
- main **deleted** a function your branch edited.

Then it runs the project's own checks on the combined code: `git config weft.check "npm test"`, or by default the first of the `check`, `typecheck`, `type-check` and `lint` scripts that `package.json` defines.

### 3. Land one at a time
`weft land` takes a lock shared by all worktrees of the repo (stale locks from dead processes are cleared), rebases onto main, runs the checks, and moves main only if it hasn't moved since: a compare-and-swap on the ref, or a fast-forward of the checkout that has main. Main never gets a combination nobody tested. No server, no PRs required.

### 4. Warn before the collision
The Claude Code hook runs before every edit. It works out which function the edit touches and whether any other worktree has unlanded changes to that same function, then hands the agent a note (it never blocks the edit):

> Heads up from weft: another agent is changing the same part of game.ts. agent-A (worktree …/A) has unlanded changes to Game.placeAt. Edits to different functions merge cleanly; edits to the same lines will clash…

It's fast enough to run on every edit. A worktree whose copy of the file matches any version main has ever had is skipped without starting git; worktrees untouched for 3 days count as abandoned; results are cached by commit and content. With 49 worktrees it takes about a second.

---

## Results

On **real agent branches** from seven private repos (TypeScript/React apps and a 7,700-line game file), re-merged read-only with [`bench/branches.mjs`](bench/branches.mjs):

| | plain git | weft |
|---|---|---|
| Recent branches (≤50 commits behind main): merges stuck | 33 of 81 | **27 of 81** |
| Conflicting files resolved automatically | – | **26 of 90** |
| Files the splitter reads losslessly | – | **2,294 of 2,299** (the rest fall back to git) |

The breaks-together check ([`bench/semantic.mjs`](bench/semantic.mjs)) flagged 3 of 50 recent real branches. The flags checked by hand were real bugs: for example, a branch still using a component that main had deleted, which would have broken the page.

Honest notes: function-level merge helps most on fresh parallel work. Long-abandoned branches (hundreds of commits behind, files deleted on one side) barely improve; for those the answer is landing sooner, which is what `weft land` is for.

---

## How it compares

| | Function-level merge | Pre-edit warnings | Catches "breaks together" | Local landing queue |
|---|---|---|---|---|
| **weft** | ✓ JS/TS/JSX, Markdown, JSON | ✓ function level | ✓ static check + your checks | ✓ across worktrees |
| [Mergiraf](https://codeberg.org/mergiraf/mergiraf) | ✓ 33 languages (tree-sitter) | – | – | – |
| [Weave](https://github.com/Ataraxy-Labs/weave) | ✓ entity level | claims/locks via MCP | – | – |
| Merge queues (GitHub, Mergify, Graphite…) | – | – | ✓ by running CI | server-side, per PR |
| Worktree managers (Conductor, Vibe Kanban…) | – | – | – | – |

If you only need a better merge for many languages, Mergiraf is excellent. weft is for the whole loop when many agents share one repo on one machine.

---

## Limitations

- **Languages**: code-aware merge covers JavaScript/TypeScript (incl. JSX), Markdown and JSON. Everything else uses git's normal merge.
- **The breaks-together check is static and name-based.** It catches the common shapes, not every semantic conflict. That's why `land` also runs your checks.
- **Clean ≠ correct**: an automatic merge is only as right as its inputs. weft keeps a diary (`weft diary`) so every merge it made can be traced.
- **The pre-edit hook is Claude Code only** for now. Every other command works with any agent or human.
- Early software (v0.1). It runs on the author's machine across every repo; expect rough edges.

## Tests

```bash
bench/e2e.sh /tmp/w-git            # three agents, plain git
bench/e2e.sh /tmp/w-weft weft      # same edits with weft
bench/e2e-land.sh /tmp/w-land      # breaks-together + simultaneous landing
```

Point the others at your own repos (read-only):

```bash
MAIN_ONLY=1 MAX_BEHIND=50 node bench/branches.mjs ~/code/repo-a ~/code/repo-b
MAX_BEHIND=50 node bench/semantic.mjs ~/code/repo-a
node bench/roundtrip.mjs ~/code/repo-a HEAD
node bench/diff3check.mjs ~/code/repo-a src/big-file.ts 200
```

## License

[MIT](LICENSE)
