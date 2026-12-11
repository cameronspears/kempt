#!/bin/bash
# Does `kempt land` stop an agent from wiping out work another agent just landed? Replays the
# rubber-band-gp accident (2 Dec 2026: an agent squashed with `git reset --soft main` a second
# after main moved, and its commit deleted the other agent's buildings) and the other common way
# it happens (rewriting a file from a copy read before the other agent landed). Then checks that
# honest changes still land: different code, a real revert, moved code, --replaces, a branch
# undoing its own work, and --squash. No AI involved.
# Usage: bench/guard.sh <workdir> [path to kempt]
set -u
HERE=$(cd "$(dirname "$0")/.." && pwd); W=$1; CLI=${2:-$HERE/kempt}
kempt() { perl -e '$t = shift; $p = fork // die; exec @ARGV or exit 127 unless $p; $SIG{ALRM} = sub { kill 9, $p }; alarm $t; waitpid $p, 0; exit($? & 127 ? 128 + ($? & 127) : $? >> 8)' "${LIMIT:-300}" "$CLI" "$@"; } # killed if it runs over 5 minutes
[ ! -e "$W" ] || [ -e "$W/.kempt-trial" ] || { echo "refusing: $W exists and is not a kempt trial folder" >&2; exit 2; }
export GIT_CONFIG_GLOBAL="$W/gitconfig" XDG_CONFIG_HOME="$W/xdg"
pass=0; fail=0
expect() { # expect <what> <landed|refused> <exit code of kempt land>
  got=landed; [ "$3" = 0 ] || got=refused
  if [ "$got" = "$2" ]; then pass=$((pass + 1)); echo "ok    $1: $got"; else fail=$((fail + 1)); echo "WRONG $1: $got (wanted $2)"; fi
}
check() { if eval "$2"; then pass=$((pass + 1)); echo "ok    $1"; else fail=$((fail + 1)); echo "WRONG $1"; fi; }
fresh() { # a repo with main, and two agents' worktrees A and B
  rm -rf "$W"; mkdir -p "$W/xdg"; touch "$W/.kempt-trial"; cd "$W"
  printf '[user]\n\tname = a\n\temail = a@a\n' > gitconfig
  git init -q -b main main && cd main
  node "$HERE/bench/fixture.mjs" . && git add -A && git commit -qm base && kempt setup >/dev/null
  git checkout -q --detach
  git worktree add -q ../A -b agent-A main; git worktree add -q ../B -b agent-B main
}
buildings() { # agent A adds the buildings: a new file and a new method, then lands
  cd "$W/A"
  python3 - <<'PY'
open('buildings.ts', 'w').write(''.join(f"export const building{i} = {{ key: 'tower-{i}', w: {i % 3 + 1}, h: 2 }};\n" for i in range(30)))
s = open('game.ts').read(); k = '  build(d: BuildDef) {'
open('game.ts', 'w').write(s.replace(k, ''.join(f"  canBuild{i}(d: BuildDef) {{ return this.placeAt(d)[2] && d.key !== 'wall-{i}'; }}\n" for i in range(10)) + k, 1))
PY
  git add -A && git commit -qm "buildings" && kempt land >/dev/null; A_SHA=$(git rev-parse main)
}
edit_b() { cd "$W/B"; sed -i.bak "s/    return x \* $1;/    return x * $1; \/\/ B/" game.ts && rm game.ts.bak; }

echo "-- the accident: B squashes with reset --soft main after A landed"
fresh; edit_b 7; git commit -qam "B work"; buildings
cd "$W/B"; git reset -q --soft main; git commit -qm "B work, squashed"; kempt land > ../out.txt 2>&1; expect "reset --soft squash" refused $?
check "  says what it would remove" "grep -q 'removes' ../out.txt && grep -q '${A_SHA:0:7}' ../out.txt"
check "  main still has the buildings" "git -C ../main show main:buildings.ts >/dev/null 2>&1"
check "  A is told" "[ -s ../main/.git/worktrees/A/kempt-inbox ]"
check "  kempt report counts it as not landed" "grep -q '\"ok\":false,\"step\":\"keeps others' ../main/.git/kempt-lands.log && (cd ../main && \"$CLI\" report | grep -q 'keeps others.* recent work 1')"
head -1 ../out.txt | sed 's/^/        /'

