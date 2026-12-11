#!/bin/bash
# Ways kempt left real agents stuck or surprised, 1-3 Dec 2026, replayed. kempt must either do the
# right thing or stop, change nothing, and say why in words: never act on what it didn't
# understand, never exit with nothing said, never wait in silence.
#  1. `kempt land --help` landed the work instead of showing help (5 times in real sessions).
#  2. A main with rewritten history: land died with no message (latent).
#  3. A push the remote rejects because both mains moved: "fix that" with no way to (expria).
#  4. The landing queue held by a paused process: everyone behind it waited in silence (headroom).
# Also: a kempt that runs away with memory must stop itself before it can freeze the machine.
# And what a bug hunt found (4 Dec 2026): file names git quotes (café.ts), commands run from a
# subfolder, a sync git won't start, a carried rename a pre-commit hook refuses, source under
# src/build/, a function called help, a settings.json with a BOM or big numbers, a worktree or
# submodule inside the repo, a main called trunk, a sync stopped on no branch; and landings that
# went wrong: main's folder detached beside a branch named main-docs, commits made while a
# landing waited, a branch started from another in the same batch, kempt land run twice in one
# folder, a polite stop after the work landed, and a leader killed mid-checkout leaving git's
# index.lock.
# Exits 1 if any outcome is wrong. Takes about 2.5 minutes (case 4 waits out kempt's real limit).
# Usage: bench/e2e-stuck.sh <workdir> [kempt binary]
set -u; HERE=$(cd "$(dirname "$0")/.." && pwd); W=$1; CLI=${2:-$HERE/kempt}
[ ! -e "$W" ] || [ -e "$W/.kempt-trial" ] || { echo "refusing: $W exists and is not a kempt trial folder" >&2; exit 2; }
rm -rf "$W"; mkdir -p "$W/xdg"; touch "$W/.kempt-trial"
export GIT_CONFIG_GLOBAL="$W/gitconfig" XDG_CONFIG_HOME="$W/xdg"
printf '[user]\n\tname = a\n\temail = a@a\n' > "$W/gitconfig"
cap() { perl -e '$t = shift; $p = fork // die; exec @ARGV or exit 127 unless $p; $SIG{ALRM} = sub { kill 9, $p }; alarm $t; waitpid $p, 0; exit($? & 127 ? 128 + ($? & 127) : $? >> 8)' "$@"; }
kempt() { cap 300 "$CLI" "$@"; }
bad=0; want() { if eval "$2"; then echo "ok    $1"; else echo "WRONG $1"; bad=1; fi; }
repo() { # repo <name>: a repo with a bare origin, main pushed, and nobody on main
  mkdir -p "$W/$1"; cd "$W/$1"; git init -q --bare -b main origin.git; git init -q -b main m; cd m
  echo one > a.txt; git add -A; git commit -qm one; git remote add origin ../origin.git; git push -q origin main
  kempt setup >/dev/null; git checkout -q --detach
}
agent() { git -C "$W/$1/m" worktree add -q "../$2" -b "agent-$2" "${3:-main}"; cd "$W/$1/$2"; echo "$2" > "$2.txt"; git add -A; git commit -qm "$2's work"; }

# 4 first, in the background: it has to wait out a real 2 minutes.
repo paused; git config kempt.check "sleep 600"; agent paused A; agent paused B
(cd "$W/paused/A" && "$CLI" land > ../A.out 2>&1) &
for i in $(seq 100); do [ -s "$W/paused/m/.git/kempt-land.lock" ] && break; sleep 0.1; done
HOLDER=$(sed -E 's/.*"pid": ?([0-9]+).*/\1/' "$W/paused/m/.git/kempt-land.lock"); sleep 1; kill -STOP "$HOLDER"
trap 'kill -CONT $HOLDER 2>/dev/null; kill -9 $HOLDER 2>/dev/null; pkill -9 -f "sleep 600" 2>/dev/null' EXIT
(cd "$W/paused/B" && s=$SECONDS; cap 200 "$CLI" land > ../B.out 2>&1; echo "$? $((SECONDS - s))" > ../B.code) & BPID=$!

