// Totals the JSON lines printed by split.mjs and stuck.mjs across repos.
// Usage: node bench/report.mjs < results.out
import { readFileSync } from 'node:fs';
const rows = readFileSync(0, 'utf8').split('\n').filter(l => l.startsWith('JSON ')).map(l => JSON.parse(l.slice(5)));
const add = (t, s) => { for (const w of ['git', 'kempt']) for (const k of Object.keys(s[w])) t[w][k] = (t[w][k] || 0) + s[w][k]; t.cases += s.cases; };
const blank = () => ({ cases: 0, git: {}, kempt: {} });
const tot = { 'different spots (split commits)': blank(), 'same-spot additions': blank(), 'neighbouring lines': blank(), 'true clash (must stop)': blank() };
const repos = new Set();
for (const r of rows) {
  repos.add(r.repo);
  if (r.score) add(tot['different spots (split commits)'], { cases: r.cases, ...r.score });
  if (r.res) { add(tot['same-spot additions'], r.res['same-spot']); add(tot['neighbouring lines'], r.res.neighbours); add(tot['true clash (must stop)'], r.res['true-clash']); }
}
const pct = (n, d) => `${(100 * (n || 0) / Math.max(1, d)).toFixed(1)}%`;
console.log(`${[...repos].length} repos\n`);
console.log('| Scenario | Cases | git right | kempt right | kempt stuck | kempt WRONG |');
console.log('|---|---|---|---|---|---|');
for (const [name, t] of Object.entries(tot)) {
  const clash = name.startsWith('true');
  console.log(`| ${name} | ${t.cases.toLocaleString()} | ${pct(t.git.right, t.cases)} | ${pct(t.kempt.right, t.cases)} | ${clash ? '–' : pct(t.kempt.stuck, t.cases)} | ${pct(t.kempt.wrong, t.cases)} (${t.kempt.wrong || 0}) |`);
}
