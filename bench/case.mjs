// Replay one split-commit case and show how weft's result differs from the real commit.
// Usage: node bench/case.mjs <repo> <commit> <file>
import { execFileSync } from 'node:child_process';
import { writeFileSync, mkdtempSync } from 'node:fs';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { merge } from '../src/merge.mjs';
const [repo, C, f] = process.argv.slice(2);
const git = (...a) => execFileSync('git', ['-C', repo, ...a], { encoding: 'utf8', maxBuffer: 1 << 28 });
const P = `${C}^`, vp = git('show', `${P}:${f}`), vc = git('show', `${C}:${f}`);
const hs = [...git('diff', '-U0', P, C, '--', f).matchAll(/^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/gm)]
  .map(m => ({ a: +m[1], b: m[2] === undefined ? 1 : +m[2], c: +m[3], d: m[4] === undefined ? 1 : +m[4] }));
const L = t => t.split(/(?<=\n)/);
const apply = hh => { const o = L(vp), cl = L(vc); for (const h of [...hh].sort((x, y) => y.a - x.a)) o.splice(h.b === 0 ? h.a : h.a - 1, h.b, ...cl.slice(h.c - 1, h.c - 1 + h.d)); return o.join(''); };
const x = apply(hs.filter((_, i) => i % 2 === 0)), y = apply(hs.filter((_, i) => i % 2 === 1));
const r = merge(f, vp, x, y), d = mkdtempSync(join(tmpdir(), 'case-'));
writeFileSync(join(d, 'want'), vc); writeFileSync(join(d, 'got'), r.text);
console.log('hunks', hs.length, 'how', r.how, 'conflict', r.conflict);
try { execFileSync('diff', ['-u', join(d, 'want'), join(d, 'got')], { stdio: 'inherit' }); } catch {}
