// Totals split.mjs + stuck.mjs output into bench/results/: peers-merge.json when it was run with
// TOOLS=git,kempt,mergiraf,weave (the peer chart), merge.json when with git and kempt only (the
// merge chart). Records the kempt and day in measured.json. Repo names are left out.
// Usage: cat out1 out2 ... | node bench/peers-merge.mjs
import { readFileSync, writeFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
const rows = readFileSync(0, 'utf8').split('\n').filter(l => l.startsWith('JSON ')).map(l => JSON.parse(l.slice(5)));
const tools = ['git', 'kempt', 'mergiraf', 'weave'];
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
const peers = rows.some(r => JSON.stringify(r).includes('"mergiraf"')), file = peers ? 'peers-merge.json' : 'merge.json';
const keep = peers ? tools : ['git', 'kempt'];
writeFileSync(new URL(`./results/${file}`, import.meta.url), JSON.stringify(out.map(s => ({ scenario: s.scenario, cases: s.cases, ...Object.fromEntries(keep.map(t => [t, s[t]])) })), null, 1) + '\n');
execFileSync(process.execPath, [new URL('./measured.mjs', import.meta.url).pathname, file], { stdio: 'inherit' });
for (const s of out) console.log(s.scenario.padEnd(48), s.cases, tools.map(t => `${t} ${(100 * s[t].right / s.cases).toFixed(1)}%r/${s[t].wrong}w`).join('  '));