echo "-- 1. options kempt doesn't know"
repo args; agent args A
for a in "land --help" "land -h" "sync --help" "rename --help"; do kempt $a > ../out.txt 2>&1; want "kempt $a shows the commands and does nothing" "[ $? = 0 ] && grep -q '^usage: kempt' ../out.txt"; done
for a in "land --pushh" "land main" "sync --rebase" "land -m" "status --json"; do kempt $a > ../out.txt 2>&1; want "kempt $a is refused, in words" "[ $? = 2 ] && grep -q 'Nothing was done' ../out.txt"; done
want "main never moved" "[ \$(git rev-list --count main) = 1 ]"
kempt land > ../out.txt 2>&1; want "a plain kempt land still lands" "[ $? = 0 ] && [ \$(git rev-list --count main) = 2 ]"

echo "-- 2. this machine's main shares no history with the remote's"
repo rewritten; git clone -q "$W/rewritten/origin.git" ../elsewhere; cd ../elsewhere
git checkout -q --orphan fresh; echo rewritten > a.txt; git add -A; git commit -qm "rewritten history"; git push -qf origin fresh:main
cd ../m; git fetch -q; agent rewritten A origin/main
for c in sync land; do
  kempt $c > ../out.txt 2>&1; code=$?
  want "kempt $c stops and says the histories share nothing" "[ $code = 1 ] && grep -q 'share no history' ../out.txt && grep -q 'changed nothing' ../out.txt"
  want "  and says not to fix it unasked" "grep -q \"don't run it unasked\" ../out.txt"
done
want "main never moved, nobody left in the queue" "[ \"\$(git log --format=%s main)\" = one ] && [ -z \"\$(ls ../m/.git/kempt-queue 2>/dev/null)\" ]"

echo "-- 3. both mains have commits the other lacks"
repo diverged; git clone -q "$W/diverged/origin.git" ../elsewhere
(cd ../elsewhere && echo two > b.txt && git add -A && git commit -qm "merged on the remote" && git push -q origin main)
agent diverged X; kempt land > /dev/null 2>&1; agent diverged A
kempt land --push > ../out.txt 2>&1; code=$?
want "the push fails with exit 1, and the work is on this machine's main" "[ $code = 1 ] && git log --format=%s main | grep -q \"A's work\""
want "says both mains moved and never to force-push" "grep -q 'has commits this machine' ../out.txt && grep -q 'never force-push' ../out.txt"
want "the remote's commit is untouched" "git -C ../origin.git log --format=%s main | grep -q 'merged on the remote'"

echo "-- a slow landing ahead of you: kempt says who you are waiting for"
repo slow; git config kempt.check "sleep 9"; agent slow A; agent slow B
(cd "$W/slow/A" && "$CLI" land > ../A.out 2>&1) & sleep 2
cd "$W/slow/B"; kempt land > ../B.out 2>&1; code=$?; wait $!
want "B lands once A's checks finish" "[ $code = 0 ] && git log --format=%s main | grep -q \"B's work\" && git log --format=%s main | grep -q \"A's work\""
want "B was told who it waited for" "grep -q \"waiting for agent-A's landing to finish\" ../B.out"

echo "-- a kempt that runs away with memory stops itself"
echo '{}' | cap 60 "$CLI" debug hog > "$W/hog.out" 2> "$W/hog.err"; code=$?
want "it stops itself (exit 143) and says why" "[ $code = 143 ] && grep -q 'over 2 GB of memory' '$W/hog.err'"

