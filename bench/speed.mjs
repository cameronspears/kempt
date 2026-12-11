// How long each kempt command takes on a real project with many agents at once.
// Builds N worktrees of a copy of <repo>, each agent with its own edits to the project's
// biggest file (half committed, half not), then times every command a few times and keeps the
// best run. Pass several to compare (a .mjs runs under Node, e.g. an older kempt from git history).
// Usage: node bench/speed.mjs <repo> [agents=24] [kempt binary=./kempt] [other...]
import { execFileSync, spawnSync } from 'node:child_process';
import { readFileSync, writeFileSync, rmSync, mkdirSync, realpathSync } from 'node:fs';
import { join, resolve, dirname } from 'node:path';
import { tmpdir } from 'node:os';
import { fileURLToPath } from 'node:url';

const HERE = dirname(dirname(fileURLToPath(import.meta.url)));
const [src, n = '24', ...clis] = process.argv.slice(2);
if (!src) { console.error('usage: node bench/speed.mjs <repo> [agents] [cli...]'); process.exit(1); }
const CLIS = (clis.length ? clis : [join(HERE, 'kempt')]).map(c => resolve(c));
const N = +n, T = process.env.TMPDIR || tmpdir();
mkdirSync(T, { recursive: true });
const W = join(realpathSync(T), 'kempt-speed'); // the real path, as Claude Code passes it (macOS's /var is a link)
const git = (cwd, ...a) => execFileSync('git', a, { cwd, env, encoding: 'utf8', maxBuffer: 1 << 28, stdio: ['ignore', 'pipe', 'pipe'] }).trimEnd();
// Isolate from the machine's own kempt install and git config.
const env = { ...process.env, GIT_CONFIG_GLOBAL: join(W, 'gitconfig'), GIT_CONFIG_NOSYSTEM: '1', XDG_CONFIG_HOME: join(W, 'xdg') };

function build() {
  rmSync(W, { recursive: true, force: true }); mkdirSync(W, { recursive: true });
  writeFileSync(env.GIT_CONFIG_GLOBAL, '[user]\n\tname = a\n\temail = a@a\n');
  execFileSync('git', ['clone', '-q', '--no-hardlinks', src, join(W, 'main')], { env });
  const main = join(W, 'main');
  const big = git(main, 'ls-files', '*.ts', '*.tsx', '*.js').split('\n').map(f => [f, readFileSync(join(main, f), 'utf8').length]).sort((a, b) => b[1] - a[1])[0][0];
  const text = readFileSync(join(main, big), 'utf8').split('\n');
  // Spots to edit: lines that open a method inside a class (two-space indent, name, paren).
  const spots = text.map((l, i) => /^  (?:private |public |static |async )*[a-zA-Z_]\w*\(.*\)[^;]*\{\s*$/.test(l) ? i : -1).filter(i => i > 0);
  for (let a = 0; a < N; a++) {
    const wt = join(W, `a${a}`);
    git(main, 'worktree', 'add', '-q', wt, '-b', `agent-${a}`);
    const t = readFileSync(join(wt, big), 'utf8').split('\n');
    const at = spots[Math.floor((a + 0.5) * spots.length / N)];
    t.splice(at + 1, 0, `    const agent${a} = ${a}; void agent${a};`); // edit inside one method
    t.splice(at, 0, `  added${a}(): number { return ${a}; }`); // add a method above it
    writeFileSync(join(wt, big), t.join('\n'));
    writeFileSync(join(wt, `NOTES-${a}.md`), `# agent ${a}\n`);
    if (a % 2 === 0) { git(wt, 'add', '-A'); git(wt, 'commit', '-qm', `agent ${a}`); }
  }
  // A checkout written in the same second as its index is "racily clean": git re-reads every file
  // the next time it looks (362 ms instead of 13 for the first merge in main). Real worktrees are
  // older than a second, so let these age, and have git note it.
  Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 1100);
  for (const d of [main, ...Array.from({ length: N }, (_, a) => join(W, `a${a}`))]) git(d, 'status', '--porcelain');
  return { main, big, spots };
}

// A .mjs runs under Node; anything else is a compiled kempt.
const launch = cli => cli.endsWith('.mjs') ? [process.execPath, cli] : [cli];
const run = (cli, cwd, args, input) => {
  const t = process.hrtime.bigint();
  const [bin, ...pre] = launch(cli), r = spawnSync(bin, [...pre, ...args], { cwd, env, input, encoding: 'utf8', maxBuffer: 1 << 28 });
  return { ms: Number(process.hrtime.bigint() - t) / 1e6, out: r.stdout, err: r.stderr, code: r.status };
};
// Best of several runs: the machine is shared, and the fastest run is the least disturbed one.
const best = xs => Math.min(...xs);

