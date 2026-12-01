// One interface over every merge tool the benchmarks compare: plain git, weft, and peers
// (Mergiraf, Weave) run exactly as git would run them, as a merge driver on three temp files.
// mergeWith(tool, path, base, ours, theirs) -> { text, conflict } or null if the tool isn't installed.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, writeFileSync, readFileSync } from 'node:fs';
import { join, extname } from 'node:path';
import { tmpdir } from 'node:os';
import { merge, lineMerge } from '../src/merge.mjs';

const dir = mkdtempSync(join(tmpdir(), 'tools-'));
const has = bin => { try { execFileSync('sh', ['-c', `command -v ${bin}`], { stdio: 'ignore' }); return true; } catch { return false; } };
export const available = { git: true, weft: true, mergiraf: has('mergiraf'), weave: has('weave-driver') };

// Write base/ours/theirs with the real file's extension (both peers pick a parser from it), run the
// driver the way git does (it rewrites "ours" in place; non-zero exit means conflicts), read back.
function asDriver(path, base, ours, theirs, cmd) {
  const ext = extname(path) || '.txt', [O, A, B] = ['base', 'ours', 'theirs'].map(n => join(dir, n + ext));
  writeFileSync(O, base); writeFileSync(A, ours); writeFileSync(B, theirs);
  let conflict = false;
  try { execFileSync(cmd[0], cmd.slice(1).map(a => a.replace('%O', O).replace('%A', A).replace('%B', B).replace('%P', path)), { stdio: 'ignore', timeout: 60e3 }); }
  catch (e) { if (e.signal || e.code === 'ETIMEDOUT') return { text: ours, conflict: true, error: 'timeout' }; conflict = true; }
  const text = readFileSync(A, 'utf8');
  return { text, conflict: conflict || /^<{7}( |$)/m.test(text) };
}

export function mergeWith(tool, path, base, ours, theirs) {
  if (!available[tool]) return null;
  if (tool === 'git') return lineMerge(ours, base, theirs);
  if (tool === 'weft') return merge(path, base, ours, theirs);
  if (tool === 'mergiraf') return asDriver(path, base, ours, theirs, ['mergiraf', 'merge', '--git', '%O', '%A', '%B', '-p', '%P']);
  if (tool === 'weave') return asDriver(path, base, ours, theirs, ['weave-driver', '%O', '%A', '%B', '7', '%P']);
  return null;
}
