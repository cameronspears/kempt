#!/bin/bash
# Bigger live trial: 12 real Claude Code agents at once on a copy of a real TypeScript
# project (one ~7,700-line file everyone touches). Plain git vs weft. Read-only on the source.
# Usage: bench/live-big.sh <workdir> <plain|weft> <source-repo> [model] [budget-per-agent-usd]
# The source repo must have node_modules installed and `npx tsc --noEmit` passing.
# The 12 tasks below are written for one public TypeScript game repo (a big Game class with
# placeAt/danger0 methods, TENETS.md, CLAUDE.md, README.md). Rewrite T=( ) for your own repo.
set -u
W=$1; ARM=$2; SRC=$3; MODEL=${4:-sonnet}; BUDGET=${5:-0.8}
WEFT_CLI="$HOME/.local/share/weft/src/cli.mjs"
rm -rf "$W"; mkdir -p "$W"; cd "$W"
export GIT_CONFIG_GLOBAL="$W/gitconfig" XDG_CONFIG_HOME="$W/xdg"; mkdir -p "$W/xdg"
printf '[user]\n\tname = agent\n\temail = agent@example.com\n' > "$GIT_CONFIG_GLOBAL"
[ "$ARM" = plain ] && export PATH=$(echo "$PATH" | tr ':' '\n' | grep -v '/.local/bin' | paste -sd: -)
git clone -q --no-hardlinks "$SRC" main && cd main && git checkout -q -B main && git remote remove origin
CHECK="node_modules/.bin/tsc --noEmit"
ln -s "$SRC/node_modules" node_modules; echo node_modules >> .git/info/exclude  # never commit the shared packages link
if [ "$ARM" = weft ]; then node "$WEFT_CLI" setup >/dev/null; git config weft.check "$CHECK"; fi

T=(
  "In src/game.ts, add a method unitsOf(team: number) to the Game class that returns this.units.filter((u) => u.team === team). Put it directly above the placeAt method (and its comment)."
  "In src/game.ts, add a method bldsOf(team: number) to the Game class that returns this.blds.filter((b) => b.team === team). Put it directly above the placeAt method (and its comment)."
  "Rename the Game method placeAt to placeAtCell everywhere in src/ (its definition and every call)."
  "In src/game.ts, add a method canPlaceHere(d: BuildDef): boolean to the Game class that returns this.placeAt(d)[2]. Put it directly below the placeAt method."
  "Rename the Game method danger0 to dangerNear everywhere in src/ (its definition and every call)."
  "In src/game.ts, add a method enemyDangerAt(x: number, y: number): number to the Game class that returns this.danger0(x, y). Put it directly below the danger0 method."
  "In TENETS.md, add the line '- Agent G: every screen answers one question.' as the last item of the list under '## The tenets' (before the next heading)."
  "In TENETS.md, add the line '- Agent H: nothing moves without a reason.' as the last item of the list under '## The tenets' (before the next heading)."
  "In src/game.ts, add 'export const VERSION_TAG = \"trial\";' on its own line directly after the last import line at the top of the file."
  "In src/game.ts, add 'export const BUILD_NOTE = \"agents\";' on its own line directly after the last import line at the top of the file."
  "At the end of CLAUDE.md, add a new line: 'Agent K: keep notes short.'"
  "At the end of README.md, add a new line: 'Agent L: built by many hands.'"
)
if [ "$ARM" = weft ]; then
  LAND="When the task is done and the check passes, commit your work, then run: weft land
If it refuses, do what it says (fix, commit) and run 'weft land' again until it reports ok: true."
  SETTINGS="{\"hooks\":{\"PreToolUse\":[{\"matcher\":\"Edit|Write|MultiEdit\",\"hooks\":[{\"type\":\"command\",\"command\":\"node \\\"$WEFT_CLI\\\" hook\",\"timeout\":10}]}]}}"
else
  LAND="When the task is done and the check passes, commit your work, then put it on main:
1. git rebase main   (if there are conflicts: fix them so the code is right and the check passes, git add the files, git rebase --continue)
2. run the check again
3. git -C ../main merge --ff-only BRANCH
If step 3 fails because main moved on, go back to step 1. Stop when step 3 succeeds."
  SETTINGS='{}'
fi
N=${#T[@]}; [ -n "${SMOKE:-}" ] && N=1
for ((i = 0; i < N; i++)); do git worktree add -q "../agent-$i" -b "agent-$i"; ln -s "$SRC/node_modules" "../agent-$i/node_modules"; done
git checkout -q --detach 2>/dev/null; git checkout -q main  # main stays checked out in ./main

start=$(date +%s)
for ((i = 0; i < N; i++)); do
  ( cd "../agent-$i" && claude -p "You are one of $N agents working on this repo at the same time, each in its own git worktree. Your folder is this one; main is checked out in ../main.
Your task: ${T[$i]}
The check is: $CHECK   (it must pass before you land; it takes about a second)
${LAND//BRANCH/agent-$i}
Keep the change minimal. Work only in this folder (and use git -C ../main only as told). There is no 'weft' tool unless the instructions above mention it. Don't ask questions; finish the task." \
    --model "$MODEL" --output-format json --max-budget-usd "$BUDGET" --setting-sources project,local --settings "$SETTINGS" \
    --permission-mode acceptEdits --no-session-persistence --add-dir "$W/main" \
    --allowedTools "Read" "Edit" "Write" "Glob" "Grep" "Bash(git *)" "Bash(git:*)" "Bash(node *)" "Bash(node:*)" "Bash(node_modules/.bin/tsc *)" "Bash(weft *)" "Bash(weft:*)" \
    > "../result-$i.json" 2> "../stderr-$i.txt" ) &
done
wait
secs=$(( $(date +%s) - start ))

cd "$W/main"; git checkout -q -f main
check=$($CHECK >/dev/null 2>&1 && echo pass || echo FAIL)
has() { grep -qF -- "$2" "$1" && echo 1 || echo 0; }
none() { grep -rqF -- "$1" src && echo 0 || echo 1; }
done_=$(( $(has src/game.ts 'unitsOf(') + $(has src/game.ts 'bldsOf(') + $( [ "$(has src/game.ts 'placeAtCell(')$(none 'placeAt(')" = 11 ] && echo 1 || echo 0) \
  + $(has src/game.ts 'canPlaceHere(') + $( [ "$(has src/game.ts 'dangerNear(')$(none 'danger0(')" = 11 ] && echo 1 || echo 0) + $(has src/game.ts 'enemyDangerAt(') \
  + $(has TENETS.md 'Agent G:') + $(has TENETS.md 'Agent H:') + $(has src/game.ts 'VERSION_TAG') + $(has src/game.ts 'BUILD_NOTE') + $(has CLAUDE.md 'Agent K:') + $(has README.md 'Agent L:') ))
node -e "
const fs=require('fs'); let cost=0, turns=0, ok=0, errs=[], worst=0;
for (let i=0;i<$N;i++){ try{ const r=JSON.parse(fs.readFileSync('$W/result-'+i+'.json','utf8')); cost+=r.total_cost_usd||0; turns+=r.num_turns||0; worst=Math.max(worst,r.num_turns||0); if(!r.is_error) ok++; else errs.push(i+':'+(r.subtype||'error')); }catch(e){ errs.push(i+':no result'); } }
console.log(JSON.stringify({ arm:'$ARM', agents:$N, model:'$MODEL', seconds:$secs, mainCheck:'$check', tasksOnMain:'$done_ of 12', agentsFinished:ok, costUsd:+cost.toFixed(2), turns, worstAgentTurns:worst, errs }));"
