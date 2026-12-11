// Mass rename test: pick N named functions/methods/constants at random from a repo, rename each
// with `kempt rename` on a clean copy, and record the outcome: renamed (checks pass), refused
// (kempt wasn't sure), or undone (checks failed, files restored). Read-only on the repo.
// Usage: node bench/renames.mjs <work-copy-of-repo (with kempt.check set)> [n=60] [seed=1]
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { splitCode } from './kempt.mjs';
const [repo, N = 60, seed0 = 1] = process.argv.slice(2);
import { KEMPT } from './kempt.mjs';
const git = (...a) => execFileSync('git', ['-C', repo, ...a], { encoding: 'utf8' }).trim();
let seed = +seed0; const rnd = n => (seed = (seed * 48271) % 2147483647) % n;
const names = new Set();
const PATS = (process.env.PATS || '*.ts *.tsx *.js *.mjs').split(' '); // PATS='*.go' for a Go project
for (const f of git('ls-files', ...PATS).split('\n').filter(Boolean)) {
  const ps = splitCode(readFileSync(`${repo}/${f}`, 'utf8'), f); if (!ps) continue;
  for (const p of ps) for (const k of [p, ...(p.kids || [])]) { const m = k.key.match(/^(?:function|m|var|class|type|interface|func|def|fn|struct|enum|trait):(?:\w+\.)?([A-Za-z_$][\w$]{3,})$/); if (m && m[1] !== 'constructor') names.add(m[1]); }
}
const pool = [...names], pick = [];
while (pick.length < Math.min(+N, pool.length)) { const x = pool.splice(rnd(pool.length), 1)[0]; pick.push(x); }
const tally = { renamed: 0, refused: 0, undone: 0, broken: 0 }, notes = [];
let edits = 0;
for (const name of pick) {
  git('checkout', '-q', '.');
  const attempt = extra => { try { return JSON.parse(execFileSync(KEMPT, ['rename', name, `${name}Renamed`, ...extra], { cwd: repo, encoding: 'utf8' })); } catch (e) { return JSON.parse(e.stdout || '{}'); } };
  let r = attempt([]);
  const hint = r.refused && r.refused.match(/--(in|file) (\S+)/); // do what the refusal suggests, like an agent would
  if (hint) { git('checkout', '-q', '.'); r = attempt([`--${hint[1]}`, hint[2]]); if (r.ok) r.viaHint = true; }
  const dirty = git('status', '--porcelain', '--untracked-files=no') !== '';
  if (r.ok) { tally.renamed++; edits += r.changes; if (r.viaHint) tally.afterHint = (tally.afterHint || 0) + 1; }
  else if (r.refused) { tally.refused++; notes.push(`refused ${name}: ${r.refused.slice(0, 90)}`); }
  else if (r.why && !dirty) { tally.undone++; notes.push(`undone ${name}: ${(r.output || '').split('\n')[0].slice(0, 110)}`); }
  else { tally.broken++; notes.push(`BROKEN ${name}: ${JSON.stringify(r).slice(0, 120)}`); }
  if (!r.ok && dirty) tally.broken++;
}
git('checkout', '-q', '.');
console.log(JSON.stringify({ repo: repo.split('/').pop(), tried: pick.length, ...tally, editsMade: edits }));
for (const n of notes.slice(0, 25)) console.log('  ' + n);
