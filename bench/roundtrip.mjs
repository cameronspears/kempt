// Splitting then re-joining a file must give back the exact same bytes: through a merge, and for
// code, through the pieces themselves (every piece's text, in order, is the file).
import { merge, splitCode } from './kempt.mjs';
import { execFileSync } from 'node:child_process';
const [repo, rev] = process.argv.slice(2);
const KIND = new RegExp(process.env.KIND || String.raw`\.(m?[jt]sx?|md|go|py|rs)$`);
const files = execFileSync('git', ['-C', repo, 'ls-tree', '-r', '--name-only', rev], { encoding: 'utf8' }).split('\n').filter(f => KIND.test(f));
const render = p => p.kids ? p.head + p.kids.map(render).join('') + p.tail : p.text;
let bad = 0, pieces = 0, unsplit = 0;
for (const f of files) {
  const s = execFileSync('git', ['-C', repo, 'show', `${rev}:${f}`], { encoding: 'utf8', maxBuffer: 1 << 28 });
  const r = merge(f, s, s, s); if (r.text !== s) { bad++; console.log('MISMATCH', f); } pieces += r.how === 'pieces';
  if (/\.md$/.test(f)) continue;
  const ps = splitCode(s, f);
  if (!ps) { unsplit++; continue; }
  if (ps.map(render).join('') !== s) { bad++; console.log('PIECES DO NOT RE-JOIN', f); }
}
console.log(`${files.length} files, ${pieces} split into pieces, ${unsplit} code files not split, ${bad} round-trip failures`);
process.exitCode = bad ? 1 : 0;