const { main, big, spots } = build();
if (process.env.BUILD_ONLY) { for (const cli of CLIS) run(cli, main, ['setup']); process.exit(0); }
const me = join(W, 'a1'); // an agent with uncommitted work
const lines = readFileSync(join(me, big), 'utf8').split('\n');
const oldStr = lines[spots[Math.floor(1.5 * spots.length / N)] + 2]; // a line in the method agent 1 is editing
// Merge-driver inputs: two agents adding different methods at the same spot (git stops; kempt merges).
const md = join(W, 'merge'); mkdirSync(md, { recursive: true });
const base = readFileSync(join(main, big), 'utf8'), bl = base.split('\n'), s = spots[spots.length >> 1];
const side = add => { const c = [...bl]; c.splice(s, 0, add); return c.join('\n'); };
writeFileSync(join(md, 'O'), base); writeFileSync(join(md, 'A0'), side('  fromOurs(): number { return 1; }')); writeFileSync(join(md, 'B'), side('  fromTheirs(): number { return 2; }'));
// A method to rename: defined once in the whole project, used often.
const all = git(main, 'ls-files', '*.ts', '*.tsx').split('\n').map(f => readFileSync(join(main, f), 'utf8')).join('\n');
const sym = [...base.matchAll(/^  ([a-z]\w{5,})\(/gm)].map(m => m[1]).find(x => all.match(new RegExp(`^\\s+${x}\\(`, 'gm')).length === 1 && all.split(x).length > 6);

const cases = [
  ['hook (before every edit)', me, ['hook'], JSON.stringify({ tool_input: { file_path: join(me, big), old_string: oldStr, new_string: oldStr + ' ' } })],
  // As git calls it: the driver's shell tried git merge-file first; 1 = the conflicts it found (older versions ignore it)
  ['merge-driver (a file git gets stuck on)', md, ['merge-driver', 'O', 'A', 'B', big, '1'], null, () => writeFileSync(join(md, 'A'), readFileSync(join(md, 'A0')))],
  ['status', me, ['status']],
  ['sync (already up to date)', join(W, 'a0'), ['sync']],
  ['rename --dry-run', join(W, 'a0'), ['rename', sym, sym + 'X', '--dry-run']],
];
const R = 5, res = {};
for (const cli of CLIS) {
  run(cli, main, ['setup']);
  for (const [name, cwd, args, input, prep] of cases) {
    const ms = [];
    for (const f of ['kempt-cache.json', 'kempt-hook-cache.json']) rmSync(join(main, '.git', f), { force: true }); // start cold
    for (let i = 0; i < R; i++) { prep?.(); const r = run(cli, cwd, args, input); if (r.code !== 0 && !(name.startsWith('merge') && r.code === 7)) { console.error(name, r.code, r.err.slice(-500)); } ms.push(r.ms); if (i === 0) (res[name] ??= []).push(r.out.trim()); }
    (res[name + ' ms'] ??= []).push(`${ms[0].toFixed(0)} / ${best(ms.slice(1)).toFixed(0)}`);
  }
}
// Batch landing: every agent lands at once (no check), timed until all are on main.
for (const cli of CLIS) {
  build(); run(cli, main, ['setup']); git(main, 'config', 'kempt.check', 'true');
  for (let a = 1; a < N; a += 2) { git(join(W, `a${a}`), 'add', '-A'); git(join(W, `a${a}`), 'commit', '-qm', `agent ${a}`); }
  const t = process.hrtime.bigint();
  const sh = Array.from({ length: N }, (_, a) => `(cd "${join(W, `a${a}`)}" && ${launch(cli).map(x => `"${x}"`).join(' ')} land > land.out 2>&1) &`).join('\n') + '\nwait';
  execFileSync('sh', ['-c', sh], { env });
  const ms = Number(process.hrtime.bigint() - t) / 1e6;
  const landed = Array.from({ length: N }, (_, a) => readFileSync(join(W, `a${a}`, 'land.out'), 'utf8')).filter(o => /"ok": true|^landed /m.test(o)).length;
  (res[`land, ${N} agents at once ms`] ??= []).push(`${ms.toFixed(0)} (${landed}/${N} landed)`);
}
console.log(`${N} agents, ${big} (${base.split('\n').length} lines). ms: first run / best of the next ${R - 1}\n`);
for (const [k, v] of Object.entries(res)) if (k.endsWith(' ms')) console.log(k.slice(0, -3).padEnd(36), v.map(x => String(x).padStart(16)).join(''));
for (const [k, v] of Object.entries(res)) if (!k.endsWith(' ms') && v.some(x => x !== v[0])) console.log(`\n${k}: output differs`, ...v.map(x => '\n  ' + x.slice(0, 300)));
