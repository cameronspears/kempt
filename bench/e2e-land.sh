#!/bin/bash
# "Passes alone, breaks together", then three agents landing at the same instant.
# Exits 1 if any outcome is wrong (the safety net runs it).
# Usage: bench/e2e-land.sh <workdir>
set -u; HERE=$(cd "$(dirname "$0")/.." && pwd); CLI="$HERE/weft"; W=$1
weft() { perl -e '$t = shift; $p = fork // die; exec @ARGV or exit 127 unless $p; $SIG{ALRM} = sub { kill 9, $p }; alarm $t; waitpid $p, 0; exit($? & 127 ? 128 + ($? & 127) : $? >> 8)' "${LIMIT:-300}" "$CLI" "$@"; } # killed if it runs over 5 minutes
rm -rf "$W"; mkdir -p "$W"; cd "$W"
git init -q -b main main && cd main && git config user.email a@a && git config user.name a
node "$HERE/bench/fixture.mjs" . && git add -A && git commit -qm base && weft setup >/dev/null
git checkout -q --detach
for a in D E F G H; do git worktree add -q ../$a -b agent-$a main; done
# D renames placeAt -> placeAtCell everywhere. Works on its own.
cd ../D; sed -i.bak 's/placeAt(/placeAtCell(/g' game.ts && rm game.ts.bak; git commit -qam "rename placeAt"
# E adds a new method that calls placeAt. Works on its own.
cd ../E; python3 -c "
s=open('game.ts').read(); k='  build(d: BuildDef) {'; open('game.ts','w').write(s.replace(k,'  canPlace(d: BuildDef) { return this.placeAt(d)[2]; }\n'+k,1))"
git commit -qam "use placeAt"
cd ../main; git merge-tree --write-tree agent-D agent-E >/dev/null && echo "plain git: merges D and E cleanly (the result calls a function that no longer exists)"
cd ../D; weft land --json | python3 -c "import json,sys;print('D lands:', json.load(sys.stdin)['ok'])" | tee ../D.txt
cd ../E; weft land --json | tee ../E.json | python3 -c "
import json,sys; d=json.load(sys.stdin); print('E lands:', d['ok'])
for s in d['steps']:
  if not s['ok']: print('  refused at:', s['step'], '-', s.get('problems',[{}])[0].get('detail',''))"
# F, G, H each change a different method and land at the same moment
cd ../F; sed -i.bak 's/    return x \* 10;/    return x * 10; \/\/ F/' game.ts && rm game.ts.bak; git commit -qam F
cd ../G; sed -i.bak 's/    return x \* 20;/    return x * 20; \/\/ G/' game.ts && rm game.ts.bak; git commit -qam G
cd ../H; printf '\nexport const H = 1;\n' >> game.ts; git commit -qam H
for a in F G H; do (cd ../$a && weft land --json > ../land-$a.json 2>&1) & done; wait
for a in F G H; do python3 -c "import json;print('$a lands:', json.load(open('../land-$a.json'))['ok'])"; done | tee ../FGH.txt
m=$(git -C ../main show main:game.ts)
echo "main has F: $(grep -c '// F' <<<"$m"), G: $(grep -c '// G' <<<"$m"), H: $(grep -c 'const H = 1' <<<"$m"), rename: $(grep -c 'placeAtCell(d' <<<"$m")"
bad=0; want() { if eval "$2"; then echo "ok    $1"; else echo "WRONG $1"; bad=1; fi; }
want "D's rename lands" "grep -q True ../D.txt"
want "E (calls the old name) lands with the rename carried into its new code" "python3 -c \"import json,sys; d=json.load(open('../E.json')); sys.exit(not (d['ok'] and any(st['step'] == 'carry renames' and 'placeAt → placeAtCell' in st.get('renames', []) for st in d['steps'])))\""
want "F, G and H all land at once" "[ \$(grep -c True ../FGH.txt) = 3 ]"
want "main has all three and the rename" "grep -q '// F' <<<\"\$m\" && grep -q '// G' <<<\"\$m\" && grep -q 'const H = 1' <<<\"\$m\" && grep -q 'placeAtCell(d' <<<\"\$m\""
want "main never calls the old name" "! grep -q 'this.placeAt(' <<<\"\$m\""
exit $bad
