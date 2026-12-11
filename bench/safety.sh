#!/bin/bash
# The safety net, run on every push. Fails if kempt
#  - merges anything wrong it merged right before, on real commits of pinned public repos
#    (scored against exact right answers, compared with bench/results/safety.json), or
#  - lets a real incident happen again: the 2 Dec wipe-out (guard.sh), the 3 Dec 16-minute push
#    hang (e2e-hang.sh), "passes alone, breaks together" (also from a new file not committed yet
#    when main moved, 7 Dec) plus a landing rush (e2e-land.sh), and
#    the ways kempt left agents stuck or surprised (e2e-stuck.sh: --help landing work, a main with
#    rewritten history, a push both sides moved under, a paused process holding the queue), or
#  - is hurt by being killed: landings and syncs interrupted at random moments and at the worst
#    ones (kill.mjs) must never damage main, land work twice, strand an agent, leave a rebase
#    half done or leave a check running.
# Each real bug found from now on gets a replay here, or a pinned repo that shows it.
# Usage: bench/safety.sh [workdir]    UPDATE=1 to rewrite the merge baseline after an improvement.
#        REPOS=<dir> keeps the cloned repos between runs.
set -u
HERE=$(cd "$(dirname "$0")/.." && pwd); W=${1:-$(mktemp -d)}; REPOS=${REPOS:-$W/repos}
mkdir -p "$W" "$REPOS"; cd "$HERE"
go build -o kempt . || exit 1
fail=0; t0=$SECONDS
step() { # step <name> <command...>: quiet when it passes, the whole log when it doesn't
  local name=$1 s=$SECONDS; shift
  if "$@" > "$W/$name.log" 2>&1; then echo "ok    $name ($((SECONDS - s)) s)"; else echo "FAIL  $name"; sed 's/^/      /' "$W/$name.log"; fail=1; fi
}
# The stuck replay waits out a real 2-minute limit, so it runs alongside everything else.
bash bench/e2e-stuck.sh "$W/stuck" > "$W/stuck.log" 2>&1 & STUCK=$!
step "landings and syncs killed at random moments and at the worst ones" node bench/kill.mjs "$W/kill" 40
step "wipe-out replay (2 Dec)" bash bench/guard.sh "$W/guard"
step "push-hang replay (3 Dec)" bash bench/e2e-hang.sh "$W/hang"
step "breaks-together and landing rush" bash bench/e2e-land.sh "$W/land"
step "Go (kempt itself), Python and Rust: rename, call the old name, add at one spot, land" bash bench/e2e-lang.sh "$W/lang"

# Real commits of public repos, pinned so the cases never change. zustand found 21 quiet wrong
# Markdown merges (a line both sides rewrote, kept twice) that kempt's own benchmarks missed.
# cobra (Go), click (Python) and fd (Rust) hold the language profiles to their scores.
# cobra and fd also found 5 quiet wrong Markdown merges (two sections added at one spot, the
# blank line between them lost).
: > "$W/merge.out"
while read -r name url sha; do
  d=$REPOS/$name
  [ -d "$d/.git" ] || git clone -q "$url" "$d" || { echo "FAIL  clone $name"; fail=1; continue; }
  git -C "$d" checkout -q --detach "$sha" || { echo "FAIL  pin $name"; fail=1; continue; }
  step "merges: $name split edits" sh -c "node bench/split.mjs '$d' 300 | tee -a '$W/merge.out'"
  step "merges: $name same spot, neighbours, clashes" sh -c "node bench/stuck.mjs '$d' 300 | tee -a '$W/merge.out'"
  step "merges: $name split and re-join every file" node bench/roundtrip.mjs "$d" HEAD
done <<'EOF'
zustand https://github.com/pmndrs/zustand e76346b36c1e29e4de747996748fda3b22cda6d9
swr https://github.com/vercel/swr 8148ef012fd5b317d1e8ec2da4b2ca0673f63c0f
cobra https://github.com/spf13/cobra adbc8813901bba65827259daa8e22ff94ec1f30e
click https://github.com/pallets/click 08b803cf32ceb2ae6a772c62d5da42757a897d44
fd https://github.com/sharkdp/fd e6d20995b0a95f1133649c71d4f40e018bb9172f
EOF
step "stuck and surprised replays (1-3 Dec)" sh -c "wait_for() { while kill -0 $STUCK 2>/dev/null; do sleep 1; done; }; wait_for; cat '$W/stuck.log'; ! grep -q '^WRONG' '$W/stuck.log' && grep -q '^ok    B left the queue' '$W/stuck.log'"
if node bench/safety.mjs "$W/merge.out" > "$W/score.log" 2>&1; then cat "$W/score.log"; else cat "$W/score.log"; fail=1; fi

echo "$([ $fail = 0 ] && echo 'safety net: all passed' || echo 'safety net: FAILED') in $((SECONDS - t0)) s"
exit $fail
