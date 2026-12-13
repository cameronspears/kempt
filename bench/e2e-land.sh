#!/bin/bash
# "Passes alone, breaks together", then three agents landing at the same instant, then the
# leader's own files, checks that change files or the shell, and main's folder in the way.
# Exits 1 if any outcome is wrong (the safety net runs it).
# Usage: bench/e2e-land.sh <workdir>
set -u; HERE=$(cd "$(dirname "$0")/.." && pwd); CLI="$HERE/kempt"; W=$1
case "$W" in /*) ;; *) W="$PWD/$W" ;; esac
kempt() { perl -e '$t = shift; $p = fork // die; exec @ARGV or exit 127 unless $p; $SIG{ALRM} = sub { kill 9, $p }; alarm $t; waitpid $p, 0; exit($? & 127 ? 128 + ($? & 127) : $? >> 8)' "${LIMIT:-300}" "$CLI" "$@"; } # killed if it runs over 5 minutes
rm -rf "$W"; mkdir -p "$W"; cd "$W"
git init -q -b main main && cd main && git config user.email a@a && git config user.name a
node "$HERE/bench/fixture.mjs" . && git add -A && git commit -qm base && kempt setup >/dev/null
git checkout -q --detach
for a in D E F G H; do git worktree add -q ../$a -b agent-$a main; done
# D renames placeAt -> placeAtCell everywhere. Works on its own.
cd ../D; sed -i.bak 's/placeAt(/placeAtCell(/g' game.ts && rm game.ts.bak; git commit -qam "rename placeAt"
# E adds a new method that calls placeAt. Works on its own.
cd ../E; python3 -c "
s=open('game.ts').read(); k='  build(d: BuildDef) {'; open('game.ts','w').write(s.replace(k,'  canPlace(d: BuildDef) { return this.placeAt(d)[2]; }\n'+k,1))"
git commit -qam "use placeAt"
cd ../main; git merge-tree --write-tree agent-D agent-E >/dev/null && echo "plain git: merges D and E cleanly (the result calls a function that no longer exists)"
cd ../D; kempt land --json | python3 -c "import json,sys;print('D lands:', json.load(sys.stdin)['ok'])" | tee ../D.txt
cd ../E; kempt land --json | tee ../E.json | python3 -c "
import json,sys; d=json.load(sys.stdin); print('E lands:', d['ok'])
for s in d['steps']:
  if not s['ok']: print('  refused at:', s['step'], '-', s.get('problems',[{}])[0].get('detail',''))"
# F, G, H each change a different method and land at the same moment
cd ../F; sed -i.bak 's/    return x \* 10;/    return x * 10; \/\/ F/' game.ts && rm game.ts.bak; git commit -qam F
cd ../G; sed -i.bak 's/    return x \* 20;/    return x * 20; \/\/ G/' game.ts && rm game.ts.bak; git commit -qam G
cd ../H; printf '\nexport const H = 1;\n' >> game.ts; git commit -qam H
for a in F G H; do (cd ../$a && kempt land --json > ../land-$a.json 2>&1) & done; wait
for a in F G H; do python3 -c "import json;print('$a lands:', json.load(open('../land-$a.json'))['ok'])"; done | tee ../FGH.txt
m=$(git -C ../main show main:game.ts)
echo "main has F: $(grep -c '// F' <<<"$m"), G: $(grep -c '// G' <<<"$m"), H: $(grep -c 'const H = 1' <<<"$m"), rename: $(grep -c 'placeAtCell(d' <<<"$m")"
bad=0; want() { if eval "$2"; then echo "ok    $1"; else echo "WRONG $1"; bad=1; fi; }
want "D's rename lands" "grep -q True ../D.txt"
want "E (calls the old name) lands with the rename carried into its new code" "python3 -c \"import json,sys; d=json.load(open('../E.json')); sys.exit(not (d['ok'] and any(st['step'] == 'carry renames' and 'placeAt → placeAtCell' in st.get('renames', []) for st in d['steps'])))\""
want "F, G and H all land at once" "[ \$(grep -c True ../FGH.txt) = 3 ]"
want "main has all three and the rename" "grep -q '// F' <<<\"\$m\" && grep -q '// G' <<<\"\$m\" && grep -q 'const H = 1' <<<\"\$m\" && grep -q 'placeAtCell(d' <<<\"\$m\""
want "main never calls the old name" "! grep -q 'this.placeAt(' <<<\"\$m\""
# The leader's own folder, the checks it runs there, and main's folder. Small plain-text repos:
# plain <name> <agent>...: main checked out in <name>/main, each agent in a worktree of its own.
plain() {
  local d="$W/$1"; shift; mkdir -p "$d"; git init -q -b main "$d/main"; cd "$d/main"
  git config user.email a@a; git config user.name a; seq 1 30 > a.txt; seq 1 30 > b.txt
  git add -A; git commit -qm base; kempt setup >/dev/null
  for a in "$@"; do git worktree add -q "../$a" -b "agent-$a" main; done
}
# lead <name> <leader> <agent>...: the leader takes the lock and lands everyone in one batch (an
# agent "on its way" for 3 s holds the leader's gathering open while the others queue).
lead() {
  local d="$W/$1" l=$2; shift 2; mkdir -p "$d/main/.git/kempt-queue"; sleep 3 & local s=$!
  echo "{\"branch\":\"on-its-way\",\"status\":\"arriving\",\"pid\":$s,\"at\":0}" > "$d/main/.git/kempt-queue/on-its-way.json"
  (cd "$d/$l" && kempt land > "../$l.out" 2>&1; echo $? > "../$l.code") & sleep 0.5
  for a in "$@"; do (cd "$d/$a" && kempt land > "../$a.out" 2>&1; echo $? > "../$a.code") & done; wait
}
landed() { [ "$(cat "$W/$1/$2.code")" = 0 ]; }

echo "-- the leader's untracked files, where another agent commits a file of the same name"
plain own A B; cd ../A; echo "A's notes" > notes.txt; echo A >> a.txt; git commit -qam "A work"
cd ../B; echo "B's notes" > notes.txt; git add notes.txt; git commit -qm "B adds notes.txt"
lead own A B
want "A leads a batch with B's notes.txt: both land" "landed own A && landed own B"
want "  A's own untracked notes.txt is kept, and A is told where" "f=\$(sed -n 's/.*your copy is safe at //p' ../A.out) && [ -n \"\$f\" ] && [ \"\$(cat \"\$f\")\" = \"A's notes\" ]"
plain own2 A B; git config kempt.check "sleep 1"; cd ../A; echo "A's notes" > notes.txt; echo A >> a.txt; git commit -qam "A work"
cd ../B; echo "B's notes" > notes.txt; git add notes.txt; git commit -qm "B adds notes.txt"
(cd ../A && kempt land > ../A.out 2>&1; echo $? > ../A.code) & sleep 0.5; (cd ../B && kempt land > ../B.out 2>&1; echo $? > ../B.code); wait
want "B, alone in A's second batch, lands (it was told \"same lines changed\")" "landed own2 B"
want "  A's notes.txt is untouched, and A is told its folder couldn't follow main" "[ \"\$(cat ../A/notes.txt)\" = \"A's notes\" ] && grep -q 'git reset --keep main' ../A.out && ! landed own2 A"

echo "-- a check that rewrites a tracked file, and a broken change to find"
plain fmt L A B; git config kempt.check "echo x >> a.txt && ! grep -q BAD b.txt"
cd ../L; echo L >> a.txt; git commit -qam "L work"; cd ../A; sed -i.bak 1s/^/A/ a.txt && rm a.txt.bak; git commit -qam "A work"
cd ../B; echo BAD >> b.txt; git commit -qam "B breaks the check"
lead fmt L A B
want "L and A land, B is refused for the check" "landed fmt L && landed fmt A && ! landed fmt B && grep -q 'checks fail' ../B.out"
plain fmt2 L A B; git config kempt.check "sleep 1 && echo x >> a.txt && ! grep -q BAD b.txt"
cd ../L; echo L >> a.txt; git commit -qam "L work"; cd ../A; sed -i.bak 1s/^/A/ a.txt && rm a.txt.bak; git commit -qam "A work"
cd ../B; echo BAD >> b.txt; git commit -qam "B breaks the check"
(cd ../L && kempt land > ../L.out 2>&1; echo $? > ../L.code) & sleep 0.5
for a in A B; do (cd ../$a && kempt land > ../$a.out 2>&1; echo $? > ../$a.code) & done; wait
want "the same in L's second batch: L's own landing still says landed, A lands, B is refused" "landed fmt2 L && grep -q '^landed' ../L.out && landed fmt2 A && ! landed fmt2 B"

echo "-- checks run at the top of the repo"
plain sub A B; echo '{"scripts":{"check":"! grep -q BAD a.txt"}}' > package.json; mkdir s; echo s > s/s.txt
git add -A; git commit -qm package.json; cd ../A; git merge -q main; echo BAD >> a.txt; git commit -qam "A breaks a.txt"
(cd s && kempt land > ../../A.out 2>&1; echo $? > ../../A.code)
want "land from a subfolder still runs package.json's check" "! landed sub A && grep -q 'checks fail' ../A.out"
cd ../main; git config kempt.check "cd s && test -f s.txt"; cd ../B; git merge -q main; echo B >> b.txt; git commit -qam "B work"
kempt land > ../B.out 2>&1; echo $? > ../B.code
want "a check that starts with cd runs as one step" "landed sub B"

echo "-- main's own folder has uncommitted edits to a file the batch changes"
plain dirty A; echo "an edit in main's folder" >> a.txt; cd ../A; echo A >> a.txt; git commit -qam "A work"
kempt land > ../A.out 2>&1; echo $? > ../A.code
want "refused, naming main's folder and the file" "! landed dirty A && grep -q \"main's own folder (.*dirty/main)\" ../A.out && grep -q 'a.txt' ../A.out"
want "  main didn't move and its folder's edit is untouched" "[ \"\$(git -C ../main log --format=%s main)\" = base ] && tail -1 ../main/a.txt | grep -q 'an edit' && [ ! -e ../main/.git/kempt-moving ]"
echo "-- a new file not committed yet calls a name main renames meanwhile (7 Dec 2026: main was left broken)"
# shop <name> <how A renames: sed|kempt> <what B runs before committing tip.ts: land|sync>
shop() {
  local d="$W/$1"; mkdir -p "$d"; git init -q -b main "$d/main"; cd "$d/main"; git config user.email a@a; git config user.name a
  printf 'export function total(prices: number[]): number { return prices.reduce((a, b) => a + b, 0); }\n' > cart.ts
  printf 'import { total } from "./cart";\n\nexport function receipt(prices: number[]): string {\n  return "Total: " + total(prices);\n}\n' > checkout.ts
  git add -A; git commit -qm base; kempt setup >/dev/null
  for a in A B; do git worktree add -q "../$a" -b "agent-$a" main; done
  cd ../B; printf 'import { total } from "./cart";\n\nexport function withTip(prices: number[]): number {\n  return total(prices) * 1.2;\n}\n' > tip.ts
  cd ../A; if [ "$2" = kempt ]; then kempt rename total sum >/dev/null; else sed -i.bak 's/total/sum/g' cart.ts checkout.ts && rm *.bak; fi
  git commit -qam "rename total to sum"; kempt land >/dev/null
  cd ../B
  if [ "$3" = batch ]; then
    kempt batch agent-B > ../early.out 2>&1
  else
    kempt "$3" > ../early.out 2>&1
  fi
  echo $? > ../early.code
  git add tip.ts; git commit -qm "add tip.ts"; kempt land > ../B.out 2>&1; echo $? > ../B.code
  git -C ../main reset -q --hard
}
for v in "sed land" "sed sync" "kempt land" "kempt batch"; do
  set -- $v; shop "shop-$1-$2" "$1" "$2"
  want "A renames with $1, B runs kempt $2 with tip.ts not committed: refused, naming the file and the rename" "[ \"\$(cat ../early.code)\" != 0 ] && grep -q 'tip.ts' ../early.out && grep -q 'renamed .total. to .sum.' ../early.out"
  want "  then B commits and lands: the rename is carried into tip.ts, import line included" "[ \"\$(cat ../B.code)\" = 0 ] && grep -q 'import { sum }' ../main/tip.ts && grep -q 'return sum(prices)' ../main/tip.ts && ! git -C ../main grep -q total -- '*.ts'"
done
# The same when the rename lands in B's own batch: B's check before queueing saw no rename yet.
# shopbatch <name> <leader> <other>: B has a commit to land and tip.ts not committed yet.
shopbatch() {
  local d="$W/$1"; mkdir -p "$d"; git init -q -b main "$d/main"; cd "$d/main"; git config user.email a@a; git config user.name a
  printf 'export function total(prices: number[]): number { return prices.reduce((a, b) => a + b, 0); }\n' > cart.ts
  printf 'import { total } from "./cart";\n\nexport function receipt(prices: number[]): string {\n  return "Total: " + total(prices);\n}\n' > checkout.ts
  echo notes > notes.txt; git add -A; git commit -qm base; kempt setup >/dev/null
  for a in A B; do git worktree add -q "../$a" -b "agent-$a" main; done
  cd ../A; sed -i.bak 's/total/sum/g' cart.ts checkout.ts && rm *.bak; git commit -qam "rename total to sum"
  cd ../B; echo "B was here" >> notes.txt; git commit -qam "B notes"
  printf 'import { total } from "./cart";\n\nexport function withTip(prices: number[]): number {\n  return total(prices) * 1.2;\n}\n' > tip.ts
  lead "$1" "$2" "$3"
  cd "$d/B"; git add tip.ts; git commit -qm "add tip.ts"; kempt sync > ../sync.out 2>&1; kempt land > ../B2.out 2>&1; echo $? > ../B2.code
  git -C ../main reset -q --hard
}
for v in "A B" "B A"; do
  set -- $v; shopbatch "shopbatch-$1" "$1" "$2"; cd "$W/shopbatch-$1/B"
  want "A's rename and B land in one batch led by $1: both land, B's folder stays put, naming tip.ts" "landed shopbatch-$1 A && grep -q '^landed' ../B.out && grep -q 'left on your old commits.*tip.ts' ../B.out"
  want "  then B commits tip.ts, syncs and lands: the rename is carried in, B's notes landed once" "[ \"\$(cat ../B2.code)\" = 0 ] && grep -q 'import { sum }' ../main/tip.ts && ! git -C ../main grep -q total -- '*.ts' && [ \"\$(git -C ../main log --format=%s main | grep -c 'B notes')\" = 1 ]"
done
# Landing from a git alias (`!kempt land`) or a hook, where git sets GIT_DIR: it once said
# "landed", left main where it was and reset the branch to main (7 Dec).
plain alias A; cd ../A; echo A >> a.txt; git commit -qam "A work"
git -c alias.land="!$CLI land" land > ../A.out 2>&1
want "land run from a git alias lands, and the branch keeps its commit" "[ \"\$(git -C ../main log --format=%s main | head -1)\" = 'A work' ] && [ \"\$(git log --format=%s -1)\" = 'A work' ]"
# On 7 Dec a check passed only because the leader had an untracked file.
# Set untracked files aside during checks.
plain forgot A; git config kempt.check "sh check.sh"; cd ../A
echo 'test -f new.txt' > check.sh; git add check.sh; git commit -qm "A needs new.txt"; echo hi > new.txt
kempt land > ../A.out 2>&1; echo $? > ../A.code
want "a check that needs a file not committed is refused, and the file is still there" "! landed forgot A && [ -f new.txt ]"
# The check from package.json is the batch's, not the leader's old copy (7 Dec): B tightens
# scripts.check and lands; A, made before that, breaks the new check and must be refused.
plain script A B; echo '{"scripts":{"check":"true"}}' > package.json; git add package.json; git commit -qm "check script"
for a in A B; do git -C ../$a reset -q --hard main; done
cd ../A; echo x > x; git add x; git commit -qm "A adds x"
cd ../B; echo '{"scripts":{"check":"test ! -f x"}}' > package.json; git commit -qam "B: no x allowed"; kempt land > ../B.out 2>&1
cd ../A; kempt land > ../A.out 2>&1; echo $? > ../A.code
want "a check script changed on main is the one the batch is checked with" "! landed script A && ! git -C ../main ls-files --error-unmatch x >/dev/null 2>&1"

# Edits made during a merge belong to neither parent.
plain resolved A B
cd ../A
echo first >> a.txt
git commit -qam first
cd ../B
echo second >> b.txt
git commit -qam second
git merge -q --no-ff --no-commit agent-A
echo combined > resolution.txt
git add resolution.txt
git commit -qm resolved
resolved=$(git rev-parse HEAD)
git config kempt.check 'test ! -f resolution.txt'
kempt land > ../blocked.out 2>&1
want "checks see the file added during the merge" 'grep -q "checks fail" ../blocked.out && [ "$(git rev-list --count main)" = 1 ]'
git config kempt.check 'test -f resolution.txt'
kempt land > ../accepted.out 2>&1
want "main keeps the merge and its resolution" '[ "$(git rev-parse main)" = "$resolved" ] && grep -q combined ../main/resolution.txt'
# A retry can leave just one branch to apply.
plain bounds
bounds() { printf 'package limits\nfunc ok(x int) bool { return x %s 0 && x %s 9 }\n' "$1" "$2" > "$3/limits.go"; }
bounds '<' '>' .
git add limits.go && git commit -qm bounds
git worktree add -q ../A -b agent-A main
git worktree add -q ../B -b agent-B main
bounds '>=' '>' ../A
bounds '<' '<=' ../B
git -C ../A commit -qam lower
git -C ../B commit -qam upper
git config kempt.mergeGoComparisons true
kempt batch agent-A > ../lower.out
kempt batch agent-B > ../blocked.out 2>&1
want "without a project check the second edit waits" 'grep -Fq "x >= 0 && x > 9" limits.go'
git config kempt.check 'grep -Fq "x >= 0 && x <= 9" limits.go'
kempt batch agent-B > ../upper.out
want "a single retry keeps both bounds" 'grep -Fq "x >= 0 && x <= 9" limits.go && [ "$(git rev-list --count main)" = 4 ]'
# A worker retries a failed change without the branch that supplied its test.
plain retrytest
printf 'module example.com/limits\n\ngo 1.22\n' > go.mod
printf 'package limits\nconst limit = 3\n' > limit.go
git add go.mod limit.go && git commit -qm limits
git worktree add -q ../A -b agent-A main
git worktree add -q ../B -b agent-B main
printf 'package limits\nconst limit = 5\n' > ../A/limit.go
git -C ../A commit -qam wrong
printf 'package limits\nimport "testing"\nfunc TestLimit(t *testing.T) { if limit != 4 {t.Fatal(limit)} }\n' > ../B/limit_test.go
git -C ../B add limit_test.go && git -C ../B commit -qm test
git config kempt.check 'go test -json -count=1 .'
kempt batch agent-A agent-B > ../failed.out 2>&1
want "hold both branches when their test fails" '[ "$(git rev-list --count main)" = 2 ] && grep -q TestLimit ../failed.out'
git -C ../A commit --amend -qm reworded
(cd ../A && kempt land > ../alone.out 2>&1)
want "a new message cannot hide a failed test" '[ "$(git rev-list --count main)" = 2 ] && grep -q TestLimit ../alone.out'
# Land another edit to the same file, then retry the failed edit on the new base.
git worktree add -q ../C -b agent-C main
printf '\nconst other = 9\n' >> ../C/limit.go
git -C ../C commit -qam independent
kempt batch agent-C > ../independent.out 2>&1
want "release the independent declaration" 'grep -q "other = 9" limit.go'
git worktree add -q ../D -b agent-D main
printf 'package limits\nconst limit= /*retry*/ 5\n\nconst other = 9\n' > ../D/limit.go
git -C ../D commit -qam retry
kempt batch agent-D > ../retry.out 2>&1
want "changing the base and formatting cannot drop the test" 'grep -q "limit = 3" limit.go && grep -q TestLimit ../retry.out'
printf 'package limits\nconst limit = 6\n\nconst other = 9\n' > ../D/limit.go
git -C ../D commit --amend -qam replacement
kempt batch agent-D > ../replacement.out 2>&1
want "the new value still needs the test" 'grep -q "limit = 3" limit.go && grep -q TestLimit ../replacement.out'
printf 'package limits\nconst limit = 4\n\nconst other = 9\n' > ../D/limit.go
git -C ../D commit -qam fixed
kempt batch agent-D agent-B > ../fixed.out 2>&1
want "land the corrected change with its test" 'grep -q "limit = 4" limit.go && grep -q "other = 9" limit.go && test -f limit_test.go'
# Two Node tests share a title, and two rates share an export file.
plain nodecheck
prices() { printf 'export const rate = %s;\n\nexport const fee = %s;\n' "$@"; }
prices 1 10 > rate.mjs
printf 'export {rate as price} from "./rate.mjs";\nexport {fee} from "./rate.mjs";\n' > index.mjs
printf 'import test from "node:test"; test("price", () => {});\n' > other.test.mjs
git add . && git commit -qm prices
git worktree add -q ../A -b agent-A main
git worktree add -q ../B -b agent-B main
git worktree add -q ../C -b agent-C main
prices 7 10 > ../A/rate.mjs
git -C ../A commit -qam wrong
prices 1 20 > ../C/rate.mjs
git -C ../C commit -qam independent
cat > ../B/rate.test.mjs <<'JS'
import test from "node:test";
import assert from "node:assert/strict";
import {price as cost} from "./index.mjs";
test("price", () => assert.equal(cost, 5));
JS
git -C ../B add rate.test.mjs && git -C ../B commit -qm test
git config kempt.check 'node --test --test-reporter=tap *.test.mjs'
git worktree add -q ../R -b agent-R main
prices 8 10 > ../R/rate.mjs
cp other.test.mjs ../R/rate.test.mjs
git -C ../R add . && git -C ../R commit -qm substitute
git worktree add -q ../W -b agent-W main
echo ready > ../W/ready.txt
git -C ../W add ready.txt && git -C ../W commit -qm ready
kempt batch agent-W > ../ready.out
kempt batch agent-R agent-A agent-B agent-C --json > ../failed.json
rate_report() {
  node -e '
    const test = require("../failed.json").find(r => r.branch === "agent-B")
    const changes = test.steps.at(-1).related[0].changes
    const source = changes.find(c => c.branch === "agent-A")
    require("node:assert/strict").deepEqual(source.exports, [{file:"rate.mjs", name:"rate"}])
  '
}
want "the failed test points to the rate in the shared file" rate_report
want "only the independent fee lands" 'grep -q "fee = 20" rate.mjs && grep -q "rate = 1" rate.mjs && ! test -e rate.test.mjs'
kempt batch agent-R > ../substitute.out 2>&1
want "a competing price cannot replace the test on retry" 'grep -q "rate = 1" rate.mjs && ! test -e rate.test.mjs'
git worktree add -q ../D -b agent-D main
prices 1 30 > ../D/rate.mjs
git -C ../D commit -qam fee
kempt batch agent-D > ../fee.out 2>&1
want "a later fee change can land while the rate waits" 'grep -q "fee = 30" rate.mjs'
sed 's/^test(/test.skip(/' ../B/rate.test.mjs > ../skipped
cp ../skipped ../B/rate.test.mjs
git -C ../B commit -qam skipped
kempt batch agent-A agent-B > ../skip.out 2>&1
want "another file cannot pass the skipped test" 'grep -q "rate = 1" rate.mjs && ! test -e rate.test.mjs'
prices 5 10 > ../A/rate.mjs
git -C ../A commit -qam fix
sed 's/^test.skip(/test(/' ../skipped > ../B/rate.test.mjs
git -C ../B commit -qam restore
kempt batch agent-A agent-B > ../fixed.out 2>&1
want "the corrected rate and its test land together" 'grep -q "rate = 5" rate.mjs && grep -q "fee = 30" rate.mjs && test -f rate.test.mjs'
git worktree add -q ../X -b agent-X main
git worktree add -q ../Y -b agent-Y main
prices 5 70 > ../X/rate.mjs
prices 5 40 > ../Y/rate.mjs
cp other.test.mjs ../X/fee.test.mjs
sed 's/price/fee/g; s/cost, 5/cost, 40/' rate.test.mjs > ../Y/fee.test.mjs
git -C ../X add . && git -C ../X commit -qm unchecked
git -C ../Y add . && git -C ../Y commit -qm checked
kempt batch agent-X agent-Y > ../competing.out 2>&1
want "the chosen fee passes both versions of the test" 'grep -q "fee = 40" rate.mjs && grep -q "cost, 40" fee.test.mjs'
credit() {
  printf 'export const credit = %s;\n' "$2" > "$1/credit.mjs"
  cat > "$1/credit.test.mjs" <<JS
import test from "node:test";
import assert from "node:assert/strict";
import {credit} from "./credit.mjs";
test("credit", () => assert.equal(credit, $2));
JS
}
for value in 50 60; do
  git worktree add -q "../offer$value" -b "offer$value" main
  credit "../offer$value" "$value"
  git -C "../offer$value" add credit.mjs credit.test.mjs
  git -C "../offer$value" commit -qm "credit $value"
done
kempt batch offer50 offer60 > ../dispute.out 2>&1
echo unrelated > ../offer50/notes
git -C ../offer50 add notes && git -C ../offer50 commit -qm notes
kempt batch offer50 > ../again.out 2>&1
want "unrelated edits cannot settle contradictory tests" '! test -e credit.mjs && grep -q "competing tests" ../again.out'
git worktree add -q ../bare -b bare main
cp ../offer50/credit.mjs ../bare/
git -C ../bare add credit.mjs && git -C ../bare commit -qm implementation
kempt batch bare > ../bare.out 2>&1
want "the disputed credit cannot land without its test" '! test -e credit.mjs && grep -q "still needs a passing" ../bare.out'
credit ../offer50 55
git -C ../offer50 commit -qam revised
kempt batch offer60 offer50 > ../revised.out 2>&1
want "a revised credit can land beside an unchanged retry" 'grep -q "credit = 55" credit.mjs && grep -q "credit, 55" credit.test.mjs'
exit $bad
