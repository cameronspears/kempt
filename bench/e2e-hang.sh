#!/bin/bash
# GitHub goes silent mid-push (accepts the connection, never answers): does `kempt land --push`
# give up, free the queue for the next agent, and say honestly that the push failed?
# Then a push that fails for another reason (a pre-push hook that prints noise and refuses).
# Exits 1 if kempt hangs, blocks the next agent, or reports a failed push as a success.
# Usage: bench/e2e-hang.sh <workdir> [kempt binary]
set -u; HERE=$(cd "$(dirname "$0")/.." && pwd); W=$1; CLI=${2:-$HERE/kempt}
cap() { perl -e '$t = shift; $p = fork // die; exec @ARGV or exit 127 unless $p; $SIG{ALRM} = sub { kill 9, $p }; alarm $t; waitpid $p, 0; exit($? & 127 ? 128 + ($? & 127) : $? >> 8)' "$@"; }
now() { perl -MTime::HiRes=time -e 'printf "%.1f", time'; }
rm -rf "$W"; mkdir -p "$W"; cd "$W"
PORT=$((20000 + RANDOM % 20000))
python3 "$HERE/bench/silent-remote.py" $PORT & SRV=$!; trap 'kill $SRV 2>/dev/null' EXIT; sleep 0.3
git init -q -b main main && cd main && git config user.email a@a && git config user.name a
echo a > a.txt && echo b > b.txt && git add -A && git commit -qm base && "$CLI" setup >/dev/null
git remote add origin "http://127.0.0.1:$PORT/r.git"; git checkout -q --detach
git worktree add -q ../A -b agent-A main && git worktree add -q ../B -b agent-B main
cd ../A && echo A >> a.txt && git commit -qam A
cd ../B && echo B >> b.txt && git commit -qam B
# A lands and pushes into the silence; B lands (no push) 3 seconds later.
t0=$(now)
(cd ../A && cap 120 "$CLI" land --push > ../A.out 2>&1; echo $? > ../A.code; now > ../A.end) & APID=$!
sleep 3
(cd ../B && cap 120 "$CLI" land > ../B.out 2>&1; echo $? > ../B.code; now > ../B.end)
wait $APID
a=$(echo "$(cat ../A.end) - $t0" | bc); b=$(echo "$(cat ../B.end) - $t0 - 3" | bc)
echo "silent remote: A (land --push) took ${a}s, exit $(cat ../A.code) $([ "$(cat ../A.code)" = 137 ] && echo '(killed at the 120 s cap: hung)')"
echo "  A said: $(head -1 ../A.out)"
echo "  B (land, started 3 s later) took ${b}s, exit $(cat ../B.code)"
echo "  main has A: $(git -C ../main show main:a.txt | grep -c A), B: $(git -C ../main show main:b.txt | grep -c B)"
# A push that a hook refuses, with noise first: the exit code must say so, and git's reason must show.
cd ../main && git init -q --bare ../bare.git && git remote set-url origin ../bare.git
mkdir -p .git/hooks && printf '#!/bin/sh\nfor i in $(seq 40); do echo "vite: some unrelated warning $i" >&2; done\nexit 1\n' > .git/hooks/pre-push && chmod +x .git/hooks/pre-push
git worktree add -q ../C -b agent-C main && cd ../C && echo C >> a.txt && git commit -qam C
cap 120 "$CLI" land --push > ../C.out 2>&1; c=$?; echo "hook refuses the push: exit $c"
echo "  C said: $(head -1 ../C.out)"
bad=0; want() { if eval "$2"; then echo "ok    $1"; else echo "WRONG $1"; bad=1; fi; }
want "A gives up on the silent remote within 60 s, exit 1" "[ \"\$(cat ../A.code)\" = 1 ] && [ \$(echo \"$a < 60\" | bc) = 1 ]"
want "B, behind A in the queue, lands within 10 s" "[ \"\$(cat ../B.code)\" = 0 ] && [ \$(echo \"$b < 10\" | bc) = 1 ]"
want "main has both A and B" "git -C ../main show main:a.txt | grep -q A && git -C ../main show main:b.txt | grep -q B"
want "a push the hook refuses exits 1 and says so" "[ $c = 1 ] && grep -q 'push failed' ../C.out"
exit $bad
