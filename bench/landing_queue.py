"""Time one landing with an already populated queue of real branches.
Run python3 bench/landing_queue.py ./kempt 100 50 to break task 50.
Replace 50 with once or relapse to test a temporary or recurring failure.
Use named for a failing function, depends for one dependency, chain for two or mixed to add a conflict.
Use cycle for two mutually dependent modules and an unrelated failure.
Use displaced when the first change fails and an alternative fixes the same file.
Use woven for two chains that share a module. Use quiet to hide the error message too.
With late, the shared module joins during the first check. Use late-bad to break a caller too.
Use during or during-bad to delay that module until the third check.
Use crash, log-fault or aged to retry after an interruption, a failed history write or a week.
Use batch-crash to interrupt one worker landing real worktrees, then retry the same list.
Use stream to split dependencies across two collectors and retry submissions.
Use handoff to check late changes against a waiting worker's test.
"""
import json
import signal
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time

binary = Path(sys.argv[1]).resolve()
n = int(sys.argv[2])
modes = {"cycle", "named", "once", "relapse", "depends", "chain", "mixed", "woven", "quiet", "late", "late-bad", "during", "during-bad", "displaced", "handoff"}
scenario = sys.argv[3] if len(sys.argv) == 4 else None
stream = scenario == "stream"
batch = stream or scenario == "batch-crash"
fault = "crash" if scenario == "batch-crash" else scenario if scenario in ("crash", "log-fault", "aged") else None
mode = scenario if scenario in modes else "normal"
if fault or stream:
    mode = "mixed"
bad = set(map(int, sys.argv[3:])) if mode == "normal" else set()
conflicts = {2} if mode in ("mixed", "woven", "quiet") else set()
dependencies = {}
late = n - 2 if mode in ("late", "late-bad", "during", "during-bad") else None
if mode == "displaced":
    bad = {0}