echo "-- a bad release can be undone: kempt rollback"
H="$W/home"; mkdir -p "$H/.local/bin"; cp "$CLI" "$H/.local/bin/kempt"
printf '#!/bin/sh\n[ "$1" = version ] && echo "kempt v0.0.1" || echo "(noise from install)"\n' > "$H/.local/bin/kempt.prev"; chmod +x "$H/.local/bin/kempt.prev"
HOME="$H" "$H/.local/bin/kempt" rollback > "$W/rb.out" 2>&1; code=$?
want "rollback swaps the earlier kempt back in and says which it is, in one line" "[ $code = 0 ] && grep -q 'back on v0.0.1' '$W/rb.out' && [ \$(wc -l < '$W/rb.out') = 1 ] && [ \"\$(\"$H/.local/bin/kempt\" version)\" = 'kempt v0.0.1' ]"
want "the kempt it left is kept, to return to" "cmp -s '$CLI' '$H/.local/bin/kempt.prev'"
# an earlier kempt that knows neither version nor rollback (every release before v0.2.11): it prints its usage
cp "$CLI" "$H/.local/bin/kempt"; printf '#!/bin/sh\n[ "$1" = install ] || { echo "usage: kempt <command>"; exit 1; }\n' > "$H/.local/bin/kempt.prev"; chmod +x "$H/.local/bin/kempt.prev"
HOME="$H" "$H/.local/bin/kempt" rollback > "$W/rb.out" 2>&1
want "an earlier kempt too old to roll forward: says so, and how to return" "[ $? = 0 ] && grep -q \"can't say its version or roll forward\" '$W/rb.out' && grep -q 'install.sh' '$W/rb.out' && ! grep -q 'usage:' '$W/rb.out'"
rm "$H/.local/bin/kempt.prev"; cp "$CLI" "$H/.local/bin/kempt"; HOME="$H" "$H/.local/bin/kempt" rollback > "$W/rb.out" 2>&1
want "with nothing to go back to, it says so and changes nothing" "[ $? = 1 ] && grep -q 'no earlier kempt' '$W/rb.out' && cmp -s '$CLI' '$H/.local/bin/kempt'"

echo "-- file names git would quote, and commands run from a subfolder"
repo names; git checkout -q main; mkdir -p sub src
printf 'export function greet() {\n  return 1;\n}\n' > café.ts; printf 'line1\nline2\nline3\n' > sub/c.txt
printf 'export function hi() {\n  return 1;\n}\n' > 'src/ü.ts'; printf 'import { hi } from "./ü";\nhi();\n' > src/use.ts
git add -A; git commit -qm files; git checkout -q --detach
agent names A; printf 'export function greet() {\n  return 2;\n}\n' > café.ts; git commit -qam "A edits greet"
git -C "$W/names/m" worktree add -q ../B -b agent-B main; printf 'export function greet() {\n  return 3;\n}\n' > ../B/café.ts
kempt status > ../out.txt 2>&1
want "status names café.ts as it is, with the function changed" "grep -q '\"café.ts\": \[' ../out.txt && grep -q '\"greet\"' ../out.txt && ! grep -q 'deleted' ../out.txt"
want "  and sees B changing the same function" "grep -q '\"sameParts\": \[' ../out.txt && grep -A3 sameParts ../out.txt | grep -q greet"
# a formatter hook that changes files after they are staged
printf '#!/bin/sh\ngit diff --cached --name-only -z | xargs -0 -I{} sh -c '"'"'echo "// fmt" >> "{}"'"'"'\n' > "$W/names/m/.git/hooks/pre-commit"; chmod +x "$W/names/m/.git/hooks/pre-commit"
printf 'export function greet() {\n  return 4;\n}\n' > café.ts
kempt commit -m "greet 4" > ../out.txt 2>&1; code=$?
want "commit folds a hook's change to café.ts into the commit" "[ $code = 0 ] && [ -z \"\$(git status --porcelain)\" ] && git show HEAD:café.ts | grep -q fmt"
echo line2-A > sub/c.txt; cd sub
kempt commit -m "sub edit" > ../../out.txt 2>&1; code=$?
want "commit from a subfolder folds the hook's change in too" "[ $code = 0 ] && [ -z \"\$(git status --porcelain)\" ] && git show HEAD:sub/c.txt | grep -q fmt"
cd ..; rm "$W/names/m/.git/hooks/pre-commit"
kempt rename hi hello --no-check > ../out.txt 2>&1
want "rename changes src/ü.ts too" "grep -q 'function hello' 'src/ü.ts' && grep -q 'hello()' src/use.ts"
git reset -q --hard
# B changes the same line of sub/c.txt and lands; A syncs from inside sub/
cd ../B; git checkout -q .; printf 'line1\nline2-B\nline3\n' > sub/c.txt; git commit -qam "B edits c"; kempt land > /dev/null 2>&1
cd ../A/sub; kempt sync > ../../out.txt 2>&1; code=$?
want "sync from a subfolder lists the conflict in sub/c.txt" "[ $code = 1 ] && grep -q '\"c.txt line 1' ../../out.txt"
want "  and its git add works from where the agent stands" "grep -q 'git add c.txt ' ../../out.txt && printf 'line1\nline2-AB\nline3\n// fmt\n' > c.txt && git add c.txt && git -c core.editor=true rebase --continue >/dev/null 2>&1"
cd ..

