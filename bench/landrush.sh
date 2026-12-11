#!/bin/bash
# N branches all run `kempt land` at the same instant, with a project check that takes CHECK_S
# seconds. Measures how long until everything is on main. No AI involved.
# Usage: bench/landrush.sh <workdir> [n=24] [check-seconds=1] [path to kempt cli]
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd); W=$1; N=${2:-24}; CHECK_S=${3:-1}; CLI=${4:-$HERE/kempt}
cap() { perl -e '$t = shift; $p = fork // die; exec @ARGV or exit 127 unless $p; $SIG{ALRM} = sub { kill 9, $p }; alarm $t; waitpid $p, 0; exit($? & 127 ? 128 + ($? & 127) : $? >> 8)' "${LIMIT:-300}" "$@"; } # killed if it runs over 5 minutes, so a stuck run can't spin forever
kempt() { case "$CLI" in *.mjs) cap node "$CLI" "$@";; *) cap "$CLI" "$@";; esac; } # an older Node kempt, or the program
[ ! -e "$W" ] || [ -e "$W/.kempt-trial" ] || { echo "refusing: $W exists and is not a kempt trial folder" >&2; exit 2; }
rm -rf "$W"; mkdir -p "$W"; touch "$W/.kempt-trial"; cd "$W"
export GIT_CONFIG_GLOBAL="$W/gitconfig" XDG_CONFIG_HOME="$W/xdg"; mkdir -p xdg
printf '[user]\n\tname = a\n\temail = a@a\n' > gitconfig
git init -q -b main main && cd main
node "$HERE/bench/fixture.mjs" . && git add -A && git commit -qm base
kempt setup >/dev/null; git config kempt.check "sleep $CHECK_S"
git checkout -q --detach
for ((i = 0; i < N; i++)); do
  git worktree add -q "../a$i" -b "a$i" main
  ( cd "../a$i" && python3 - "$i" <<'PY'
import sys; i = int(sys.argv[1]); s = open('game.ts').read()
k = f'    return x * {i + 1};\n' # each agent edits a different method
s = s.replace(k, f'    return x * {i + 1}; // agent {i}\n', 1)
open('game.ts', 'w').write(s)
PY
  git commit -qam "agent $i" )
done
start=$(python3 -c 'import time; print(time.time())')
for ((i = 0; i < N; i++)); do ( cd "../a$i" && kempt land --json > "../land-$i.json" 2>&1 ) & done; wait
end=$(python3 -c 'import time; print(time.time())')
ok=$(grep -l '"ok": true' ../land-*.json | wc -l | tr -d ' ')
onmain=$(git show main:game.ts | grep -c '// agent ')
batches=$(cat ../land-*.json | grep -o '"landedTogether": [0-9]*' | grep -o '[0-9]*$' | sort -n | uniq -c | awk '{printf "%s%s x%s", (NR > 1 ? ", " : ""), $2, $1}')
secs=$(python3 -c "print(round($end - $start, 1))")
echo "{\"n\": $N, \"seconds\": $secs, \"landed\": $ok, \"changesOnMain\": $onmain, \"batches\": \"$batches\"}"
