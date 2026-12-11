# kempt

**Git for many AI agents working on one repo at once.**

Run a dozen coding agents on one codebase and git becomes the bottleneck. It stops on changes that don't really conflict, lets through changes that break each other, and every untangle costs the agents turns and you money. kempt is one small program that sits on top of git and handles that part. You keep using git exactly as before.

<!--b:chart:turns-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/turns-dark.svg">
  <img alt="Turns per round by agents: 6: plain 62, kempt 25; 12: plain 112, kempt 51; 24: plain 353, kempt 105; 36: plain 639, kempt 165; 48: plain 969, kempt 228" src="docs/charts/turns.svg" width="720">
</picture>
<!--/b-->

With <!--n:live.maxAgents-->48<!--/n--> Claude Code agents working at once on a real TypeScript project, kempt cut the agents' turns by **<!--n:live.turnsCut-->76<!--/n-->%** and the cost by **<!--n:live.costCut-->50<!--/n-->%**. Every task landed either way.

## What it does

- **Merges by function, not by line.** When two agents add different functions at the same spot, git stops and kempt keeps both: <!--n:merge.spotKempt-->97.7<!--/n-->% right in real cases, against git's <!--n:merge.spotGit-->1.2<!--/n-->%. Genuine disagreements still stop. <!--n:merge.wrongKempt-->1<!--/n--> quiet wrong merge in <!--n:merge.cases-->19,903<!--/n--> cases.
- **Catches "passes alone, breaks together".** One agent renames a function while another adds a call to the old name: git merges both and main breaks. kempt spots it before main moves, carries a plain rename over itself, and refuses the rest with a plain note.
- **Renames safely in one step.** `kempt rename old new` changes every real use and nothing else, runs your checks, and puts everything back if they fail. <!--n:renames.tried-->220<!--/n--> random renames, <!--n:renames.broken-->0<!--/n--> left a project broken.
- **Lands everyone together.** `kempt land` is a merge queue on your own machine. Agents that finish together land in one batch with one run of your checks: <!--n:landing.maxAgents-->96<!--/n--> agents in <!--n:landing.batch-->3.1<!--/n--> seconds instead of <!--n:landing.single-->116<!--/n--> one at a time.
- **Runs slow checks once.** Agents don't run your checks themselves: `land` runs them once per batch, never twice on the same code, and finds a broken change using just the fast step that failed. With <!--n:checksLive.agents-->20<!--/n--> real agents and a slow check, the slow step ran <!--n:checksLive.slowNow-->27<!--/n--> times instead of <!--n:checksLive.slowBefore-->56<!--/n--> over <!--n:checksLive.rounds-->2<!--/n--> rounds; one broken change among <!--n:checks.n-->12<!--/n--> costs <!--n:checks.brokenNow-->444<!--/n--> seconds instead of <!--n:checks.brokenBefore-->1272<!--/n-->.
- **Won't let one agent wipe out another's work.** Before main moves, kempt checks what the landing does to the lines other agents landed in the last 6 hours. If it would remove most of one of their commits (a squash with `git reset --soft main` onto a stale tree, a file rewritten from an old copy), it refuses, names the commit, and tells its owner. Real reverts and moved code go through; `--replaces <commit>` says you mean it.
- **Warns before a clash.** Before an agent edits, a Claude Code hook tells it if another agent is changing the same function. It never blocks the edit.

## Install

Needs git. On a Mac or Linux:

```bash
curl -fsSL https://raw.githubusercontent.com/cameronspears/kempt/main/install.sh | sh
```

This puts kempt in `~/.local/bin`, turns it on for every git repo on your machine, adds the warning hook to Claude Code, and tells your agents how to use it (a marked section of `~/.claude/CLAUDE.md`). With Go installed, `go install github.com/cameronspears/kempt@latest && kempt install` does the same. `kempt off` takes it all out again.

## Use

You start agents as usual, each in its own git worktree. They use three commands, and kempt does the rest:

