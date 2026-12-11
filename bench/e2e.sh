#!/bin/bash
# Three agents edit the same big file and the same notes file in parallel worktrees, then
# land one by one. Run it twice to compare: plain git vs kempt.
# Usage: bench/e2e.sh <workdir> [kempt]
set -u; HERE=$(cd "$(dirname "$0")/.." && pwd); CLI="$HERE/kempt"; W=$1; LAYER=${2:-}
kempt() { perl -e '$t = shift; $p = fork // die; exec @ARGV or exit 127 unless $p; $SIG{ALRM} = sub { kill 9, $p }; alarm $t; waitpid $p, 0; exit($? & 127 ? 128 + ($? & 127) : $? >> 8)' "${LIMIT:-300}" "$CLI" "$@"; } # killed if it runs over 5 minutes
# the plain-git run must ignore a globally installed kempt
[ -z "$LAYER" ] && export GIT_CONFIG_GLOBAL=/dev/null XDG_CONFIG_HOME="$W.noconfig"
rm -rf "$W"; mkdir -p "$W"; cd "$W"
git init -q -b main main && cd main && git config user.email a@a && git config user.name a
node "$HERE/bench/fixture.mjs" . && git add -A && git commit -qm base
[ -n "$LAYER" ] && kempt setup >/dev/null
for a in A B C; do git worktree add -q ../$a -b agent-$a; done
edit() { python3 - "$@" <<'PY'
import sys; f, find, new = sys.argv[1:4]; new = new.replace('\\n', '\n'); s = open(f).read(); assert find in s, (f, find); open(f, 'w').write(s.replace(find, new, 1))
PY
}
# A: edits inside placeAt, adds a method just above it, appends a rule
cd ../A; edit game.ts '    let explored = true;' '    let explored = true; // A: fog rule'
edit game.ts '  // Top-left cell for a structure centred' '  rangeOf(u: number) { return u * 2; }\n  // Top-left cell for a structure centred'
printf -- '- Agent A: every order gets a voice line.\n' >> NOTES.md
# B: adds a different method at the same spot, edits another line of placeAt, appends a rule
cd ../B; edit game.ts '  // Top-left cell for a structure centred' '  armorOf(u: number) { return u + 1; }\n  // Top-left cell for a structure centred'
edit game.ts '    return [cx, cy, ok];' '    return [cx, cy, ok]; // B'
printf -- '- Agent B: no menu deeper than two clicks.\n' >> NOTES.md
# C: adds an import at the top, a helper at the end, appends a rule
cd ../C; edit game.ts 'type BuildDef' "import { clamp } from './util';\ntype BuildDef"
printf '\nexport const AGENT_C = 1;\n' >> game.ts
printf -- '- Agent C: the map is readable at a glance.\n' >> NOTES.md
for a in A B C; do (cd ../$a && git commit -qam "agent $a"); done
if [ -n "$LAYER" ]; then echo "what agent B sees before landing (kempt status):"
  (cd ../B && kempt status | python3 -c "import json,sys;[print('  ',o['file'],'vs',o['branch'],'->',o['risk'],o['sameParts']) for o in json.load(sys.stdin)['overlaps']]"); fi
for a in A B C; do cd ../$a
  if git rebase -q main >/dev/null 2>&1; then git -C ../main merge -q --ff-only agent-$a && echo "agent $a: landed"
  else echo "agent $a: STUCK in $(git diff --name-only --diff-filter=U | tr '\n' ' ')"; git rebase --abort; fi
done
cd ../main; kept=0
for p in 'Agent A:' 'Agent B:' 'Agent C:'; do grep -q "$p" NOTES.md && kept=$((kept+1)); done
for p in 'rangeOf(u' 'armorOf(u' "from './util'" 'AGENT_C' 'A: fog rule' 'ok]; // B'; do grep -qF "$p" game.ts && kept=$((kept+1)); done
echo "changes on main: $kept of 9"
