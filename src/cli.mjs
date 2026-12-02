#!/usr/bin/env node
// A layer on top of git for many agents working in one repo at once.
// Agents keep using plain git; `setup` makes git's own merges, rebases and pulls use the
// code-aware merger. The other commands answer the questions agents keep asking git.
import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync, mkdirSync, existsSync, openSync, closeSync, unlinkSync, appendFileSync, statSync, cpSync, rmSync, renameSync, readdirSync, realpathSync } from 'node:fs';
import { GIT, git, tryGit, gitAll, show, repoOf, refSha, headOf, worktrees, weftOn, memo } from './git.mjs';
import { homedir } from 'node:os';
import { dirname, join, resolve, basename } from 'node:path';
import { fileURLToPath } from 'node:url';
import { createHash } from 'node:crypto';
import { merge, splitCode, splitCss } from './merge.mjs';
import { breaksTogether, carryRenames } from './semantic.mjs';
import { planRename } from './rename.mjs';

const ME = fileURLToPath(import.meta.url);
const out = (o) => console.log(typeof o === 'string' ? o : JSON.stringify(o, null, 1));
const die = (msg, code = 1) => { console.error(msg); process.exit(code); };

const FILES = ['*.ts', '*.tsx', '*.js', '*.jsx', '*.mjs', '*.cjs', '*.md', '*.json', '*.css', '*.scss'];
const repo = () => repoOf('.') || die('not in a git repo');
const tip = (common, name) => refSha(common, name.startsWith('origin/') ? `refs/remotes/${name}` : `refs/heads/${name}`);
const mainBranch = (common = repo().common) => ['main', 'master'].find(b => tip(common, b)) || die('no main or master branch');
// What to catch up with: local main (where weft land puts work), unless the remote's main is ahead of it.
const upstream = (common = repo().common) => { const m = mainBranch(common), o = `origin/${m}`, os = tip(common, o);
  if (!os || os === tip(common, m)) return m;
  return tryGit(['merge-base', '--is-ancestor', o, m]) !== null ? m : tryGit(['merge-base', '--is-ancestor', m, o]) !== null ? o : m; };

// ---------- setup: plug the merger into git (this clone only, nothing committed) ----------
function setup() {
  const common = git(['rev-parse', '--git-common-dir']);
  git(['config', 'merge.weft.name', 'code-aware merge for parallel agents']);
  git(['config', 'merge.weft.driver', driverCmd(ME)]);
  const attr = join(common, 'info', 'attributes'); mkdirSync(dirname(attr), { recursive: true });
  const have = existsSync(attr) ? readFileSync(attr, 'utf8') : '';
  const add = FILES.filter(f => !have.includes(`${f} merge=weft`)).map(f => `${f} merge=weft\n`).join('') + (have.includes('*-lock.json merge=text') ? '' : '*-lock.json merge=text\n');
  if (add) writeFileSync(attr, have + (have && !have.endsWith('\n') ? '\n' : '') + add);
  git(['config', 'rerere.enabled', 'true']); // a conflict solved once stays solved
  out(`ready: git merge, rebase, pull and cherry-pick now merge by function for ${FILES.join(' ')} (all worktrees of this repo)`);
}

// ---------- install / off: every repo on this Mac at once, one switch ----------
// Uses git's default global attributes file, so no existing setting is touched.
const globalAttr = () => { const x = tryGit(['config', '--global', 'core.attributesFile']); return x ? x.replace(/^~/, homedir()) : join(process.env.XDG_CONFIG_HOME || join(homedir(), '.config'), 'git', 'attributes'); };
const MARK = '# weft: merge by function (remove with: weft off)';
// The live copy is frozen: editing the source folder never changes what git runs until `weft install`.
const LIVE = join(homedir(), '.local', 'share', 'weft');
// git runs the driver through sh. Git's own line merge goes first, right in the shell: when it
// works, that is weft's answer anyway, and it saves starting Node (most merges end here).
// Otherwise weft runs: exit 0 = merged, 7 = real conflict (written with markers). Anything else
// (a crash) falls back to git's own merge, so a bug can't leave a half-merged file.
const driverCmd = cli => `g="${GIT}"; [ -x "$g" ] || g=git; "$g" merge-file -q -p %A %O %B > %A.weft && mv %A.weft %A && exit 0; rm -f %A.weft; ` +
  `node "${cli}" merge-driver %O %A %B %P; s=$?; [ $s -eq 0 ] && exit 0; [ $s -eq 7 ] && exit 1; git merge-file -L ours -L base -L theirs %A %O %B`;
// The block of agent instructions weft adds to ~/.claude/CLAUDE.md (between markers, so `off` can take it out).
const AGENT_NOTE = `<!-- weft:start -->
# Git with several agents (weft)

Several agents may work in this repo at once, each in its own worktree. weft handles that; keep using plain git for everything else.
- Before starting work in a worktree, and before landing: \`weft sync\`. If it's stuck, it names the function and what each side was doing: keep both intents.
- To put finished work on main: \`weft land\` (\`--push\` to push too). Don't merge or push to main by hand. If \`land\` refuses, fix what it names, commit, and land again.
- If a hook says another agent is changing the same function, change something else if you can, keep the edit small, and land soon.
- To rename a function, method, class, type or constant: \`weft rename <old> <new>\`, not by hand. If it refuses, run the command it suggests.
- \`weft status\` shows where you are and who else is touching what.
<!-- weft:end -->`;
const claudeDir = () => join(homedir(), '.claude');
const isWeftHook = h => typeof h?.command === 'string' && /weft[\\/]src[\\/]cli\.mjs"? hook/.test(h.command);

