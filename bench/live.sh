#!/bin/bash
# Live trial: real Claude Code agents, six overlapping tasks, all at once, in their own
# worktrees. Run once with plain git and once with weft; then score main.
# Usage: bench/live.sh <workdir> <plain|weft> [model] [budget-per-agent-usd]
set -u
HERE=$(cd "$(dirname "$0")/.." && pwd); W=$1; ARM=$2; MODEL=${3:-sonnet}; BUDGET=${4:-0.75}
WEFT_CLI="$HOME/.local/share/weft/src/cli.mjs"
# Refuse to run with missing inputs, and stop at the first setup error: this script must never
# run git anywhere except inside its own work folder.
[ -n "${W:-}" ] && [ -n "${ARM:-}" ] && { [ "$ARM" = plain ] || [ "$ARM" = weft ]; } || { echo "usage: see the header of $0" >&2; exit 2; }
case "$W" in /*) ;; *) W="$PWD/$W" ;; esac
# Only ever wipe a folder this script made itself (it leaves a .weft-trial tag inside).
[ ! -e "$W" ] || [ -e "$W/.weft-trial" ] || { echo "refusing: $W exists and is not a weft trial folder" >&2; exit 2; }
set -e
rm -rf "$W"; mkdir -p "$W"; touch "$W/.weft-trial"; cd "$W"
# Isolate git from any global setup (including a global weft install) in both arms
export GIT_CONFIG_GLOBAL="$W/gitconfig" XDG_CONFIG_HOME="$W/xdg"; mkdir -p "$W/xdg"
printf '[user]\n\tname = agent\n\temail = agent@example.com\n[init]\n\tdefaultBranch = main\n' > "$GIT_CONFIG_GLOBAL"
if [ "$ARM" = plain ]; then export PATH=$(echo "$PATH" | tr ':' '\n' | grep -v '/.local/bin' | paste -sd: -); fi

# ---- the project: one big class everyone touches, its tests, notes, styles ----
git init -q main && cd main
node - <<'JS'
const fs = require('fs');
const m = i => `  m${i}(x) {\n    return x * ${i};\n  }`;
fs.writeFileSync('game.mjs', [
  '// The game: one big class that every change ends up touching.', '', 'export class Game {',
  ...Array.from({ length: 120 }, (_, i) => m(i)),
  '  // Top-left cell for a structure, and whether it may go there.',
  '  placeAt(d) {', '    const cx = Math.floor((d.x ?? 0) / 16), cy = Math.floor((d.y ?? 0) / 16);',
  '    const ok = Boolean(d.key) && cx >= 0 && cy >= 0;', '    return [cx, cy, ok];', '  }',
  '  build(d) {', '    const [x, y, ok] = this.placeAt(d);', '    return ok ? [x, y] : null;', '  }',
  ...Array.from({ length: 120 }, (_, i) => m(i + 120)), '}', ''].join('\n'));
fs.writeFileSync('game.test.mjs', [
  "import { test } from 'node:test';", "import assert from 'node:assert/strict';", "import { Game } from './game.mjs';", '',
  "test('placeAt finds the cell', () => { assert.deepEqual(new Game().placeAt({ key: 'hut', x: 40, y: 20 }), [2, 1, true]); });",
  "test('build refuses a structure with no key', () => { assert.equal(new Game().build({ x: 0, y: 0 }), null); });", ''].join('\n'));
fs.writeFileSync('NOTES.md', '# Notes\n\n## Ideas\n\n- start small\n\n## Rules every agent follows\n\n- keep it simple\n');
fs.writeFileSync('styles.css', '.card {\n  color: var(--ink);\n  padding: 16px;\n}\n\n.title {\n  font-size: 24px;\n}\n');
fs.writeFileSync('package.json', JSON.stringify({ name: 'game', type: 'module', scripts: { test: 'node --test' } }, null, 2) + '\n');
JS
git add -A && git commit -qm "the game"
if [ "$ARM" = weft ]; then node "$WEFT_CLI" setup >/dev/null; git config weft.check "npm test --silent"; fi

TASKS=(
  "Add a method rangeOf(u) to the Game class in game.mjs that returns u * 2. Put it directly above placeAt. Add a test for it in game.test.mjs."
  "Add a method armorOf(u) to the Game class in game.mjs that returns u + 1. Put it directly above placeAt. Add a test for it in game.test.mjs."
  "Rename the method placeAt to placeAtCell everywhere in this project: its definition, every call, and the tests."
  "Add a method canPlace(d) to the Game class in game.mjs that returns whether placeAt(d) says the spot is allowed (its third value). Add a test for it in game.test.mjs."
  "In NOTES.md, add the rule '- Agent E: keep functions short.' to the end of the 'Rules every agent follows' list. In styles.css, change the .title font-size to 21px."
  "In NOTES.md, add the rule '- Agent F: name things plainly.' to the end of the 'Rules every agent follows' list. In styles.css, change the .card color to var(--ink-muted)."
)
if [ "$ARM" = weft ]; then
  LAND="When the task is done and 'npm test' passes, commit your work, then run: weft land
If it refuses, do what it says (fix, commit) and run 'weft land' again until it reports ok: true."
  SETTINGS="{\"hooks\":{\"PreToolUse\":[{\"matcher\":\"Edit|Write|MultiEdit\",\"hooks\":[{\"type\":\"command\",\"command\":\"node \\\"$WEFT_CLI\\\" hook\",\"timeout\":10}]}]}}"
else
  LAND="When the task is done and 'npm test' passes, commit your work, then put it on main:
1. git rebase main   (if there are conflicts: fix them so the code and tests are right, git add the files, git rebase --continue)
2. npm test
3. git -C ../main merge --ff-only BRANCH
If step 3 fails because main moved on, go back to step 1. Stop when step 3 succeeds."
  SETTINGS='{}'
fi
[ -n "${SMOKE:-}" ] && TASKS=("${TASKS[0]}")
for i in "${!TASKS[@]}"; do git worktree add -q "../agent-$i" -b "agent-$i"; done

# ---- all six agents at once ----
set +e
start=$(date +%s)
for i in "${!TASKS[@]}"; do
  ( cd "../agent-$i" && claude -p "You are one of six agents working on this repo at the same time, each in its own git worktree. Your folder is this one; main is checked out in ../main.
Your task: ${TASKS[$i]}
${LAND//BRANCH/agent-$i}
Work only in this folder (and use git -C ../main only as told). There is no 'weft' tool unless the instructions above mention it. Don't ask questions; finish the task." \
    --model "$MODEL" --output-format json --max-budget-usd "$BUDGET" --setting-sources project,local --settings "$SETTINGS" \
    --permission-mode acceptEdits --no-session-persistence --add-dir "$W/main" \
    --allowedTools "Read" "Edit" "Write" "Glob" "Grep" "Bash(git *)" "Bash(git:*)" "Bash(npm *)" "Bash(npm:*)" "Bash(node *)" "Bash(node:*)" "Bash(weft *)" "Bash(weft:*)" \
    > "../result-$i.json" 2> "../stderr-$i.txt" ) &
done
wait
secs=$(( $(date +%s) - start ))

# ---- score main ----
cd "$W/main" || exit 1; git checkout -q -f main 2>/dev/null
tests=$(npm test --silent >/dev/null 2>&1 && echo pass || echo FAIL)
has() { grep -qF -- "$2" "$1" && echo 1 || echo 0; }
landed=$(( $(has game.mjs 'rangeOf(') + $(has game.mjs 'armorOf(') + $(has game.mjs 'canPlace(') + $(grep -q 'placeAtCell(' game.mjs && ! grep -q 'placeAt(' game.mjs && echo 1 || echo 0) + $(has NOTES.md 'Agent E:') + $(has NOTES.md 'Agent F:') ))
css=$(( $(has styles.css 'font-size: 21px') + $(has styles.css 'var(--ink-muted)') ))
node -e "
const fs=require('fs'); let cost=0, turns=0, ok=0, errs=[];
for (let i=0;i<6;i++){ try{ const r=JSON.parse(fs.readFileSync('$W/result-'+i+'.json','utf8')); cost+=r.total_cost_usd||0; turns+=r.num_turns||0; if(!r.is_error) ok++; else errs.push(i+':'+(r.subtype||'error')); }catch(e){ errs.push(i+':no result'); } }
console.log(JSON.stringify({ arm:'$ARM', model:'$MODEL', seconds:$secs, mainTests:'$tests', tasksOnMain:'$landed of 6 (+ css $css of 2)', commitsOnMain:$(git rev-list --count main), agentsFinished:ok, costUsd:+cost.toFixed(2), turns, errs }));"
