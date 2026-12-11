// Cases where plain git gets stuck, with exact right answers, built from real commits.
//  same-spot: a real commit inserted 2+ new blocks together. Agent X adds the first part,
//             agent Y the rest, at the same spot. Right answer: the real insertion.
//  neighbours: a real commit rewrote 2+ lines in a row. X rewrites the top half, Y the
//             bottom half. Right answer: the real rewrite.
// Usage: node bench/stuck.mjs <repo> [maxCommits]
import { execFileSync } from 'node:child_process';
import { writeFileSync, mkdtempSync } from 'node:fs';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { lineMerge, lineDepths } from './kempt.mjs';
import { mergeWith, available } from './tools.mjs';
const TOOLS = (process.env.TOOLS || 'git,kempt').split(',').filter(t => available[t]); // which merge tools to score
const [repo, max = 400] = process.argv.slice(2).filter(a => !a.startsWith('--'));
const show = process.argv.includes('--show');
const git = (...a) => execFileSync('git', ['-C', repo, ...a], { encoding: 'utf8', maxBuffer: 1 << 28 });
const KIND = new RegExp(process.env.KIND || String.raw`\.(m?[jt]sx?|cjs|go|pyi?|rs|md|s?css|html?)$`); // KIND='\.(html?)$' scores one kind
const L = t => t.split(/(?<=\n)/);
const splice = (lines, at, del, add) => { const o = [...lines]; o.splice(at, del, ...add); return o.join(''); };
const blank = () => ({ cases: 0, ...Object.fromEntries(TOOLS.map(t => [t, { stuck: 0, right: 0, wrong: 0 }])) });
const res = { 'same-spot': blank(), neighbours: blank(), 'true-clash': blank() }, wrongs = [];

