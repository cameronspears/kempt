// Real parallel work: every unmerged branch (and every pair of them) merged with plain git,
// then each conflicting file retried with the code-aware merger. Read-only on the repos.
import { execFileSync } from 'node:child_process';
import { merge } from '../src/merge.mjs';
import * as require_fs from 'node:fs';
const sh = (repo, ...a) => { try { return execFileSync('git', ['-C', repo, ...a], { encoding: 'utf8', maxBuffer: 1 << 28, stdio: ['ignore', 'pipe', 'ignore'] }); } catch (e) { return e.status === 1 ? e.stdout : null; } };
const why = {}; const note = (k) => why[k] = (why[k] || 0) + 1;
const tot = { merges: 0, gitConflictMerges: 0, newConflictMerges: 0, files: 0, filesFixed: 0, byFile: {} };
const samples = [], stuck = [];
for (const repo of process.argv.slice(2)) {
  const main = ['main', 'master'].find(b => sh(repo, 'rev-parse', '-q', '--verify', b)); if (!main) continue;
  const tips = sh(repo, 'for-each-ref', '--format=%(refname:short)', 'refs/heads', 'refs/remotes').trim().split('\n')
    .filter(b => b && !/(^|\/)(main|master|HEAD)$/.test(b) && sh(repo, 'rev-list', '-n1', `${main}..${b}`)?.trim());
  const behind = b => Number(sh(repo, 'rev-list', '--count', `${b}..${main}`) || 1e9);
  const uniq = [...new Map(tips.filter(b => behind(b) <= Number(process.env.MAX_BEHIND || 1e9)).map(b => [sh(repo, 'rev-parse', b).trim(), b])).values()].slice(0, Number(process.env.MAXB || 12));
  const pairs = uniq.map(b => [main, b]);
  if (!process.env.MAIN_ONLY) for (let i = 0; i < uniq.length; i++) for (let j = i + 1; j < uniq.length; j++) pairs.push([uniq[i], uniq[j]]);
  console.error(repo, pairs.length, "pairs");
  for (const [x, y] of pairs) {
    const out = sh(repo, 'merge-tree', '--write-tree', '--name-only', x, y); if (out == null) continue;
    tot.merges++;
    const lines = out.split('\n'); const files = []; for (let i = 1; i < lines.length && lines[i]; i++) files.push(lines[i]);
    if (!files.length) continue;
    tot.gitConflictMerges++;
    const base = sh(repo, 'merge-base', x, y)?.trim(); let still = false;
    for (const f of new Set(files)) {
      tot.files++; tot.byFile[f.split('/').pop()] = (tot.byFile[f.split('/').pop()] || 0) + 1;
      const [b, o, t] = [base, x, y].map(r => sh(repo, 'show', `${r}:${f}`));
      if (o == null || t == null) { still = true; note(b == null ? 'add vs delete' : 'edited vs deleted'); continue; }
      const r = merge(f, b, o, t); if (!r.conflict && b == null) note('both added the file: fixed');
      if (r.conflict) { still = true;
        const ext = (f.match(/\.(\w+)$/) || [, 'none'])[1];
        const blocks = (r.text.match(/^<<<<<<< /gm) || []).length;
        note(`${/^(m?[jt]sx?|cjs)$/.test(ext) ? 'code' : ext} stuck (${r.how})`); tot.blocks = (tot.blocks || 0) + blocks;
        stuck.push({ repo: repo.split('/').pop(), x, y, f, blocks });
      } else { tot.filesFixed++; samples.push({ repo, x, y, f }); }
    }
    if (still) tot.newConflictMerges++;
  }
}
tot.byFile = Object.entries(tot.byFile).sort((a, b) => b[1] - a[1]).slice(0, 10);
console.log(JSON.stringify(tot, null, 1));
console.log('why still stuck:', Object.entries(why).sort((a, b) => b[1] - a[1]));
require_fs.writeFileSync(new URL('./stuck.json', import.meta.url), JSON.stringify(stuck));
console.log('fixed samples:', samples.slice(0, 5).map(s => `${s.repo.split('/').pop()} ${s.x}..${s.y} ${s.f}`));
