#!/bin/bash
# Ways weft left real agents stuck or surprised, 1-3 Dec 2026, replayed. weft must either do the
# right thing or stop, change nothing, and say why in words: never act on what it didn't
# understand, never exit with nothing said, never wait in silence.
#  1. `weft land --help` landed the work instead of showing help (5 times in real sessions).
#  2. A main with rewritten history: land died with no message (latent).
#  3. A push the remote rejects because both mains moved: "fix that" with no way to (expria).
#  4. The landing queue held by a paused process: everyone behind it waited in silence (headroom).
# Also: a weft that runs away with memory must stop itself before it can freeze the machine; and
# landings that went wrong in a bug hunt (4 Dec 2026): main's folder detached beside a branch named
# main-docs, commits made while a landing waited, a branch started from another in the same
# batch, weft land run twice in one folder, a polite stop after the work landed, and a leader
# killed mid-checkout leaving git's index.lock.
# Exits 1 if any outcome is wrong. Takes about 2.5 minutes (case 4 waits out weft's real limit).
# Usage: bench/e2e-stuck.sh <workdir> [weft binary]
set -u; HERE=$(cd "$(dirname "$0")/.." && pwd); W=$1; CLI=${2:-$HERE/weft}
[ ! -e "$W" ] || [ -e "$W/.weft-trial" ] || { echo "refusing: $W exists and is not a weft trial folder" >&2; exit 2; }
rm -rf "$W"; mkdir -p "$W/xdg"; touch "$W/.weft-trial"
export GIT_CONFIG_GLOBAL="$W/gitconfig" XDG_CONFIG_HOME="$W/xdg"
printf '[user]\n\tname = a\n\temail = a@a\n' > "$W/gitconfig"
cap() { perl -e '$t = shift; $p = fork // die; exec @ARGV or exit 127 unless $p; $SIG{ALRM} = sub { kill 9, $p }; alarm $t; waitpid $p, 0; exit($? & 127 ? 128 + ($? & 127) : $? >> 8)' "$@"; }
weft() { cap 300 "$CLI" "$@"; }
bad=0; want() { if eval "$2"; then echo "ok    $1"; else echo "WRONG $1"; bad=1; fi; }
repo() { # repo <name>: a repo with a bare origin, main pushed, and nobody on main
  mkdir -p "$W/$1"; cd "$W/$1"; git init -q --bare -b main origin.git; git init -q -b main m; cd m
  echo one > a.txt; git add -A; git commit -qm one; git remote add origin ../origin.git; git push -q origin main
  weft setup >/dev/null; git checkout -q --detach
}
agent() { git -C "$W/$1/m" worktree add -q "../$2" -b "agent-$2" "${3:-main}"; cd "$W/$1/$2"; echo "$2" > "$2.txt"; git add -A; git commit -qm "$2's work"; }

# 4 first, in the background: it has to wait out a real 2 minutes.
repo paused; git config weft.check "sleep 600"; agent paused A; agent paused B
(cd "$W/paused/A" && "$CLI" land > ../A.out 2>&1) &
for i in $(seq 100); do [ -s "$W/paused/m/.git/weft-land.lock" ] && break; sleep 0.1; done
HOLDER=$(sed -E 's/.*"pid": ?([0-9]+).*/\1/' "$W/paused/m/.git/weft-land.lock"); sleep 1; kill -STOP "$HOLDER"
trap 'kill -CONT $HOLDER 2>/dev/null; kill -9 $HOLDER 2>/dev/null; pkill -9 -f "sleep 600" 2>/dev/null' EXIT
(cd "$W/paused/B" && s=$SECONDS; cap 200 "$CLI" land > ../B.out 2>&1; echo "$? $((SECONDS - s))" > ../B.code) & BPID=$!

echo "-- 1. options weft doesn't know"
repo args; agent args A
for a in "land --help" "land -h" "sync --help" "rename --help"; do weft $a > ../out.txt 2>&1; want "weft $a shows the commands and does nothing" "[ $? = 0 ] && grep -q '^usage: weft' ../out.txt"; done
for a in "land --pushh" "land main" "sync --rebase" "land -m" "status --json"; do weft $a > ../out.txt 2>&1; want "weft $a is refused, in words" "[ $? = 2 ] && grep -q 'Nothing was done' ../out.txt"; done
want "main never moved" "[ \$(git rev-list --count main) = 1 ]"
weft land > ../out.txt 2>&1; want "a plain weft land still lands" "[ $? = 0 ] && [ \$(git rev-list --count main) = 2 ]"

