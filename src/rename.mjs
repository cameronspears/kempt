// weft rename: rename a function, method, class, type or constant everywhere it's used, and
// nothing else. Agents otherwise rename by hand, one call site at a time, which is the slowest
// thing they do. Safety rules:
//  - only real code changes (never strings, comments or JSX text), found by the same scanner the
//    merger uses;
//  - work out what the name is (a method of one class, or a top-level binding) and touch only
//    uses of that: `x.old` for a member, plain `old` (and its imports) for a top-level binding;
//  - when it can't be sure (the name is a method on two classes, say), refuse and say why;
//  - the caller runs the project's checks afterwards and undoes everything if they fail.
import { lineDepths, splitCode } from './merge.mjs';
// tsconfig "paths" (e.g. "@/*": ["./*"]): imports like '@/utils/x' point into the project too.
// tsconfig allows comments and trailing commas, so strip those (outside strings) before parsing.
import { readFileSync, existsSync } from 'node:fs';
function readJsonc(path) {
  let t; try { t = readFileSync(path, 'utf8'); } catch { return null; }
  let out = '', i = 0, str = false;
  while (i < t.length) {
    const c = t[i];
    if (str) { out += c; if (c === '\\') { out += t[i + 1] ?? ''; i += 2; continue; } if (c === '"') str = false; i++; continue; }
    if (c === '"') { str = true; out += c; i++; continue; }
    if (c === '/' && t[i + 1] === '/') { while (i < t.length && t[i] !== '\n') i++; continue; }
    if (c === '/' && t[i + 1] === '*') { const e = t.indexOf('*/', i + 2); i = e < 0 ? t.length : e + 2; continue; }
    out += c; i++;
  }
  try { return JSON.parse(out.replace(/,(\s*[}\]])/g, '$1')); } catch { return null; }
}
function aliases() {
  const j = readJsonc('tsconfig.json'), o = j?.compilerOptions || {}, base = (o.baseUrl || '.').replace(/^\.\/?/, '').replace(/\/$/, '');
  return Object.entries(o.paths || {}).map(([k, v]) => ({ prefix: k.replace(/\*$/, ''), wild: k.endsWith('*'), to: (v || []).map(x => [base, x.replace(/^\.\//, '')].filter(Boolean).join('/').replace(/\*$/, '')) }));
}


const NAME = /^[A-Za-z_$][\w$]*$/;
const around = (t, a, b) => { // nearest non-space characters before and after [a, b)
  let p = a - 1; while (p >= 0 && /\s/.test(t[p])) p--;
  let q = b; while (q < t.length && /\s/.test(t[q])) q++;
  return { before: t[p] || '', after: t[q] || '', after2: t[q + 1] || '', at: q };
};

// Where each top-level piece and class member starts and ends (offsets into the text).
function layout(text, file) {
  const ps = splitCode(text, file); if (!ps) return null;
  const top = [], members = []; let pos = 0;
  for (const p of ps) {
    if (p.kids) {
      const s = pos; pos += p.head.length;
      for (const k of p.kids) { members.push({ key: k.key, cls: p.key.replace(/^class:/, ''), start: pos, end: pos + k.text.length }); pos += k.text.length; }
      pos += p.tail.length; top.push({ key: p.key, start: s, end: pos });
    } else { top.push({ key: p.key, start: pos, end: pos + p.text.length }); pos += p.text.length; }
  }
  return { top, members };
}

// The innermost bracket that encloses position i: '{' means an object (or destructuring),
// where `{ old }` is shorthand for `{ old: old }`; '(' or '[' means a call or a list.
const opener = (t, i) => {
  let depth = 0;
  for (let k = i - 1, stop = Math.max(0, i - 4000); k >= stop; k--) {
    const c = t[k];
    if (c === ')' || c === ']' || c === '}') depth++;
    else if (c === '(' || c === '[' || c === '{') { if (depth === 0) return c === '{' && t[k - 1] === '$' ? '${' : c === '{' && /\b(import|export)\s+(type\s+)?([\w$]+\s*,\s*)?$/.test(t.slice(Math.max(0, k - 60), k)) ? 'import{' : c; depth--; }
  }
  return '';
};

export function planRename(files, from, to, opts = {}) {
  if (!NAME.test(from) || !NAME.test(to)) return { refused: 'both names must be plain identifiers' };
  if (from === to) return { refused: 'the names are the same' };
  const found = []; // every code use of `from`, with what it looks like
  const memberDefs = [], topDefs = [], fieldLike = [], clashes = [];
  for (const f of files) {
    const L = layout(f.text, f.path);
    if (!L) { if (f.text.includes(from)) return { refused: `can't read ${f.path} safely` }; continue; }
    for (const m of L.members) {
      const name = (m.key.match(/^m:(?:get |set )?([\w$#]+)/) || [])[1];
      if (name === from) memberDefs.push({ file: f.path, cls: m.cls, start: m.start, end: m.end, isMethod: /^\s*(?:(?:public|private|protected|static|readonly|async|override|get|set)\s+)*[\w$]+\s*[(<]/m.test(f.text.slice(m.start, m.end).split('\n').find(l => l.trim() && !/^\s*(\/\/|\*|\/\*|@)/.test(l)) || '') });
      if (name === to) clashes.push(`${m.cls}.${to} already exists (${f.path})`);
    }
    for (const t of L.top) {
      const name = (t.key.match(/^(?:function\*?|class|var|type|interface|enum|namespace):([\w$]+)$/) || [])[1];
      if (name === from) topDefs.push({ file: f.path, kind: t.key.split(':')[0], exported: /^\s*(\/\/.*\n|\s)*export\b/.test(f.text.slice(t.start, t.end).replace(/^(\s*\/\/.*\n|\s*\/\*[\s\S]*?\*\/\s*)*/, '')) });
      if (name === to) clashes.push(`${to} already exists in ${f.path}`);
    }
    lineDepths(f.text, /\.[jt]sx$/.test(f.path), (a, b, jsxSlot) => {
      if (f.text.slice(a, b) !== from) return;
      const c = around(f.text, a, b);
      const use = { file: f.path, a, b, jsxSlot, member: c.before === '.' && f.text[a - 2] !== '.', call: c.after === '(' || (c.after === '<' && /^<[\w$.,\s[\]|]*>\s*\(/.test(f.text.slice(c.at, c.at + 60))),
        key: (c.after === ':' || (c.after === '?' && c.after2 === ':')) && /[{,;(\n]/.test(c.before) };
      found.push(use);
      if (use.key) fieldLike.push(use);
    });
  }
  if (clashes.length) return { refused: `can't rename to ${to}: ${clashes[0]}` };

  const edits = [], skipped = [];
  let what, needsCheck = false;
  if (memberDefs.length) {
    const classes = [...new Set(memberDefs.map(d => d.cls))];
    const ask = `weft rename ${from} ${to} --in ${classes[0]}`;
    let guess = false; // true: rename every plausible use and let the type checker sort out the rest
    if (opts.cls && !classes.includes(opts.cls)) return { refused: `no class ${opts.cls} has a member ${from} (found: ${classes.join(', ')})` };
    if (classes.length > 1 && !opts.cls) {
      const methods = memberDefs.filter(d => d.isMethod).map(d => d.cls);
      if (methods.length > 1) return { refused: `${from} is a method on more than one class (${[...new Set(methods)].join(', ')}). Say which one, e.g.: ${ask}  (needs a type check, which sorts out whose calls are whose)` };
    }
    const target = (opts.cls && memberDefs.find(d => d.cls === opts.cls && d.isMethod)) || (opts.cls && memberDefs.find(d => d.cls === opts.cls)) || memberDefs.find(d => d.isMethod) || memberDefs[0];
    const others = memberDefs.filter(d => d !== target).length + fieldLike.filter(u => !(u.file === target.file && u.a >= target.start && u.a < target.end)).length;
    what = `${target.cls}.${from} (${target.isMethod ? 'method' : 'field'})`;
    if (others && !target.isMethod && !opts.cls) return { refused: `${from} is a field of ${target.cls}, and other objects also have a ${from}. Say which, e.g.: weft rename ${from} ${to} --in ${target.cls}  (needs a type check, which sorts out whose uses are whose)` };
    if (others && opts.cls) guess = true;
    for (const u of found) {
      const inDef = u.file === target.file && u.a >= target.start && u.a < target.end;
      if (inDef && !u.member) { // the definition itself: the first bare use inside the member
        if (!edits.some(e => e.file === u.file && e.a >= target.start && e.a < target.end && !e.member)) edits.push(u);
        continue;
      }
      if (!u.member) continue;                       // a plain `spot` is some other thing
      const otherDef = memberDefs.some(d => d !== target && u.file === d.file && u.a >= d.start && u.a < d.end && !u.member);
      if (otherDef) continue;
      if (others && !u.call && !guess) { skipped.push(u); continue; } // `x.spot` could be another object's field: only calls are safe
      edits.push(u);
    }
    if (guess) needsCheck = true;
  } else if (topDefs.length === 1 || (opts.file && topDefs.some(d => d.file === opts.file))) {
    const d = topDefs.length === 1 ? topDefs[0] : topDefs.find(x => x.file === opts.file);
    what = `${from} (${d.kind === 'var' ? 'constant' : d.kind} in ${d.file})`;
    // Follow the name through the import graph: files importing it from a module that has it,
    // re-exports (index files), `export *`, and whole-module imports (import * as m / await import()).
    const paths = new Set(files.map(f => f.path)), esc = from.replace(/\$/g, '\\$');
    const alias = aliases();
    const resolve = (f, spec) => {
      if (!spec.startsWith('.')) { // a tsconfig path alias, like '@/utils/x'?
        for (const a of alias) if (a.wild ? spec.startsWith(a.prefix) : spec === a.prefix) for (const to of a.to) { const hit = resolve('_', './' + to + (a.wild ? spec.slice(a.prefix.length) : '')); if (hit) return hit; }
        return null;
      }
      const parts = [...f.split('/').slice(0, -1), ...spec.split('/')], out2 = [];
      for (const x of parts) { if (x === '..') out2.pop(); else if (x !== '.' && x !== '') out2.push(x); }
      const base = out2.join('/'), stem = base.replace(/\.[mc]?jsx?$/, '');
      return [base, ...['.ts', '.tsx', '.js', '.jsx', '.mjs', '.cjs', '.mts'].flatMap(e => [stem + e, `${base}/index${e}`])].find(c => paths.has(c)) || null;
    };
    const has = new Set([d.file]), importers = new Set([d.file]), spaces = new Map(); // file -> namespace aliases
    if (d.exported) for (let grew = true; grew;) {
      grew = false;
      for (const f of files) {
        for (const m of f.text.matchAll(/\b(import|export)\s+(type\s+)?([^;]*?)\s+from\s*['"]([^'"]+)['"]/g)) {
          const target = resolve(f.path, m[4]); if (!target || !has.has(target)) continue;
          const named = new RegExp(`\\{[^}]*(?<![\\w$])${esc}(?![\\w$])[^}]*\\}`).test(m[3]);
          const ns = m[3].match(/\*\s*as\s+([\w$]+)/);
          if (named && !importers.has(f.path)) { importers.add(f.path); grew = true; }
          if (m[1] === 'export' && (named || /^\*$/.test(m[3].trim())) && !has.has(f.path)) { has.add(f.path); grew = true; }
          if (ns) { const set = spaces.get(f.path) || new Set(); if (!set.has(ns[1])) { set.add(ns[1]); spaces.set(f.path, set); grew = true; } }
        }
        for (const m of f.text.matchAll(/(?:const|let|var)\s+([\w$]+)\s*=\s*(?:await\s+)?import\(\s*['"]([^'"]+)['"]\s*\)/g)) {
          const target = resolve(f.path, m[2]); if (!target || !has.has(target)) continue;
          const set = spaces.get(f.path) || new Set(); if (!set.has(m[1])) { set.add(m[1]); spaces.set(f.path, set); grew = true; }
        }
      }
    }
    for (const u of found) {
      if (u.key) continue;
      if (!u.member) { if (importers.has(u.file)) edits.push(u); continue; }
      const t = files.find(f => f.path === u.file).text; let p = u.a - 1; while (p >= 0 && /\s/.test(t[p])) p--; p--; while (p >= 0 && /\s/.test(t[p])) p--;
      let q = p; while (q >= 0 && /[\w$]/.test(t[q])) q--;
      if (spaces.get(u.file)?.has(t.slice(q + 1, p + 1))) edits.push(u); // ns.old, where ns is the module
    }
  } else if (topDefs.length > 1) {
    return { refused: `${from} is defined in more than one file (${topDefs.map(d => d.file).join(', ')}). Say which, e.g.: weft rename ${from} ${to} --file ${topDefs[0].file}` };
  } else return { refused: `couldn't find where ${from} is defined` };

  // apply, from the end of each file backwards; `{ old }` shorthand keeps its key: `{ old: new }`
  const out = new Map(files.map(f => [f.path, f.text])), byFile = {};
  for (const e of [...edits].sort((x, y) => (x.file < y.file ? -1 : x.file > y.file ? 1 : y.a - x.a))) {
    const t = out.get(e.file), c = around(t, e.a, e.b), line = t.slice(t.lastIndexOf('\n', e.a) + 1, t.indexOf('\n', e.b) === -1 ? t.length : t.indexOf('\n', e.b));
    const shorthand = !e.member && !e.jsxSlot && /[{,]/.test(c.before) && /[},]/.test(c.after) && opener(t, e.a) === '{'; // import/export lists ('import{') name the thing itself
    out.set(e.file, t.slice(0, e.a) + (shorthand ? `${from}: ${to}` : to) + t.slice(e.b));
    byFile[e.file] = (byFile[e.file] || 0) + 1;
  }
  return { what, needsCheck, changes: edits.length, files: byFile, skipped: skipped.length ? `${skipped.length} uses of .${from} without a call were left alone: they may belong to other objects` : undefined, texts: out };
}