echo "-- a sync git refuses to start"
repo blocked; agent blocked A; echo mine > new.txt # not b.txt: on a Mac that is B's own B.txt
agent blocked B; echo theirs > new.txt; git add -A; git commit -qm "B adds new.txt"; kempt land > /dev/null 2>&1
cd ../A; kempt sync > ../out.txt 2>&1; code=$?
want "sync says the untracked new.txt is in the way, and how to fix it" "[ $code = 1 ] && grep -q 'new.txt' ../out.txt && grep -qi 'move or delete' ../out.txt && ! grep -q 'check afterwards failed' ../out.txt"
want "  and changed nothing" "[ \"\$(cat new.txt)\" = mine ] && [ \$(git rev-list --count HEAD) = 2 ]"

echo "-- a carried rename meets a pre-commit hook that says no"
repo carry; git checkout -q main; printf 'export function placeAt(x: number) {\n  return x;\n}\n' > p.ts; git add -A; git commit -qm p; git checkout -q --detach
agent carry A; agent carry B; sed -i.bak 's/placeAt/placeAtCell/' p.ts; rm p.ts.bak; git commit -qam "B renames placeAt"; kempt land > /dev/null 2>&1
cd ../A; printf 'import { placeAt } from "./p";\nexport const y = placeAt(1);\n' > use.ts; git add -A; git commit -qm "A calls placeAt"
printf '#!/bin/sh\necho "lint: no" >&2; exit 1\n' > "$W/carry/m/.git/hooks/pre-commit"; chmod +x "$W/carry/m/.git/hooks/pre-commit"
kempt sync > ../out.txt 2>&1; code=$?
want "sync never says ok with the carried rename left uncommitted" "[ -z \"\$(git status --porcelain --untracked-files=no)\" ] || { [ $code != 0 ] && ! grep -q '\"ok\": true' ../out.txt; }"
want "  and the next sync isn't stuck on it" "kempt sync > /dev/null 2>&1"

echo "-- tracked source under a folder named build"
repo built; git checkout -q main; mkdir -p src/build dist
printf 'export function calc() {\n  return 1;\n}\n' > src/build/c.ts; printf 'import { calc } from "./build/c";\ncalc();\n' > src/m.ts
printf 'function calc() { return 1; }\n' > dist/out.js; git add -A; git commit -qm files; git checkout -q --detach
agent built A; kempt rename calc compute --no-check > ../out.txt 2>&1
want "rename changes src/build/c.ts" "grep -q 'function compute' src/build/c.ts && grep -q 'compute()' src/m.ts"
want "  but not the built output in dist/" "grep -q 'function calc' dist/out.js"

