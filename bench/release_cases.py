"""Compare two local Kempt binaries on six known conflicts. Print JSON."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time

commands = "handlers = {\n    'help': usage,\n    'list': listing,\n}\n"
first = commands.replace("    'help'", "    'clean-label': clean,\n    'help'")
body = "a = 1\nb = 2\nc = 3\n"
fruit = "from .a import fruit\n" + body
cases = [
    # name, path, base, main, incoming, expected main (None means refuse)
    ("Same command", "commands.py", commands, first,
     commands.replace("}", '    "clean-label": reverse,\n}'), None),
    ("Two commands", "commands.py", commands, first,
     commands.replace("}", '    "reverse-label": reverse,\n}'),
     first.replace("}", '    "reverse-label": reverse,\n}')),
    ("Same import name", "utils.py", body, fruit,
     body + "from .b import banana as fruit\n", None),
    ("Two import names", "utils.py", body, fruit,
     body + "from .b import banana\n", fruit + "from .b import banana\n"),
    ("Two JSON fields", "p.json", '{"a":1,"b":2}', '{"a":3,"b":2}',
     '{"a":1,"b":4}', '{"a":3,"b":4}'),
    ("Same JSON field", "p.json", '{"a":1,"b":2}', '{"a":3,"b":2}',
     '{"a":5,"b":2}', None),
]


def trial(binary, case, root):
    name, path, base, main, incoming, expected = case
    env = dict(os.environ, HOME=str(root), GIT_CONFIG_GLOBAL=os.devnull,
               GIT_CONFIG_NOSYSTEM="1", GIT_AUTHOR_NAME="trial", GIT_AUTHOR_EMAIL="trial@local",
               GIT_COMMITTER_NAME="trial", GIT_COMMITTER_EMAIL="trial@local")
    repo, branch = root / "main", root / "second"
    repo.mkdir()

    def run(*args, cwd=repo):
        return subprocess.check_output(args, cwd=cwd, env=env, text=True).strip()

    run("git", "init", "-qb", "main")
    (repo / path).write_text(base)
    run("git", "add", path)
    run("git", "commit", "-qm", "base")
    run(binary, "setup")
    run("git", "config", "kempt.check", "true")
    run("git", "worktree", "add", "-qb", "second", branch, "main")
    (repo / path).write_text(main)
    run("git", "commit", "-qam", "first")
    original = run("git", "rev-parse", "HEAD")
    (branch / path).write_text(incoming)
    run("git", "commit", "-qam", "second", cwd=branch)
    start = time.monotonic()
    result = subprocess.run([binary, "land", "--json"], cwd=branch, env=env,
                            text=True, capture_output=True, timeout=30)
    ms = int((time.monotonic() - start) * 1000)
    verdict = json.loads(result.stdout)
    if verdict["ok"] != (result.returncode == 0):
        raise RuntimeError(result.stdout)
    actual = (repo / path).read_text()
    if verdict["ok"]:
        outcome = "merged" if actual == expected else "wrong merge"
    else:
        if run("git", "rev-parse", "HEAD") != original or actual != main:
            raise RuntimeError("refusal changed main")
        outcome = "refused" if expected is None else "unnecessary stop"
    return dict(case=name, outcome=outcome, ms=ms)


if __name__ == "__main__":
    old, new = [Path(arg).resolve(strict=True) for arg in sys.argv[1:]]
    results = {binary: [] for binary in (old, new)}
    for index in range(7):
        for case in cases:
            for binary in ((old, new) if index % 2 else (new, old)):
                with tempfile.TemporaryDirectory() as folder:
                    results[binary].append(trial(binary, case, Path(folder)))
    print(json.dumps([dict(version=subprocess.check_output([b, "version"], text=True).strip(),
                           runs=runs) for b, runs in results.items()], indent=2))
