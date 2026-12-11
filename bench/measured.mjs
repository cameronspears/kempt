// Records which kempt (this checkout's commit, "+" if it has uncommitted changes) and which day a
// results file was measured, in bench/results/measured.json. The charts are stamped with it.
// Usage: node bench/measured.mjs <results file name, e.g. landing.json>
import { readFileSync, writeFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
const f = process.argv[2], path = new URL('./results/measured.json', import.meta.url);
const git = (...a) => execFileSync('git', a, { cwd: new URL('..', import.meta.url), encoding: 'utf8' }).trim();
const m = JSON.parse(readFileSync(path, 'utf8'));
if (!m[f]) { console.error(`no entry for ${f} in measured.json: add one (with "code" and "rerun") first`); process.exit(1); }
m[f] = { ...m[f], kempt: git('rev-parse', '--short', 'HEAD') + (git('status', '--porcelain', '--untracked-files=no') ? '+' : ''), date: new Date().toISOString().slice(0, 10) };
writeFileSync(path, JSON.stringify(m, null, 1) + '\n');
console.log(`measured.json: ${f} measured ${m[f].date} with kempt ${m[f].kempt}`);
