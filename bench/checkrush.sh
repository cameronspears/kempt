#!/bin/bash
# N branches of a real TypeScript project all run `kempt land` at once, with a check shaped like the
# project's real one: a type check, then a slow simulation (stood in for by `sleep SIM_S`, so it
# costs time but not memory). Optionally one branch has a type error. Counts every check step run.
# Usage: bench/checkrush.sh <workdir> <source-repo> [n=12] [sim-seconds=20] [broken=0|1] [kempt binary]
# The source repo needs node_modules installed and `tsc --noEmit` passing. Read-only on the source.
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd); W=$1; SRC=$2; N=${3:-12}; SIM_S=${4:-20}; BROKEN=${5:-0}; CLI=${6:-$HERE/kempt}
case "$W" in /*) ;; *) W="$PWD/$W" ;; esac
[ ! -e "$W" ] || [ -e "$W/.kempt-trial" ] || { echo "refusing: $W exists and is not a kempt trial folder" >&2; exit 2; }
rm -rf "$W"; mkdir -p "$W"; touch "$W/.kempt-trial"; cd "$W"
export GIT_CONFIG_GLOBAL="$W/gitconfig" XDG_CONFIG_HOME="$W/xdg"; mkdir -p xdg
printf '[user]\n\tname = a\n\temail = a@a\n' > gitconfig
# step <name> <command...>: run one check step, logging when it started and how long it took
cat > step <<EOF
#!/bin/bash
n=\$1; shift; s=\$(python3 -c 'import time; print(time.time())')
"\$@"; c=\$?
echo "\$n \$(python3 -c "import time; print(round(time.time() - \$s, 2))") \$c" >> "$W/steps.log"; exit \$c
EOF
chmod +x step
git clone -q --no-hardlinks "$SRC" main && cd main && git checkout -q -B main && git remote remove origin
ln -s "$SRC/node_modules" node_modules; echo node_modules >> .git/info/exclude
"$CLI" setup >/dev/null; git config kempt.check "$W/step typecheck node_modules/.bin/tsc --noEmit && $W/step sim sleep $SIM_S"
git checkout -q --detach
FILES=(ai art audio bake build career challenges combat dmath font hash hills hud look maps models path records save shade split sprites)
for ((i = 0; i < N; i++)); do
  git worktree add -q "../a$i" -b "a$i" main; ln -s "$SRC/node_modules" "../a$i/node_modules"
  f="src/${FILES[$((i % ${#FILES[@]}))]}.ts"
  if [ "$BROKEN" = 1 ] && [ $i = $((N / 2)) ]; then echo "export const kemptAgent$i: number = 'oops';" >> "../a$i/$f"
  else echo "export const kemptAgent$i = $i;" >> "../a$i/$f"; fi
  git -C "../a$i" commit -qam "agent $i"
done
: > "$W/steps.log"
start=$(python3 -c 'import time; print(time.time())')
for ((i = 0; i < N; i++)); do ( cd "../a$i" && "$CLI" land --json > "../land-$i.json" 2>&1 ) & done; wait
end=$(python3 -c 'import time; print(time.time())')
ok=$(grep -l '"ok": true' ../land-*.json | wc -l | tr -d ' ')
onmain=$(git -C "$W/main" grep -c 'kemptAgent' main -- src | awk -F: '{s += $NF} END {print s + 0}')
node -e "
const L = require('fs').readFileSync('$W/steps.log', 'utf8').trim().split('\n').filter(Boolean).map((l) => l.split(' '));
const by = {}; for (const [n, s] of L) { by[n] = by[n] || { runs: 0, seconds: 0 }; by[n].runs++; by[n].seconds = +(by[n].seconds + +s).toFixed(1); }
console.log(JSON.stringify({ n: $N, broken: $BROKEN, simSeconds: $SIM_S, seconds: +($end - $start).toFixed(1), landed: $ok, changesOnMain: $onmain, stepRuns: by }));"
