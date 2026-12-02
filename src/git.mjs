// Talking to git quickly. Every git process costs 10 to 40ms to start (more on a busy machine,
// and macOS's /usr/bin/git is a launcher that adds about 15ms more), which is far more than the
// work weft asks of it. So: run the real binary, read the small files git keeps (HEAD, refs,
// the worktree list) directly, start independent calls at the same time, and fetch many file
// versions through one process.
import { execFileSync, execFile, spawn } from 'node:child_process';
import { readFileSync, writeFileSync, existsSync, realpathSync, readdirSync, mkdirSync, renameSync } from 'node:fs';
import { homedir } from 'node:os';
import { dirname, join, resolve } from 'node:path';

const BIG = { encoding: 'utf8', maxBuffer: 1 << 28 };

// The real git binary behind any launcher, found once and remembered.
export const GIT = (() => {
  if (process.platform !== 'darwin') return 'git';
  const memo = join(homedir(), 'Library', 'Caches', 'weft-git-path');
  try { const p = readFileSync(memo, 'utf8').trim(); if (existsSync(p)) return p; } catch {}
  try {
    const p = realpathSync(join(execFileSync('git', ['--exec-path'], BIG).trim(), 'git'));
    try { mkdirSync(dirname(memo), { recursive: true }); writeFileSync(memo, p); } catch {}
    return p;
  } catch { return 'git'; }
})();

export const git = (args, opts = {}) => execFileSync(GIT, args, { ...BIG, stdio: ['ignore', 'pipe', 'pipe'], ...opts }).trimEnd();
export const tryGit = (args, opts) => { try { return git(args, opts); } catch { return null; } };
// Several git calls at once. Each gives its output, or null if it failed.
export const gitAll = (calls, opts = {}) => Promise.all(calls.map(args => new Promise(done =>
  execFile(GIT, args, { ...BIG, ...opts }, (e, out) => done(e ? null : out.trimEnd())))));

// Many file versions ('main:src/a.ts', '<sha>:path') through one git process. null where missing.
export function show(specs, cwd) {
  if (!specs.length) return Promise.resolve([]);
  return new Promise(done => {
    const p = spawn(GIT, ['cat-file', '--batch'], { cwd, stdio: ['pipe', 'pipe', 'ignore'] }), parts = [];
    p.stdout.on('data', d => parts.push(d));
    p.on('error', () => done(specs.map(() => null)));
    p.on('close', () => {
      const buf = Buffer.concat(parts), out = []; let at = 0;
      for (let k = 0; k < specs.length; k++) {
        const eol = buf.indexOf(10, at); if (eol < 0) { out.push(null); continue; }
        const line = buf.toString('utf8', at, eol); at = eol + 1;
        const m = line.match(/^[0-9a-f]{40,64} (\w+) (\d+)$/); if (!m) { out.push(null); continue; } // missing or ambiguous
        const size = +m[2]; out.push(m[1] === 'blob' ? buf.toString('utf8', at, at + size) : null); at += size + 1;
      }
      done(out);
    });
    p.stdin.end(specs.join('\n') + '\n');
  });
}

// ---------- git's own files, read directly ----------
const read = f => { try { return readFileSync(f, 'utf8'); } catch { return null; } };
const real = p => { try { return realpathSync(p); } catch { return resolve(p); } };

// The worktree that holds `dir` (null if none), its git dir and the repo's shared git dir.
export function repoOf(dir) {
  for (let d = real(dir); ; d = dirname(d)) {
    const dot = join(d, '.git'), link = read(dot);
    if (link !== null || existsSync(join(dot, 'HEAD'))) {
      const gd = link === null ? dot : resolve(d, (link.match(/^gitdir: (.*)$/m) || [])[1]?.trim() || dot);
      const cd = read(join(gd, 'commondir'));
      return { top: d, gitDir: gd, common: cd ? resolve(gd, cd.trim()) : gd };
    }
    if (dirname(d) === d) return null;
  }
}
// A ref's commit: its own file, or the packed-refs list. null if there is no such ref.
export function refSha(common, ref) {
  if (existsSync(join(common, 'reftable'))) return tryGit(['--git-dir', common, 'rev-parse', '-q', '--verify', ref]); // newer ref storage: ask git
  const loose = read(join(common, ref)); if (loose) return loose.trim();
  const m = (read(join(common, 'packed-refs')) || '').match(new RegExp(`^([0-9a-f]{40,64}) ${ref.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}$`, 'm'));
  return m ? m[1] : null;
}
// A worktree's current commit and branch, from its HEAD file.
export function headOf(gitDir, common) {
  const h = (read(join(gitDir, 'HEAD')) || '').trim();
  if (!h.startsWith('ref: ')) return { sha: h, branch: null };
  const ref = h.slice(5); return { sha: refSha(common, ref) || '', branch: ref.replace(/^refs\/heads\//, '') };
}
// Every worktree of the repo: { top, gitDir }.
export function worktrees(common) {
  const out = [];
  if (existsSync(join(common, 'HEAD')) && !/^\s*bare\s*=\s*true/m.test(read(join(common, 'config')) || '') && common.endsWith('.git')) out.push({ top: real(dirname(common)), gitDir: common });
  let ids = []; try { ids = readdirSync(join(common, 'worktrees')); } catch {}
  for (const id of ids) {
    const gd = join(common, 'worktrees', id), dot = read(join(gd, 'gitdir'));
    if (dot && existsSync(dot.trim())) out.push({ top: real(dirname(dot.trim())), gitDir: gd });
  }
  return out;
}
// Is weft's merger set up for this repo? (Its section in the repo's or the user's git config.)
export function weftOn(common) {
  const xdg = process.env.XDG_CONFIG_HOME || join(homedir(), '.config');
  return [join(common, 'config'), process.env.GIT_CONFIG_GLOBAL || join(homedir(), '.gitconfig'), join(xdg, 'git', 'config')]
    .some(f => /^\s*\[merge\s+"weft"\]/m.test(read(f) || ''));
}

// A small JSON file in the repo's git dir that remembers answers between runs. Written whole
// and renamed into place, so agents writing at the same moment never leave a torn file.
export function memo(common, name = 'weft-cache.json', keep = 2000) {
  const f = join(common, name); let data = {}, dirty = false;
  try { data = JSON.parse(readFileSync(f, 'utf8')); } catch {}
  return {
    get: k => data[k],
    set: (k, v) => { data[k] = v; dirty = true; return v; },
    save: () => { if (!dirty) return; const ks = Object.keys(data); for (const k of ks.slice(0, Math.max(0, ks.length - keep))) delete data[k];
      try { const t = `${f}.${process.pid}`; writeFileSync(t, JSON.stringify(data)); renameSync(t, f); } catch {} },
  };
}
