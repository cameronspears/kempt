# What we measured

[Back to the README](../README.md)

## Six release cases

We ran [six small examples](../bench/release_cases.py) against v0.3.0 and the v0.4.0 release candidate. Each example starts with two branches. We put the first change on main and ask Kempt to land the second. The project check always passes, so only Kempt can catch a bad combination.

<!--b:chart:decisions-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/decisions-dark.svg">
  <img alt="Same command (v0.3.0 / v0.4.0) Missed clash / Stopped. Two commands (v0.3.0 / v0.4.0) Kept both / Kept both. Same import name (v0.3.0 / v0.4.0) Missed clash / Stopped. Two import names (v0.3.0 / v0.4.0) Kept both / Kept both. Two JSON fields (v0.3.0 / v0.4.0) False alarm / Kept both. Same JSON field (v0.3.0 / v0.4.0) Stopped / Stopped" src="charts/decisions.svg" width="720">
</picture>
<!--/b-->

Kempt v0.3.0 let two Python changes hide earlier work and stopped a safe JSON merge. The v0.4.0 build stopped both Python conflicts and merged the separate JSON edits. Both builds also kept two independent commands, kept two independent imports, and refused competing edits to one JSON field.

We repeated each case seven times on one Mac and alternated which binary went first. We checked the resulting file for a merge and checked that main stayed put for a refusal. The chart counts each distinct case once. These examples target known problems and can't predict a success rate for a new project.