echo "-- the word help as a name"
repo helpw; agent helpw A; printf 'export function help() {}\nhelp();\n' > h.ts; git add -A; git commit -qm h
kempt rename help showHelp --no-check > ../out.txt 2>&1
want "kempt rename help showHelp renames, not prints usage" "grep -q 'function showHelp' h.ts"
kempt help > ../out.txt 2>&1; want "kempt help still shows the commands" "grep -q '^usage: kempt' ../out.txt"
kempt rename help > ../out.txt 2>&1; want "kempt rename help still shows the commands" "grep -q '^usage: kempt' ../out.txt"

echo "-- kempt off and install with a settings.json written by another tool"
CH="$W/claude-home"; mkdir -p "$CH/.claude"
printf '\xef\xbb\xbf{"big": 12345678901234567890, "f": 1.50, "s": "\\ud83d", "hooks": {}}\n' > "$CH/.claude/settings.json"
HOME="$CH" kempt install > ../out.txt 2>&1; code=$?
want "install reads a settings.json that starts with a BOM, and adds the hook" "[ $code = 0 ] && grep -q '\" hook' '$CH/.claude/settings.json'"
want "  and keeps the BOM, big numbers and odd escapes exactly" "head -c3 '$CH/.claude/settings.json' | od -An -tx1 | tr -s ' ' | grep -q 'ef bb bf' && grep -q '12345678901234567890' '$CH/.claude/settings.json' && grep -q '1.50' '$CH/.claude/settings.json' && grep -q 'ud83d' '$CH/.claude/settings.json'"
HOME="$CH" kempt off > ../out.txt 2>&1
want "off takes the hook out" "! grep -q '\" hook' '$CH/.claude/settings.json' && grep -q '12345678901234567890' '$CH/.claude/settings.json'"
HOME="$CH" kempt install > /dev/null 2>&1; printf '{"hooks": {"PreToolUse": [{"hooks": [{"type": "command", "command": "\\"%s/.local/share/kempt/kempt\\" hook"}]}]},}\n' "$CH" > "$CH/.claude/settings.json"
HOME="$CH" kempt off > ../out.txt 2>&1; code=$?
want "off says when it can't read settings.json, instead of claiming the hook is gone" "[ $code != 0 ] && grep -q 'settings.json' ../out.txt && ! grep -q 'hook and the kempt notes' ../out.txt"
git config --global --unset merge.kempt.driver; rm -f "$W/xdg/git/attributes"
HOME="$CH" kempt install > ../out.txt 2>&1; code=$?
want "install with an unreadable settings.json changes nothing" "[ $code != 0 ] && ! git config --global merge.kempt.driver >/dev/null && [ ! -e '$W/xdg/git/attributes' ]"
rm -rf "$CH/.claude"; git config --global --remove-section merge.kempt 2>/dev/null; git config --global --unset rerere.enabled; rm -f "$W/xdg/git/attributes"

echo "-- a worktree inside the main one, and a submodule"
repo nested; agent nested A; cd ../m; git worktree add -q .claude/wt -b agent-n main
kempt status > ../out.txt 2>&1
want "status in the main folder leaves out a worktree inside it" "! grep -q 'claude/wt' ../out.txt"
cd ../A; git -c protocol.file.allow=always submodule add -q ../origin.git sub > /dev/null 2>&1; git commit -qm "add sub"
kempt land > /dev/null 2>&1; (cd sub && echo x > z.txt && git add -A && git commit -qm z)
kempt status > ../out.txt 2>&1
want "status leaves out an updated submodule" "! grep -q '\"sub\"' ../out.txt && ! grep -q deleted ../out.txt"