function install(args = []) {
  rmSync(LIVE, { recursive: true, force: true }); mkdirSync(LIVE, { recursive: true });
  cpSync(dirname(ME), join(LIVE, 'src'), { recursive: true });
  const cli = join(LIVE, 'src', 'cli.mjs'), done = [];
  // 1. git: every repo merges through weft
  git(['config', '--global', 'merge.weft.name', 'code-aware merge for parallel agents']);
  git(['config', '--global', 'merge.weft.driver', driverCmd(cli)]);
  git(['config', '--global', 'rerere.enabled', 'true']);
  const f = globalAttr(); mkdirSync(dirname(f), { recursive: true });
  const block = [MARK, ...FILES.map(x => `${x} merge=weft`), '*-lock.json merge=text', '*.lock merge=text', '# weft end'].join('\n') + '\n';
  const have = existsSync(f) ? readFileSync(f, 'utf8').replace(markedBlock(), '') : ''; // always write the current list
  writeFileSync(f, have + (have && !have.endsWith('\n') ? '\n' : '') + block);
  done.push(`git merges by function for ${FILES.join(' ')}`);
  if (!args.includes('--git-only')) {
    // 2. Claude Code: the pre-edit warning hook (merged into settings, nothing else touched)
    const sp = join(claudeDir(), 'settings.json'); let st = {};
    if (existsSync(sp)) { try { st = JSON.parse(readFileSync(sp, 'utf8')); } catch { die(`can't read ${sp} as JSON; fix it or run: weft install --git-only`); } }
    const pre = ((st.hooks ??= {}).PreToolUse ??= []);
    for (const g of pre) if (Array.isArray(g.hooks)) g.hooks = g.hooks.filter(h => !isWeftHook(h));
    st.hooks.PreToolUse = pre.filter(g => !Array.isArray(g.hooks) || g.hooks.length);
    st.hooks.PreToolUse.push({ matcher: 'Edit|Write|MultiEdit', hooks: [{ type: 'command', command: `node "${cli}" hook`, timeout: 10 }] });
    mkdirSync(claudeDir(), { recursive: true }); writeFileSync(sp, JSON.stringify(st, null, 2) + '\n');
    done.push('Claude Code warns an agent before it edits a function another agent is changing');
    // 3. Claude Code: how to use weft, in the global CLAUDE.md (an older unmarked weft section is replaced)
    const mp = join(claudeDir(), 'CLAUDE.md'); let md = existsSync(mp) ? readFileSync(mp, 'utf8') : '';
    md = md.replace(/<!-- weft:start -->[\s\S]*?<!-- weft:end -->\n?/, '').replace(/^# Git with several agents \(weft\)\n[\s\S]*?(?=^# |(?![\s\S]))/m, '');
    writeFileSync(mp, md.replace(/\s*$/, '\n\n') + AGENT_NOTE + '\n');
    done.push('agents are told how to use weft (in ~/.claude/CLAUDE.md)');
  }
  out({ ok: true, on: done, running: LIVE, undo: 'weft off' });
}
const markedBlock = () => new RegExp(`${MARK.replace(/[()]/g, '\\$&')}[\\s\\S]*?# weft end\\n?`);
function off() {
  for (const k of ['merge.weft.name', 'merge.weft.driver']) tryGit(['config', '--global', '--unset', k]);
  const f = globalAttr();
  if (existsSync(f)) writeFileSync(f, readFileSync(f, 'utf8').replace(markedBlock(), ''));
  const sp = join(claudeDir(), 'settings.json');
  if (existsSync(sp)) { try { const st = JSON.parse(readFileSync(sp, 'utf8')); const pre = st.hooks?.PreToolUse;
    if (pre) { for (const g of pre) if (Array.isArray(g.hooks)) g.hooks = g.hooks.filter(h => !isWeftHook(h)); st.hooks.PreToolUse = pre.filter(g => !Array.isArray(g.hooks) || g.hooks.length); if (!st.hooks.PreToolUse.length) delete st.hooks.PreToolUse; }
    writeFileSync(sp, JSON.stringify(st, null, 2) + '\n'); } catch {} }
  const mp = join(claudeDir(), 'CLAUDE.md');
  if (existsSync(mp)) writeFileSync(mp, readFileSync(mp, 'utf8').replace(/\n*<!-- weft:start -->[\s\S]*?<!-- weft:end -->\n?/, '\n'));
  out({ ok: true, off: ['git merges like plain git again everywhere (rerere stays on; it only remembers your own fixes)', 'the Claude Code hook and the weft notes in ~/.claude/CLAUDE.md are removed'] });
}

// git calls this with: base file, ours file (write result here), theirs file, path.
function mergeDriver([O, A, B, P]) {
  const r = merge(P, readFileSync(O, 'utf8'), readFileSync(A, 'utf8'), readFileSync(B, 'utf8'));
  writeFileSync(A, r.text);
  // diary: every merge git couldn't do alone, so anything odd can be traced later (weft diary)
  try { const g = repoOf('.'); appendFileSync(join(g.common, 'weft-merges.log'), JSON.stringify({ at: new Date().toISOString(), file: P, how: r.how, conflict: r.conflict, branch: headOf(g.gitDir, g.common).branch || '' }) + '\n'); } catch {}
  process.exit(r.conflict ? 7 : 0);
}

// ---------- which functions/sections did a change touch? ----------
// Every named piece of a file (functions, methods as Class.method, CSS rules, Markdown
// sections) with its text, or null if the file can't be split.
const piecesSeen = new Map(); // agents mostly share one old version of a file: split it once
function namedPieces(file, text) {
  if (text == null || !/\.(m?[jt]sx?|cjs|md|s?css)$/.test(file)) return null;
  const k = file + '\0' + text; if (!piecesSeen.has(k)) piecesSeen.set(k, splitNamed(file, text)); return piecesSeen.get(k);
}
function splitNamed(file, text) {
  const ps = /\.md$/.test(file) ? mdHeads(text) : /\.s?css$/.test(file) ? splitCss(text) : splitCode(text, file);
  const flat = (list, pre = '') => list.flatMap(p => p.kids ? [[pre + p.key, p.head + p.tail], ...flat(p.kids, short(p.key) + '.')] : [[pre + p.key, p.text]]);
  return ps ? new Map(flat(ps).map(([k, v]) => [short(k), v])) : null;
}
function changedPieces(file, before, after) {
  if (after == null) return ['(deleted)'];
  if (before == null) return ['(new file)'];
  const bm = namedPieces(file, before), am = namedPieces(file, after);
  if (!bm || !am) return ['(whole file)'];
  const same = (x, y) => x != null && y != null && x.trimEnd() === y.trimEnd(); // blank lines at the end don't count
  return [...new Set([...bm.keys(), ...am.keys()])].filter(k => !same(bm.get(k), am.get(k)) && k !== '<end>' && !k.endsWith('.<end>'));
}
const short = k => k.replace(/^(m|var|function\*?|class|interface|type|enum|namespace|css):/, '').replace(/^(\w+\.)(m|var):/, '$1').replace(/^text:(.{0,40}).*/, '"$1…"');
const mdHeads = text => { const out = []; let cur = { key: '<top>', text: '' };
  for (const l of text.split(/(?<=\n)/)) { if (/^#{1,6} /.test(l)) { out.push(cur); cur = { key: l.trim(), text: '' }; } cur.text += l; }
  out.push(cur); return out; };

// Abandoned copies (no commit and no edit to this file in 3 days) don't count as "another agent".
const STALE_MS = 3 * 864e5;
const isStale = (w, common, file) => { // no git needed: the file's and the branch tip's modification times
  let m = 0; try { m = statSync(join(w.top, file)).mtimeMs; } catch {}
  return Date.now() - Math.max(headTime(w.gitDir, common), m) > STALE_MS;
};
// When a worktree's branch last moved, from its ref file's modification time (commits and resets touch it).
function headTime(gitDir, common) {
  try {
    const head = readFileSync(join(gitDir, 'HEAD'), 'utf8').trim(); if (!head.startsWith('ref: ')) return statSync(join(gitDir, 'HEAD')).mtimeMs;
    try { return statSync(join(common, head.slice(5))).mtimeMs; } catch { return statSync(join(gitDir, 'HEAD')).mtimeMs; }
  } catch { return Date.now(); } // unsure: treat as active
}
const blobId = buf => createHash('sha1').update(`blob ${buf.length}\0`).update(buf).digest('hex');

// What the other agents' worktrees have changed in `files` and not landed yet:
// { others: [{ top, branch, files: { file: pieces } }], abandoned }. Answers are remembered by
// (file, where that worktree left main, its copy's contents), so they survive other agents
// landing and only a copy that really changed costs anything. What's left goes to git all at
// once: the merge bases side by side, then every old version through one process.
// `only` (piece names) asks just "did they touch these?": a copy that still holds main's exact
// text of each is ruled out with a text search, no splitting needed.
async function theirWork(r, up, files, only = null) {
  const upSha = tip(r.common, up), cache = memo(r.common), res = [];
  for (const w of worktrees(r.common)) {
    if (w.top === r.top) continue;
    const head = headOf(w.gitDir, r.common), copies = [];
    for (const f of files) { let buf = null; try { buf = readFileSync(join(w.top, f)); } catch {} copies.push({ f, buf }); } // null: not there (deleted, or never had it)
    res.push({ w, head, copies, got: {} });
  }
  const heads = [...new Set(res.map(x => x.head.sha))].filter(h => !cache.get(`mb|${h}|${upSha}`));
  (await gitAll(heads.map(h => ['merge-base', h, upSha]), { cwd: r.top })).forEach((b, i) => b && cache.set(`mb|${heads[i]}|${upSha}`, b));
  const misses = [];
  for (const x of res) {
    const base = cache.get(`mb|${x.head.sha}|${upSha}`); if (!base) continue;
    for (const { f, buf } of x.copies) {
      const key = `p|${f}|${base}|${buf ? blobId(buf) : '-'}`, hit = cache.get(key);
      if (hit === undefined) misses.push({ x, f, buf, key, spec: `${base}:${f}` }); else if (hit) x.got[f] = hit;
    }
  }
  if (only?.length) {
    const ukeys = m => only.map(n => `u|${m.key}|${upSha}|${n}`);
    const open = misses.filter(m => !ukeys(m).every(k => cache.get(k)));
    const mp = open.length ? namedPieces(files[0], (await show([`${upSha}:${files[0]}`], r.top))[0]) : null; // (the hook asks about one file)
    misses.splice(0, misses.length, ...open.filter(m => {
      const text = m.buf && m.buf.toString('utf8'), ok = !!(mp && text) && only.every(n => mp.get(n) && text.includes(mp.get(n).trim()));
      if (ok) ukeys(m).forEach(k => cache.set(k, 1)); return !ok;
    }));
  }
  const before = await show(misses.map(m => m.spec), r.top);
  misses.forEach((m, i) => { const now = m.buf && m.buf.toString('utf8'), p = before[i] === now ? [] : changedPieces(m.f, before[i], now);
    if (p.length) m.x.got[m.f] = p; cache.set(m.key, p.length ? p : 0); });
  cache.save();
  const others = []; let abandoned = 0;
  for (const { w, head, got } of res) {
    const fs = Object.keys(got); if (!fs.length) continue;
    if (fs.every(f => isStale(w, r.common, f))) { abandoned++; continue; }
    others.push({ top: w.top, branch: head.branch, files: got });
  }
  return { others, abandoned };
}

async function status() {
  const r = repo(), up = upstream(r.common); // no fetch here: status should be instant (sync fetches)
  const g = a => ['-C', r.top, ...a];
  const [base, untracked, porcelain, counts] = await gitAll([g(['merge-base', 'HEAD', up]), g(['ls-files', '--others', '--exclude-standard']), g(['status', '--porcelain']), g(['rev-list', '--left-right', '--count', `${up}...HEAD`])]);
  const [behind, ahead] = (counts || '0 0').split(/\s+/).map(Number);
  const changed = {};
  if (base) {
    const files = [...new Set(((await gitAll([g(['diff', '--name-only', base])]))[0] || '').split('\n').concat((untracked || '').split('\n')).filter(Boolean))];
    const before = await show(files.map(f => `${base}:${f}`), r.top);
    files.forEach((f, i) => { let after = null; try { after = readFileSync(join(r.top, f), 'utf8'); } catch {} changed[f] = changedPieces(f, before[i], after); });
  }
  const s = {
    branch: headOf(r.gitDir, r.common).branch || '(detached)', main: up, ahead, behind,
    uncommitted: (porcelain || '').split('\n').filter(Boolean).length,
    inProgress: ['MERGE_HEAD', 'rebase-merge', 'rebase-apply', 'CHERRY_PICK_HEAD'].filter(f => existsSync(join(r.gitDir, f))),
    changed, overlaps: [],
  };
  // Other agents = other worktrees of this repo with work not yet on main.
  const mine = Object.keys(changed);
  const { others, abandoned } = mine.length ? await theirWork(r, up, mine) : { others: [], abandoned: 0 };
  if (abandoned) s.abandoned = abandoned;
  for (const o of others) for (const [f, pieces] of Object.entries(o.files)) {
    const both = changed[f].filter(p => pieces.includes(p) || p.startsWith('(') || pieces.some(q => q.startsWith('(')));
    s.overlaps.push({ file: f, worktree: o.top, branch: o.branch, sameParts: both, risk: both.length ? 'same part: check before landing' : 'same file, different parts: will merge cleanly' });
  }
  out(s);
}

// ---------- sync: bring my branch up to date with main ----------
async function sync() {
  const r = repo(), remote = /^\s*\[remote\s/m.test(readFileSync(join(r.common, 'config'), 'utf8'));
  const [, dirty] = await gitAll([remote ? ['fetch', '-q'] : ['--version'], ['status', '--porcelain', '--untracked-files=no']]); // both at once
  if (dirty === null) die('git status failed here');
  if (dirty) die('you have uncommitted changes: commit them first (weft commit -m "...")');
  const up = upstream(r.common), before = headOf(r.gitDir, r.common).sha, upSha = tip(r.common, up);
  if (before === upSha || tryGit(['merge-base', '--is-ancestor', upSha, before]) !== null) return out({ ok: true, onTopOf: up, note: 'already up to date' });
  const base = git(['merge-base', 'HEAD', up]);
  try {
    git(['rebase', '--no-autosquash', up], { env: { ...process.env, GIT_EDITOR: 'true' } });
    // Exact renames meeting the other side's new code get carried here too, not only at landing.
    const res = { ok: true, onTopOf: up, note: before === git(['rev-parse', 'HEAD']) ? 'already up to date' : `rebased onto ${up}` };
    const mainTip = git(['rev-parse', up]), problems = base === mainTip ? [] : breaksTogether('.', base, before, mainTip);
    const fixes = problems.filter(p => p.fix);
    if (fixes.length && carryRenames('.', base, mainTip, fixes.map(p => p.fix)) && tryGit(['commit', '-q', '-am', `weft: carry renames into new code (${fixes.map(p => `${p.fix.from} → ${p.fix.to}`).join(', ')})`]) !== null) res.carried = fixes.map(p => `${p.fix.from} → ${p.fix.to}`);
    const rest = problems.filter(p => !p.fix);
    if (rest.length) { res.heads_up = rest.map(p => p.detail); res.next = 'fix these before landing (weft land will refuse them otherwise)'; }
    out(res);
  } catch {
    const files = (tryGit(['diff', '--name-only', '--diff-filter=U']) || '').split('\n').filter(Boolean);
    const where = files.map(f => {
      const text = readFileSync(f, 'utf8'); const blocks = [];
      const lines = text.split('\n'); let fn = '';
      lines.forEach((l, i) => { const m = l.match(/^\s*(?:(?:async|static|private|public|protected|get|set)\s+)*(?:function\s+)?([\w$#]+)\s*\(/); if (m && !/^\s*(if|for|while|switch|catch|return)\b/.test(l)) fn = m[1]; if (l.startsWith('<<<<<<<')) blocks.push({ line: i + 1, near: fn }); });
      // the intent behind each side, so whoever resolves it knows what both were trying to do
      const subjects = range => (tryGit(['log', '--format=%s', range, '--', f]) || '').split('\n').filter(Boolean).slice(0, 5);
      return { file: f, conflicts: blocks, mainWasDoing: subjects(`${base}..${up}`), youWereDoing: subjects(`${base}..${before}`) };
    });
    out({ ok: false, stuck: where, next: 'keep both intents where you can. Edit the marked spots, then: git add <file> && git -c core.editor=true rebase --continue   (or give up: git rebase --abort)' });
    process.exit(1);
  }
}

// ---------- commit: never leave behind changes a hook made ----------
function commit(args) {
  const i = args.indexOf('-m'); if (i < 0 || !args[i + 1]) die('usage: weft commit -m "message" [files...]');
  const msg = args[i + 1], files = args.filter((_, k) => k !== i && k !== i + 1);
  if (files.length) git(['add', '--', ...files]); else git(['add', '-A']);
  const staged = git(['diff', '--cached', '--name-only']).split('\n').filter(Boolean);
  if (!staged.length) return out({ ok: true, note: 'nothing to commit' });
  try { git(['commit', '-q', '-m', msg], { stdio: ['ignore', 'pipe', 'pipe'] }); }
  catch (e) { out({ ok: false, why: 'a pre-commit check refused the commit', output: String(e.stderr || e.stdout).slice(-2000) }); process.exit(1); }
  // A hook that reformats files changes them after they were staged: the commit has the old version.
  const left = git(['diff', '--name-only']).split('\n').filter(f => f && staged.includes(f));
  if (left.length) { git(['add', '--', ...left]); git(['commit', '-q', '--amend', '--no-edit', '--no-verify']); }
  out({ ok: true, commit: git(['rev-parse', '--short', 'HEAD']), files: staged.length, ...(left.length && { fixed: `a commit hook changed ${left.join(', ')} after staging; those changes are now in the commit too` }) });
}


// ---------- hook: warn an agent *before* it edits a function another agent is changing ----------
// Claude Code PreToolUse hook for Edit/Write. Reads the tool call on stdin; if another worktree
// has unlanded changes to the same function, the agent gets a note (the edit is not blocked).
function pieceAt(file, text, needle) {
  if (!/\.(m?[jt]sx?|cjs|md|s?css)$/.test(file) || text == null) return null;
  const ps = /\.md$/.test(file) ? mdHeads(text) : /\.s?css$/.test(file) ? splitCss(text) : splitCode(text, file); if (!ps) return null;
  const at = needle ? text.indexOf(needle) : -1; if (needle && at < 0) return null;
  let pos = 0; const found = [];
  const walk = (list, pre) => { for (const p of list) {
    if (p.kids) { const s = pos; pos += p.head.length; walk(p.kids, short(p.key) + '.'); pos += p.tail.length; if (!found.length && at >= s && at < pos) found.push(pre + p.key); }
    else { const s = pos; pos += p.text.length; if (at < pos && at + needle.length > s) found.push(pre + p.key); } } }; // the edit overlaps this piece
  walk(ps, '');
  return found.map(short);
}

async function hook() {
  let input; try { input = JSON.parse(readFileSync(0, 'utf8')); } catch { return; }
  const file = input.tool_input?.file_path; if (!file) return;
  const r = repoOf(dirname(file)); if (!r || !weftOn(r.common)) return; // not a repo, or weft is off for it: say nothing
  if (!['main', 'master'].some(b => tip(r.common, b))) return; // never get in the way
  process.chdir(r.top);
  let dir = dirname(file); try { dir = realpathSync(dir); } catch {} // the same spelling of the path as r.top (/tmp vs /private/tmp)
  const rel = join(dir, basename(file)).slice(r.top.length + 1), up = upstream(r.common);
  let current = null; try { current = readFileSync(file, 'utf8'); } catch {}
  const old = input.tool_input.old_string ?? input.tool_input.edits?.[0]?.old_string;
  const mine = old ? pieceAt(rel, current, old) : null; // Write = whole file
  const { others } = await theirWork(r, up, [rel], mine);
  const notes = [];
  for (const o of others) {
    const theirs = o.files[rel], clash = mine ? mine.filter(p => theirs.includes(p)) : theirs;
    if (clash.length) notes.push(`${o.branch || o.top} (worktree ${o.top}) has unlanded changes to ${clash.slice(0, 5).join(', ')}`);
  }
  if (!notes.length) return;
  out({ hookSpecificOutput: { hookEventName: 'PreToolUse', additionalContext:
    `Heads up from weft: another agent is changing the same part of ${rel}. ${notes.join('; ')}. ` +
    `Edits to different functions merge cleanly; edits to the same lines will clash. If you can, make your change somewhere else, keep it small, and land soon (weft land).` } });
}

function diary() {
  const f = join(git(['rev-parse', '--git-common-dir']), 'weft-merges.log');
  const lines = existsSync(f) ? readFileSync(f, 'utf8').trim().split('\n').filter(Boolean).map(l => JSON.parse(l)) : [];
  const done = lines.filter(l => !l.conflict && l.how !== 'line');
  out({ merges: lines.length, solvedByAg: done.length, stuck: lines.filter(l => l.conflict).length, recent: lines.slice(-15) });
}

// ---------- checks: pass, or at least add no new errors ----------
// Many real projects already fail their own type check. Then "did this change add errors?" is
// the useful question: errors are compared by file and message (line numbers shift as code moves).
function runCheckCmd(check) {
  try { execFileSync('sh', ['-c', check], { stdio: ['ignore', 'pipe', 'pipe'], encoding: 'utf8', maxBuffer: 1 << 28, timeout: 30 * 60e3 }); return null; }
  catch (e) { return String((e.stdout || '') + (e.stderr || '')) || `exited with code ${e.status}`; }
}
const errorsOf = out => { const m = new Map();
  for (const l of out.split('\n')) { const x = l.match(/^(.+?)\(\d+,\d+\): (error \w+: .*)$/) || l.match(/^(.+?):\d+:\d+ - (error \w+: .*)$/); if (x) { const k = `${x[1]} ${x[2]}`; m.set(k, (m.get(k) || 0) + 1); } }
  return m; };
// The errors in `after` that `before` didn't have, or null when the outputs can't be compared.
function newErrors(before, after) {
  const b = errorsOf(before), a = errorsOf(after); if (!a.size || !b.size) return null;
  return [...a].filter(([k, n]) => n > (b.get(k) || 0)).map(([k]) => k);
}

// ---------- rename: a function, method, class, type or constant, everywhere, safely ----------
function rename(args) {
  const opt = k => { const i = args.indexOf(k); return i >= 0 ? args[i + 1] : undefined; };
  const [from, to] = args.filter((a, i) => !a.startsWith('--') && !['--in', '--file'].includes(args[i - 1]));
  if (!from || !to) die('usage: weft rename <old-name> <new-name> [--in Class] [--file path] [--dry-run] [--no-check]');
  process.chdir(git(['rev-parse', '--show-toplevel']));
  const paths = git(['ls-files', '*.ts', '*.tsx', '*.js', '*.jsx', '*.mjs', '*.cjs', '*.mts', '*.cts']).split('\n').filter(Boolean)
    .filter(p => !/(^|\/)(node_modules|dist|build)\//.test(p) && existsSync(p));
  const files = paths.map(p => ({ path: p, text: readFileSync(p, 'utf8') }));
  const plan = planRename(files, from, to, { cls: opt('--in'), file: opt('--file') });
  if (plan.refused) { out({ ok: false, refused: plan.refused }); return void (process.exitCode = 1); }
  const summary = { renamed: plan.what, to, changes: plan.changes, files: plan.files, ...(plan.skipped && { leftAlone: plan.skipped }) };
  if (args.includes('--dry-run')) return out({ ok: true, dryRun: true, ...summary });
  const check0 = args.includes('--no-check') ? null : tryGit(['config', 'weft.check']) || autoCheck();
  if (plan.needsCheck && !check0) { out({ ok: false, refused: `${from} has look-alikes, so weft needs a type check to sort them out, and this project has none set (git config weft.check "npx tsc --noEmit")` }); return void (process.exitCode = 1); }
  const before = new Map(files.map(f => [f.path, f.text]));
  for (const [p, t] of plan.texts) if (t !== before.get(p)) writeFileSync(p, t);
  const check = args.includes('--no-check') ? null : tryGit(['config', 'weft.check']) || autoCheck();
  if (check) {
    let baseline; // the project's errors before the rename, fetched only if the check fails
    const run = () => {
      const o = runCheckCmd(check); if (o === null) return null;
      if (baseline === undefined) { const now = new Map([...plan.texts.keys()].map(p => [p, readFileSync(p, 'utf8')]));
        for (const [p, t] of before) if (now.get(p) !== t) writeFileSync(p, t); baseline = runCheckCmd(check) || ''; for (const [p, t] of now) if (t !== before.get(p)) writeFileSync(p, t); }
      if (!baseline) return o; // it passed before, so any failure is new
      const fresh = newErrors(baseline, o); if (fresh === null) return o;
      return fresh.length ? o.split('\n').filter(l => fresh.some(k => { const x = l.match(/^(.+?)\(\d+,\d+\): (error \w+: .*)$/); return x && `${x[1]} ${x[2]}` === k; })).join('\n') : null;
    };
    let failed = run(), guided = 0;
    // Let the type checker point at what the text alone couldn't tell: an error naming the new
    // name at a spot weft changed (another object's member) is undone; an error naming the old
    // name (a use reached some other way) is renamed. Then check again.
    for (let round = 0; failed && round < 4; round++) {
      let acted = 0;
      for (const m of failed.matchAll(/^([^\s(][^(\n]*)\((\d+),(\d+)\): error TS\d+: (.*)$/gm)) {
        const [, file, ln, col, msg] = m; if (!existsSync(file)) continue;
        const text = readFileSync(file, 'utf8'), lines = text.split('\n'); if (+ln > lines.length) continue;
        const at = lines.slice(0, +ln - 1).reduce((a, l) => a + l.length + 1, 0) + (+col - 1);
        for (const [name, other] of [[to, from], [from, to]]) {
          if (text.slice(at, at + name.length) !== name || /[\w$]/.test(text[at + name.length] || '') || !msg.includes(`'${name}'`)) continue;
          writeFileSync(file, text.slice(0, at) + other + text.slice(at + name.length)); acted++; break;
        }
      }
      if (!acted) break;
      guided += acted; failed = run();
    }
    if (failed) { // all or nothing: put every file back
      for (const [p, t] of before) if (readFileSync(p, 'utf8') !== t) writeFileSync(p, t);
      out({ ok: false, why: `the checks failed after renaming, so nothing was changed`, check, output: failed.slice(-2000), plan: summary });
      return void (process.exitCode = 1);
    }
    summary.check = baseline ? `no new errors: ${check} (it already failed before)` : `passed: ${check}`; if (guided) summary.fixedWithChecks = `${guided} spots adjusted where the type checker showed weft was wrong`;
  } else summary.check = 'none run (set one: git config weft.check "npm test")';
  out({ ok: true, ...summary });
}

// ---------- land: checked, onto main, in batches ----------
const alive = pid => { try { process.kill(pid, 0); return true; } catch (e) { return e.code === 'EPERM'; } };
function lock(file, who, waitMs) {
  const until = Date.now() + waitMs;
  for (;;) {
    try { const fd = openSync(file, 'wx'); writeFileSync(fd, JSON.stringify({ pid: process.pid, who, at: new Date().toISOString() })); closeSync(fd); return true; }
    catch (e) {
      if (e.code !== 'EEXIST') throw e;
      let held; try { held = JSON.parse(readFileSync(file, 'utf8')); } catch { held = {}; }
      if (held.pid && !alive(held.pid)) { try { unlinkSync(file); } catch {} continue; } // its owner died
      if (Date.now() > until) return held;
      sleep(300);
    }
  }
}

// Landing in batches (like a merge queue, but local): every agent that runs `weft land` joins
// a queue. Whoever gets the lock lands everyone waiting at once: stack each branch on main in
// turn (code-aware merge, breaks-together check, rename carry), run the checks once, move main
// once. If the batch fails its checks, it falls back to one at a time so one bad change can't
// block the rest. Queue time stops growing with the number of agents.
const sleep = ms => Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
let QD; const qdir = () => QD ??= join(repo().common, 'weft-queue');
const qfile = b => join(qdir(), b.replace(/[^\w.-]/g, '_') + '.json');
const qread = b => { try { return JSON.parse(readFileSync(qfile(b), 'utf8')); } catch { return null; } };
const qwrite = e => { mkdirSync(qdir(), { recursive: true }); const f = qfile(e.branch), t = f + '.' + process.pid; writeFileSync(t, JSON.stringify(e)); renameSync(t, f); };
const qall = () => { try { return readdirSync(qdir()).filter(f => f.endsWith('.json')).map(f => { try { return JSON.parse(readFileSync(join(qdir(), f), 'utf8')); } catch { return null; } }).filter(Boolean); } catch { return []; } };

function land(args) {
  const r = repo(), anyway = args.includes('--anyway'), m = mainBranch(r.common), { branch, sha } = headOf(r.gitDir, r.common);
  if (!branch || branch === m) die(`land from your own branch, not ${branch || 'a detached HEAD'}`);
  if (git(['status', '--porcelain', '--untracked-files=no'])) die('you have uncommitted changes: commit them first (weft commit -m "...")');
  const lockFile = join(r.common, 'weft-land.lock');
  qwrite({ branch, head: sha, at: Date.now(), pid: process.pid, status: 'waiting', anyway });
  const until = Date.now() + 10 * 60e3;
  for (;;) { // wait for my turn, unless a leader lands (or refuses) me first
    const e = qread(branch); if (e && e.status !== 'waiting') return settle(e, m, args);
    if (lock(lockFile, branch, 0) === true) break;
    if (Date.now() > until) die('the landing queue has been busy for over 10 minutes; try again later');
    sleep(50); // a file read: checking often costs nothing, and the next leader starts sooner
  }
  try {
    const e = qread(branch); if (e && e.status !== 'waiting') return settle(e, m, args);
    // Keep landing whoever is waiting (agents who joined during the last batch too) before
    // handing the lock on: no gap between batches. Capped so a busy queue can't hold me forever.
    for (const stop = Date.now() + 60e3; Date.now() < stop;) {
      const batch = qall().filter(x => x.status === 'waiting' && alive(x.pid)).sort((x, y) => x.at - y.at);
      if (!batch.length) break;
      leadBatch(batch, m, branch);
    }
    return settle(qread(branch), m, args);
  } finally { try { unlinkSync(lockFile); } catch {} }
}

// I hold the lock: land the whole batch, working in my own (clean) worktree so the project's
// installed packages are there for the checks. My branch is restored afterwards.
function leadBatch(batch, m, myBranch) {
  const g = repo(), HEAD = () => headOf(g.gitDir, g.common).sha; // detached while stacking: HEAD holds the commit itself
  const check = tryGit(['config', 'weft.check']) || autoCheck();
  const ed = { env: { ...process.env, GIT_EDITOR: 'true' } };
  const baselines = new Map(); // main commit -> its check output ('' = passed)
  const runCheck = start => {
    if (!check) return { ok: true };
    const o = runCheckCmd(check); if (o === null) return { ok: true };
    if (!baselines.has(start)) { const here = HEAD(); git(['checkout', '-q', '--detach', start]); baselines.set(start, runCheckCmd(check) || ''); git(['checkout', '-q', '--detach', here]); }
    const fresh = baselines.get(start) && newErrors(baselines.get(start), o);
    return fresh && !fresh.length ? { ok: true, note: 'no new errors (main already fails this check)' } : { ok: false, output: o.slice(-3000) };
  };
  // stack entries on the current main; returns the ones that went on cleanly
  const stack = entries => {
    const start = tip(g.common, m), on = [];
    git(['checkout', '-q', '--detach', start]);
    for (const e of entries) {
      const save = HEAD(), [base, list] = [git(['merge-base', e.head, start]), git(['rev-list', '--reverse', '--no-merges', e.head, `^${start}`])];
      const commits = list.split('\n').filter(Boolean);
      try { if (commits.length) git(['cherry-pick', '--allow-empty', '--keep-redundant-commits', ...commits], ed); }
      catch { tryGit(['cherry-pick', '--abort']); git(['reset', '-q', '--hard', save]); qwrite({ ...e, status: 'refused', steps: [{ step: 'catch up with main', ok: false, why: 'same lines changed on both sides' }], next: 'run: weft sync   (it shows exactly where), then weft land' }); continue; }
      let problems = breaksTogether('.', base, e.head, save), carried = [];
      if (problems.length && problems.every(p => p.fix)) {
        const n = carryRenames('.', base, save, problems.map(p => p.fix));
        if (n && tryGit(['commit', '-q', '-am', `weft: carry renames into new code (${problems.map(p => `${p.fix.from} → ${p.fix.to}`).join(', ')})`]) !== null) { carried = problems.map(p => `${p.fix.from} → ${p.fix.to}`); problems = []; }
      }
      if (problems.length && !e.anyway) { git(['reset', '-q', '--hard', save]); qwrite({ ...e, status: 'refused', steps: [{ step: 'breaks-together check', ok: false, problems }], next: 'fix these (run weft sync first to get main\'s changes), commit, and land again; or `weft land --anyway` if they are false alarms' }); continue; }
      on.push({ e, carried });
    }
    return { start, on };
  };
  const moveMain = (tip, before) => {
    const where = git(['worktree', 'list', '--porcelain']).split('\n\n').find(b => b.includes(`branch refs/heads/${m}`));
    if (where) git(['-C', where.match(/^worktree (.*)$/m)[1], 'merge', '--ff-only', '-q', tip]);
    else git(['update-ref', `refs/heads/${m}`, tip, before]);
  };
  const landed = (r, size) => { const tip = HEAD(); moveMain(tip, r.start);
    for (const { e, carried } of r.on) qwrite({ ...e, status: 'landed', main: tip, batch: size, steps: [{ step: 'catch up with main', ok: true }, ...(carried.length ? [{ step: 'carry renames', ok: true, renames: carried }] : []), { step: 'breaks-together check', ok: true }, { step: check ? `checks: ${check}` : 'checks', ok: true, ...(check ? {} : { note: 'none set (git config weft.check "npm test")' }) }, { step: 'move main', ok: true, main: tip.slice(0, 8), landedTogether: size }] }); };
  try {
    const r = stack(batch);
    if (r.on.length) {
      const c = runCheck(r.start);
      if (c.ok) landed(r, r.on.length);
      else if (r.on.length === 1) qwrite({ ...r.on[0].e, status: 'refused', steps: [{ step: `checks: ${check}`, ok: false, output: c.output }], next: 'the combined code fails the checks: run weft sync, fix, commit, land again' });
      else for (const one of r.on) { // the batch failed: find the culprit by landing one at a time
        const r1 = stack([one.e]); if (!r1.on.length) continue;
        const c1 = runCheck(r1.start);
        if (c1.ok) landed(r1, 1); else qwrite({ ...one.e, status: 'refused', steps: [{ step: `checks: ${check}`, ok: false, output: c1.output }], next: 'the combined code fails the checks: run weft sync, fix, commit, land again' });
      }
    }
  } finally {
    tryGit(['cherry-pick', '--abort']); tryGit(['reset', '-q', '--hard']); git(['checkout', '-q', myBranch]);
  }
}

// Report how my entry went; if it landed, bring my branch level with main.
function settle(e, m, args) {
  const report = { branch: e.branch, onto: m, steps: e.steps || [] };
  if (e.next) report.next = e.next;
  try { unlinkSync(qfile(e.branch)); } catch {}
  if (e.status === 'landed') {
    tryGit(['reset', '-q', '--keep', m]); // my work is on main now
    if (args.includes('--push')) { try { git(['push', '-q', 'origin', m]); report.steps.push({ step: 'push', ok: true }); } catch (err) { report.steps.push({ step: 'push', ok: false, output: String(err.stderr).slice(-1000) }); } }
    return finish(report, 0);
  }
  return finish(report, 1);
}
// No check set? Use the project's own quick check if package.json has one (not the full test suite).
function autoCheck() {
  try { const sc = JSON.parse(readFileSync('package.json', 'utf8')).scripts || {};
    const k = ['check', 'typecheck', 'type-check', 'lint'].find(k => sc[k]);
    return k ? `npm run -s ${k}` : null; } catch { return null; }
}
const finish = (report, code) => { report.ok = code === 0; out(report); process.exitCode = code; };

const [cmd, ...rest] = process.argv.slice(2);
const cmds = { install: () => install(rest), off, notes: () => console.log(AGENT_NOTE.replace(/<!-- weft:(start|end) -->\n?/g, '').trim()), diary, setup, status: () => status(), sync: () => sync(), commit: () => commit(rest), land: () => land(rest), rename: () => rename(rest), hook: () => hook().catch(() => {}) /* a broken hook must never block an edit */, 'merge-driver': () => mergeDriver(rest) };
if (!cmds[cmd]) {
  out(`usage: weft <command>
  install   turn on for every git repo on this Mac, plus Claude Code's warning hook and agent
            notes (--git-only for just git). Undo: weft off
  off       back to plain git everywhere (and removes the Claude Code hook and notes)
  notes     print the agent instructions, to paste into AGENTS.md for other agents
  diary     every merge weft made in this repo, and how it went
  setup     turn on for this repo only
  status    where am I, and which other agents are editing the same functions
  sync      catch up with main; if stuck, says exactly which functions clash
  commit    weft commit -m "msg" [files]  (also catches changes made by commit hooks)
  land      put my branch on main: one agent at a time, checked for 'breaks together' and by
            the project's checks (git config weft.check "npm test"); --push to push main after
  rename    weft rename <old> <new>: rename a function, method, class, type or constant everywhere it's
            used (only real code: not strings, comments or same-named fields of other objects);
            runs the checks and undoes everything if they fail. --dry-run to preview
  hook      (for Claude Code) warn an agent before it edits a function another agent is changing`);
  process.exit(cmd ? 1 : 0);
}
cmds[cmd]();
