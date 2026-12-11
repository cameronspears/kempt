// The benchmark with exact right answers. Take a real commit; split its edits (git's own
// -U0 hunks) between two "agents" who both start from the parent. Merging the two halves
// should give back the real commit exactly. Hunks alternate, so the agents often edit
// neighbouring lines: the hard, realistic case.
// Scores: stuck (conflict), right (== real commit), wrong (finished but != real commit).
// Usage: node bench/split.mjs <repo> [maxCommits] [--show-wrong]
import { execFileSync } from 'node:child_process';
import { mergeWith, available } from './tools.mjs';
const TOOLS = (process.env.TOOLS || 'git,kempt').split(',').filter(t => available[t]); // which merge tools to score
const [repo, max = 400] = process.argv.slice(2).filter(a => !a.startsWith('--'));
const showWrong = process.argv.includes('--show-wrong');
const git = (...a) => execFileSync('git', ['-C', repo, ...a], { encoding: 'utf8', maxBuffer: 1 << 28 });
const KIND = new RegExp(process.env.KIND || String.raw`\.(m?[jt]sx?|cjs|go|pyi?|rs|md|json|s?css|html?)$`); // KIND='\.(html?)$' scores one kind

function hunks(p, c, f) {
  const out = [];
  for (const m of git('diff', '-U0', '--no-color', p, c, '--', f).matchAll(/^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/gm))
    out.push({ a: +m[1], b: m[2] === undefined ? 1 : +m[2], c: +m[3], d: m[4] === undefined ? 1 : +m[4] });
  return out;
}
const lines = t => t.split(/(?<=\n)/);
function apply(P, C, hs) { // apply chosen hunks of P->C to P
  const out = lines(P), cl = lines(C);
  for (const h of [...hs].sort((x, y) => y.a - x.a)) {
    const start = h.b === 0 ? h.a : h.a - 1; // b=0: insert after line a
    out.splice(start, h.b, ...cl.slice(h.c - 1, h.c - 1 + h.d));
  }
  return out.join('');
}

const zero = () => ({ stuck: 0, right: 0, wrong: 0 }), perTool = () => Object.fromEntries(TOOLS.map(t => [t, zero()]));
const score = perTool();
const byKind = {}, wrongs = [];
let cases = 0;
const commits = git('rev-list', '--no-merges', '--first-parent', '-n', String(max), 'HEAD').trim().split('\n');
for (const C of commits) {
  let P; try { P = git('rev-parse', '-q', '--verify', `${C}^`).trim(); } catch { continue; }
  for (const f of git('diff', '--name-only', '--diff-filter=M', P, C).trim().split('\n').filter(f => KIND.test(f))) {
    const hs = hunks(P, C, f); if (hs.length < 2) continue;
    let vp, vc; try { vp = git('show', `${P}:${f}`); vc = git('show', `${C}:${f}`); } catch { continue; }
    if (vp.length > 2e6 || vp.includes('\0')) continue;
    const x = apply(vp, vc, hs.filter((_, i) => i % 2 === 0)), y = apply(vp, vc, hs.filter((_, i) => i % 2 === 1));
    if (apply(vp, vc, hs) !== vc) continue; // our hunk replay must reproduce the commit
    cases++;
    const kind = f.match(KIND)[1].replace(/^m?([jt])sx?$/, '$1s').replace('cjs', 'js');
    const k = byKind[kind] ??= { cases: 0, ...perTool() }; k.cases++;
    for (const [who, r] of TOOLS.map(t => [t, mergeWith(t, f, vp, x, y)])) {
      const v = r.conflict ? 'stuck' : r.text === vc ? 'right' : 'wrong';
      score[who][v]++; k[who][v]++;
      if (who === 'kempt' && v === 'wrong') wrongs.push({ commit: C.slice(0, 9), f, how: r.how });
    }
  }
}
const pct = (n, d) => `${(100 * n / Math.max(1, d)).toFixed(1)}%`;
console.log(`${repo.split('/').pop()}: ${cases} two-agent cases from ${commits.length} real commits`);
for (const who of TOOLS) { const s = score[who]; console.log(`  ${who.padEnd(5)} right ${pct(s.right, cases).padStart(6)}  stuck ${pct(s.stuck, cases).padStart(6)}  WRONG ${pct(s.wrong, cases).padStart(6)}   (${s.right}/${s.stuck}/${s.wrong})`); }
for (const [kind, k] of Object.entries(byKind)) console.log(`    .${kind.padEnd(4)} ${String(k.cases).padStart(5)} cases   ` + TOOLS.map(t => `${t} right ${pct(k[t].right, k.cases)}`).join('  '));
if (showWrong) for (const w of wrongs.slice(0, 30)) console.log('  wrong:', w.commit, w.f, w.how);
console.log('JSON', JSON.stringify({ repo: repo.split('/').pop(), cases, score, wrongs }));
