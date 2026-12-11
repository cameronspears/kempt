#!/bin/bash
# Bigger live trial: up to 48 real Claude Code agents (AGENTS=n for fewer) at once on a copy of a real TypeScript
# project (one ~7,700-line file everyone touches). Plain git vs kempt. Read-only on the source.
# Usage: bench/live-big.sh <workdir> <plain|kempt|mergiraf|weave> <source-repo> [model] [budget-per-agent-usd]
# Peer arms: mergiraf = plain git landing with Mergiraf as the merge driver; weave = Weave set up for
# the repo, landing with `weave land --onto main --verify-cmd <check>` (Weave's own workflow).
# The source repo must have node_modules installed and `npx tsc --noEmit` passing.
# The tasks below are written for one public TypeScript game repo (a big Game class with
# placeAt/danger0 methods, TENETS.md, CLAUDE.md, README.md). Rewrite T=( ) for your own repo.
set -u
W=$1; ARM=$2; SRC=$3; MODEL=${4:-sonnet}; BUDGET=${5:-0.8}
KEMPT_CLI="${KEMPT_CLI:-$HOME/.local/share/kempt/kempt}"
# SIM_S=n: a slow check shaped like a real one (type check, then an n-second simulation stood in for
# by sleep), every step logged. ONCE=1: kempt agents are told land runs the check (not to run it first).
# Refuse to run with missing inputs, and stop at the first setup error: this script must never
# run git anywhere except inside its own work folder.
[ -n "${W:-}" ] && [ -n "${ARM:-}" ] && { [ "$ARM" = plain ] || [ "$ARM" = kempt ] || [ "$ARM" = mergiraf ] || [ "$ARM" = weave ]; } || { echo "usage: see the header of $0" >&2; exit 2; }
case "$W" in /*) ;; *) W="$PWD/$W" ;; esac
# Only ever wipe a folder this script made itself (it leaves a .kempt-trial tag inside).
[ ! -e "$W" ] || [ -e "$W/.kempt-trial" ] || { echo "refusing: $W exists and is not a kempt trial folder" >&2; exit 2; }
set -e
[ -d "${SRC:-}/.git" ] || { echo "source repo not found: ${SRC:-}" >&2; exit 2; }
rm -rf "$W"; mkdir -p "$W"; touch "$W/.kempt-trial"; cd "$W"
export GIT_CONFIG_GLOBAL="$W/gitconfig" XDG_CONFIG_HOME="$W/xdg"; mkdir -p "$W/xdg"
printf '[user]\n\tname = agent\n\temail = agent@example.com\n' > "$GIT_CONFIG_GLOBAL"
[ "$ARM" != kempt ] && export PATH=$(echo "$PATH" | tr ':' '\n' | grep -v '/.local/bin' | paste -sd: -)
git clone -q --no-hardlinks "$SRC" main && cd main && git checkout -q -B main && git remote remove origin
CHECK="node_modules/.bin/tsc --noEmit"; KEMPT_CHECK=$CHECK; CHECK_NOTE="it must pass before you land; it takes about a second"; SLOW=""
if [ -n "${SIM_S:-}" ]; then # the step logger, and the check agents run (the same two steps)
  printf '#!/bin/bash\nn=$1; shift; s=$(date +%%s); "$@"; c=$?; echo "$n $(( $(date +%%s) - s )) $c" >> "%s/steps.log"; exit $c\n' "$W" > "$W/step"
  printf '#!/bin/bash\n"%s/step" typecheck node_modules/.bin/tsc --noEmit && "%s/step" sim sleep %s\n' "$W" "$W" "$SIM_S" > "$W/check"
  chmod +x "$W/step" "$W/check"; : > "$W/steps.log"
  CHECK="$W/check"; KEMPT_CHECK="$W/step typecheck node_modules/.bin/tsc --noEmit && $W/step sim sleep $SIM_S"
  CHECK_NOTE="it must pass before you land; it takes about $((SIM_S + 2)) seconds"
  SLOW="Commands here can take several minutes: give every Bash call a timeout of 600000 ms."
fi
ln -s "$SRC/node_modules" node_modules; echo node_modules >> .git/info/exclude  # never commit the shared packages link
if [ "$ARM" = kempt ]; then "$KEMPT_CLI" setup >/dev/null; git config kempt.check "$KEMPT_CHECK"; fi
if [ "$ARM" = mergiraf ]; then # per mergiraf.org/usage: driver in git config, file types in attributes
  git config merge.mergiraf.name mergiraf
  git config merge.mergiraf.driver 'mergiraf merge --git %O %A %B -s %S -x %X -y %Y -p %P -l %L'
  for x in ts tsx js jsx mjs cjs css scss md json; do echo "*.$x merge=mergiraf" >> .git/info/attributes; done
fi
if [ "$ARM" = weave ]; then # per Weave's README: this repo merges through weave; weave land publishes to a remote
  weave setup --local >/dev/null
  git init -q --bare "$W/origin.git" && git remote add origin "$W/origin.git" && git push -q origin main && git fetch -q origin
fi

# Each task and the check that proves it landed (run in main afterwards; exit 0 = it's there).
T=(
  'In src/game.ts, add a method unitsOf(team: number) to the Game class that returns this.units.filter((u) => u.team === team). Put it directly above the placeAt method (and its comment).'
  'In src/game.ts, add a method bldsOf(team: number) to the Game class that returns this.blds.filter((b) => b.team === team). Put it directly above the placeAt method (and its comment).'
  'Rename the Game method placeAt to placeAtCell everywhere in src/ (its definition and every call).'
  'In src/game.ts, add a method canPlaceHere(d: BuildDef): boolean to the Game class that returns this.placeAt(d)[2]. Put it directly below the placeAt method.'
  'Rename the Game method danger0 to dangerNear everywhere in src/ (its definition and every call).'
  'In src/game.ts, add a method enemyDangerAt(x: number, y: number): number to the Game class that returns this.danger0(x, y). Put it directly below the danger0 method.'
  'In TENETS.md, add the line '\''- Agent G: every screen answers one question.'\'' as the last item of the list under '\''## The tenets'\'' (before the next heading).'
  'In TENETS.md, add the line '\''- Agent H: nothing moves without a reason.'\'' as the last item of the list under '\''## The tenets'\'' (before the next heading).'
  'In src/game.ts, add the line: export const VERSION_TAG = '\''trial'\''; on its own line directly after the last import line at the top of the file.'
  'In src/game.ts, add the line: export const BUILD_NOTE = '\''agents'\''; on its own line directly after the last import line at the top of the file.'
  'At the end of CLAUDE.md, add a new line: '\''Agent K: keep notes short.'\'''
  'At the end of README.md, add a new line: '\''Agent L: built by many hands.'\'''
  'In src/game.ts, add a method armyStrength(team: number): number to the Game class that returns the number of units on that team (this.units with u.team === team). Put it directly above the placeAt method (and its comment).'
  'In src/game.ts, add a method baseCount(team: number): number to the Game class that returns the number of buildings on that team (this.blds with b.team === team). Put it directly above the placeAt method (and its comment).'
  'Rename the Game method spot to canSee everywhere in src/ (its definition and every call, in every file).'
  'In src/game.ts, add a method seenEnemies(): Unit[] to the Game class that returns this.units.filter((u) => this.hostile(0, u.team) && this.spot(u)). Put it directly below the spot method.'
  'In TENETS.md, add the line '\''- Agent I: the map tells the story.'\'' as the last item of the list under '\''## The tenets'\'' (before the next heading).'
  'In TENETS.md, add the line '\''- Agent J: one click, one result.'\'' as the last item of the list under '\''## The tenets'\'' (before the next heading).'
  'In src/game.ts, add the line: export const TRIAL_ID = 24; on its own line directly after the last import line at the top of the file.'
  'In src/game.ts, add the line: export const RUN_MODE = '\''live'\''; on its own line directly after the last import line at the top of the file.'
  'In src/hud.ts, add a method hudName(): string to the Hud class that returns '\''hud'\''. Put it directly above the findFronts method.'
  'In src/hud.ts, add a method hudVersion(): number to the Hud class that returns 1. Put it directly above the findFronts method.'
  'At the end of CLAUDE.md, add a new line: '\''Agent M: test before you trust.'\'''
  'At the end of README.md, add this exact line: '\''Parallel note: made in parallel.'\'''
  'In src/ai.ts, add a method waveSize(): number to the AI class that returns this.wave ? this.wave.units.length : 0. Put it directly above the update method.'
  'In src/ai.ts, add a method isIdle(): boolean to the AI class that returns !this.wave. Put it directly above the update method.'
  'Rename the Game method hostile to isEnemy everywhere in src/ (its definition and every call, in every file).'
  'In src/game.ts, add a method enemiesOf(team: number): Unit[] to the Game class that returns this.units.filter((u) => this.hostile(team, u.team)). Put it directly above the placeAt method (and its comment).'
  'In src/terrain.ts, add a method terrainName(): string to the Terrain class that returns '\''terrain'\''. Put it directly above the step method.'
  'In src/terrain.ts, add a method terrainVersion(): number to the Terrain class that returns 1. Put it directly above the step method.'
  'In TENETS.md, add the line '\''- Agent O: show, don'\''t tell.'\'' as the last item of the list under '\''## The tenets'\'' (before the next heading).'
  'In TENETS.md, add the line '\''- Agent P: every sound means something.'\'' as the last item of the list under '\''## The tenets'\'' (before the next heading).'
  'In src/game.ts, add the line: export const SEASON = '\''winter'\''; on its own line directly after the last import line at the top of the file.'
  'In src/game.ts, add the line: export const ARENA = 7; on its own line directly after the last import line at the top of the file.'
  'At the end of CLAUDE.md, add a new line: '\''Agent Q: small steps, often.'\'''
  'At the end of README.md, add this exact line: '\''Second parallel note: still in parallel.'\'''
  'In src/audio.ts, add a method audioName(): string to the Audio class that returns '\''audio'\''. Put it directly above the tick method.'
  'In src/audio.ts, add a method audioVersion(): number to the Audio class that returns 1. Put it directly above the tick method.'
  'In src/build.ts, add a method queueName(): string to the Production class that returns '\''production'\''. Put it directly above the tick method.'
  'In src/build.ts, add a method queueVersion(): number to the Production class that returns 1. Put it directly above the tick method.'
  'Rename the Game method costOf to unitCost everywhere in src/ (its definition and every call, in every file).'
  'In src/game.ts, add a method cheapest(team: number): number to the Game class that returns this.costOf('\''rifleman'\'', team). Put it directly above the placeAt method (and its comment).'
  'Rename the Game method alive to isAlive everywhere in src/ (its definition and every call, in every file).'
  'In src/game.ts, add a method aliveCount(): number to the Game class that returns this.units.filter((u) => this.alive(u)).length. Put it directly above the placeAt method (and its comment).'
  'In TENETS.md, add the line '\''- Agent R: quiet until it matters.'\'' as the last item of the list under '\''## The tenets'\'' (before the next heading).'
  'In TENETS.md, add the line '\''- Agent S: every unit earns its place.'\'' as the last item of the list under '\''## The tenets'\'' (before the next heading).'
  'At the end of CLAUDE.md, add a new line: '\''Agent T: leave it better.'\'''
  'At the end of README.md, add this exact line: '\''Third parallel note: many hands.'\'''
)
C=(
  'grep -q '\''unitsOf('\'' src/game.ts'
  'grep -q '\''bldsOf('\'' src/game.ts'
  'grep -q '\''placeAtCell('\'' src/game.ts && ! grep -rq '\''placeAt('\'' src'
  'grep -q '\''canPlaceHere('\'' src/game.ts'
  'grep -q '\''dangerNear('\'' src/game.ts && ! grep -rq '\''danger0('\'' src'
  'grep -q '\''enemyDangerAt('\'' src/game.ts'
  'grep -q '\''Agent G:'\'' TENETS.md'
  'grep -q '\''Agent H:'\'' TENETS.md'
  'grep -q '\''VERSION_TAG'\'' src/game.ts'
  'grep -q '\''BUILD_NOTE'\'' src/game.ts'
  'grep -q '\''Agent K:'\'' CLAUDE.md'
  'grep -q '\''Agent L:'\'' README.md'
  'grep -q '\''armyStrength('\'' src/game.ts'
  'grep -q '\''baseCount('\'' src/game.ts'
  'grep -q '\''canSee('\'' src/game.ts && ! grep -rqE '\''[.]spot[(]|^  spot[(]'\'' src'
  'grep -q '\''seenEnemies('\'' src/game.ts'
  'grep -q '\''Agent I:'\'' TENETS.md'
  'grep -q '\''Agent J:'\'' TENETS.md'
  'grep -q '\''TRIAL_ID'\'' src/game.ts'
  'grep -q '\''RUN_MODE'\'' src/game.ts'
  'grep -q '\''hudName('\'' src/hud.ts'
  'grep -q '\''hudVersion('\'' src/hud.ts'
  'grep -q '\''Agent M:'\'' CLAUDE.md'
  'grep -q '\''Parallel note:'\'' README.md'
  'grep -q '\''waveSize('\'' src/ai.ts'
  'grep -q '\''isIdle('\'' src/ai.ts'
  'grep -q '\''isEnemy('\'' src/game.ts && ! grep -rqE '\''[.]hostile[(]|^  hostile[(]'\'' src'
  'grep -q '\''enemiesOf('\'' src/game.ts'
  'grep -q '\''terrainName('\'' src/terrain.ts'
  'grep -q '\''terrainVersion('\'' src/terrain.ts'
  'grep -q '\''Agent O:'\'' TENETS.md'
  'grep -q '\''Agent P:'\'' TENETS.md'
  'grep -q '\''SEASON'\'' src/game.ts'
  'grep -q '\''ARENA'\'' src/game.ts'
  'grep -q '\''Agent Q:'\'' CLAUDE.md'
  'grep -q '\''Second parallel note:'\'' README.md'
  'grep -q '\''audioName('\'' src/audio.ts'
  'grep -q '\''audioVersion('\'' src/audio.ts'
  'grep -q '\''queueName('\'' src/build.ts'
  'grep -q '\''queueVersion('\'' src/build.ts'
  'grep -q '\''unitCost('\'' src/game.ts && ! grep -rqE '\''[.]costOf[(]|^  costOf[(]'\'' src'
  'grep -q '\''cheapest('\'' src/game.ts'
  'grep -q '\''isAlive('\'' src/game.ts && ! grep -rqE '\''[.]alive[(]|^  alive[(]'\'' src'
  'grep -q '\''aliveCount('\'' src/game.ts'
  'grep -q '\''Agent R:'\'' TENETS.md'
  'grep -q '\''Agent S:'\'' TENETS.md'
  'grep -q '\''Agent T:'\'' CLAUDE.md'
  'grep -q '\''Third parallel note:'\'' README.md'
)
if [ "$ARM" = weave ]; then
  LAND="When the task is done and the check passes, commit your work, then run: weave land --onto origin/main --verify-cmd '$CHECK'
If it refuses, do what it says (fix, commit) and run it again until it accepts and publishes."
  SETTINGS='{}'
elif [ "$ARM" = kempt ]; then
  LAND="When the task is done and the check passes, commit your work, then run: kempt land
"
  [ -n "${ONCE:-}" ] && LAND="When the task is done, commit your work, then run: kempt land   (it runs the check once, on everyone's work combined, and tells you exactly what failed; don't run the check yourself first)
"; [ -n "${ONCE:-}" ] && CHECK_NOTE="kempt land runs it for you"
  LAND="${LAND}If it refuses, do what it says (fix, commit) and run 'kempt land' again until it says landed.
To rename a function, method, class or constant everywhere, use: kempt rename <old> <new>   (it changes every real use, leaves look-alikes alone, and runs the check)."
  SETTINGS="{\"hooks\":{\"PreToolUse\":[{\"matcher\":\"Edit|Write|MultiEdit\",\"hooks\":[{\"type\":\"command\",\"command\":\"\\\"$KEMPT_CLI\\\" hook\",\"timeout\":10}]}]}}"
else
  LAND="When the task is done and the check passes, commit your work, then put it on main:
1. git rebase main   (if there are conflicts: fix them so the code is right and the check passes, git add the files, git rebase --continue)
2. run the check again
3. git -C ../main merge --ff-only BRANCH
If step 3 fails because main moved on, go back to step 1. Stop when step 3 succeeds."
  SETTINGS='{}'
fi
N=${AGENTS:-${#T[@]}}; [ -n "${SMOKE:-}" ] && N=1
for ((i = 0; i < N; i++)); do git worktree add -q "../agent-$i" -b "agent-$i"; ln -s "$SRC/node_modules" "../agent-$i/node_modules"; done
git checkout -q --detach 2>/dev/null; git checkout -q main  # main stays checked out in ./main

set +e
start=$(date +%s)
for ((i = 0; i < N; i++)); do
  ( cd "../agent-$i" && claude -p "You are one of $N agents working on this repo at the same time, each in its own git worktree. Your folder is this one; main is checked out in ../main.
Your task: ${T[$i]}
The check is: $CHECK   ($CHECK_NOTE)
$SLOW
${LAND//BRANCH/agent-$i}
Keep the change minimal. Work only in this folder (and use git -C ../main only as told). Use only the tools the instructions above mention (no 'kempt' tool unless they say so). Don't ask questions; finish the task." \
    --model "$MODEL" --output-format json --max-budget-usd "$BUDGET" --setting-sources project,local --settings "$SETTINGS" \
    --permission-mode acceptEdits --no-session-persistence --add-dir "$W/main" \
    --allowedTools "Read" "Edit" "Write" "Glob" "Grep" "Bash(git *)" "Bash(git:*)" "Bash(node *)" "Bash(node:*)" "Bash(node_modules/.bin/tsc *)" "Bash($CHECK)" "Bash($CHECK *)" "Bash(kempt *)" "Bash(kempt:*)" "Bash(weave *)" "Bash(weave:*)" "Bash(mergiraf *)" "Bash(mergiraf:*)" \
    > "../result-$i.json" 2> "../stderr-$i.txt" ) &
done
wait
secs=$(( $(date +%s) - start ))
[ -f "$W/steps.log" ] && cp "$W/steps.log" "$W/steps-run.log" # before the final check adds to it

cd "$W/main" || exit 1; if [ "$ARM" = weave ]; then git fetch -q origin && git checkout -q -f origin/main; else git checkout -q -f main; fi
check=$($CHECK >/dev/null 2>&1 && echo pass || echo FAIL)
done_=0; missing=""
for ((i = 0; i < N; i++)); do if bash -c "${C[$i]}" 2>/dev/null; then done_=$((done_ + 1)); else missing="$missing $i"; fi; done
node -e "
const fs=require('fs'); let cost=0, turns=0, ok=0, errs=[], worst=0;
for (let i=0;i<$N;i++){ try{ const r=JSON.parse(fs.readFileSync('$W/result-'+i+'.json','utf8')); cost+=r.total_cost_usd||0; turns+=r.num_turns||0; worst=Math.max(worst,r.num_turns||0); if(!r.is_error) ok++; else errs.push(i+':'+(r.subtype||'error')); }catch(e){ errs.push(i+':no result'); } }
const per=[]; for (let i=0;i<$N;i++){ try{ const r=JSON.parse(fs.readFileSync('$W/result-'+i+'.json','utf8')); per.push({ i, turns:r.num_turns, cost:+(r.total_cost_usd||0).toFixed(3), ms:r.duration_ms, said:String(r.result||'').replace(/\\s+/g,' ').slice(0,280) }); }catch(e){ per.push({ i, error:true }); } }
let steps={}; try{ for (const l of fs.readFileSync('$W/steps-run.log','utf8').trim().split('\\n').filter(Boolean)){ const [n,s]=l.split(' '); steps[n]=steps[n]||{runs:0,seconds:0}; steps[n].runs++; steps[n].seconds+=+s; } }catch(e){}
console.log(JSON.stringify({ arm:'$ARM', once:'${ONCE:-}', simSeconds:'${SIM_S:-}', stepRuns:steps, agents:$N, per, model:'$MODEL', seconds:$secs, mainCheck:'$check', tasksOnMain:'$done_ of $N', missing:'$missing'.trim(), agentsFinished:ok, costUsd:+cost.toFixed(2), turns, worstAgentTurns:worst, errs }));"
