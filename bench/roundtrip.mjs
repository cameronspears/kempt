// Splitting then re-joining a file must give back the exact same bytes.
import { merge } from './weft.mjs';
import { execFileSync } from 'node:child_process';
const [repo, rev] = process.argv.slice(2);
const files = execFileSync('git', ['-C', repo, 'ls-tree', '-r', '--name-only', rev], { encoding: 'utf8' }).split('\n').filter(f => /\.(m?[jt]sx?|md)$/.test(f));
let bad = 0, pieces = 0;
for (const f of files) {
  const s = execFileSync('git', ['-C', repo, 'show', `${rev}:${f}`], { encoding: 'utf8', maxBuffer: 1 << 28 });
  const r = merge(f, s, s, s); if (r.text !== s) { bad++; console.log('MISMATCH', f); } pieces += r.how === 'pieces';
}
console.log(`${files.length} files, ${pieces} split into pieces, ${bad} round-trip failures`);
process.exitCode = bad ? 1 : 0;
