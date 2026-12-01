// Run the breaks-together check on every real unmerged branch vs main; print every alarm.
import { execFileSync } from 'node:child_process';
import { breaksTogether } from '../src/semantic.mjs';
const sh = (r, ...a) => { try { return execFileSync('git', ['-C', r, ...a], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim(); } catch { return null; } };
let n = 0, flagged = 0;
for (const repo of process.argv.slice(2)) {
  const main = ['main', 'master'].find(b => sh(repo, 'rev-parse', '-q', '--verify', b)); if (!main) continue;
  const tips = [...new Set((sh(repo, 'for-each-ref', '--format=%(refname:short)', 'refs/heads') || '').split('\n').filter(b => b && b !== main && sh(repo, 'rev-list', '-n1', `${main}..${b}`)))];
  for (const b of tips) {
    const base = sh(repo, 'merge-base', main, b); if (!base || base === sh(repo, 'rev-parse', main)) continue;
    if (Number(sh(repo, 'rev-list', '--count', `${base}..${main}`)) > Number(process.env.MAX_BEHIND || 1e9)) continue;
    n++; const p = breaksTogether(repo, base, b, main);
    if (p.length) { flagged++; console.log(`${repo.split('/').pop()} ${b}:`); p.slice(0, 4).forEach(x => console.log('   ', x.detail)); }
  }
}
console.log(`${n} branches behind main checked, ${flagged} flagged`);