echo "-- B rewrites game.ts from a copy it read before A landed"
fresh; cp "$W/B/game.ts" "$W/stale.ts"; buildings
cd "$W/B"; kempt sync >/dev/null; cp ../stale.ts game.ts; edit_b 9; git commit -qam "B from a stale copy"
kempt land > ../out.txt 2>&1; expect "stale copy" refused $?
kempt land --replaces "${A_SHA:0:7}" > ../out.txt 2>&1; expect "  same, with --replaces" landed $?
check "  commit says what it replaces" "git -C ../main log -1 --format=%B main | grep -q 'Kempt-Replaces: ${A_SHA:0:7}'"
cat ../main/.git/worktrees/A/kempt-inbox | sed "s/^/        /"
check "  A is told" "grep -q 'on purpose' ../main/.git/worktrees/A/kempt-inbox"

echo "-- honest changes"
fresh; buildings; cd "$W/B"; kempt sync >/dev/null; edit_b 11; git commit -qam "B elsewhere"
kempt land > ../out.txt 2>&1; expect "different code" landed $?
head -1 ../out.txt | sed 's/^/        /'
fresh; buildings; cd "$W/B"; kempt sync >/dev/null; git revert --no-edit "$A_SHA" >/dev/null; kempt land >/dev/null 2>&1; expect "real git revert" landed $?
fresh; buildings; cd "$W/B"; kempt sync >/dev/null
python3 - <<'PY'
s = open('game.ts').read(); moved = [l for l in s.split('\n') if 'canBuild' in l]
open('game.ts', 'w').write('\n'.join(l for l in s.split('\n') if 'canBuild' not in l))
open('rules.ts', 'w').write('export const rules = {\n' + '\n'.join(moved) + '\n};\n')
PY
git add -A; git commit -qm "move the rules"; kempt land >/dev/null 2>&1; expect "moved code" landed $?
fresh; buildings; cd "$W/A"; git rm -q buildings.ts; git commit -qm "no buildings after all"; kempt land >/dev/null 2>&1; expect "A undoes its own work" landed $?
fresh; cd "$W/B"; for n in 13 15 17; do edit_b $n; git commit -qam "step $n"; done
kempt land > ../out.txt 2>&1; c=$?; check "  several commits: suggests --squash" "grep -q -- '--squash' ../out.txt"
fresh; cd "$W/B"; for n in 13 15 17; do edit_b $n; git commit -qam "step $n"; done
kempt land --squash -m "B in one" >/dev/null 2>&1; expect "--squash" landed $?
check "  as one commit" "[ \$(git -C ../main rev-list --count main) = 2 ] && [ \"\$(git -C ../main log -1 --format=%s main)\" = 'B in one' ]"

fresh; cd "$W/A"; sed -i.bak 's/let cx = Math.floor/let cx = Math.round/' game.ts && rm game.ts.bak; git commit -qam "round the cell"; kempt land >/dev/null
cd "$W/B"; sed -i.bak 's/return \[cx, cy, ok\];/return [cx, cy, ok \&\& cx >= 0];/' game.ts && rm game.ts.bak; git commit -qam "no negative cells"
kempt land > ../out.txt 2>&1; expect "same function, different lines" landed $?
check "  lists the other agent's commit on that function" "grep -A1 'same functions' ../out.txt | grep -q 'round the cell (agent-A): .*placeAt'"
sed 's/^/        /' ../out.txt
fresh; cd "$W/A"; sed -i.bak 's/let cx = Math.floor/let cx = Math.round/' game.ts && rm game.ts.bak; git commit -qam "round the cell"; kempt land >/dev/null
edit_b 7; git commit -qam "B elsewhere"; kempt land > ../out.txt 2>&1; expect "different functions" landed $?
check "  says nothing about the same functions" "! grep -q 'same functions' ../out.txt" # B leads its own batch: its folder is on main before it reports

echo "-- the hook"
fresh; buildings; cd "$W/B"
d=$(printf '{"tool_name":"Bash","cwd":"%s","tool_input":{"command":"git reset --soft main && git commit -m x"}}' "$W/B" | kempt hook)
check "refuses reset --soft main when behind" "grep -q '\"deny\"' <<<'$d'"
d=$(printf '{"tool_name":"Bash","cwd":"%s","tool_input":{"command":"git commit -m \\"docs: never run git reset --soft main here\\""}}' "$W/B" | kempt hook)
check "allows a commit message that only mentions it" "! grep -q deny <<<'$d'"
kempt sync >/dev/null
d=$(printf '{"tool_name":"Bash","cwd":"%s","tool_input":{"command":"git reset --soft main"}}' "$W/B" | kempt hook)
check "allows it when up to date" "! grep -q deny <<<'$d'"

echo "$pass right, $fail wrong"; [ $fail = 0 ]
