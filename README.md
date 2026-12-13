# Kempt

Kempt coordinates coding agents in one [Git](https://git-scm.com/) repository. It gives each agent a place to work, figures out which tasks need to wait, and checks the combined changes before they reach `main`.

Say one agent changes how you calculate tax. Another updates checkout to use the new rule. A third fixes a typo. You want the typo fixed now, and you want checkout tested against the **new** tax rule.

<!--b:chart:how-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/how-dark.svg">
  <img alt="Pricing and docs start together. Checkout starts after the tax rule lands." src="docs/charts/how.svg" width="720">
</picture>
<!--/b-->

## Try it

On macOS or Linux with Git installed, run the [installer](install.sh).

```sh
curl -fsSL https://raw.githubusercontent.com/cameronspears/kempt/main/install.sh | sh
export PATH="$HOME/.local/bin:$PATH"
kempt version
```

This turns on Kempt for **all Git repositories you use with this account**. It also adds an edit warning and instructions for [Claude Code](https://code.claude.com/docs/en/overview). Prefer one repo? Download the [binary](https://github.com/cameronspears/kempt/releases/latest) for your machine, put it on your path as `kempt`, and run `kempt setup` there.

### See what would wait

Try this in a fresh copy of Kempt. The preview reads committed code. It won't start agents or change any files.

```sh
git clone https://github.com/cameronspears/kempt.git
cd kempt
kempt plan --draft --calls 'Update teamArgs()' 'Update checkArgs()' 'Update TestOptionAsValue()'
```

Look for two `--after` entries on the test. The two functions call each other. Both edits can start now, but the test needs both. We caught Kempt starting the test too early when one of those edits took 12 seconds longer than the other.

## Pick how much to hand over

| If you already have… | Start here |
| --- | --- |
| An agent in each [worktree](https://git-scm.com/docs/git-worktree) | Run `kempt status` to see overlapping edits. Use `kempt sync` to catch up with main. |
| Two agents about to edit the same function | Reserve it with `kempt plan "Fix tax rounding" tax.go#Round`. Other agents that use the planner can take another task. |
| A finished branch | Commit your edits, then run `kempt land` to check and combine them locally. Add `--push` to publish. |
| Several finished branches | Run `kempt batch pricing checkout docs`. |
| A list of tasks and a program that can do them | Run `kempt team --jobs 1 -- ./worker < tasks.json`. [Try a working example](docs/how-it-works.md#run-a-team-without-an-api-key). |

You supply the worker. It can be a script or a program that calls your coding agent. Parallel team runs need `headroom` on your path. A single worker can still pause a task, finish its prerequisite, and come back.

**Set your project checks first.** For this repo, run `git config kempt.check 'go test -json ./...'` with [Go](https://go.dev/) installed. Kempt requires checks for team runs. Ordinary landings can proceed without a configured test suite.

## What changed in v0.4

Two branches can each add a command called `clean-label` in a different part of the same Python dictionary. Git merges the lines. Python keeps the last value. One agent's command disappears.

Kempt now catches that collision before landing. It also notices two imports that give the same name different meanings, and it can combine edits to separate fields in a one-line JSON file.

<!--b:chart:decisions-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/decisions-dark.svg">
  <img alt="Same command (v0.3.0 / v0.4.0) Missed clash / Stopped. Two commands (v0.3.0 / v0.4.0) Kept both / Kept both. Same import name (v0.3.0 / v0.4.0) Missed clash / Stopped. Two import names (v0.3.0 / v0.4.0) Kept both / Kept both. Two JSON fields (v0.3.0 / v0.4.0) False alarm / Kept both. Same JSON field (v0.3.0 / v0.4.0) Stopped / Stopped" src="docs/charts/decisions.svg" width="720">
</picture>
<!--/b-->

We picked these cases to test known problems. They don't tell you how often conflicts happen in your repo. On the two routine cases both versions merged correctly, median landing time rose from <!--n:cases.oldMs-->180.5<!--/n--> ms to <!--n:cases.newMs-->193.5<!--/n--> ms. [See the inputs and rerun the comparison](docs/proof.md#six-release-cases).

## Does it save work?

In an earlier trial with <!--n:live.maxAgents-->48<!--/n--> Claude Code agents on one TypeScript project, both groups finished every task. The agents using Kempt took <!--n:live.turnsCut-->76<!--/n-->% fewer turns. That trial predates the team command.

<!--b:chart:turns-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/charts/turns-dark.svg">
  <img alt="Turns per round by agents: 6: plain 62, kempt 25; 12: plain 112, kempt 51; 24: plain 353, kempt 105; 36: plain 639, kempt 165; 48: plain 969, kempt 228" src="docs/charts/turns.svg" width="720">
</picture>
<!--/b-->

[Read the benchmark methods and limitations](docs/proof.md) or measure your own work.

```sh
kempt report --days 7
kempt report --all --days 30 --json
```

Reports stay on your machine. Kempt keeps local records of merges and landings, including code samples for replay. [See what it stores](docs/how-it-works.md#what-stays-on-your-machine).

## Where it can miss

- Kempt can map calls between named Go functions. It can miss calls that depend on runtime choices. Check the plan and add missing prerequisites.
- The Claude Code hook warns about overlapping edits. It won't stop someone from editing a file directly.
- A clean merge can still be wrong. Give Kempt tests for behavior you care about.

## Roll back or turn it off

After an installer upgrade, run `kempt rollback` to switch to the previous binary. Run it again to switch back. Use `kempt off` to remove the global integration. [Check the details before switching](docs/how-it-works.md#switch-versions).

## Contribute

Run `go test -count=1 .` and `node bench/charts.mjs --check`. See [the safety tests](bench/safety.sh) for the bugs we replay on every push.

[MIT license](LICENSE)
