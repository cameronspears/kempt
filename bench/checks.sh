#!/bin/bash
# Checks run once: N branches of a real TypeScript project land at the same instant with a check
# shaped like that project's real one (a type check, then a slow simulation, stood in for by sleep).
# Before (kempt b254067, the last version that ran the whole check per change when hunting a bad
# one) vs now, with every change good and with one broken change. Writes bench/results/checks.json.
# Usage: bench/checks.sh <source-repo> [n=12] [sim-seconds=175]
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd); SRC=$1; N=${2:-12}; SIM_S=${3:-175}
WORK=${TMPDIR:-/tmp}/kempt-checks; mkdir -p "$WORK"
git -C "$HERE" worktree add -q --detach "$WORK/old-src" b254067 2>/dev/null || true
(cd "$WORK/old-src" && go build -o "$WORK/kempt-old" .) && (cd "$HERE" && go build -o "$WORK/kempt-new" .)
run() { "$HERE/bench/checkrush.sh" "$WORK/run" "$SRC" "$N" "$SIM_S" "$2" "$WORK/kempt-$1"; }
{ echo "["
  echo " { \"kempt\": \"before\", \"result\": $(run old 0) },"
  echo " { \"kempt\": \"now\", \"result\": $(run new 0) },"
  echo " { \"kempt\": \"before\", \"result\": $(run old 1) },"
  echo " { \"kempt\": \"now\", \"result\": $(run new 1) }"
  echo "]"; } > "$WORK/checks.json"
cp "$WORK/checks.json" "$HERE/bench/results/checks.json"; cat "$HERE/bench/results/checks.json"
