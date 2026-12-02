// "Passes alone, breaks together": two changes that each work, merge cleanly, and break
// when combined. The common shape: one side removes or renames a function, the other side
// adds a new use of the old name. Git can't see it; this checks for it in a second or so.
import { execFileSync } from 'node:child_process';
import { splitCode } from './merge.mjs';
import { GIT } from './git.mjs';
import * as require_fs from 'node:fs';

const CODE = /\.(m?[jt]sx?|cjs)$/;
const git = (repo, args) => { try { return execFileSync(GIT, ['-C', repo, ...args], { encoding: 'utf8', maxBuffer: 1 << 28, stdio: ['ignore', 'pipe', 'ignore'] }); } catch (e) { return e.status === 1 ? '' : null; } };

// Names a file defines, with a one-line signature for functions/methods.
function defined(text, file) {
  const out = new Map(), pieces = text != null && splitCode(text, file);
  if (!pieces) return out;
  const add = (p) => {
    const m = p.key.match(/^(?:function\*?|class|var|type|interface|enum|m):(?:get |set )?([\w$#]+)/);
    if (!m) return;
    const body = p.text ?? p.head, code = body.split('\n').find(l => l.trim() && !/^\s*(\/\/|\*|\/\*|@)/.test(l)) || '';
    const sig = (code.match(/\(([^)]*)\)/) || [])[1];
    out.set(m[1], { sig: sig === undefined ? null : sig.replace(/\s+/g, ' ').trim(), body });
  };
  for (const p of pieces) { add(p); p.kids?.forEach(add); }
  return out;
}

const changedFiles = (repo, a, b) => (git(repo, ['diff', '--name-only', a, b]) || '').split('\n').filter(f => CODE.test(f));
const addedLines = (repo, a, b) => (git(repo, ['diff', '-U0', a, b, '--', '*.ts', '*.tsx', '*.js', '*.jsx', '*.mjs', '*.cjs']) || '')
  .split('\n').filter(l => l.startsWith('+') && !l.startsWith('+++')).map(l => l.slice(1));
const word = n => new RegExp(`(?<![\\w$])${n.replace(/\$/g, '\\$')}(?![\\w$])`, 'g');
const stripStrings = l => l.replace(/\/\/.*$/, '').replace(/(['"`])(?:\\.|(?!\1).)*\1/g, '""');

// What one side removed and what it changed the shape of, between `from` and `to`.
function shapeChanges(repo, from, to) {
  const removed = new Set(), resig = new Map(), edited = new Set(), renamed = new Map();
  for (const f of changedFiles(repo, from, to)) {
    const before = defined(git(repo, ['show', `${from}:${f}`]), f), after = defined(git(repo, ['show', `${to}:${f}`]), f);
    const gone = [...before.keys()].filter(n => !after.has(n)), fresh = [...after.keys()].filter(n => !before.has(n));
    const flat = t => t.replace(/\s+/g, ''); // spacing slips don't make it a different function
    const call = n => new RegExp(`(?<![\\w$])${n.replace(/\$/g, '\\$')}(?=\\s*[(<])`, 'g'); // the name where it's defined or called
    const same = (x, y) => [word(x), call(x)].some(re => flat(before.get(x).body.replace(re, y)) === flat(after.get(y).body)); // comments may keep the old word
    for (const x of gone) for (const y of fresh) if (same(x, y)) { renamed.set(x, y); break; }
    for (const [name, { sig, body }] of before) {
      const a = after.get(name);
      if (!a) { removed.add(name); continue; }
      if (a.body !== body) edited.add(name);
      if (sig != null && a.sig != null && sig !== a.sig) resig.set(name, [sig, a.sig]);
    }
  }
  // Defined in another changed file now (a move, not a removal)? Still used anywhere in `to`? Then it's not gone.
  for (const name of removed) if (name.length < 3) removed.delete(name);
  if (removed.size) { // one search for all of them: which names still appear anywhere in `to`?
    const hits = git(repo, ['grep', '-h', '-o', '-w', '-F', ...[...removed].flatMap(n => ['-e', n]), to]) || '';
    for (const h of new Set(hits.split('\n'))) removed.delete(h.slice(h.indexOf(':') + 1));
  }
  // A changed signature only matters if that name means one thing: `render` in a React app means dozens.
  for (const name of resig.keys()) {
    const n = name.replace('$', '[$]'), sp = '[[:space:]]';
    const defs = git(repo, ['grep', '-c', '-E', `(function[*]?|class|const|let|var)${sp}+${n}([^A-Za-z0-9_$]|$)|^${sp}+((async|static|get|set)${sp}+)*${n}${sp}*[(<]`, to, '--', '*.ts', '*.tsx', '*.js', '*.jsx', '*.mjs']) || '';
    const count = defs.split('\n').reduce((a, l) => a + (Number(l.split(':').pop()) || 0), 0);
    if (count > 1) resig.delete(name);
  }
  return { removed, resig, edited, renamed };
}

const uses = (lines, name, call) => lines.some(l => { const s = stripStrings(l); return call ? new RegExp(`(^|[^\\w$])${name.replace('$', '\\$')}\\s*\\(`).test(s) : new RegExp(`(^|[^\\w$])${name.replace('$', '\\$')}([^\\w$]|$)`).test(s); });

// base: where my branch started. mine: my branch tip. main: what I'm landing onto.
// Fast path: these problems need a definition removed, renamed or re-shaped on one side. If
// neither side's diff touches a line that defines something, there is nothing to find.
const DEF = /^-\s*(export\s+)?(default\s+)?(async\s+)?(function|class|const|let|var|type|interface|enum)\b|^-\s+(static\s+|async\s+|get\s+|set\s+|private\s+|public\s+|protected\s+)*[\w$#]+\s*\(.*\)\s*(:[^=]*)?\{/m;
const touchesDefs = (repo, a, b) => DEF.test((git(repo, ['diff', '-U0', '--no-color', a, b, '--', '*.ts', '*.tsx', '*.js', '*.jsx', '*.mjs', '*.cjs']) || '').split('\n').filter(l => l.startsWith('-') && !l.startsWith('---')).join('\n'));

export function breaksTogether(repo, base, mine, main) {
  const problems = [];
  if (!touchesDefs(repo, base, mine) && !touchesDefs(repo, base, main)) return problems;
  const theirs = shapeChanges(repo, base, main), ours = shapeChanges(repo, base, mine);
  const myNew = addedLines(repo, base, mine), theirNew = addedLines(repo, base, main);
  // A function main renamed (not deleted) that I edited is fine: the merge carries my edit into the renamed function.
  for (const n of theirs.removed) if (uses(myNew, n) && !(ours.edited.has(n) && theirs.renamed.has(n))) problems.push(ours.edited.has(n)
    ? { kind: 'edited what main deleted', name: n, detail: `main deleted \`${n}\`, which your branch still has and changed; decide whether it should come back` }
    : { kind: 'uses removed name', name: n, detail: `main removed or renamed \`${n}\`, and your new code still uses it`, ...(theirs.renamed.has(n) && { fix: { from: n, to: theirs.renamed.get(n), in: 'mine' } }) });
  for (const n of ours.removed) if (uses(theirNew, n)) problems.push({ kind: 'uses removed name', name: n, detail: `you removed or renamed \`${n}\`, and new code on main still uses it`, ...(ours.renamed.has(n) && { fix: { from: n, to: ours.renamed.get(n), in: 'main' } }) });
  // Exact renames are known precisely, so they don't need the "name vanished everywhere" test:
  // look for new *calls* to the old name (this.spot(...)), which stay right even for common words.
  const named = new Set(problems.map(p => p.name));
  for (const [x, y] of theirs.renamed) if (!named.has(x) && uses(myNew, x, true)) problems.push({ kind: 'uses removed name', name: x, detail: `main renamed \`${x}\` to \`${y}\`, and your new code still calls \`${x}\``, fix: { from: x, to: y, in: 'mine', calls: true } });
  for (const [x, y] of ours.renamed) if (!named.has(x) && uses(theirNew, x, true)) problems.push({ kind: 'uses removed name', name: x, detail: `you renamed \`${x}\` to \`${y}\`, and new code on main still calls \`${x}\``, fix: { from: x, to: y, in: 'main', calls: true } });
  for (const [n, [was, now]] of theirs.resig) if (uses(myNew, n, true) && !ours.resig.has(n)) problems.push({ kind: 'changed signature', name: n, detail: `main changed \`${n}(${was})\` to \`${n}(${now})\`; check your new calls to it` });
  for (const [n, [was, now]] of ours.resig) if (uses(theirNew, n, true) && !theirs.resig.has(n)) problems.push({ kind: 'changed signature', name: n, detail: `you changed \`${n}(${was})\` to \`${n}(${now})\`; new code on main calls it` });
  return problems;
}

// Carry exact renames into the other side's new code, in the working tree (which is my
// branch rebased onto main). in 'main': lines main added since base; in 'mine': lines I added
// on top of main. Only whole-word uses on those lines change. Returns how many lines changed.
export function carryRenames(repo, base, mainTip, fixes) {
  const { readFileSync, writeFileSync } = require_fs; let changed = 0;
  for (const fx of fixes) {
    const range = fx.in === 'main' ? [base, mainTip] : [mainTip, 'HEAD'];
    let file = null; const added = new Map();
    for (const l of (git(repo, ['diff', '-U0', '--no-color', ...range]) || '').split('\n')) {
      if (l.startsWith('+++ ')) { file = l.slice(6); continue; }
      if (file && l.startsWith('+') && word(fx.from).test(l)) { (added.get(file) ?? added.set(file, new Set()).get(file)).add(l.slice(1)); word(fx.from).lastIndex = 0; }
    }
    for (const [f, lines] of added) {
      const path = `${repo}/${f}`, text = readFileSync(path, 'utf8');
      const re = fx.calls ? new RegExp(`(?<![\\w$])${fx.from.replace(/\$/g, '\\$')}(?=\\s*\\()`, 'g') : word(fx.from); // calls only, for common-word names
      const out = text.split('\n').map(l => lines.has(l) ? (changed++, l.replace(re, fx.to)) : l).join('\n');
      if (out !== text) writeFileSync(path, out);
    }
  }
  return changed;
}