echo "-- 2. this machine's main shares no history with the remote's"
repo rewritten; git clone -q "$W/rewritten/origin.git" ../elsewhere; cd ../elsewhere
git checkout -q --orphan fresh; echo rewritten > a.txt; git add -A; git commit -qm "rewritten history"; git push -qf origin fresh:main
cd ../m; git fetch -q; agent rewritten A origin/main
for c in sync land; do
  weft $c > ../out.txt 2>&1; code=$?
  want "weft $c stops and says the histories share nothing" "[ $code = 1 ] && grep -q 'share no history' ../out.txt && grep -q 'changed nothing' ../out.txt"
  want "  and says not to fix it unasked" "grep -q \"don't run it unasked\" ../out.txt"
done
want "main never moved, nobody left in the queue" "[ \"\$(git log --format=%s main)\" = one ] && [ -z \"\$(ls ../m/.git/weft-queue 2>/dev/null)\" ]"

echo "-- 3. both mains have commits the other lacks"
repo diverged; git clone -q "$W/diverged/origin.git" ../elsewhere
(cd ../elsewhere && echo two > b.txt && git add -A && git commit -qm "merged on the remote" && git push -q origin main)
agent diverged X; weft land > /dev/null 2>&1; agent diverged A
weft land --push > ../out.txt 2>&1; code=$?
want "the push fails with exit 1, and the work is on this machine's main" "[ $code = 1 ] && git log --format=%s main | grep -q \"A's work\""
want "says both mains moved and never to force-push" "grep -q 'has commits this machine' ../out.txt && grep -q 'never force-push' ../out.txt"
want "the remote's commit is untouched" "git -C ../origin.git log --format=%s main | grep -q 'merged on the remote'"

echo "-- a slow landing ahead of you: weft says who you are waiting for"
repo slow; git config weft.check "sleep 9"; agent slow A; agent slow B
(cd "$W/slow/A" && "$CLI" land > ../A.out 2>&1) & sleep 2
cd "$W/slow/B"; weft land > ../B.out 2>&1; code=$?; wait $!
want "B lands once A's checks finish" "[ $code = 0 ] && git log --format=%s main | grep -q \"B's work\" && git log --format=%s main | grep -q \"A's work\""
want "B was told who it waited for" "grep -q \"waiting for agent-A's landing to finish\" ../B.out"

echo "-- a weft that runs away with memory stops itself"
echo '{}' | cap 60 "$CLI" debug hog > "$W/hog.out" 2> "$W/hog.err"; code=$?
want "it stops itself (exit 143) and says why" "[ $code = 143 ] && grep -q 'over 2 GB of memory' '$W/hog.err'"

echo "-- a bad release can be undone: weft rollback"
H="$W/home"; mkdir -p "$H/.local/bin"; cp "$CLI" "$H/.local/bin/weft"
printf '#!/bin/sh\n[ "$1" = version ] && echo "weft v0.0.1" || echo "(noise from install)"\n' > "$H/.local/bin/weft.prev"; chmod +x "$H/.local/bin/weft.prev"
HOME="$H" "$H/.local/bin/weft" rollback > "$W/rb.out" 2>&1; code=$?
want "rollback swaps the earlier weft back in and says which it is, in one line" "[ $code = 0 ] && grep -q 'back on v0.0.1' '$W/rb.out' && [ \$(wc -l < '$W/rb.out') = 1 ] && [ \"\$(\"$H/.local/bin/weft\" version)\" = 'weft v0.0.1' ]"
want "the weft it left is kept, to return to" "cmp -s '$CLI' '$H/.local/bin/weft.prev'"
# an earlier weft that knows neither version nor rollback (every release before v0.2.11): it prints its usage
cp "$CLI" "$H/.local/bin/weft"; printf '#!/bin/sh\n[ "$1" = install ] || { echo "usage: weft <command>"; exit 1; }\n' > "$H/.local/bin/weft.prev"; chmod +x "$H/.local/bin/weft.prev"
HOME="$H" "$H/.local/bin/weft" rollback > "$W/rb.out" 2>&1
want "an earlier weft too old to roll forward: says so, and how to return" "[ $? = 0 ] && grep -q \"can't say its version or roll forward\" '$W/rb.out' && grep -q 'install.sh' '$W/rb.out' && ! grep -q 'usage:' '$W/rb.out'"
rm "$H/.local/bin/weft.prev"; cp "$CLI" "$H/.local/bin/weft"; HOME="$H" "$H/.local/bin/weft" rollback > "$W/rb.out" 2>&1
want "with nothing to go back to, it says so and changes nothing" "[ $? = 1 ] && grep -q 'no earlier weft' '$W/rb.out' && cmp -s '$CLI' '$H/.local/bin/weft'"

echo "-- main's folder is detached, and another branch's name starts with main's"
repo prefix; git worktree add -q ../docs -b main-docs main; agent prefix A
weft land > ../out.txt 2>&1
want "A lands on main, not on main-docs" "[ $? = 0 ] && git log --format=%s main | grep -q \"A's work\" && ! git log --format=%s main-docs | grep -q \"A's work\""
want "  and A's branch still has its work" "git log --format=%s agent-A | grep -q \"A's work\""

