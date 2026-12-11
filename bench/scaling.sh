#!/bin/bash
# The live scaling matrix: N real agents at once on a copy of a real TypeScript project, plain
# git vs kempt, two rounds each, arms alternated (plain, kempt, kempt, plain) so neither always goes
# first. Every result is appended to bench/results/live.jsonl, which the charts are drawn from.
# Usage: [ARMS="plain kempt kempt plain"] bench/scaling.sh <source-repo> [sizes="6 12 24 36"] [model=sonnet]
set -u
HERE=$(cd "$(dirname "$0")/.." && pwd); SRC=$1; SIZES=${2:-"6 12 24 36"}; MODEL=${3:-sonnet}
WORK=${TMPDIR:-/tmp}/kempt-scaling; OUT="$HERE/bench/results/live.jsonl"; mkdir -p "$HERE/bench/results"
VERSION=$(git -C "$HERE" rev-parse --short HEAD)
# Run a frozen copy of the trial script: bash reads scripts as it goes, so editing bench/ mid-run
# must not change (or break) rounds still to come.
mkdir -p "$WORK"; LIVE="$WORK/live-big.$$.sh"; cp "$HERE/bench/live-big.sh" "$LIVE"
for n in $SIZES; do
  for arm in ${ARMS:-plain kempt kempt plain}; do
    line=$(AGENTS=$n bash "$LIVE" "$WORK/run-$n-$arm" "$arm" "$SRC" "$MODEL" 0.8 2>&1 | tail -1)
    if echo "$line" | grep -q '"arm"'; then
      echo "$line" | node -e "const r=JSON.parse(require('fs').readFileSync(0,'utf8')); r.kempt='$VERSION'; r.at=new Date().toISOString(); for (const p of r.per || []) if (p.said) p.said = p.said.replace(/\/(private|Users|var|tmp|home)\/\S*/g, '<path>'); /* no local paths in public results */ console.log(JSON.stringify(r))" >> "$OUT"
      echo "$n $arm: $line"
    else echo "$n $arm: FAILED: $line" >&2; fi
    rm -rf "$WORK/run-$n-$arm"
  done
done