echo "-- a main branch called trunk"
mkdir -p "$W/trunk"; cd "$W/trunk"; git init -q -b trunk up; (cd up && echo one > a.txt && git add -A && git commit -qm one)
git clone -q up m; cd m; kempt setup > /dev/null; git checkout -q --detach
agent trunk A trunk
kempt status > ../out.txt 2>&1; want "status works with trunk as main (the remote's default branch)" "[ $? = 0 ] && grep -q '\"main\": \"trunk\"' ../out.txt"
git -C ../m remote remove origin; git config kempt.main trunk
kempt status > ../out.txt 2>&1; want "status works with trunk as main, named in config" "[ $? = 0 ] && grep -q '\"main\": \"trunk\"' ../out.txt"
kempt land > ../out.txt 2>&1; want "land puts the work on trunk" "[ $? = 0 ] && git log --format=%s trunk | grep -q \"A's work\""
kempt sync > ../out.txt 2>&1; want "sync works with trunk" "[ $? = 0 ]"

echo "-- small things sync said wrong"
cd "$W/names/A"; kempt sync -m "folded" > ../out.txt 2>&1; code=$?
want "sync -m without --squash is refused, saying it needs --squash" "[ $code = 2 ] && grep -q -- '--squash' ../out.txt"
# a sync stopped part-way on no branch (held mid-rebase by a slow post-checkout hook)
git checkout -q --detach; echo d > d.txt; git add d.txt; git commit -qm d
cd ../B; echo e > e.txt; git add e.txt; git commit -qm e; kempt land > /dev/null 2>&1; cd ../A
printf '#!/bin/sh\nsleep 30\n' > "$W/names/m/.git/hooks/post-checkout"; chmod +x "$W/names/m/.git/hooks/post-checkout"
"$CLI" sync > /dev/null 2>&1 & SPID=$!
for i in $(seq 100); do [ -d "$W/names/m/.git/worktrees/A/rebase-merge" ] && break; sleep 0.1; done; sleep 0.5; kill -9 $SPID; sleep 1.5
rm "$W/names/m/.git/hooks/post-checkout"; kempt status > /dev/null 2> ../out.txt
want "a stopped sync on no branch says which commit it put the folder back on" "grep -qE 'back on [0-9a-f]{8} as it was' ../out.txt"
echo "-- main's folder is detached, and another branch's name starts with main's"
repo prefix; git worktree add -q ../docs -b main-docs main; agent prefix A
kempt land > ../out.txt 2>&1
want "A lands on main, not on main-docs" "[ $? = 0 ] && git log --format=%s main | grep -q \"A's work\" && ! git log --format=%s main-docs | grep -q \"A's work\""
want "  and A's branch still has its work" "git log --format=%s agent-A | grep -q \"A's work\""

echo "-- an agent commits more while its landing waits"
repo waited; git config kempt.check "sleep 3"; agent waited C; agent waited A
(cd ../C && "$CLI" land > /dev/null 2>&1) & P1=$!; sleep 1
(cd ../A && "$CLI" land > ../A.out 2>&1) & P2=$!; sleep 1
echo more > more.txt; git add -A; git commit -qm "A more"; wait $P1 $P2
want "the newer commit is still on A's branch" "git log --format=%s agent-A | grep -q 'A more' && git log --format=%s main | grep -q \"A's work\""
want "  and A is told it isn't on main yet, and what to run" "grep -q 'Not on main yet' ../A.out && grep -q 'kempt sync, then kempt land' ../A.out"

echo "-- B started from A's branch, both in one batch"
repo stacked; git config kempt.check "sleep 2"; agent stacked C; agent stacked A
echo again >> A.txt; git commit -qam "A again"; git -C ../m worktree add -q ../B -b agent-B agent-A
cd ../B; echo B > B.txt; git add -A; git commit -qm "B's work"
(cd ../C && "$CLI" land > /dev/null 2>&1) & P1=$!; sleep 1
(cd ../B && "$CLI" land > ../B.out 2>&1; echo $? > ../B.code) & P2=$!; (cd ../A && "$CLI" land > ../A.out 2>&1; echo $? > ../A.code) & P3=$!; wait $P1 $P2 $P3
want "both land, each commit once" "[ \$(cat ../A.code)\$(cat ../B.code) = 00 ] && [ \$(git log --format=%s main | wc -l) = 5 ] && [ -z \"\$(git log --format=%s main | sort | uniq -d)\" ]"
want "  B is told about its own commit only" "grep -q landed ../B.out && ! grep -q 'commits;' ../B.out"

