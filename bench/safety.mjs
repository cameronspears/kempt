// The safety net's merge scorecard. Reads the JSON lines split.mjs and stuck.mjs print, compares
// kempt's scores per repo and scenario with bench/results/safety.json, and fails if kempt got anything wrong
// it didn't before, or got fewer right. UPDATE=1 writes the new scores as the baseline (only
// after a real improvement: say why in the commit).
// Usage: node bench/safety.mjs <file of JSON lines>
import { readFileSync, writeFileSync } from 'node:fs';
const base = new URL('./results/safety.json', import.meta.url);
const now = {};
for (const l of readFileSync(process.argv[2], 'utf8').split('\n')) {
  if (!l.startsWith('JSON ')) continue;
  const j = JSON.parse(l.slice(5));
  if (j.score) now[`${j.repo} · split edits`] = { cases: j.cases, ...j.score.kempt };
  if (j.res) for (const [k, r] of Object.entries(j.res)) now[`${j.repo} · ${k}`] = { cases: r.cases, ...r.kempt };
}
if (!Object.keys(now).length) { console.log('no scores found: did the merge runs fail?'); process.exit(1); }
if (process.env.UPDATE) { writeFileSync(base, JSON.stringify(now, null, 1) + '\n'); console.log('baseline written: bench/results/safety.json'); process.exit(0); }
const was = JSON.parse(readFileSync(base, 'utf8'));
let bad = 0;
const row = (k, v) => console.log(`${k.padEnd(28)} ${String(v.cases).padStart(5)} cases  right ${String(v.right).padStart(5)}  stuck ${String(v.stuck).padStart(4)}  wrong ${String(v.wrong).padStart(3)}`);
for (const k of new Set([...Object.keys(was), ...Object.keys(now)])) {
  const a = was[k], b = now[k];
  if (!b) { console.log(`WRONG ${k}: no score this time`); bad++; continue; }
  row(k, b);
  if (!a) { console.log(`      new: not in the baseline (UPDATE=1 to add it)`); continue; }
  if (a.cases !== b.cases) { console.log(`WRONG cases changed ${a.cases} -> ${b.cases}: the repos must be pinned`); bad++; }
  if (b.wrong > a.wrong) { console.log(`WRONG quiet wrong merges ${a.wrong} -> ${b.wrong}`); bad++; }
  if (b.right < a.right) { console.log(`WRONG right answers ${a.right} -> ${b.right}`); bad++; }
  if (b.wrong < a.wrong || b.right > a.right) console.log(`      better than the baseline: UPDATE=1 to keep it that way`);
}
console.log(bad ? `${bad} merge score(s) got worse` : 'merge scores: none worse than the baseline');
process.exit(bad ? 1 : 0);