// where can an inserted block be cut into two complete parts?
function cutPoint(lines, file) {
  if (/\.md$/.test(file)) return lines.length >= 2 ? Math.ceil(lines.length / 2) : -1;
  if (/\.html?$/.test(file) && /^\s*</.test(lines[0])) { // markup: cut only between whole elements
    const depth = t => { let d = 0; for (const m of t.matchAll(/<!--[\s\S]*?-->|<(\/?)([a-zA-Z][\w-]*)\b[^>]*?(\/?)>/g)) { const n = (m[2] || '').toLowerCase(); if (!n || m[3] || /^(area|base|br|col|embed|hr|img|input|link|meta|source|track|wbr)$/.test(n)) continue; d += m[1] ? -1 : 1; if (d < 0) return -1; } return d; };
    const cuts = []; for (let k = 1; k < lines.length; k++) if (depth(lines.slice(0, k).join('')) === 0 && depth(lines.slice(k).join('')) === 0) cuts.push(k);
    return cuts.length ? cuts[Math.floor(cuts.length / 2)] : -1;
  }
  const d = lineDepths(lines.join(''), /\.[jt]sx$/.test(file), file), ind = l => l.length - l.trimStart().length;
  const base = ind(lines[0]), cuts = [];
  for (let k = 1; k < lines.length; k++)
    if (d[k].depth === 0 && !d[k].inside && lines[k].trim() && ind(lines[k]) === base && !/^\s*([)\]}.,?:]|\/\/|\*|\/\*)/.test(lines[k]) && !(/\.pyi?$/.test(file) && /^\s*(else|elif|except|finally|#)\b|^\s*#/.test(lines[k]))) cuts.push(k); // (Python's else: is its } else {)
  return cuts.length ? cuts[Math.floor(cuts.length / 2)] : -1;
}

function score(kind, f, C, vp, x, y, truth, alsoRight = null) {
  const r = res[kind]; r.cases++;
  for (const [who, m] of TOOLS.map(t => [t, mergeWith(t, f, vp, x, y)])) {
    const v = m.conflict ? 'stuck' : m.text === truth || m.text === alsoRight ? 'right' : 'wrong'; r[who][v]++;
    if (who === 'kempt' && v === 'wrong') {
      const blankOnly = m.text.replace(/\n\s*\n/g, '\n') === truth.replace(/\n\s*\n/g, '\n');
      wrongs.push({ kind, commit: C.slice(0, 9), f, how: m.how, blankOnly });
      if (show) { const d = mkdtempSync(join(tmpdir(), 'w-')); writeFileSync(join(d, 'want'), truth); writeFileSync(join(d, 'got'), m.text);
        try { execFileSync('diff', ['-u', join(d, 'want'), join(d, 'got')], { encoding: 'utf8' }); } catch (e) { console.log(`--- ${kind} ${C.slice(0, 9)} ${f} (${m.how})${blankOnly ? ' [blank lines only]' : ''}\n` + e.stdout.split('\n').slice(2, 24).map(l => l.slice(0, 130)).join('\n')); } }
    }
  }
}

const commits = git('rev-list', '--no-merges', '--first-parent', '-n', String(max), 'HEAD').trim().split('\n');
for (const C of commits) {
  let P; try { P = git('rev-parse', '-q', '--verify', `${C}^`).trim(); } catch { continue; }
  for (const f of git('diff', '--name-only', '--diff-filter=M', P, C).trim().split('\n').filter(f => KIND.test(f))) {
    let vp, vc; try { vp = git('show', `${P}:${f}`); vc = git('show', `${C}:${f}`); } catch { continue; }
    if (vp.length > 2e6) continue;
    const pl = L(vp), cl = L(vc);
    for (const m of git('diff', '-U0', '--no-color', P, C, '--', f).matchAll(/^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/gm)) {
      const a = +m[1], b = m[2] === undefined ? 1 : +m[2], c = +m[3], d = m[4] === undefined ? 1 : +m[4];
      const added = cl.slice(c - 1, c - 1 + d);
      if (b === 0 && d >= 2) { // pure insertion after line a
        const k = cutPoint(added, f); if (k < 1) continue;
        const truth = splice(pl, a, 0, added);
        score('same-spot', f, C, vp, splice(pl, a, 0, added.slice(0, k)), splice(pl, a, 0, added.slice(k)), truth, splice(pl, a, 0, [...added.slice(k), ...added.slice(0, k)])); // either order is right
      }
      if (b >= 1 && d >= 1 && b === d) { // true clash: both rewrite the same lines differently. Only right answer: stuck.
        // A genuine clash: on every changed line, this agent *replaced* some text (not just deleted or
        // inserted it), and the other agent replaces exactly that text with something else.
        let genuine = true;
        const at = a - 1, other = pl.slice(at, at + b).map((bl, i) => {
          const ol = added[i]; if (bl === ol) return bl;
          let p = 0; while (p < bl.length && p < ol.length && bl[p] === ol[p]) p++;
          let q = 0; while (q < bl.length - p && q < ol.length - p && bl[bl.length - 1 - q] === ol[ol.length - 1 - q]) q++;
          if (!bl.slice(p, bl.length - q).trim() || !ol.slice(p, ol.length - q).trim()) genuine = false;
          return bl.slice(0, p) + 'otherAgent' + bl.slice(bl.length - q); // same span, different edit
        });
        const r = genuine ? res['true-clash'] : null; if (r) r.cases++;
        const xa = splice(pl, at, b, added), yo = splice(pl, at, b, other);
        if (r) for (const [who, mm] of TOOLS.map(t => [t, mergeWith(t, f, vp, xa, yo)])) {
          r[who][mm.conflict ? 'right' : 'wrong']++; // here "right" means: correctly stopped
          if (who === 'kempt' && !mm.conflict) wrongs.push({ kind: 'true-clash', commit: C.slice(0, 9), f, how: mm.how });
        }
      }
      if (b >= 2 && b === d) { // same number of lines rewritten in place
        const h = Math.floor(b / 2), at = a - 1, old = pl.slice(at, at + b);
        const truth = splice(pl, at, b, added);
        score('neighbours', f, C, vp, splice(pl, at, b, [...added.slice(0, h), ...old.slice(h)]), splice(pl, at, b, [...old.slice(0, h), ...added.slice(h)]), truth);
      }
    }
  }
}
const pct = (n, t) => `${(100 * n / Math.max(1, t)).toFixed(1)}%`.padStart(6);
console.log(`${repo.split('/').pop()}: from ${commits.length} real commits`);
for (const [kind, r] of Object.entries(res)) {
  console.log(`  ${kind} (${r.cases} cases)${kind === 'true-clash' ? '  [right = correctly stopped; WRONG = merged a real disagreement]' : ''}`);
  for (const who of TOOLS) { const s = r[who]; console.log(`    ${who.padEnd(5)} right ${pct(s.right, r.cases)}  stuck ${pct(s.stuck, r.cases)}  WRONG ${pct(s.wrong, r.cases)}`); }
}
for (const w of wrongs.slice(0, 20)) console.log('  wrong:', w.kind, w.commit, w.f, w.how, w.blankOnly ? '(blank lines only)' : '');
console.log('JSON', JSON.stringify({ repo: repo.split('/').pop(), res, wrongs }));
