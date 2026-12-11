#!/bin/bash
# Landing speed by team size: one-at-a-time landing (kempt before batching, from git history)
# vs batch landing (current), N agents landing at the same instant with a 1-second check.
# Writes bench/results/landing.json for the charts. No AI involved.
# Usage: bench/landing.sh [sizes="6 12 24 48 96"]
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd); SIZES=${1:-"6 12 24 48 96"}
WORK=${TMPDIR:-/tmp}/kempt-landing; mkdir -p "$WORK/old/src"
for f in cli merge diff3 semantic; do git -C "$HERE" show 481da35:src/$f.mjs > "$WORK/old/src/$f.mjs"; done # last one-at-a-time version
secs() { "$HERE/bench/landrush.sh" "$1" "$2" 1 "$3" | node -e "const r=JSON.parse(require('fs').readFileSync(0,'utf8')); if (r.landed !== r.n || r.changesOnMain !== r.n) process.exit(1); console.log(r.seconds)"; }
echo "[" > "$WORK/landing.json"; first=1
for n in $SIZES; do
  s=$(secs "$WORK/run-old" "$n" "$WORK/old/src/cli.mjs")
  b=$(for r in 1 2 3 4 5; do secs "$WORK/run-new" "$n" "$HERE/kempt"; done | sort -n | sed -n 3p) # median of 5: a slow run or two (a busy machine) can't decide it
  [ $first = 1 ] || echo "," >> "$WORK/landing.json"; first=0
  printf ' { "n": %s, "single": %s, "batch": %s }' "$n" "$s" "$b" >> "$WORK/landing.json"; echo "$n agents: one at a time $s s, batches $b s"
done
printf '\n]\n' >> "$WORK/landing.json"; mkdir -p "$HERE/bench/results"; cp "$WORK/landing.json" "$HERE/bench/results/landing.json"
node "$HERE/bench/measured.mjs" landing.json