elif mode == "named":
    bad = {n // 2}
elif late is not None:
    if mode in ("late-bad", "during-bad"):
        assert n >= 8
        bad = {n // 2}
    dependencies = {i: late for i in range(n) if i != late}
elif mode == "cycle":
    assert n >= 8
    bad = {4}
    dependencies = {1: 6, 3: 6, 6: 3, 2: 7, 7: 5}
elif mode == "depends":
    assert n >= 4
    bad = {n // 2}
    dependencies = {0: n - 1}
elif mode in ("chain", "mixed", "woven", "quiet"):
    assert n >= 16
    bad = {7 * n // 8}
    dependencies = {0: n // 2, n // 2: n - 1}
    if stream:
        dependencies[6] = 7
        provider, peer = [i for i in range(8, n - 1) if i != n // 2 and i not in bad][:2]
        dependencies[5] = provider
    if mode in ("woven", "quiet"):
        dependencies.update({n // 2: 3, 3: n - 1, 4: 5, 5: n // 2})
assert n > 1 and bad <= set(range(n - 1))

with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp).resolve()
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1",
               GIT_AUTHOR_NAME="test", GIT_AUTHOR_EMAIL="test@example.org",
               GIT_COMMITTER_NAME="test", GIT_COMMITTER_EMAIL="test@example.org",
               KEMPT_TRACE=str(root / "trace"))
    repo = root / "repo"

    def git(*args, data=None):
        return subprocess.check_output(["git", *args], cwd=repo, env=env, text=True, input=data).strip()

    repo.mkdir()
    git("init", "-q", "-b", "main")
    if scenario == "handoff":
        (repo / "price.mjs").write_text("export const price = 1;\n")
        git("add", "price.mjs")
    git("commit", "--allow-empty", "-qm", "base")
    base = git("rev-parse", "HEAD")
    if scenario == "handoff":
        git("config", "kempt.check", "node --test --test-reporter=tap")
        changes = {
            "test": ("price.test.mjs", """import test from "node:test";
import assert from "node:assert/strict";
import {price} from "./price.mjs";
test("price", () => assert.equal(price, 5));
"""),
            "other": ("other", "unrelated\n"),
            "price": ("price.mjs", "export const price = 5;\n"),
        }
        lines = {}
        for name, (path, body) in changes.items():
            w = str(root / name)
            git("worktree", "add", "-qb", name, w, base)
            (Path(w) / path).write_text(body)
            git("-C", w, "add", path)
            git("-C", w, "commit", "-qm", name)
            lines[name] = name + " " + git("rev-parse", name) + "\n"
        cmd = [binary, "batch", "--stdin", "--json"]
        with subprocess.Popen(cmd, cwd=repo, env=env, text=True, stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE) as first:
            try:
                first.stdin.write(lines["test"] + lines["other"])
                first.stdin.flush()
                deadline = time.monotonic() + 60
                while git("rev-parse", "main") == base:
                    assert first.poll() is None and time.monotonic() < deadline
                    time.sleep(.05)
                assert git("log", "-1", "--format=%s") == "other"
                second = subprocess.run(cmd, cwd=repo, env=env, text=True, input=lines["price"],
                                        stdout=subprocess.PIPE, timeout=60, check=True)
                output, _ = first.communicate(timeout=60)
            finally:
                if first.poll() is None:
                    first.kill()
        rows = json.loads(output) + json.loads(second.stdout)
        receipts = {r["branch"]: r for r in rows}
        assert len(rows) == len(receipts) == 3
        assert receipts["price"]["main"] == receipts["test"]["main"]
        for name, row in receipts.items():
            assert row["status"] == "landed" and git("log", "-1", "--format=%s", row["landedAs"]) == name
        # A worker can start its next assignment before the reply arrives.
        for name in ("test", "price"):
            (root / name / "notes").write_text("next assignment")
            git("-C", str(root / name), "add", "notes")
        git("-C", str(root / "test"), "commit", "-qm", "next assignment")
        new_head = git("rev-parse", "test")
        retry = subprocess.run(cmd, cwd=repo, env=env, text=True, input="".join(lines.values()),
                               stdout=subprocess.PIPE, timeout=60, check=True)
        replay = json.loads(retry.stdout)
        assert [row["branch"] for row in replay] == list(lines)
        for row in replay:
            assert row["replayed"] and row["commits"] == 0
            for field in ("head", "landedAs", "onTopOf"):
                assert row[field] == receipts[row["branch"]][field]
        assert git("rev-parse", "test") == new_head
        assert git("-C", str(root / "price"), "show", ":notes") == "next assignment"
        assert not (repo / "notes").exists()
        assert git("rev-list", "--count", base + "..main") == "3"
        print("The price and its test landed together. All receipts match.")
        sys.exit()
    # Give each task its own real branch and file. Keep the order fixed across runs.
    def filename(i):
        return f"task-{i}.py" if mode == "named" else f"task-{i}"

    commits = []
    files = {}
    for i in range(n):
        text = f"task {i}\n"
        if mode == "named":
            text = f"def value_{i}(): return {-1 if i in bad else i}\n"
        if dependencies:
            text = f"module.exports = {i};\n"
            if i in dependencies:
                dep = dependencies[i]
                text = f"module.exports = require('./task-{dep}') - {dep-i};\n"
                if mode == "cycle":
                    text = f"module.exports = () => require('./task-{dep}') ? {i} : -1;\n"
            if i in bad:
                text = "module.exports = -1;\n"
        files[filename(i)] = text.rstrip()
        # Two branches add incompatible versions of the same module.
        path = "task-1" if i in conflicts or (mode == "displaced" and i == 0) else filename(i)
        message = f"task {i}\n"
        commits.append(f"commit refs/heads/a{i}\ncommitter test <test@example.org> 1700000000 +0000\n"
                       f"data {len(message)}\n{message}from {base}\nM 100644 inline {path}\ndata {len(text)}\n{text}\n")
    git("fast-import", "--quiet", data="".join(commits))
    command = [binary, "land", "--json"]
    if batch:
        branches = [f"a{i}" for i in range(n)]
        for branch in branches:
            git("worktree", "add", "-q", str(root / branch), branch)
        # A clean descendant must not bring an unfinished branch into main.
        draft = root / "draft"
        git("worktree", "add", "-q", "-b", "draft", str(draft), base)
        (draft / "note").write_text("original")
        git("-C", str(draft), "add", "note")
        git("-C", str(draft), "commit", "-qm", "unfinished")
        git("worktree", "add", "-q", "-b", "child", str(root / "child"), "draft")
        git("-C", str(root / "child"), "commit", "--allow-empty", "-qm", "child")
        (draft / "note").write_text("staged")
        git("-C", str(draft), "add", "note")
        (draft / "note").write_text("still editing")
        command = [binary, "batch", "--json", "draft", *branches, "child"]
    else:
        git("checkout", "-q", f"a{n-1}")
    check = root / "check"
    script = ["echo check >> ../runs"]
    if stream:
        # Hold the first failing subset until the helper reaches stdin.
        script.append(f"""if test -e task-5 && ! test -e task-{provider}; then
  if test -e ../failed-group; then
    touch ../checking-subset
    while ! test -e ../sent; do sleep .02; done
  fi
  touch ../failed-group
  echo 'unresolved import'
  exit 1
fi""")
    if late is not None:
        trigger = 'test "$(wc -l < ../runs)" -ge 3 && ' if mode.startswith("during") else ""
        script.append(f'if {trigger}test -f ../late; then mv ../late .git/kempt-queue/a{late}.json || exit 1; fi')
    if mode in ("once", "relapse"):
        # Fail the first time the full set runs. In relapse mode also
        # fail the final confirmation after a successful diagnostic run.
        script += [f"if test -f task-{n-1}; then",
                   "  echo full >> ../full",
                   "  case $(wc -l < ../full | tr -d ' ') in",
                   "    1" + ("|3" if mode == "relapse" else "") + ") echo temporary failure; exit 1 ;;",
                   "  esac", "fi"]
    if mode == "displaced":
        script.append("""if grep -qx 'task 0' task-1 2>/dev/null; then echo 'task-1 failed'; exit 1; fi""")
    elif mode == "named":
        script.append("""if grep 'return -1$' task-*.py 2>/dev/null; then exit 1; fi""")
    elif dependencies:
        (root / "verify.cjs").write_text("""
const fs = require('node:fs');
for (const name of fs.readdirSync('.').filter(f => f.startsWith('task-'))) {
    const item = require(process.cwd() + '/' + name);
    const value = typeof item === 'function' ? item() : item;
    if (value !== Number(name.slice(5))) {
        throw Error(process.argv[2] === 'cycle' ? 'bad value' : name);
    }
}
""")
        stderr = " 2>/dev/null" if mode == "quiet" else ""
        script.append(f"node ../verify.cjs {mode}{stderr} || exit 1")
    else:
        for i in sorted(bad):
            script.append(f'if test -f task-{i}; then echo "task-{i} failed"; exit 1; fi')
    check.write_text("\n".join(script + ["exit 0", ""]))
    git("config", "kempt.check", "sh ../check")
    q = repo / ".git/kempt-queue"
    q.mkdir()
    for row in git("for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/a*").splitlines():
        branch, head = row.split()
        i = int(branch[1:])
        if not batch and i != n - 1 and not (fault == "aged" and i == 3):
            entry = root / "late" if i == late else q / (branch + ".json")
            entry.write_text(json.dumps(dict(
                branch=branch, head=head, pid=os.getpid(), status="waiting", at=i, top=str(repo))))
    log = repo / ".git/kempt-landed.log"
    moving = repo / ".git/kempt-moving"
    if fault == "log-fault":
        # Make the history path unavailable just after main moves.
        hook = repo / ".git/hooks/reference-transaction"
        hook.write_text("""#!/bin/sh
if test "$1" = committed && grep -q ' refs/heads/main$' && ! test -e ../obstruction; then
    mkdir .git/kempt-landed.log
fi
exit 0
""")
        hook.chmod(0o755)
    start = time.monotonic()
    if fault == "crash":
        # Stop only this trial's leader, after Git changes the ref, before
        # control returns to Kempt. A plain retry must recover the batch.
        hook = repo / ".git/hooks" / ("post-merge" if batch else "reference-transaction")
        hook.write_text("""#!/bin/sh
if { test "$1" = 0 || { test "$1" = committed && grep -q ' refs/heads/main$'; }; } && ! test -e ../released; then
    touch ../moved
    while ! test -e ../released; do sleep 0.02; done
fi
exit 0
""")
        hook.chmod(0o755)
        with subprocess.Popen(command, cwd=repo, env=env) as proc:
            try:
                while not (root / "moved").exists():
                    assert proc.poll() is None and time.monotonic() - start < 180
                    time.sleep(.02)
                assert moving.exists()
                proc.kill()
                assert proc.wait(5) == -signal.SIGKILL
            finally:
                (root / "released").touch()
            interrupted = json.loads(moving.read_text())
            assert git("rev-parse", "main") == interrupted["tip"]

    if stream:
        pending = subprocess.run([binary, "land", "--defer", "--json"], cwd=root / "a0",
                                 env=env, text=True, stdout=subprocess.PIPE, timeout=60)
        receipt = json.loads(pending.stdout)
        assert pending.returncode == 3 and not receipt["ok"] and receipt["status"] == "deferred"
        assert receipt["retry"] == f"a0 {git('rev-parse', 'a0')} refs/heads/main"
        assert git("rev-parse", "main") == base and not list(q.glob("*.json"))

        def line(branch):
            if branch == "a0":
                return receipt["retry"] + "\n"
            head = base if branch == "a3" else git("rev-parse", branch)
            return f"{branch} {head}\n"

        with subprocess.Popen([binary, "batch", "--stdin", "--json"], cwd=repo, env=env,
                              text=True, stdin=subprocess.PIPE, stdout=subprocess.PIPE) as proc:
            try:
                sent = []
                def wave(items, marker):
                    sent.extend(items)
                    proc.stdin.write("".join(map(line, items)))
                    proc.stdin.flush()
                    while marker not in git("ls-tree", "--name-only", "main").splitlines():
                        assert proc.poll() is None and time.monotonic() - start < 60
                        time.sleep(.02)

                proc.stdin.write(line("a0").replace("refs/heads/main", "refs/heads/release"))
                wave(["draft", "child", "a0", "a1"], "task-1")
                assert git("ls-tree", "--name-only", "main") == "task-1"
                # Redeliver a refusal, a waiting caller and a landed task.
                proc.stdin.write(line("draft") + line("a0") + line("a1"))
                proc.stdin.write(f"a1 {base}\n" * 2)
                wave([branches[n // 2], "a4"], "task-4")
                assert git("ls-tree", "--name-only", "main").splitlines() == ["task-1", "task-4"]
                # A helper lands elsewhere. No further input should be needed.
                external = subprocess.run([binary, "batch", "--json", branches[-1]], cwd=repo,
                                          env=env, text=True, stdout=subprocess.PIPE, timeout=60, check=True)
                wave([], "task-0")
                pair = ["a5", branches[peer]]
                sent.extend(pair)
                proc.stdin.write("".join(map(line, pair)))
                proc.stdin.flush()
                while not (root / "checking-subset").exists():
                    assert proc.poll() is None and time.monotonic() - start < 60
                    time.sleep(.02)
                sent.append(branches[provider])
                proc.stdin.write(line(branches[provider]))
                proc.stdin.flush()
                (root / "sent").touch()
                wave([], "task-5")
                remaining = [b for b in branches[:-1] if b not in sent and b != "a7"]
                sent.extend(remaining)
                proc.stdin.write("".join(map(line, remaining)))
                proc.stdin.close()
                proc.stdin = None
                # Submit the last helper while the first collector owns the lock.
                while not (q / "a6.json").exists():
                    assert proc.poll() is None and time.monotonic() - start < 90
                    time.sleep(.01)
                helper = subprocess.run(proc.args, input=line("a7"), cwd=repo, env=env,
                                        text=True, stdout=subprocess.PIPE, timeout=180, check=True)
                output, _ = proc.communicate(timeout=180)
                result = subprocess.CompletedProcess(proc.args, proc.returncode, output)
            finally:
                (root / "sent").touch()
                if proc.poll() is None:
                    proc.kill()
    else:
        result = subprocess.run(command, cwd=repo, env=env, text=True,
                                stdout=subprocess.PIPE, timeout=180)
    if fault in ("log-fault", "aged"):
        assert result.returncode == 0 and json.loads(result.stdout)["ok"]
        if fault == "log-fault":
            log.rename(root / "obstruction")
            assert moving.exists(), "lost the recovery plan"
        else:
            # Eight days pass while a caller is offline. A later landing
            # prunes history before the caller retries its original work.
            records = list(map(json.loads, log.read_text().splitlines()))
            for rec in records:
                rec["at"] -= 8 * 86400000
            log.write_text("".join(json.dumps(r) + "\n" for r in records))
            git("checkout", "-q", "a3")
            subprocess.run([binary, "land", "--json"], cwd=repo, env=env, text=True,
                           stdout=subprocess.PIPE, timeout=180, check=True)
        git("checkout", "-q", "a0")
        result = subprocess.run([binary, "land", "--json"], cwd=repo, env=env, text=True,
                                stdout=subprocess.PIPE, timeout=180)
    elapsed = time.monotonic() - start
    expected = set() if mode == "relapse" else set(range(n)) - bad - conflicts
    if stream:
        expected.remove(3)
    if result.returncode != (0 if expected and not batch else 1):
        print("Commits landed", git("rev-list", "--count", base+"..main"),
              "checks", len((root / "runs").read_text().splitlines()), "seconds", elapsed)
        raise AssertionError(result.stdout)
    report = json.loads(result.stdout)
    if batch:
        if stream:
            wrong = report.pop(0)
            assert wrong["status"] == "refused" and "refs/heads/release" in wrong["steps"][0]["why"]
            changed = report.pop(4)
            assert (changed["branch"], changed["head"], changed["status"]) == ("a1", base, "refused")
            assert "different commit" in changed["steps"][0]["why"]
            assert [e["branch"] for e in report] == sent
            report.extend(json.loads(external.stdout))
            assert report[-1]["branch"] == branches[-1]
            report.extend(json.loads(helper.stdout))
            assert report[-1]["branch"] == "a7" and len(report) == n + 2
            by_branch = {e["branch"]: e for e in report}
            report = [by_branch[b] for b in ["draft", *branches, "child"]]
            assert report[4]["head"] == base and report[4]["steps"][0]["step"] == "prepare"
        for e in [report[0], report[-1]]:
            assert e["status"] == "refused" and "draft" in e["steps"][0]["why"], e
        assert (draft / "note").read_text() == "still editing"
        assert git("-C", str(draft), "show", ":note") == "staged"
        report = report[1:-1]
        assert [e["branch"] for e in report] == branches
        assert not list(q.glob("*.json"))
        for branch in branches:
            assert git("-C", str(root / branch), "branch", "--show-current") == branch
            assert not git("-C", str(root / branch), "status", "--porcelain")
    else:
        assert report["ok"] == bool(expected)
    if mode == "relapse":
        assert "batch failed" in report["summary"]
        assert "temporary failure" in report["details"]
    if mode in ("once", "relapse"):
        assert len((root / "full").read_text().splitlines()) == 3
    contents = git("ls-tree", "--name-only", "main").splitlines()
    wanted = {filename(i) for i in expected}
    assert set(contents) == wanted, (len(contents), wanted ^ set(contents))
    if contents:
        blobs = git("cat-file", "--batch", data="".join(f"main:{f}\n" for f in contents))
        assert blobs.splitlines()[1::3] == [files[f] for f in contents]
    subjects = git("log", "--format=%s", base+"..main").splitlines()
    assert sorted(subjects) == sorted(f"task {i}" for i in expected), (len(subjects),len(expected))
    if fault:
        assert not moving.exists()
        records = list(map(json.loads, log.read_text().splitlines()))
        if fault != "aged":
            assert sorted(r["branch"] for r in records) == sorted(f"a{i}" for i in expected)
        if scenario == "batch-crash":
            before = {r["head"]: r for r in map(json.loads, interrupted["told"]) if r["status"] == "landed"}
            after = {r["head"]: r for r in report if r["status"] == "landed"}
            assert before.keys() == after.keys()
            for head, receipt in before.items():
                assert after[head]["replayed"] and after[head]["commits"] == 0
                for field in ("landedAs", "onTopOf"):
                    assert after[head][field] == receipt[field], (head, field)
        assert git("status", "--porcelain") == ""
    for i in range(n if batch else n - 1):
        if (fault == "log-fault" and i == 0) or (fault == "aged" and i in (0, 3)):
            continue
        entry = report[i] if batch else json.loads((q / f"a{i}.json").read_text())
        assert entry["status"] == ("landed" if i in expected else "refused"), entry
        if i in conflicts:
            step = entry["steps"][0]
            assert step["step"] == "catch up with main", entry
            assert step["files"] == ["task-1"] and step["commit"] == entry["head"], entry
            assert git("show", step["against"] + ":task-1") == files["task-1"], entry
        if i in bad:
            assert entry["steps"][0]["step"] == "checks", entry
    trace = (root / "trace").read_text()
    print(json.dumps(dict(tasks=n, landed=len(expected), refused=n-len(expected), seconds=round(elapsed, 4),
                          checks=len((root / "runs").read_text().splitlines()),
                          picks=trace.count("git hash-object commit"))))
