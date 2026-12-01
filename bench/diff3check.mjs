// Does the in-process merge agree with `git merge-file` on real file versions?
import { execFileSync } from 'node:child_process';
import { diff3 } from '../src/diff3.mjs';
import { lineMerge } from '../src/merge.mjs';
const [repo, file, N = 300] = process.argv.slice(2);
const git = (...a) => execFileSync('git', ['-C', repo, ...a], { encoding: 'utf8', maxBuffer: 1 << 28 });
const revs = git('rev-list', 'main', '--', file).trim().split('\n');
let same = 0, flag = 0, text = 0, tj = 0, tg = 0; let seed = 7; const rnd = n => (seed = (seed * 48271) % 2147483647) % n;
const vers = new Map(); const v = r => { if (!vers.has(r)) vers.set(r, git('show', `${r}:${file}`)); return vers.get(r); };
for (let i = 0; i < N; i++) {
  const k = rnd(revs.length - 6), base = revs[k + 3 + rnd(3)], o = revs[k + rnd(3)], t = revs[k + 1 + rnd(3)];
  const [vb, vo, vt] = [v(base), v(o), v(t)];
  let s = performance.now(); const j = diff3(vo, vb, vt); tj += performance.now() - s;
  s = performance.now(); const g = lineMerge(vo, vb, vt); tg += performance.now() - s;
  if (j.conflict !== g.conflict) flag++; else if (!j.conflict && j.text !== g.text) text++; else same++;
}
console.log({ cases: N, agree: same, conflictDisagree: flag, cleanButDifferentText: text, msPerMerge: { js: +(tj / N).toFixed(1), git: +(tg / N).toFixed(1) } });
