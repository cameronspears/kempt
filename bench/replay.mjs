// Replay the real merges kempt kept (<repo>/.git/kempt-merges, written by the merge driver) through
// this checkout's kempt. For each: does kempt still give the answer it gave then? And for the ones
// it finished, does the result look right: every line either agent added is still there, and no
// line both agents kept has gone? A "no" is a merge to read by eye, not proof it is wrong.
// Read-only. One merge at a time, so it is light on the machine.
// Usage: node bench/replay.mjs <repo> [more repos...] [--show]     exits 1 if any answer changed
import { readdirSync, readFileSync, existsSync } from 'node:fs';
import { join } from 'node:path';
import { execFileSync } from 'node:child_process';
import { merge } from './kempt.mjs';
const repos = process.argv.slice(2).filter(a => !a.startsWith('--')), show = process.argv.includes('--show');
const lines = t => t.split('\n').filter(l => l.trim());
let n = 0, same = 0, changed = 0, finished = 0, odd = 0;
for (const repo of repos) {
  let common; try { common = execFileSync('git', ['-C', repo, 'rev-parse', '--path-format=absolute', '--git-common-dir'], { encoding: 'utf8' }).trim(); } catch { console.log(`${repo}: not a git repo`); continue; }
  const dir = join(common, 'kempt-merges'); if (!existsSync(dir)) { console.log(`${repo.split('/').pop()}: no merges kept yet (kempt keeps them from v0.2.11)`); continue; }
  for (const f of readdirSync(dir).sort()) {
    let c; try { c = JSON.parse(readFileSync(join(dir, f), 'utf8')); } catch { continue; }
    n++;
    const r = merge(c.file, c.base, c.ours, c.theirs);
    if (r.text === c.result && r.conflict === c.conflict) same++;
    else { changed++; console.log(`CHANGED ${repo.split('/').pop()} ${c.at} ${c.file}: was ${c.conflict ? 'handed back' : 'finished'} (${c.how}), now ${r.conflict ? 'handed back' : 'finished'} (${r.how})   ${join(dir, f)}`); }
    if (c.conflict) continue;
    finished++;
    const res = new Set(lines(c.result)), base = new Set(lines(c.base)), o = new Set(lines(c.ours)), t = new Set(lines(c.theirs));
    const lostAdds = [...lines(c.ours).filter(l => !base.has(l)), ...lines(c.theirs).filter(l => !base.has(l))].filter(l => !res.has(l));
    const lostKept = lines(c.base).filter(l => o.has(l) && t.has(l) && !res.has(l));
    if (lostAdds.length || lostKept.length) {
      odd++; console.log(`READ ME ${repo.split('/').pop()} ${c.at} ${c.file} (${c.how}): ${lostAdds.length} added line(s) missing, ${lostKept.length} kept line(s) gone   ${join(dir, f)}`);
      if (show) for (const l of [...lostAdds, ...lostKept].slice(0, 6)) console.log(`        ${l.slice(0, 120)}`);
    }
  }
}
console.log(`${n} real merges replayed: ${same} same answer as then, ${changed} changed. Of ${finished} kempt finished, ${odd} worth reading by eye.`);
process.exit(changed ? 1 : 0);