For the two safe Python cases, median time from starting the land command to its exit went from <!--n:cases.oldMs-->180.5<!--/n--> ms to <!--n:cases.newMs-->193.5<!--/n--> ms. The [raw results](../bench/results/release-cases.json) include all attempts. To repeat the run with [release binaries](https://github.com/cameronspears/kempt/releases), run this from the project root.

```sh
python3 bench/release_cases.py /path/to/v0.3.0 /path/to/v0.4.0
```

## Earlier benchmarks

The results below cover earlier builds. The agent trials predate `kempt team`. Read each chart's date and commit before comparing results. [The chart generator](../bench/charts.mjs) reads [committed measurements](../bench/results) and flags stale results. Run `node bench/charts.mjs --check` to check the generated sections.

- [Real agents working at once](#real-agents-working-at-once)
- [Landing many agents at the same instant](#landing-many-agents-at-the-same-instant)
- [Slow checks, run once](#slow-checks-run-once)
- [How fast each command is](#how-fast-each-command-is)
- [Merges, scored against the right answer](#merges-scored-against-the-right-answer)
- [Safe renames](#safe-renames)
- ["Passes alone, breaks together", on real branches](#passes-alone-breaks-together-on-real-branches)
- [Go, Python and Rust](#go-python-and-rust)
- [Against Mergiraf and Weave](#against-mergiraf-and-weave)
- [The safety net, on every push](#the-safety-net-on-every-push)
- [Repeat it yourself](#repeat-it-yourself)

## Real agents working at once

Real Claude Code agents (Sonnet), each in its own worktree, all started at the same moment on a copy of a real TypeScript game with one 7,700-line file everyone touches. The tasks collide the way real work does: agents adding methods at the same spot, three renames each paired with an agent that starts calling the old name (one renames a method used 49 times), agents appending to the same list, editing the same stylesheet. Same tasks, model and instructions in both arms, apart from how to land. <!--n:live.rounds-->2<!--/n--> rounds per arm per size, arms alternated. The project's own type check must pass on main at the end. ([`bench/scaling.sh`](../bench/scaling.sh))

<!--b:table:live-->
| Agents at once | Tasks landed | Turns (git → kempt) | Cost (git → kempt) | Time (git → kempt) | Slowest agent |
|---|---|---|---|---|---|
| 6 | all, both | 62 → **25** (−60%) | $0.89 → **$0.65** (−28%) | 52 s → **23 s** | 22 → **6** turns |
| 12 | all, both | 112 → **51** (−55%) | $1.73 → **$1.29** (−25%) | 56 s → **23 s** | 20 → **7** turns |
| 24 | all, both | 353 → **105** (−70%) | $4.25 → **$2.64** (−38%) | 118 s → **56 s** | 40 → **10** turns |
| 36 | all, both | 639 → **165** (−74%) | $7.01 → **$3.96** (−43%) | 125 s → **76 s** | 54 → **13** turns |
| 48 | all, both | 969 → **228** (−76%) | $10.34 → **$5.20** (−50%) | 205 s → **151 s** | 53 → **22** turns |
<!--/b-->

<!--b:chart:cost-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/cost-dark.svg">
  <img alt="Cost per round by agents: 6: plain $0.89, kempt $0.65; 12: plain $1.73, kempt $1.29; 24: plain $4.25, kempt $2.64; 36: plain $7.01, kempt $3.96; 48: plain $10.34, kempt $5.20" src="charts/cost.svg" width="720">
</picture>
<!--/b-->

<!--b:chart:time-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/time-dark.svg">
  <img alt="Seconds per round by agents: 6: plain 52, kempt 23; 12: plain 56, kempt 23; 24: plain 118, kempt 56; 36: plain 125, kempt 76; 48: plain 205, kempt 151" src="charts/time.svg" width="720">
</picture>
<!--/b-->

<!--b:chart:slowest-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/slowest-dark.svg">
  <img alt="Slowest agent's turns by agents: 6: plain 22, kempt 6; 12: plain 20, kempt 7; 24: plain 40, kempt 10; 36: plain 54, kempt 13; 48: plain 53, kempt 22" src="charts/slowest.svg" width="720">
</picture>
<!--/b-->

- **Plain git's waste grows faster than the team.** From <!--n:live.minAgents-->6<!--/n--> to <!--n:live.maxAgents-->48<!--/n--> agents (<!--n:live.sizeGrowth-->8<!--/n-->×), plain git's turns grew <!--n:live.gitTurnGrowth-->16<!--/n-->×; kempt's grew <!--n:live.kemptTurnGrowth-->9<!--/n-->×, close to the extra work.
- **The tail is where git hurts.** A round ends when its slowest agent does. With plain git someone is always stuck in a rebase-fix-retry loop (<!--n:live.slowestGit-->53<!--/n--> turns at <!--n:live.maxAgents-->48<!--/n--> agents). With kempt the slowest agent took <!--n:live.slowestKempt-->22<!--/n-->.
- **Wall time** includes one laptop running every agent and every type check, so it's the noisiest measure.
- **When:** <!--n:live.stamp-->measured 1 December 2026 · kempt 2f1272d, 7d00ce7, 592208e<!--/n-->. These trials cost real money, so they haven't been re-run since. kempt gives the same merge and rename answers today; landing has become faster since.

## Landing many agents at the same instant

N branches all run `kempt land` at the same instant, with a one-second project check. No AI involved. One at a time, the queue grows by a check per agent. kempt lands everyone waiting in one batch with one run of the checks: each agent says it's coming the moment it runs `kempt land`, and the first leader waits for those on their way. "One at a time" is kempt's last one-at-a-time version, from git history. ([`bench/landing.sh`](../bench/landing.sh))

<!--b:chart:landing-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/landing-dark.svg">
  <img alt="Seconds until all are on main: 6 agents: one at a time 7.2 s, kempt batches 1.2 s; 12 agents: one at a time 14.5 s, kempt batches 1.2 s; 24 agents: one at a time 29.1 s, kempt batches 1.5 s; 48 agents: one at a time 58 s, kempt batches 1.9 s; 96 agents: one at a time 116 s, kempt batches 3.1 s." src="charts/landing.svg" width="720">
</picture>
<!--/b-->

<!--n:landing.maxAgents-->96<!--/n--> agents land in **<!--n:landing.batch-->3.1<!--/n--> seconds instead of <!--n:landing.single-->116<!--/n-->**, about <!--n:landing.times-->37<!--/n-->× faster, and every change ends up on main both ways. Both lines were measured in one run on a 4-vCPU Linux VM; kempt's is the median of 5 runs, <!--n:landing.stamp-->measured 4 December 2026 · kempt c2a6590<!--/n-->.

## Slow checks, run once

Real projects have slow checks. The game these tests use checks itself with a type check and four simulations: <!--n:checks.realMin-->91<!--/n--> to <!--n:checks.realMax-->306<!--/n--> seconds over <!--n:checks.realRuns-->3<!--/n--> runs on this laptop, depending on how busy it was, with the biggest simulation using about 2.6 GB of memory. So these tests use a check of the same shape: the real type check, then a simulation stood in for by a wait of about the same length, so time is real but memory isn't (on this 16 GB laptop, 48 real simulations at once would mostly be waiting on each other).

**No AI.** <!--n:checks.n-->12<!--/n--> branches of the game land at the same instant, with a <!--n:checks.sim-->175<!--/n-->-second simulation step. "Before" is kempt b254067, which ran the whole check once per change when it had to find a bad one. ([`bench/checks.sh`](../bench/checks.sh))

<!--b:table:checks-->
| Branches landing at once | Time (before → now) | Slow step runs | Type check runs | Landed |
|---|---|---|---|---|
| all good | 357 s → 357 s | 2 → 2 | 2 → 2 | 12 → 12 of 12 |
| one with a type error | 1272 s → 444 s | 7 → 2 | 9 → 9 | 7 → 11 of 12 |
<!--/b-->

With one broken change, the batch fails the type check in a second or two. kempt then splits the batch in half and tests each half with the type check only, finds the broken change, and runs the slow step once for the rest: **<!--n:checks.brokenBefore-->1272<!--/n--> s → <!--n:checks.brokenNow-->444<!--/n--> s** (<!--n:checks.brokenTimes-->2.9<!--/n-->×), and the slow step ran <!--n:checks.slowBefore-->7<!--/n--> times → <!--n:checks.slowNow-->2<!--/n-->. Before, it ran once per change, so the gap grows with the batch. <!--n:checks.stamp-->measured 2 December 2026 · kempt 4a1bb52<!--/n-->.

When every change is good there is nothing to save: one batch, one check, the same time. Before also told only 7 of the 12 agents their change landed: the other waits gave up after 10 minutes while the hunt went on. Now an agent waits up to an hour.

**Real agents.** <!--n:checksLive.agents-->20<!--/n--> Claude Code agents on the same tasks as above, with a <!--n:checksLive.sim-->60<!--/n-->-second simulation step. Before: agents run the check, then land, and `land` runs it again on the combined code. Now: agents land, and `kempt land` runs the check (the only change in their instructions); `kempt rename` runs only the type check. <!--n:checksLive.rounds-->2<!--/n--> rounds per arm, taking turns. ([`bench/live-big.sh`](../bench/live-big.sh) with `SIM_S=60 AGENTS=20`, and `ONCE=1` for now)

<!--b:table:checksLive-->
| Round | kempt | Last agent started | Time | Slow step runs | Checking time | Cost |
|---|---|---|---:|---:|---:|---:|
| a | before | 408 s after the first | 688 s | 30 | 31 min | $2.75 |
| a | now | 1065 s after the first | 1227 s | 19 | 20 min | $2.79 |
| b | before | 30 s after the first | 447 s | 26 | 27 min | $2.85 |
| b | now | 150 s after the first | 359 s | 8 | 8 min | $2.75 |
<!--/b-->

- **Slow step runs, all rounds: <!--n:checksLive.slowBefore-->56<!--/n--> → <!--n:checksLive.slowNow-->27<!--/n--> (<!--n:checksLive.slowTimes-->2.1<!--/n-->× fewer).** Checking time across the laptop: <!--n:checksLive.minBefore-->58<!--/n--> minutes → <!--n:checksLive.minNow-->28<!--/n-->. What's left is one run per landing batch. Batches form only when agents finish close together: in round a, the "now" agents started one by one over 18 minutes, so most landed alone and each needed its own run.
- **Time isn't a fair comparison here.** Claude Code didn't start all the agents at once (see "last agent started"), and the late starts hit the "now" arm harder in both rounds. Even so, round b finished sooner with kempt checking once.
- **Cost, all rounds: $<!--n:checksLive.costBefore-->5.60<!--/n--> → $<!--n:checksLive.costNow-->5.54<!--/n-->**, about the same. Both arms landed <!--n:checksLive.landed-->every task in every round, with the check passing<!--/n-->.
- **Not measured:** real simulations in parallel. Before, every agent runs its own; on this laptop they'd queue for memory, so the real gap is larger than this test shows.
- **When:** <!--n:checksLive.stamp-->measured 2 December 2026 · kempt b254067, 4a1bb52<!--/n-->. Earlier 48-agent rounds stay in the results file but are left out, each with its reason: the first "now" round ran before `kempt rename` was limited to the type check, and later rounds timed Claude Code starting sessions in waves rather than kempt.

## How fast each command is

24 agents in worktrees of a real TypeScript project, each with its own edits to the biggest file, the one everyone touches (half committed, half not). Each command runs 5 times; the table shows the best of the repeat runs, <!--n:speed.stamp-->measured 4 December 2026 · kempt c2a6590<!--/n-->. ([`bench/speed.mjs`](../bench/speed.mjs))

<!--b:table:speed-->
| Command | Before (Node) | Faster Node | Go | Go, tuned | Now |
|---|---|---|---|---|---|
| `kempt status` | 2.5 s | 98 ms | 44 ms | 18 ms | 11 ms |
| Edit hook (before every edit) | 222 ms | 59 ms | 17 ms | 7 ms | 6 ms |
| `kempt rename --dry-run` | 160 ms | 139 ms | 22 ms | 28 ms | 14 ms |
| Merge, one file git can't do | 88 ms | 68 ms | 17 ms | 12 ms | 6 ms |
| `kempt sync` (already up to date) | 173 ms | 64 ms | 32 ms | 7 ms | 5 ms |
| 24 agents run `kempt land` at once | 26 s | 9.3 s | 1.7 s | 1.5 s | 1.1 s |
<!--/b-->

All versions give identical output. The Node columns were measured together in one run, and "Go" in a later one, on a laptop with a 7,700-line file. "Go, tuned" and "Now" were measured together, three runs each, on a 4-vCPU Linux VM with an 11,500-line file; the landing row there is the median of the three. The merge row is a file git gets stuck on, run the way git runs it. With many agents, `land` mostly waits on git and on the project's own check (this test skips the check).

## Merges, scored against the right answer

Most merge benchmarks count "did it finish". A merge that finishes *wrong* is worse than one that stops, so kempt is scored against exact right answers. Take a real commit, give part of it to one "agent" and part to another, both starting from the commit's parent: the real commit is the right answer. <!--n:merge.cases-->19,903<!--/n--> cases from three real projects (TypeScript, React, JavaScript, CSS, Markdown, JSON), <!--n:merge.stamp-->measured 2 December 2026 · kempt a019f2b<!--/n-->. ([`bench/split.mjs`](../bench/split.mjs), [`bench/stuck.mjs`](../bench/stuck.mjs))

<!--b:chart:merge-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/merge-dark.svg">
  <img alt="Edit different spots of a file: git right 3840, stuck 3, wrong 0; kempt right 3842, stuck 1, wrong 0. Each add new code at the same spot: git right 22, stuck 1863, wrong 0; kempt right 1841, stuck 43, wrong 1. Change neighbouring lines: git right 0, stuck 2209, wrong 0; kempt right 2194, stuck 15, wrong 0. Change the same lines differently (should stop): git right 0, stuck 11966, wrong 0; kempt right 0, stuck 11966, wrong 0" src="charts/merge.svg" width="720">
</picture>
<!--/b-->

- **Where git already works, kempt changes nothing.** Git's own merge runs first and a clean git result is used untouched (<!--n:merge.splitGit-->99.9<!--/n-->% right for git, <!--n:merge.splitKempt-->99.97<!--/n-->% for kempt on edits to different spots).
- **Where git stops for no good reason, kempt gets it right:** two agents adding code at the same spot (<!--n:merge.spotKempt-->97.7<!--/n-->%, from git's <!--n:merge.spotGit-->1.2<!--/n-->%) and two agents changing neighbouring lines (<!--n:merge.nbKempt-->99.3<!--/n-->%, from <!--n:merge.nbGit-->0.0<!--/n-->%).
- **Where two agents genuinely disagree, it stops.** No merger should guess between two different edits to the same line. Quiet wrong merges on genuine disagreements: <!--n:merge.clashWrongKempt-->0<!--/n-->.
- **Silently wrong merges: <!--n:merge.wrongKempt-->1<!--/n--> in <!--n:merge.cases-->19,903<!--/n-->.** Everywhere else kempt either got the right answer or stopped.

To keep this fair, both new blocks in either order count as right (two independent additions), and a clash only counts as genuine when both agents replace the same text with different text. Both rules were added after checking the other tools' "wrong" answers by hand; the earlier, stricter versions favoured kempt.

## Safe renames

Renaming is the slowest thing agents do, one edit per call site, and it's where parallel agents break each other. Random functions, methods, classes and constants, each renamed with `kempt rename` on a clean copy and type-checked, <!--n:renames.stamp-->measured 1 December 2026 · kempt d1b7aca<!--/n-->. ([`bench/renames.mjs`](../bench/renames.mjs))

<!--b:chart:renames-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/renames-dark.svg">
  <img alt="TypeScript game (one 7,700-line file): 178 of 180 renamed, 2 undone, 0 broken. React app (1,900 files, type check already failing): 40 of 40 renamed, 0 undone, 0 broken" src="charts/renames.svg" width="720">
</picture>
<!--/b-->

<!--n:renames.tried-->220<!--/n--> random renames, **<!--n:renames.broken-->0<!--/n--> left a project broken**. In the live trials, agents took 7 to 40 turns per rename by hand; with `kempt rename` they took 3 to 6 (counted from the trial logs, not yet in `bench/results/`).

## "Passes alone, breaks together", on real branches

Run on every recent unmerged agent branch in seven real repos, the breaks-together check flagged 3 of 50. The flags checked by hand were real bugs: a branch still using a component main had deleted, which would have broken the page; a branch adding uses of constants main had just removed. ([`bench/semantic.mjs`](../bench/semantic.mjs); this one is a one-off count, not yet in `bench/results/`.)

The benchmarks also found kempt's own bugs, all fixed and re-measured before the numbers above: statements reordered in a script, duplicated functions when both sides renamed one, blank lines lost, a rename next to another agent's new method, two renames on one line, a false "main deleted this" when main had only renamed it, `sync` catching up with a stale remote main, and two git calls started at once both looking up where git lives. That's why git runs first and why every automatic step is checked.

## Go, Python and Rust

The same tests as TypeScript, on real projects in each language: real commits split between two agents and scored against the real commit, and random renames checked by the compiler (Go, Rust) or by the project's own tests plus a scan for undefined names (Python, which has no compiler). Go includes kempt's own history. <!--n:languages.stamp-->measured 4 December 2026 · kempt 9a3a3b7<!--/n-->. ([`bench/languages.mjs`](../bench/languages.mjs))

<!--b:table:languages-->
| Language | Cases | Same spot (git → kempt) | Neighbouring lines (git → kempt) | Same lines, should stop | Silently wrong | Renames kept, checks pass |
|---|---:|---|---|---|---:|---|
| TypeScript | 19,903 | 1.2% → **97.7%** | 0.0% → **99.3%** | always stops | 1 | 218 of 220, 0 broken |
| Go (7 projects) | 5,531 | 0.5% → **96.3%** | 0.0% → **98.9%** | always stops | 0 | 158 of 160, 0 broken |
| Python (4 projects) | 3,535 | 2.7% → **96.4%** | 0.0% → **99.1%** | always stops | 0 | 19 of 20, 0 broken |
| Rust (4 projects) | 1,981 | 11.8% → **95.8%** | 0.0% → **99.6%** | always stops | 0 | 19 of 20, 0 broken |
<!--/b-->

Projects: <!--n:languages.repos-->Go: kempt, cobra, bubbletea, fzf, client_golang, viper, hugo; Python: requests, click, flask, httpx; Rust: fd, ripgrep, bat, axum<!--/n-->. Each language has a small profile ([`lang.go`](../lang.go)) that says what its functions, methods, types and imports look like; the merge, the clash warning, the rename and the breaks-together check are shared. [`bench/e2e-lang.sh`](../bench/e2e-lang.sh) runs the whole loop in each language on every push: six agents rename a function, call the old name, add functions and imports at the same spot, and land at once; every task lands, the rename is carried over, and main passes its check (plain git conflicts on both same-spot pairs).

Python renames are the most careful: with no compiler, a method is renamed only when every `.name` in the project goes through `self`, `cls` or its own class, and a top-level name only in files that import it. Where kempt can't tell, it refuses and says why.

## Against Mergiraf and Weave

[Mergiraf](https://mergiraf.org) (syntax-aware merging for 30 programming languages and 11 file formats) and [Weave](https://github.com/Ataraxy-Labs/weave) (entity-level merging for agents, with its own `weave land`) also tackle merging for parallel agents. Rather than compare feature lists, we ran both through the same tests as kempt, each used the way its own documentation says. Versions tested: Mergiraf 0.20.0 and Weave 0.7.1, the current releases on 1 December 2026.

### Real agents, every tool its own way

<!--n:peers.agents-->24<!--/n--> real Claude Code agents, the same tasks on the same project, all four set-ups interleaved in one batch, two rounds each: plain git; plain git with Mergiraf as the merge driver; Weave set up for the repo and landing with `weave land --onto origin/main --verify-cmd <type check>`; and kempt. Every set-up landed every task in both rounds with the type check passing. <!--n:peers.liveStamp-->measured 1 December 2026 · kempt 7d00ce7<!--/n-->. ([`bench/scaling.sh`](../bench/scaling.sh), `ARMS="plain mergiraf weave kempt …"`)

<!--b:chart:peers-turns-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/peers-turns-dark.svg">
  <img alt="Agent turns per round, 24 agents at once: plain git 353, git + Mergiraf 353, Weave 211, kempt 105." src="charts/peers-turns.svg" width="720">
</picture>
<!--/b-->

<!--b:chart:peers-cost-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/peers-cost-dark.svg">
  <img alt="Cost per round, 24 agents at once: plain git $4.25, git + Mergiraf $4.40, Weave $3.62, kempt $2.64." src="charts/peers-cost.svg" width="720">
</picture>
<!--/b-->

<!--b:chart:peers-time-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/peers-time-dark.svg">
  <img alt="Seconds per round, 24 agents at once: plain git 118 s, git + Mergiraf 109 s, Weave 278 s, kempt 56 s." src="charts/peers-time.svg" width="720">
</picture>
<!--/b-->

- **A better merge alone doesn't change much.** With Mergiraf, agents still go round the same rebase-fix-retry loop to get onto main, so turns and cost match plain git.
- **Weave cuts turns by <!--n:peers.weaveTurnsCut-->40<!--/n-->%**, because its landing step does more of the work. But it lands one agent at a time and retries whenever main has moved, so with agents finishing close together, some waited minutes and were refused three times. Its rounds took <!--n:peers.weaveTimeX-->2.4<!--/n-->× as long as plain git's.
- **kempt cut turns by <!--n:peers.kemptTurnsCut-->70<!--/n-->%, cost by <!--n:peers.kemptCostCut-->38<!--/n-->% and time by <!--n:peers.kemptTimeCut-->53<!--/n-->%.** Most of the difference is batch landing (no queue of retries) and merges that never stop for no reason.

### Merges, every tool on the same cases

The same right-answer benchmark, with each tool run exactly as git runs a merge driver (on real file contents, with the real file name so each tool picks its parser). Replaying a sample inside real `git merge` runs gave the same behavior. <!--n:peers.cases-->14,864<!--/n--> cases, <!--n:peers.stamp-->measured 1 December 2026 · kempt 7d684d0<!--/n-->. "Wrong" means the tool finished the merge quietly and the result is not the right answer: the dangerous outcome, because nobody is told.

<!--b:chart:peers-merge-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/peers-merge-dark.svg">
  <img alt="Edit different spots of a file: plain git right 3465, stopped 3, wrong 0; kempt right 3467, stopped 1, wrong 0; Mergiraf right 3463, stopped 4, wrong 1; Weave right 3123, stopped 322, wrong 23. Each add new code at the same spot: plain git right 22, stopped 1189, wrong 0; kempt right 1186, stopped 24, wrong 1; Mergiraf right 422, stopped 767, wrong 22; Weave right 360, stopped 706, wrong 145. Change neighbouring lines: plain git right 0, stopped 1467, wrong 0; kempt right 1457, stopped 10, wrong 0; Mergiraf right 427, stopped 1025, wrong 15; Weave right 242, stopped 1208, wrong 17. Change the same lines differently (should stop): plain git right 0, stopped 8718, wrong 0; kempt right 0, stopped 8718, wrong 0; Mergiraf right 0, stopped 8682, wrong 36; Weave right 0, stopped 8638, wrong 80" src="charts/peers-merge.svg" width="720">
</picture>
<!--/b-->

<!--b:table:peers-merge-->
| Two agents… | Cases | plain git | kempt | Mergiraf | Weave |
|---|---|---|---|---|---|
| edit different spots of a file | 3,468 | 99.91% right | **99.97% right** | 99.86% right, 1 wrong | 90.1% right, 23 wrong |
| each add new code at the same spot | 1,211 | 1.8% right | **97.9% right, 1 wrong** | 34.8% right, 22 wrong | 29.7% right, 145 wrong |
| change neighbouring lines | 1,467 | 0.0% right | **99.3% right** | 29.1% right, 15 wrong | 16.5% right, 17 wrong |
| change the same lines differently (right answer: stop) | 8,718 | always stops | always stops | 36 merged anyway | 80 merged anyway |
<!--/b-->

- **kempt resolves almost everything git gives up on and almost never guesses wrong:** <!--n:peers.wrongKempt-->1<!--/n--> quiet wrong merge in <!--n:peers.cases-->14,864<!--/n--> (a test case that cuts a CSS rule in half; every tool got that case wrong).
- **Mergiraf is careful but resolves about a third** of the cases git stops on, with <!--n:peers.wrongMergiraf-->74<!--/n--> quiet wrong merges, half of them on real disagreements it should have stopped on.
- **Weave resolves less than a third and makes the most quiet mistakes** (<!--n:peers.wrongWeave-->265<!--/n-->). It also stops on <!--n:peers.weaveSplitStuck-->9<!--/n-->% of edits to different spots that plain git merges without trouble.
- One clash run, on the biggest file (7,700 lines), was left out: Weave took about 10 seconds per merge on it. The split runs on that project are included.

### Feature by feature

| | Merge that understands code | Warns before a clash | Catches "breaks together" | Safe rename | Landing |
|---|---|---|---|---|---|
| **kempt** | JS/TS/JSX, Go, Python, Rust, CSS, Markdown, JSON, HTML; git first | function level, before every edit | across files + your checks | checked, all or nothing | batches everyone waiting, on your machine |
| [Weave](https://github.com/Ataraxy-Labs/weave) | 38 languages; replaces git's merge | advisory claims (experimental, off by default) | per-file gate (lost changes, duplicates, syntax), `weave check` for names left dangling in other files, + your verify command | – | one at a time, retries, publishes to a remote (a queue is experimental) |
| [Mergiraf](https://mergiraf.org) | 30 languages + 11 file formats | – | – | – | – |
| Merge queues (GitHub, Mergify, Graphite) | – | – | by running CI | – | server-side, per pull request |
| Worktree managers (Conductor, Vibe Kanban) | – | – | – | – | – (each agent gets a copy; merging is plain git) |

If you only need better merging across many languages, Mergiraf and Weave cover far more of them. kempt is for the whole loop when many agents share one repo in JavaScript, TypeScript, Go, Python or Rust.

## The safety net, on every push

The trials above are run by hand and cost time or money, so they go stale. [`bench/safety.sh`](../bench/safety.sh) runs on every push and fails if anything got worse:

- **Merges on code kempt was never tuned on.** Real commits of two pinned public repos ([zustand](https://github.com/pmndrs/zustand) and [swr](https://github.com/vercel/swr)), cut into two agents' halves and scored against the real commit, the same way as above. Every score is compared with [`bench/results/safety.json`](../bench/results/safety.json): one more wrong merge, or one fewer right answer, fails the push.
- **Every real incident, replayed.** The 2 December wipe-out ([`guard.sh`](../bench/guard.sh)), the 3 December push that hung the queue for 16 minutes ([`e2e-hang.sh`](../bench/e2e-hang.sh)), "passes alone, breaks together" with a landing rush ([`e2e-land.sh`](../bench/e2e-land.sh)), and four ways kempt left real agents stuck or surprised ([`e2e-stuck.sh`](../bench/e2e-stuck.sh)): `kempt land --help` landing the work, a main with rewritten history, a push both sides had moved under, and a paused process holding the landing queue.

- **Being killed.** [`kill.mjs`](../bench/kill.mjs) has three agents land at once and kills one kempt at a random moment, 40 times, half with `kill -9` and half with the polite stop a closed session sends. Then three aimed cases: killed at the instant main moves (a git hook does the killing, so kempt has no test switch), and killed, then stopped, in the middle of a long check. Every time: main only moves forward and holds each agent's work exactly once, the agent's plain `kempt land` retry works, every folder is back on its branch, and no check is left running. kempt v0.2.10 got 33 of 63 wrong (15 agents stranded off their branch, 3 pieces of work landed twice, both long checks left running); now 0 of 63. `kempt sync` gets the same treatment, killed while it replays 8 commits: v0.2.10 left 20 of 60 with a rebase half done (and answered "already up to date" when asked again); now 0 of 60.

The first run found a bug the benchmarks above had missed: in Markdown, when two agents rewrote the same line differently and that line also appeared elsewhere in the section, kempt kept both rewrites instead of stopping. On zustand that was 42 quiet wrong merges in 550 genuine disagreements (last 400 commits). Fixed, and put back on purpose once to check the safety net fails on it (it did: "quiet wrong merges 0 -> 21" on the pinned 300 commits).

## Repeat it yourself

```bash
go build                                                   # the benchmarks run ./kempt
bench/e2e.sh /tmp/w-git && bench/e2e.sh /tmp/w-kempt kempt   # three agents, plain git vs kempt
bench/e2e-land.sh /tmp/w-land                              # breaks-together + simultaneous landing
bench/guard.sh /tmp/w-guard                                # wiping out another agent's landed work is refused; honest changes land
bench/scaling.sh ~/code/your-ts-repo "6 12 24"            # real agents, both arms (rewrite the tasks in bench/live-big.sh)
bench/landing.sh "6 12 24 48 96"                           # simultaneous landings, no AI
node bench/speed.mjs ~/code/your-ts-repo 24                # how fast each command is, with 24 agents
node bench/split.mjs ~/code/repo 300                       # two agents, exact right answers
node bench/stuck.mjs ~/code/repo 300                       # where git gets stuck, and true clashes
node bench/renames.mjs ~/copy-of-repo 60                   # random renames on a copy with kempt.check set
node bench/languages.mjs /tmp/langs                        # Go, Python and Rust: merges and renames on pinned repos
bench/e2e-lang.sh /tmp/w-lang                              # the whole loop in Go, Python and Rust
node bench/charts.mjs                                      # rewrite the charts and every number in the docs
node bench/charts.mjs --check                              # are the docs in step with bench/results/?
```

`bench/landing.sh` and `bench/peers-merge.mjs` record which kempt and which day they measured in [`bench/results/measured.json`](../bench/results/measured.json); after any other benchmark, run `node bench/measured.mjs <results file>`. Then `node bench/charts.mjs` redraws the charts and rewrites every number in these pages. The live trials run on one laptop, two rounds per arm per size: treat exact numbers as indicative. The direction held in every round.