```bash
kempt sync              # catch up with what the other agents have landed
kempt rename old new    # rename a function, method, class or constant everywhere
kempt land              # put my finished work on main (--squash -m "..." to land it as one commit)
```

For agents other than Claude Code (Cursor, Codex, Aider), `kempt notes >> AGENTS.md` adds the same instructions to your repo.

To see whether kempt is helping in your own work, not just on benchmarks, run `kempt report` (or `kempt report --all` for every repo on your machine). It reads the diaries kempt keeps in each repo: how many merges git couldn't finish, how many of those kempt finished, which files it handed back most, and how your landings went. Nothing leaves your machine.

## How it works

<!--b:chart:how-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/how-dark.svg">
  <img alt="Three agents, each working in its own copy, send their work through kempt, which warns before clashes, renames safely, combines changes by function, checks the combined pieces fit, and puts everyone’s work on main together. Main always works." src="docs/charts/how.svg" width="720">
</picture>
<!--/b-->

kempt is a git merge driver, so every `merge`, `rebase`, `pull` and `cherry-pick` goes through it. Git's own merge always runs first, and kempt only steps in where git stops. Before main moves, kempt checks the combined code for broken names and runs your own checks once for the whole batch, skipping any step that already passed on the exact same code.

- **It never guesses.** When two agents genuinely disagree, it stops and says where.
- **It never second-guesses git.** If git can combine a file on its own, kempt leaves git's result alone.
- **It never puts unchecked work on main.**
- **It never acts on what it didn't understand, and never stops without saying why.** An option it doesn't know is refused, not ignored; when it can't go on, it changes nothing and says what happened and who needs to act.
- **It can be stopped at any moment.** Kill a landing or a sync part-way, even with `kill -9`, and main is whole, no work lands twice, its check stops with it, and the agent's next `kempt land` or `kempt sync` just works.
- **It never locks you in.** It's plain git underneath, and `kempt off` removes it.

[How it works in detail](docs/how-it-works.md) covers every command and each step.

## How it compares

[Mergiraf](https://mergiraf.org) and [Weave](https://github.com/Ataraxy-Labs/weave) also merge code by structure. In the same trial with <!--n:peers.agents-->24<!--/n--> real agents, kempt cut turns by <!--n:peers.kemptTurnsCut-->70<!--/n-->% against plain git, Weave by <!--n:peers.weaveTurnsCut-->40<!--/n-->%, and Mergiraf made no difference. On the same <!--n:peers.cases-->14,864<!--/n--> merges, kempt made <!--n:peers.wrongKempt-->1<!--/n--> quiet wrong merge, Mergiraf <!--n:peers.wrongMergiraf-->74<!--/n-->, Weave <!--n:peers.wrongWeave-->265<!--/n-->. Both cover far more languages than kempt. [The full comparison](docs/proof.md#against-mergiraf-and-weave).

## Limitations

- **Languages:** code-aware merging and renaming cover JavaScript and TypeScript (including JSX), Go, Python and Rust, plus CSS, Markdown, JSON and HTML pages for merging ([each language measured](docs/proof.md#go-python-and-rust)). In a page, each inline script and style is merged as its own language, and two elements added at the same spot are both kept. Everything else uses git's normal merge.
- **The breaks-together check reads names, not meaning.** It catches the common shapes, which is why `land` also runs your checks.
- **The warning hook is Claude Code only.** Every command works with any agent or person.
- **Early software (v0.2)**, measured on one laptop and a few real projects.

## The proof

Every number on this page is written from the measurements in [`bench/results/`](bench/results) by [`bench/charts.mjs`](bench/charts.mjs), and every chart says when it was measured and with which version. On every push, [`bench/safety.sh`](bench/safety.sh) scores kempt's merges against exact right answers on real commits of pinned public repos, and replays every real incident so far. It fails if anything got worse. [The proof](docs/proof.md) has all of it: the trials, the method, and how to repeat each one.

## License

[MIT](LICENSE)