echo "-- an agent commits more while its landing waits"
repo waited; git config weft.check "sleep 3"; agent waited C; agent waited A
(cd ../C && "$CLI" land > /dev/null 2>&1) & P1=$!; sleep 1
(cd ../A && "$CLI" land > ../A.out 2>&1) & P2=$!; sleep 1
echo more > more.txt; git add -A; git commit -qm "A more"; wait $P1 $P2
want "the newer commit is still on A's branch" "git log --format=%s agent-A | grep -q 'A more' && git log --format=%s main | grep -q \"A's work\""
want "  and A is told it isn't on main yet, and what to run" "grep -q 'Not on main yet' ../A.out && grep -q 'weft sync, then weft land' ../A.out"

echo "-- B started from A's branch, both in one batch"
repo stacked; git config weft.check "sleep 2"; agent stacked C; agent stacked A
echo again >> A.txt; git commit -qam "A again"; git -C ../m worktree add -q ../B -b agent-B agent-A
cd ../B; echo B > B.txt; git add -A; git commit -qm "B's work"
(cd ../C && "$CLI" land > /dev/null 2>&1) & P1=$!; sleep 1
(cd ../B && "$CLI" land > ../B.out 2>&1; echo $? > ../B.code) & P2=$!; (cd ../A && "$CLI" land > ../A.out 2>&1; echo $? > ../A.code) & P3=$!; wait $P1 $P2 $P3
want "both land, each commit once" "[ \$(cat ../A.code)\$(cat ../B.code) = 00 ] && [ \$(git log --format=%s main | wc -l) = 5 ] && [ -z \"\$(git log --format=%s main | sort | uniq -d)\" ]"
want "  B is told about its own commit only" "grep -q landed ../B.out && ! grep -q 'commits;' ../B.out"

echo "-- weft land run twice in one folder"
repo twice; git config weft.check "sleep 2"; agent twice A
("$CLI" land > ../A1.out 2>&1) & P1=$!; sleep 0.5
weft land > ../A2.out 2>&1
want "the second says a landing is already running here, and to wait" "[ $? = 1 ] && grep -q 'already running in this folder' ../A2.out && grep -q 'Wait for it' ../A2.out"
wait $P1; want "  the first lands" "grep -q '^landed' ../A1.out"

echo "-- an agent stopped politely after its work landed"
repo stopped; git config weft.check "sleep 2"; agent stopped C; agent stopped A
(cd ../C && "$CLI" land > /dev/null 2>&1) & P1=$!; sleep 0.5
"$CLI" land > ../A.out 2>&1 & APID=$!; Q=../m/.git/weft-queue/agent-%41.json
for i in $(seq 100); do grep -q '"waiting"' $Q 2>/dev/null && break; sleep 0.05; done; kill -STOP $APID
for i in $(seq 600); do grep -q '"landed"' $Q 2>/dev/null && break; sleep 0.05; done; kill -TERM $APID; kill -CONT $APID; wait $APID $P1
want "it says the work landed, not that it was undone" "git log --format=%s main | grep -q \"A's work\" && grep -q 'already landed on main' ../A.out && ! grep -q 'is undone' ../A.out"

echo "-- a leader killed mid-checkout leaves git's index.lock behind"
repo locked; git config weft.check "sleep 3"; agent locked A
"$CLI" land > /dev/null 2>&1 & APID=$!; G=../m/.git/worktrees/A
for i in $(seq 100); do [ -e $G/weft-busy ] && break; sleep 0.05; done; sleep 0.5
kill -9 $APID; wait $APID 2>/dev/null # (its check dies with it)
touch $G/index.lock; sed -i.bak -E 's/,"group":[0-9]+//' $G/weft-busy; sleep 1.5 # as a killed plain git leaves it
weft land > ../out.txt 2>&1
want "the next weft land puts the folder back and lands" "[ $? = 0 ] && [ \"\$(git branch --show-current)\" = agent-A ] && git log --format=%s main | grep -q \"A's work\""

echo "-- 4. the queue is held by a paused process"
wait $BPID; read code took < "$W/paused/B.code"
want "B stops (exit 1) between 2 and 3 minutes, not after an hour" "[ $code = 1 ] && [ $took -ge 115 ] && [ $took -le 180 ]"
want "B says the holder is paused, and its work is safe" "grep -q 'has paused that process' '$W/paused/B.out' && grep -q 'safe on your branch' '$W/paused/B.out'"
want "B said so while it waited" "grep -q \"waiting for agent-A's landing, which is paused\" '$W/paused/B.out'"
want "B left the queue; main never moved" "[ ! -e '$W/paused/m/.git/weft-queue/agent-%42.json' ] && [ \$(git -C '$W/paused/m' rev-list --count main) = 1 ]"
sed 's/^/        /' "$W/paused/B.out" | tail -2

exit $bad
