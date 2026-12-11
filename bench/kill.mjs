// Kill a landing at a random moment, many times, and check nothing is ever damaged or stranded.
// Each trial: three agents run `kempt land` at the same instant (with a short check, so there is
// a landing to interrupt); one kempt process, picked at random, is killed at a random moment
// (kill -9, or a polite TERM as a stopped session sends). Then every agent whose work isn't on
// main simply runs `kempt land` again, as a real agent would. What must hold, every time:
//   - main only ever moves forward, and holds each agent's work exactly once, intact
//   - nobody is stranded: the plain retry lands, and every agent ends on its own branch, clean
//   - nothing is left behind: no check still running, and after one more agent lands,
//     nobody in the queue, no half-finished plan (the lock is the operating system's: it ends with kempt)
// Then three aimed cases: kempt killed at the very instant main moves (a git hook does it, so no
// test switch inside kempt), and a landing killed, then politely stopped, in the middle of a long
// check, which must die with it.
// And `kempt sync` killed the same way while it replays 8 commits over a main that moved: the
// plain retry must leave the branch whole, on top of main, with no rebase half done.
// A landing that sits for a minute is looked at before it is killed: if something outside kempt
// had paused its processes (a memory manager does that on this laptop), the trial is set aside
// and counted, not scored.
// Seeded, so a failing trial can be run again: SEED=7 ONLY=12 node bench/kill.mjs <workdir>
// Usage: node bench/kill.mjs <workdir> [trials=40] [kempt binary]     exits 1 if any trial fails
import { execFileSync, spawn } from 'node:child_process';
import { mkdirSync, rmSync, writeFileSync, existsSync, readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const [W, N = '40', CLI = fileURLToPath(new URL('../kempt', import.meta.url))] = process.argv.slice(2);
if (!W) { console.error('usage: node bench/kill.mjs <workdir> [trials] [kempt binary]'); process.exit(2); }
if (existsSync(W) && !existsSync(join(W, '.kempt-trial'))) { console.error(`refusing: ${W} exists and is not a kempt trial folder`); process.exit(2); }
rmSync(W, { recursive: true, force: true }); mkdirSync(join(W, 'xdg'), { recursive: true }); writeFileSync(join(W, '.kempt-trial'), '');
writeFileSync(join(W, 'gitconfig'), '[user]\n\tname = a\n\temail = a@a\n[init]\n\tdefaultBranch = main\n');
const env = { ...process.env, GIT_CONFIG_GLOBAL: join(W, 'gitconfig'), XDG_CONFIG_HOME: join(W, 'xdg') };
let seed = Number(process.env.SEED || 1); const rnd = n => (seed = (seed * 48271) % 2147483647) % n;
const sh = (cwd, cmd, ...a) => execFileSync(cmd, a, { cwd, env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();
const git = (cwd, ...a) => sh(cwd, 'git', ...a);
const sleep = ms => new Promise(r => setTimeout(r, ms));
const AGENTS = ['A', 'B', 'C'];
const alive = pid => { try { process.kill(pid, 0); return true; } catch { return false; } };

// run `kempt land` in an agent's folder: { pid, done: Promise<{code, out}> }; killed if it runs a minute
let pausedOutside = false; // set when a stalled landing turns out to have stopped (state T) processes
const land = dir => kempt(dir, 'land');
function kempt(dir, what) {
  const p = spawn(CLI, [what], { cwd: dir, env, stdio: ['ignore', 'pipe', 'pipe'] });
  let out = ''; p.stdout.on('data', d => out += d); p.stderr.on('data', d => out += d);
  const t = setTimeout(() => { // a minute for a 1-second job: see why before ending it
    const ps = execFileSync('ps', ['-axo', 'pid=,ppid=,state=,command='], { encoding: 'utf8' }).split('\n').filter(l => l.includes(W) || l.includes(CLI) || / git /.test(l));
    if (ps.some(l => /^\s*\d+\s+\d+\s+T/.test(l))) pausedOutside = true;
    out += `\n[stalled 60 s; processes then:\n${ps.join('\n')}]`;
    p.kill('SIGKILL');
  }, 60e3);
  return { pid: p.pid, done: new Promise(r => p.on('close', (code, sig) => { clearTimeout(t); r({ code: sig ? `killed by ${sig}` : code, sig, out }); })) };
}
function repo(d, check) { // a repo with three agents, each with one commit to land
  const m = join(d, 'm'); mkdirSync(m, { recursive: true });
  git(m, 'init', '-q', '-b', 'main'); writeFileSync(join(m, 'base.txt'), 'base\n'); git(m, 'add', '-A'); git(m, 'commit', '-qm', 'base');
  sh(m, CLI, 'setup'); git(m, 'config', 'kempt.check', check); git(m, 'checkout', '-q', '--detach');
  for (const a of AGENTS) agent(d, a);
  return m;
}
function agent(d, a) {
  git(join(d, 'm'), 'worktree', 'add', '-q', `../${a}`, '-b', `agent-${a}`, 'main');
  writeFileSync(join(d, a, `${a}.txt`), `${a}'s work\n`); git(join(d, a), 'add', '-A'); git(join(d, a), 'commit', '-qm', `${a}'s work`);
}
// what must hold once every agent has had its plain retry
async function verdict(d, base, tag, say) {
  const m = join(d, 'm'), onMain = () => git(m, 'log', '--format=%s', 'main').split('\n');
  for (const a of AGENTS) { // the retry a real agent would make: just `kempt land` again, nothing else
    if (onMain().includes(`${a}'s work`) && git(join(d, a), 'status', '--porcelain') === '' && git(join(d, a), 'rev-parse', '--abbrev-ref', 'HEAD') === `agent-${a}`) continue;
    const r = await land(join(d, a)).done;
    if (r.code !== 0) say(`${a}'s plain retry of kempt land exited ${r.code}: ${r.out.trim().split('\n')[0]}`);
  }
  const log = onMain();
  try { git(m, 'merge-base', '--is-ancestor', base, 'main'); } catch { say('main no longer contains where it started'); }
  for (const a of AGENTS) {
    const n = log.filter(s => s === `${a}'s work`).length;
    if (n !== 1) say(`${a}'s work is on main ${n} times`);
    else if (git(m, 'show', `main:${a}.txt`) !== `${a}'s work`) say(`${a}'s file on main is damaged`);
    const br = git(join(d, a), 'rev-parse', '--abbrev-ref', 'HEAD');
    if (br !== `agent-${a}`) say(`${a}'s folder is left on ${br === 'HEAD' ? 'no branch (detached)' : br}`);
    if (git(join(d, a), 'status', '--porcelain') !== '') say(`${a}'s folder has stray changes`);
  }
  if (log.length !== 4) say(`main has ${log.length} commits, wanted 4: ${log.join(' | ')}`);
  await sleep(1500); // anything of the check alive after this was abandoned
  let left = ''; try { left = sh(d, 'pgrep', '-f', tag); } catch { /* none */ }
  if (left) { say(`a check is still running after its landing was killed`); for (const p of left.split('\n')) try { process.kill(+p, 'SIGKILL'); } catch { /* gone */ } }
  // the next agent to come along must land as usual, and leave the place tidy
  git(m, 'config', 'kempt.check', 'true'); agent(d, 'D');
  const r = await land(join(d, 'D')).done;
  if (r.code !== 0 || !onMain().includes("D's work")) say(`the next agent couldn't land: ${r.out.trim().split('\n')[0]}`);
  const gd = join(m, '.git');
  if (existsSync(join(gd, 'kempt-moving'))) say('a half-finished plan to move main is left behind');
  const q = existsSync(join(gd, 'kempt-queue')) ? readdirSync(join(gd, 'kempt-queue')) : [];
  if (q.length) say(`left in the queue: ${q.join(', ')}`);
  for (const a of AGENTS) { const f = join(gd, 'worktrees', a, 'kempt-busy'); if (existsSync(f)) say(`${a}'s interrupted-landing note is left behind: ${readFileSync(f, 'utf8').trim()}`); }
}

async function trial(i) {
  const d = join(W, `t${i}`), tag = `killtrial_${process.pid}_${i}`;
  const m = repo(d, `node -e "setTimeout(()=>{},300)" ${tag}`), base = git(m, 'rev-parse', 'main');
  const victim = AGENTS[rnd(3)], sig = rnd(2) ? 'SIGKILL' : 'SIGTERM', at = rnd(900);
  const runs = Object.fromEntries(AGENTS.map(a => [a, land(join(d, a))]));
  await sleep(at);
  const was = alive(runs[victim].pid); try { process.kill(runs[victim].pid, sig); } catch { /* it had already finished */ }
  const first = Object.fromEntries(await Promise.all(AGENTS.map(async a => [a, await runs[a].done])));
  const bad = [], say = s => bad.push(s);
  for (const a of AGENTS) if (a !== victim && first[a].code !== 0) say(`${a} (not killed) exited ${first[a].code}: ${first[a].out.trim().split('\n').slice(0, 12).join('\n          ')}`);
  await verdict(d, base, tag, say);
  if (!bad.length) rmSync(d, { recursive: true, force: true });
  return { name: `trial ${i}: ${sig} to ${victim} at ${at} ms${was ? '' : ' (already finished)'}`, was, bad };
}

// kempt killed the instant main moves: git runs this hook as the ref update commits, and the hook
// kills the kempt that asked for it. The batch has been stacked and checked, main has moved, and
// nobody has been told.
async function killedAsMainMoves() {
  const d = join(W, 'moves'), tag = `killtrial_${process.pid}_moves`;
  const m = repo(d, `node -e "setTimeout(()=>{},300)" ${tag}`), base = git(m, 'rev-parse', 'main');
  writeFileSync(join(m, '.git/hooks/reference-transaction'), `#!/bin/sh
[ "$1" = committed ] || exit 0
while read old new ref; do
  if [ "$ref" = refs/heads/main ] && [ -e "${d}/armed" ]; then rm -f "${d}/armed"; kill -9 $(ps -o ppid= -p $PPID); fi
done
exit 0
`, { mode: 0o755 });
  writeFileSync(join(d, 'armed'), '');
  const runs = Object.fromEntries(AGENTS.map(a => [a, land(join(d, a))]));
  const first = Object.fromEntries(await Promise.all(AGENTS.map(async a => [a, await runs[a].done])));
  const bad = [], say = s => bad.push(s), killed = AGENTS.filter(a => first[a].sig === 'SIGKILL');
  if (killed.length !== 1 || existsSync(join(d, 'armed'))) say(`the hook should have killed exactly one landing; it killed ${killed.length}`);
  if (git(m, 'rev-parse', 'main') === base) say('main had not moved when kempt was killed: the case did not happen');
  for (const a of AGENTS) if (!killed.includes(a) && first[a].code !== 0) say(`${a} (not killed) exited ${first[a].code}: ${first[a].out.trim().split('\n')[0]}`);
  await verdict(d, base, tag, say);
  return { name: 'killed at the instant main moves', was: true, bad };
}

// A landing in the middle of a 20-second check, killed outright and then stopped politely: the
// check must not outlive it, and the agent must be back on its branch (at once when stopped
// politely; after its next kempt command when killed outright).
async function killedMidCheck(sig) {
  const d = join(W, `check-${sig}`), tag = `killtrial_${process.pid}_check${sig}`;
  const m = repo(d, `node -e "setTimeout(()=>{},20000)" ${tag}`), base = git(m, 'rev-parse', 'main');
  const run = land(join(d, 'A')); await sleep(1500);
  let running = ''; try { running = sh(d, 'pgrep', '-f', tag); } catch { /* none */ }
  const bad = [], say = s => bad.push(s);
  if (!running) say('the check had not started when the landing was killed: the case did not happen');
  process.kill(run.pid, sig); await run.done; await sleep(2500);
  let left = ''; try { left = sh(d, 'pgrep', '-f', tag); } catch { /* none */ }
  if (left) { say(`the check is still running 2.5 s after its landing was ${sig === 'SIGKILL' ? 'killed' : 'stopped'}`); for (const p of left.split('\n')) try { process.kill(+p, 'SIGKILL'); } catch { /* gone */ } }
  if (sig === 'SIGTERM' && git(join(d, 'A'), 'rev-parse', '--abbrev-ref', 'HEAD') !== 'agent-A') say("a politely stopped landing left A's folder off its branch");
  if (git(m, 'rev-parse', 'main') !== base) say('main moved though the check never finished');
  git(m, 'config', 'kempt.check', 'true');
  await verdict(d, base, tag, say);
  return { name: `landing ${sig === 'SIGKILL' ? 'killed' : 'stopped politely'} in the middle of a long check`, was: true, bad };
}

// `kempt sync` killed at a random moment while it replays 8 commits; then the agent runs it again.
async function syncTrial(i) {
  const d = join(W, `s${i}`), m = join(d, 'm'), A = join(d, 'A'); mkdirSync(m, { recursive: true });
  git(m, 'init', '-q', '-b', 'main'); writeFileSync(join(m, 'base.txt'), 'base\n'); git(m, 'add', '-A'); git(m, 'commit', '-qm', 'base'); sh(m, CLI, 'setup');
  git(m, 'worktree', 'add', '-q', '../A', '-b', 'agent-A', 'main');
  for (let k = 1; k <= 8; k++) { writeFileSync(join(A, `a${k}.txt`), `a${k}\n`); git(A, 'add', '-A'); git(A, 'commit', '-qm', `A ${k}`); }
  writeFileSync(join(m, 'other.txt'), 'other\n'); git(m, 'add', '-A'); git(m, 'commit', '-qm', 'main moved');
  const sig = rnd(2) ? 'SIGKILL' : 'SIGTERM', at = rnd(250);
  const run = kempt(A, 'sync'); await sleep(at);
  const was = alive(run.pid); try { process.kill(run.pid, sig); } catch { /* it had already finished */ }
  await run.done;
  const bad = [], say = s => bad.push(s);
  const again = await kempt(A, 'sync').done;
  if (again.code !== 0) say(`the plain retry of kempt sync exited ${again.code}: ${again.out.trim().split('\n')[0]}`);
  const br = git(A, 'rev-parse', '--abbrev-ref', 'HEAD');
  if (br !== 'agent-A') say(`the folder is left on ${br === 'HEAD' ? 'no branch (detached)' : br}`);
  if (git(A, 'status', '--porcelain') !== '') say('the folder has stray changes');
  const gd = git(A, 'rev-parse', '--absolute-git-dir');
  if (existsSync(join(gd, 'rebase-merge')) || existsSync(join(gd, 'rebase-apply'))) say('a rebase is left half done');
  if (existsSync(join(gd, 'kempt-busy'))) say('the interrupted-sync note is left behind');
  const log = git(A, 'log', '--format=%s').split('\n').join(' | '), want = 'A 8 | A 7 | A 6 | A 5 | A 4 | A 3 | A 2 | A 1 | main moved | base';
  if (log !== want) say(`the branch's history is wrong: ${log}`);
  if (!bad.length) rmSync(d, { recursive: true, force: true });
  return { name: `sync ${i}: ${sig} at ${at} ms${was ? '' : ' (already finished)'}`, was, bad };
}

let failed = 0, hit = 0, setAside = 0, ran = 0; const kinds = {};
const only = process.env.ONLY ? Number(process.env.ONLY) : null;
function score(r) {
  ran++; hit += r.was;
  if (pausedOutside) { pausedOutside = false; setAside++; console.log(`set aside ${r.name}: something outside kempt had paused its processes`); return; }
  if (!r.bad.length) return;
  failed++; console.log(`WRONG ${r.name}`);
  for (const b of r.bad) { console.log(`        ${b}`); const k = b.replace(/\b[ABC]\b('s)?/g, 'an agent$1').replace(/exited [^]*/, 'failed').replace(/:[^]*/, ''); kinds[k] = (kinds[k] || 0) + 1; }
}
for (let i = 1; i <= Number(N); i++) {
  if (only && i !== only) { rnd(3); rnd(2); rnd(900); continue; } // keep the same draws as a full run
  score(await trial(i));
}
if (!only) { score(await killedAsMainMoves()); score(await killedMidCheck('SIGKILL')); score(await killedMidCheck('SIGTERM')); }
if (!only) for (let i = 1; i <= Number(N); i++) score(await syncTrial(i));
console.log(`${ran} interrupted (${only ? '1 landing' : `${N} landings and ${N} syncs at random moments, 3 landings at the worst ones`}; ${hit} caught kempt still running): ${ran - failed - setAside} right, ${failed} wrong${setAside ? `, ${setAside} set aside` : ''}`);
for (const [k, v] of Object.entries(kinds).sort((a, b) => b[1] - a[1])) console.log(`  ${String(v).padStart(3)}× ${k}`);
console.log('JSON', JSON.stringify({ trials: ran, killedLive: hit, wrong: failed, setAside, kinds }));
process.exit(failed ? 1 : 0);
