// Totals split.mjs + stuck.mjs output (run with TOOLS=git,weft,mergiraf,weave) into
// bench/results/peers-merge.json for the peer chart. Repo names are left out.
// Usage: cat out1 out2 ... | node bench/peers-merge.mjs
import { readFileSync, writeFileSync } from 'node:fs';
const rows = readFileSync(0, 'utf8').split('\n').filter(l => l.startsWith('JSON ')).map(l => JSON.parse(l.slice(5)));
const tools = ['git', 'weft', 'mergiraf', 'weave'];
const blank = () => ({ cases: 0, ...Object.fromEntries(tools.map(t => [t, { right: 0, stuck: 0, wrong: 0 }])) });
const acc = { split: blank(), 'same-spot': blank(), neighbours: blank(), 'true-clash': blank() };
const add = (a, s, n) => { a.cases += n; for (const t of tools) if (s[t]) for (const k of ['right', 'stuck', 'wrong']) a[t][k] += s[t][k] || 0; };
for (const r of rows) {
  if (r.score) add(acc.split, r.score, r.cases);
  if (r.res) for (const k of ['same-spot', 'neighbours', 'true-clash']) add(acc[k], r.res[k], r.res[k].cases);
}
// in a true clash the right outcome is to stop: show a correct stop as "stopped", a merge as "wrong"
for (const t of tools) { const c = acc['true-clash'][t]; acc['true-clash'][t] = { right: 0, stuck: c.right, wrong: c.wrong }; }
const names = { split: 'Edit different spots of a file', 'same-spot': 'Each add new code at the same spot', neighbours: 'Change neighbouring lines', 'true-clash': 'Change the same lines differently (should stop)' };
const out = Object.entries(acc).map(([k, v]) => ({ scenario: names[k], cases: v.cases, ...Object.fromEntries(tools.map(t => [t, v[t]])) }));
writeFileSync(new URL('./results/peers-merge.json', import.meta.url), JSON.stringify(out, null, 1));
for (const s of out) console.log(s.scenario.padEnd(48), s.cases, tools.map(t => `${t} ${(100 * s[t].right / s.cases).toFixed(1)}%r/${s[t].wrong}w`).join('  '));