echo "-- kempt land run twice in one folder"
repo twice; git config kempt.check "sleep 2"; agent twice A
("$CLI" land > ../A1.out 2>&1) & P1=$!; sleep 0.5
kempt land > ../A2.out 2>&1
want "the second says a landing is already running here, and to wait" "[ $? = 1 ] && grep -q 'already running in this folder' ../A2.out && grep -q 'Wait for it' ../A2.out"
wait $P1; want "  the first lands" "grep -q '^landed' ../A1.out"

echo "-- an agent stopped politely after its work landed"
# In order, whatever the machine's load: C leads, held at its check until A waits behind it and is
# paused; then C's checks pass, C lands A too, and A is stopped as it wakes to hear so.
repo stopped; git config kempt.check "until [ -e '$W/stopped/go' ]; do sleep 0.05; done"; agent stopped C; agent stopped A
(cd ../C && "$CLI" land > /dev/null 2>&1) & P1=$!
for i in $(seq 600); do [ -s ../m/.git/kempt-land.lock ] && break; sleep 0.05; done
"$CLI" land > ../A.out 2>&1 & APID=$!; Q=../m/.git/kempt-queue/agent-%41.json
for i in $(seq 600); do grep -q '"waiting"' $Q 2>/dev/null && break; sleep 0.05; done; kill -STOP $APID; touch ../go
for i in $(seq 600); do grep -q '"landed"' $Q 2>/dev/null && break; sleep 0.05; done; kill -TERM $APID; kill -CONT $APID; wait $APID $P1
want "it says the work landed, not that it was undone" "git log --format=%s main | grep -q \"A's work\" && grep -q 'already landed on main' ../A.out && ! grep -q 'is undone' ../A.out"

echo "-- a leader killed mid-checkout leaves git's index.lock behind"
repo locked; git config kempt.check "sleep 3"; agent locked A
"$CLI" land > /dev/null 2>&1 & APID=$!; G=../m/.git/worktrees/A
for i in $(seq 100); do [ -e $G/kempt-busy ] && break; sleep 0.05; done; sleep 0.5
kill -9 $APID; wait $APID 2>/dev/null # (its check dies with it)
touch $G/index.lock; sed -i.bak -E 's/,"group":[0-9]+//' $G/kempt-busy; sleep 1.5 # as a killed plain git leaves it
kempt land > ../out.txt 2>&1
want "the next kempt land puts the folder back and lands" "[ $? = 0 ] && [ \"\$(git branch --show-current)\" = agent-A ] && git log --format=%s main | grep -q \"A's work\""

echo "-- 4. the queue is held by a paused process"
wait $BPID; read code took < "$W/paused/B.code"
want "B stops (exit 1) between 2 and 3 minutes, not after an hour" "[ $code = 1 ] && [ $took -ge 115 ] && [ $took -le 180 ]"
want "B says the holder is paused, and its work is safe" "grep -q 'has paused that process' '$W/paused/B.out' && grep -q 'safe on your branch' '$W/paused/B.out'"
want "B said so while it waited" "grep -q \"waiting for agent-A's landing, which is paused\" '$W/paused/B.out'"
want "B left the queue; main never moved" "[ ! -e '$W/paused/m/.git/kempt-queue/agent-%42.json' ] && [ \$(git -C '$W/paused/m' rev-list --count main) = 1 ]"
sed 's/^/        /' "$W/paused/B.out" | tail -2

exit $bad
