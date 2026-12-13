# How Kempt works

[Back to the README](../README.md)

Kempt runs on your machine. Each worker edits a separate [Git worktree](https://git-scm.com/docs/git-worktree). They share a task list and the branch they want to change.

<!--b:chart:how-->
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="charts/how-dark.svg">
  <img alt="Pricing and docs start together. Checkout starts after the tax rule lands." src="charts/how.svg" width="720">
</picture>
<!--/b-->

## Run a team without an API key

This example uses [Git](https://git-scm.com/), Kempt, and [Python 3](https://www.python.org/). It creates a temporary repo and gives a small script two tasks. The greeting needs the name, so we list the greeting first to see whether Kempt waits.

```sh
demo=$(mktemp -d)
git init -q -b main "$demo/repo"
cd "$demo/repo"
git config user.name "Kempt example"
git config user.email "example@localhost"
git commit -q --allow-empty -m "Start the example"
kempt setup
git config kempt.check 'test ! -f greeting.txt || grep -qx "Hello, Ada" greeting.txt'

cat > ../tasks.json <<'JSON'
[
  ["Write the greeting", "greeting.txt", "--id", "greet", "--after", "name"],
  ["Choose a name", "name.txt", "--id", "name"]
]
JSON

cat > ../worker.py <<'PY'
from pathlib import Path
import json, subprocess, sys

job = json.load(sys.stdin)
path = Path(job["args"][1])
if job["id"] == "name":
    path.write_text("Ada\n")
else:
    path.write_text("Hello, " + Path("name.txt").read_text())
subprocess.run(["git", "add", str(path)], check=True)
subprocess.run(["git", "commit", "-qm", job["task"]], check=True)
PY

kempt team --jobs 1 -- python3 "$demo/worker.py" < ../tasks.json
cat greeting.txt
kempt team --jobs 1 -- python3 "$demo/worker.py" < ../tasks.json
```

Expect `Hello, Ada`. The second run checks both changes again. Look for `"slots":0` in the final line. It means Kempt didn't start another worker.

## Bring your own worker

Switch to `main` and check that `git status` shows a clean working tree. Set `kempt.check` to the command that tests your project. Use a worker you trust. It can run programs and write files with your permissions.

- **Plan.** Pass a list of descriptions or explicit assignments like the example. With Go, `kempt plan --draft --calls` follows calls between named functions. Add `--tests` in place of `--calls` to require tests Kempt can trace. Run those checks with `go test -json`.
- **Assign.** Kempt sends one JSON object on standard input. Read `id`, `task`, `args`, and `after`. The last field maps prerequisite IDs to the commits that supplied them. A worker gets a separate checkout. Parallel runs use the local `headroom run` scheduler.
- **Edit.** Leave one commit in the assigned scope. Run `kempt plan --extend path/to/file` before touching another file. If the assignment starts with `--explore`, use `kempt plan --scope taskID file` before you edit.
- **Check.** Kempt combines the work and runs your checks. With `--repair`, it can send one failed check back to the worker program. The program reads `repair.failure` and commits a fix.
- **Verify.** Run `kempt plan --verify < tasks.json` with the original explicit queue. Kempt checks the commits, prerequisites, and required tests against main. For descriptions, use the saved queue path in the team result.

Keep IDs stable for retries. Completion records last seven days. Give new work a new ID. Kempt saves the original plan so a retry won't silently change the assignment.

## When a task changes

If you discover a dependency after editing, commit your partial work with a `Kempt-After: taskID` trailer and exit with code 76. If you know only the function, use `Kempt-Uses: tax.go#Round`. Exactly one other assignment in the original queue must own it.

Kempt saves the commit and frees the worker for other work. A later assignment includes `checkpoint` and the saved edits staged on the new base. Review them and commit the finished change. If two tasks need each other, Kempt reports the cycle. Decide which one can go first.

Use `--resume-edits` only if your worker knows how to resume. On exit 1, Kempt can retry once with in-scope edits. The `savedEdits` commit holds the working files and its parent holds the staged version. Unassigned edits stay in place. See `kempt help` for retry options and the progress watchdog.

## If you already manage worktrees

Keep using your usual Git commands. Run `kempt sync` to catch up, `kempt rename old new` to carry a rename across files, and `kempt land` from a work branch to combine the changes. The Claude Code hook warns before edits. Other tools can read the instructions from `kempt notes`.

Git tries its normal merge first. When it stops, Kempt can compare functions, classes, and other named parts. It supports JavaScript, TypeScript, Go, Python, Rust, CSS, Markdown, JSON, and HTML, with different coverage for each. [See the language results](proof.md#go-python-and-rust).

Before landing, Kempt looks for changes that break each other even when Git merged the text. For example, one agent renames a function and another adds a call to its old name. Kempt can carry over a clear rename or stop and show you the conflict. Your project checks cover behavior the code alone can't reveal.

## What stays on your machine

Kempt keeps records in the shared Git directory. Run `git rev-parse --git-common-dir` to find it. Treat that directory as private.

| Record | Contents |
| --- | --- |
| `kempt-merges.log` and `kempt-merges/` | Merge outcomes and up to 300 recent replay samples. Samples can include the base, both edits, and the result. |
| `kempt-lands.log` | Branch, time, outcome, failed step, duration, and Kempt version for recorded landing attempts. |
| `kempt-teams.log` | Version, time, duration, pass or fail, and worker slots for team runs that reached verification. |
| `kempt-plans.json` and `kempt-team/` | Assignments, completion records, saved queues, and worker checkouts. |
| `refs/kempt/` | Local Git references to saved drafts and repair attempts. |

Run `kempt report --all --days 7` for recent activity in repos Kempt finds under your home directory. Add `--json` to compare versions. Older landing records appear as `unversioned`. The p95 time covers successful landings. A repeat that verifies earlier work counts as a team run, even if it starts no workers. Reports can't tell you whether a successful merge was correct.

Kempt doesn't upload these records. Check reports for private paths and names before sharing them. Your worker and project checks have their own data policies.

## Switch versions

Finish active team runs first. The [installer](../install.sh) saves the previous executable beside the current one. Run `kempt rollback`, then `kempt version`. Repeat to return. Switching binaries leaves commits, local records, and unfinished work in place. Older releases may lack the commands to resume that work.

Run `kempt off` to remove the global setup. A repo where you ran `kempt setup` can still have its own Git configuration.
