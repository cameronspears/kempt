// Code-aware three-way merge.
// Git merges line by line, so two agents touching neighbouring lines, or adding
// things at the same spot, "conflict" even when their work is independent.
// Here a file is split into named pieces (functions, methods, types, sections).
// Pieces merge by name; only two edits to the *same* piece fall back to git's line merge.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, writeFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { diff3, combineSeparate, combineRenames } from './diff3.mjs';
import { join } from 'node:path';
import { GIT } from './git.mjs';

let tmp; // made on first use: most runs never need it

// Plain git line merge. Returns { text, conflict }.
export function lineMerge(ours, base, theirs, style = []) {
  if (!tmp) { tmp = mkdtempSync(join(tmpdir(), 'merge-')); process.on('exit', () => rmSync(tmp, { recursive: true, force: true })); }
  const p = ['o', 'b', 't'].map((n, i) => { const f = join(tmp, n); writeFileSync(f, [ours, base, theirs][i]); return f; });
  try { return { text: execFileSync(GIT, ['merge-file', '-p', ...style, ...p], { encoding: 'utf8', maxBuffer: 1 << 28 }), conflict: false }; }
  catch (e) { if (e.status > 0 && e.status < 128) return { text: e.stdout, conflict: true }; throw e; }
}

// ---------- splitting files into named pieces ----------
// A piece: { key, text } or, for a class, { key, head, kids, tail } (kids are pieces).

// For JS/TS: a small scanner (no dependencies). It tracks brackets, strings, template
// literals, comments and regexes, and notes the bracket depth at the start of every line.
// A piece starts on a line at the right depth and indent that begins real code; comment
// and decorator lines just above it travel with it.
// onIdent(start, end), if given, is called for every identifier in code (not in strings,
// comments or JSX text), which is what a safe rename needs.
// Character classes by code (ASCII only, like the regexes \w and [A-Za-z_$]): 1 = part of a name, 2 = can start one.
const CH = new Uint8Array(128);
for (let c = 0; c < 128; c++) { const s = String.fromCharCode(c); CH[c] = (/[\w$]/.test(s) ? 1 : 0) | (/[A-Za-z_$]/.test(s) ? 2 : 0); }
const REGEX_AFTER = '(,=:[!&|?{};+-*%<>~^'; // a '/' after one of these starts a regex, not a division
const isWord = c => c < 128 && (CH[c] & 1) === 1, isStart = c => c < 128 && (CH[c] & 2) === 2;
// Split into lines, each keeping its '\n' (same as text.split(/(?<=\n)/), several times faster).
export const splitLines = text => { const out = []; let s = 0;
  for (let e = text.indexOf('\n'); e >= 0; e = text.indexOf('\n', s)) { out.push(text.slice(s, e + 1)); s = e + 1; }
  if (s < text.length || !out.length) out.push(text.slice(s)); return out; };

export function lineDepths(text, jsx = false, onIdent = null) {
  const out = [{ depth: 0, inside: false }]; let depth = 0, i = 0, prev = '';
  const stack = []; // template literal nesting: depth at which each ${ opened
  const n = text.length;
  const skipString = q => { const qc = q.charCodeAt(0); i++; while (i < n) { const d = text.charCodeAt(i); if (d === qc) break; if (d === 92) i++; else if (d === 10) { i--; break; } i++; } }; // unterminated: let the main loop see the newline
  const skipTemplate = () => { // returns true if we stopped at ${
    i++; while (i < n) { const c = text[i];
      if (c === '\\') { i += 2; continue; }
      if (c === '`') return false;
      if (c === '$' && text[i + 1] === '{') { i++; return true; }
      if (c === '\n') out.push({ depth, inside: true });
      i++; } return false; };
  // React (JSX): inside <tags>text</tags> an apostrophe is just a letter, and {...} is code again.
  const nl = () => out.push({ depth, inside: true });
  const ident = (jsxSlot = false) => { // at the first letter of a name: report it, leave i on its last letter
    let j = i + 1; while (j < n && isWord(text.charCodeAt(j))) j++;
    if (onIdent) onIdent(i, j, jsxSlot); i = j - 1; }; // jsxSlot: directly inside a JSX {…} value, where {x} is not an object
  const startsName = () => isStart(text.charCodeAt(i)) && !isWord(text.charCodeAt(i - 1));
  const skipExpr = () => { // at '{': skip to its matching '}'
    let d = 0;
    for (; i < n; i++) { const c = text[i];
      if (c === '\n') nl();
      else if (c === '"' || c === "'") skipString(c);
      else if (c === '`') { while (++i < n && text[i] !== '`') { if (text[i] === '\\') i++; else if (text[i] === '\n') nl(); } }
      else if (c === '/' && text[i + 1] === '/') { while (i < n && text[i + 1] !== '\n') i++; }
      else if (c === '/' && text[i + 1] === '*') { i += 2; while (i < n && !(text[i] === '*' && text[i + 1] === '/')) { if (text[i] === '\n') nl(); i++; } i++; }
      else if (c === '<' && jsxStart()) skipJsx();
      else if (startsName()) ident(d === 1);
      else if (c === '{') d++;
      else if (c === '}' && --d === 0) return;
    } };
  const tag = () => { // at '<' of an opening tag; returns true if self-closing (<br/>)
    if (/[A-Za-z_$]/.test(text[i + 1] || '')) { i++; ident(); while (text[i + 1] === '.' && /[A-Za-z_$]/.test(text[i + 2] || '')) { i += 2; ident(); } } // the tag's name (a component)
    for (i++; i < n; i++) { const c = text[i];
      if (c === '\n') nl();
      else if (c === '/' && text[i + 1] === '/') { while (i < n && text[i + 1] !== '\n') i++; }
      else if (c === '/' && text[i + 1] === '*') { i += 2; while (i < n && !(text[i] === '*' && text[i + 1] === '/')) { if (text[i] === '\n') nl(); i++; } i++; }
      else if (c === '"' || c === "'") { const q = c; while (++i < n && text[i] !== q) if (text[i] === '\n') nl(); }
      else if (c === '{') skipExpr();
      else if (c === '/' && text[i + 1] === '>') { i++; return true; }
      else if (c === '>') return false;
    } return true; };
  const skipJsx = () => {
    if (tag()) return;
    for (let nest = 1, k = i + 1; k < n; k++) { i = k; const c = text[i];
      if (c === '\n') nl();
      else if (c === '{') { skipExpr(); k = i; }
      else if (c === '<' && text[i + 1] === '/') { i += 2; if (startsName()) ident(); while (i < n && text[i] !== '>') i++; k = i; if (--nest === 0) return; }
      else if (c === '<' && /[A-Za-z>]/.test(text[i + 1])) { if (!tag()) nest++; k = i; }
    } };
  const jsxStart = () => jsx && /[A-Za-z>]/.test(text[i + 1] || '') && !/^<[\w$.]+\s*(,|extends\b)/.test(text.slice(i, i + 40)) &&
    (!prev || /[(,=:[!&|?{};>]/.test(prev) || /\b(return|default|yield|await)$/.test(text.slice(Math.max(0, i - 8), i).trimEnd()));
  for (; i < n; i++) {
    const cc = text.charCodeAt(i);
    if (cc === 10) { out.push({ depth, inside: false }); continue; }
    if (cc === 32 || cc === 9 || cc === 13) continue;
    if (isStart(cc) && !isWord(text.charCodeAt(i - 1))) { ident(); prev = 'x'; continue; } // most of a file: names
    const c = text[i];
    if (c === '<' && jsxStart()) { skipJsx(); prev = 'x'; continue; }
    if (c === '/' && text[i + 1] === '/') { const e = text.indexOf('\n', i); i = e < 0 ? n : e - 1; continue; }
    if (c === '/' && text[i + 1] === '*') { const e = text.indexOf('*/', i + 2), end = e < 0 ? n : e;
      for (let k = text.indexOf('\n', i + 2); k >= 0 && k < end; k = text.indexOf('\n', k + 1)) out.push({ depth, inside: true });
      i = end + 1; continue; }
    if (c === '"' || c === "'") { skipString(c); prev = 'x'; continue; }
    if (c === '`') { if (skipTemplate()) { stack.push(depth); depth++; } prev = 'x'; continue; }
    if (c === '/' && (!prev || REGEX_AFTER.includes(prev) || (prev === 'x' && /\b(return|typeof|case|do|else|in|of|void|yield|await)$/.test(text.slice(Math.max(0, i - 7), i).trimEnd())))) {
      i++; let cls = false; while (i < n && text[i] !== '\n') { const d = text[i]; if (d === '\\') i++; else if (d === '[') cls = true; else if (d === ']') cls = false; else if (d === '/' && !cls) break; i++; }
      if (text[i] === '\n') i--; // not a regex after all: let the main loop see the newline
      prev = 'x'; continue;
    }
    if (c === '{' || c === '(' || c === '[') depth++;
    else if (c === '}' || c === ')' || c === ']') {
      depth--;
      if (c === '}' && stack.length && stack[stack.length - 1] === depth) { stack.pop(); if (skipTemplate()) { stack.push(depth); depth++; } }
    }
    // `x!` (TypeScript's non-null mark) ends an expression, unlike a leading `!`
    prev = isWord(c.charCodeAt(0)) || (c === '!' && /[x)\]]/.test(prev)) ? 'x' : c;
  }
  return out;
}

const TOP_NAME = [
  [/^(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?(?:async\s+)?(function\*?|class|interface|type|enum|namespace)\s+([\w$]+)/, m => `${m[1]}:${m[2]}`],
  [/^(?:export\s+)?(?:declare\s+)?(?:const|let|var)\s+([\w$]+|\{[^}]*\}|\[[^\]]*\])/, m => `var:${m[1]}`],
  [/^import\b[\s\S]*?from\s*(['"][^'"]+['"])|^import\s*(['"][^'"]+['"])/, m => `import:${m[1] || m[2]}`],
  [/^export\s*(?:type\s*)?\{[\s\S]*?\}\s*from\s*(['"][^'"]+['"])/, m => `export:${m[1]}`],
];
const MEMBER_NAME = /^(?:@[\w.]+(?:\([^)]*\))?\s+)*(?:(?:public|private|protected|static|readonly|async|override|declare|abstract|accessor)\s+)*(get\s+|set\s+)?\*?\s*(#?[\w$]+|\[[^\]]+\]|'[^']*'|"[^"]*")/;
const isCodeStart = l => l.trim() && !/^\s*(\/\/|\/\*|\*|\}|\)|\]|\.|\?|:|&&|\|\||\+|,)/.test(l);
const isLead = l => /^\s*(\/\/|\/\*|\*|@)/.test(l) || !l.trim();

function cut(lines, depths, from, to, depth, indent, keyOf) {
  // Find piece start lines within [from, to), then pull leading comments/blank lines along.
  const starts = [];
  for (let i = from; i < to; i++) {
    const d = depths[i], l = lines[i];
    if (d.inside || d.depth !== depth || !isCodeStart(l) || l.length - l.trimStart().length !== indent) continue;
    let s = i; while (s > from && (starts.length ? s - 1 > starts[starts.length - 1] : true) && isLead(lines[s - 1]) && !depths[s - 1].inside) s--;
    // a blank line separates: keep only the comment block directly above
    while (s < i && !lines[s].trim()) s++;
    starts.push(s);
  }
  if (!starts.length || starts[0] !== from) starts.unshift(from);
  const seen = new Map(), out = [];
  starts.forEach((s, k) => {
    const e = k + 1 < starts.length ? starts[k + 1] : to;
    const text = lines.slice(s, e).join('');
    const firstCode = lines.slice(s, e).find(isCodeStart)?.trim() ?? '';
    let key = (k === 0 && !isCodeStart(lines[s]) && s === from && !firstCode) ? '<lead>' : keyOf(firstCode) ?? `text:${firstCode.replace(/\s+/g, ' ')}` /* first line: survives edits to the body */;
    const c = seen.get(key) || 0; seen.set(key, c + 1); if (c) key += `#${c}`;
    out.push({ key, s, e, text, firstCode });
  });
  return out;
}

export function splitCode(text, file = '') {
  const lines = splitLines(text), depths = lineDepths(text, /\.[jt]sx$/.test(file));
  if (depths[depths.length - 1].depth !== 0 && text.endsWith('\n')) return null; // unbalanced: don't be clever
  const topKey = l => { for (const [re, f] of TOP_NAME) { const m = l.match(re); if (m) return f(m); } return null; };
  return cut(lines, depths, 0, lines.length, 0, 0, topKey).map(p => {
    if (!/^(?:export\s+)?(?:default\s+)?(?:abstract\s+)?class\b/.test(p.firstCode)) return { key: p.key, text: p.text };
    // Class: head line(s) up to the line that opens the body, members, closing line(s).
    let open = p.s; while (open < p.e && depths[open + 1]?.depth !== 1) open++;
    let close = p.e - 1; while (close > open && !/^\}/.test(lines[close])) close--;
    if (close <= open + 1) return { key: p.key, text: p.text };
    const body = lines.slice(open + 1, close), first = body.find(isCodeStart);
    if (!first) return { key: p.key, text: p.text };
    const indent = first.length - first.trimStart().length;
    const memberKey = l => { const m = l.match(MEMBER_NAME); return m ? `m:${m[1] ? m[1].trim() + ' ' : ''}${m[2]}` : null; };
    const kids = cut(lines, depths, open + 1, close, 1, indent, memberKey).map(k => ({ key: k.key, text: k.text }));
    return { key: p.key, head: lines.slice(p.s, open + 1).join(''), kids, tail: lines.slice(close, p.e).join('') };
  });
}

// Markdown: one piece per heading section; text before the first heading is its own piece.
function splitMarkdown(text) {
  const out = [], seen = new Map(); let cur = { key: '<top>', text: '' }, fence = false;
  for (const line of text.split(/(?<=\n)/)) {
    if (/^(```|~~~)/.test(line)) fence = !fence;
    if (!fence && /^#{1,6} /.test(line)) {
      out.push(cur);
      let key = line.trim(); const k = seen.get(key) || 0; seen.set(key, k + 1); if (k) key += `#${k}`;
      cur = { key, text: '' };
    }
    cur.text += line;
  }
  out.push(cur);
  return out;
}

// CSS: one piece per rule (keyed by its selector or @-rule); blocks that hold rules
// (@media, @supports, native nesting) are split again inside. Comments travel with the
// rule below them. Returns null if braces don't balance.
export function splitCss(text) {
  const out = [], seen = new Map(), n = text.length; let depth = 0, start = 0, open = -1;
  const piece = (s, e, o) => {
    const t = text.slice(s, e), head = (o >= 0 ? text.slice(s, o) : t).replace(/\/\*[\s\S]*?\*\//g, '').replace(/\s+/g, ' ').trim();
    let key = head ? `css:${head.replace(/;$/, '')}` : '<end>';
    const k = seen.get(key) || 0; seen.set(key, k + 1); if (k) key += `#${k}`;
    const close = t.lastIndexOf('}'), inner = o >= 0 ? text.slice(o + 1, s + close) : '';
    if (o >= 0 && inner.includes('{')) { const kids = splitCss(inner); if (kids) return { key, head: text.slice(s, o + 1), kids, tail: t.slice(close) }; }
    return { key, text: t };
  };
  for (let i = 0; i < n; i++) {
    const c = text[i];
    if (c === '/' && text[i + 1] === '*') { const e = text.indexOf('*/', i + 2); i = e < 0 ? n : e + 1; continue; }
    if (c === '"' || c === "'") { i++; while (i < n && text[i] !== c && text[i] !== '\n') { if (text[i] === '\\') i++; i++; } continue; }
    if (c === '{') { if (depth++ === 0) open = i; }
    else if (c === '}') { if (--depth < 0) return null; if (depth === 0) { let e = i + 1; while (e < n && text[e] !== '\n' && /\s/.test(text[e])) e++; if (text[e] === '\n') e++; out.push(piece(start, e, open)); start = e; open = -1; i = e - 1; } }
    else if (c === ';' && depth === 0) { let e = i + 1; if (text[e] === '\n') e++; out.push(piece(start, e, -1)); start = e; i = e - 1; }
  }
  if (depth) return null;
  out.push({ key: '<end>', text: text.slice(start) });
  return out;
}

const render = p => p.text ?? p.head + p.kids.map(render).join('') + p.tail;

// ---------- merging pieces ----------

// Order: follow the side that moved things (if only one did); slot the other side's new
// pieces in after their nearest earlier neighbour.
const sameOrder = (x, y) => { const ys = new Set(y.map(p => p.key)), xs = new Set(x.map(p => p.key));
  const a = x.map(p => p.key).filter(k => ys.has(k)), b = y.map(p => p.key).filter(k => xs.has(k));
  return a.every((k, i) => k === b[i]); };
function order(b, o, t) {
  if (sameOrder(b, o) && !sameOrder(b, t)) [o, t] = [t, o];
  const inB = new Set(b.map(p => p.key)), inT = new Set(t.map(p => p.key));
  const newIn = (side, key) => !inB.has(key) && !inT.has(key) && side.some(p => p.key === key);
  const res = o.map(p => p.key), have = new Set(res);
  t.forEach((p, i) => {
    if (have.has(p.key)) return;
    let at = -1;
    for (let j = i - 1; j >= 0 && at < 0; j--) { const ix = res.indexOf(t[j].key); if (ix >= 0) at = ix + 1; }
    for (let j = i + 1; j < t.length && at < 0; j++) { const ix = res.indexOf(t[j].key); if (ix >= 0) at = ix; } // else: just before its next neighbour
    if (at < 0) at = res.length;
    while (at < res.length && newIn(o, res[at])) at++; // both added at one spot: ours first, like keepBothAdds
    if (at === res.length && res[res.length - 1] === '<end>') at--; // never after the file's end
    res.splice(at, 0, p.key); have.add(p.key);
  });
  return res;
}

// A piece that vanished from one side while a new one appeared in exactly its spot is the
// same piece renamed (e.g. a changed function signature or heading). Give it back its old
// name, so two edits to it are seen as two edits to one thing, not two new things.
function remapRenames(B, S) {
  const inB = new Set(B.map(p => p.key)), inS = new Set(S.map(p => p.key)), used = new Set();
  const pos = new Map(S.map((p, i) => [p.key, i])), out = S.map(p => ({ ...p }));
  B.forEach((r, i) => {
    if (inS.has(r.key)) return;
    let lo = -1, hi = S.length;
    for (let j = i - 1; j >= 0; j--) if (pos.has(B[j].key)) { lo = pos.get(B[j].key); break; }
    for (let j = i + 1; j < B.length; j++) if (pos.has(B[j].key)) { hi = pos.get(B[j].key); break; }
    for (let k = lo + 1; k < hi; k++) if (!inB.has(S[k].key) && !used.has(k)) { used.add(k); out[k].key = r.key; break; }
  });
  return out;
}

function mergePieces(B, O, T, opts) {
  O = remapRenames(B, O); T = remapRenames(B, T);
  const b = new Map(B.map(p => [p.key, p])), o = new Map(O.map(p => [p.key, p])), t = new Map(T.map(p => [p.key, p]));
  let conflicts = 0; const out = [];
  for (const key of order(B, O, T)) {
    const pb = b.get(key), po = o.get(key), pt = t.get(key);
    const rb = pb && render(pb), ro = po && render(po), rt = pt && render(pt);
    if (ro === rt) { if (po) out.push(po); continue; }          // same on both sides (or both deleted)
    if (rb === ro) { if (pt) out.push(pt); continue; }          // only theirs changed / added / deleted
    if (rb === rt) { if (po) out.push(po); continue; }          // only ours changed / added / deleted
    if (po && pt && po.kids && pt.kids && (!pb || pb.kids)) {    // both edited one class: go inside it
      const inner = mergePieces(pb ? pb.kids : [], po.kids, pt.kids, opts);
      const head = mergeText(pb ? pb.head : '', po.head, pt.head, opts), tail = mergeText(pb ? pb.tail : '', po.tail, pt.tail, opts);
      conflicts += inner.conflicts + head.conflict + tail.conflict;
      out.push({ key, head: head.text, kids: inner.pieces, tail: tail.text });
      continue;
    }
    if (!po || !pt) { conflicts++; out.push({ key, text: `<<<<<<< ours\n${ro ?? ''}=======\n${rt ?? ''}>>>>>>> theirs (one side deleted this)\n` }); continue; }
    const m = mergeText(rb ?? '', ro, rt, opts);
    conflicts += m.conflict; out.push({ key, text: m.text });
  }
  return { pieces: out, conflicts };
}

// Two edits to the same piece. Prose sections where both sides only added lines keep both.
function mergeText(base, ours, theirs, opts) {
  const m = diff3(ours, base, theirs);
  if (m.conflict && opts.prose) {
    let shared = false; // the two additions must be independent: no line in both (else keeping both duplicates it)
    const keepBoth = m.text.replace(/<<<<<<< .*\n([\s\S]*?)=======\n([\s\S]*?)>>>>>>> .*\n/g, (_, o, t) => {
      const ol = new Set(o.split('\n').filter(l => l.trim())); if (t.split('\n').some(l => l.trim() && ol.has(l))) shared = true; return o + t; });
    if (!shared && onlyAdds(base, ours) && onlyAdds(base, theirs)) return { text: keepBoth, conflict: 0 };
  }
  return { text: m.text, conflict: m.conflict ? 1 : 0 };
}
const onlyAdds = (base, side) => { const s = new Set(side.split('\n')); return base.split('\n').every(l => s.has(l)); };

// ---------- entry point ----------

const CODE = /\.(m?[jt]sx?|cjs)$/, PROSE = /\.(md|markdown|txt)$/i, CSS = /\.(css|scss)$/i;

// JSON (package.json, tsconfig, settings): merge setting by setting. Two agents adding
// different dependencies is the classic case git can't handle.
function mergeJson(base, ours, theirs) {
  let b, o, t; try { [b, o, t] = [base || '{}', ours, theirs].map(s => JSON.parse(s)); } catch { return null; }
  let conflict = false;
  const isObj = v => v && typeof v === 'object' && !Array.isArray(v);
  const same = (x, y) => JSON.stringify(x) === JSON.stringify(y);
  const m = (b, o, t) => {
    if (same(o, t)) return o; if (same(b, o)) return t; if (same(b, t)) return o;
    if (isObj(o) && isObj(t)) {
      const bb = isObj(b) ? b : {}, res = {};
      for (const k of [...new Set([...Object.keys(o), ...Object.keys(t)])]) {
        const v = m(bb[k], o[k], t[k]); if (v !== undefined) res[k] = v;
      }
      return res;
    }
    conflict = true; return o;
  };
  const r = m(b, o, t);
  if (conflict) return null;
  const indent = (ours.match(/\n([ \t]+)"/) || [, '  '])[1];
  return { text: JSON.stringify(r, null, indent) + (ours.endsWith('\n') ? '\n' : ''), conflict: false, how: 'json' };
}

// Both sides added new, complete blocks at the same spot (git's most common needless stop):
// keep both, in place, ours first. Needs git's view of the base to know nothing was replaced.
function keepBothAdds(ours, base, theirs, kind, file) {
  const whole = lines => { const t = lines.join(''); if (!t.trim()) return false; if (kind === 'prose') return true;
    if (kind === 'css') return !/^\s*}/.test(t) && !!splitCss(t);
    const d = lineDepths(t, /\.[jt]sx$/.test(file)), last = d[d.length - 1];
    return last.depth === 0 && !last.inside && !/^\s*[)\]}.,?:]/.test(t); };
  // only regions where neither side replaced anything (base empty), and each side's addition is complete
  let how = 'both-added';
  const r = diff3(ours, base, theirs, undefined, (ro, rb, rt) => {
    if (!rb.length) return whole(ro) && whole(rt) ? [...ro, ...rt] : null; // truly nothing replaced, not even a blank line
    const c = combineSeparate(ro, rb, rt); if (c) { how = 'separate-lines'; return c; } // neighbours: different lines changed
    const n = kind === 'code' && combineRenames(ro, rb, rt); if (n) how = 'renames'; return n || null; // two renames on one line
  });
  if (r.conflict) return null;
  if ((kind === 'code' && !splitCode(r.text, file)) || (kind === 'css' && !splitCss(r.text))) return null; // brackets must still balance
  return { text: r.text, conflict: false, how };
}

// Did the merge keep each side's pieces in that side's order? (A misplaced statement in a
// script is a silent bug, so a merge that reorders anything is not trusted.)
const keysOf = ps => ps.flatMap(p => p.kids ? [p.key, ...p.kids.map(k => p.key + '/' + k.key)] : [p.key]);
function keepsOrder(side, result) {
  const pos = new Map(keysOf(result).map((k, i) => [k, i])); let last = -1;
  for (const k of keysOf(side)) { const i = pos.get(k); if (i === undefined) continue; if (i < last) return false; last = i; }
  return true;
}

// A name used more than once is told apart by its place (`.a`, `.a#1`). If one side adds,
// removes or renames a copy, the later copies' numbers shift and would pair up the wrong pieces.
function shiftsRepeats(B, S) {
  const counts = (ps, at = '', m = new Map()) => {
    for (const p of ps) { const k = at + p.key.replace(/#\d+$/, ''); m.set(k, (m.get(k) || 0) + 1); if (p.kids) counts(p.kids, k + '/', m); }
    return m;
  };
  const b = counts(B), s = counts(S);
  for (const k of new Set([...b.keys(), ...s.keys()])) {
    const x = b.get(k) || 0, y = s.get(k) || 0;
    if (x !== y && Math.max(x, y) > 1) return true;
  }
  return false;
}

export function merge(file, base, ours, theirs) {
  base ??= ''; // both sides added the file: merge as if it started empty
  // 1. Git first. If git merges it cleanly, that's the answer: weft can't make a merge git
  //    gets right come out differently.
  const line = lineMerge(ours, base, theirs);
  if (!line.conflict) return { ...line, how: 'line' };
  // 2. Git is stuck. Do better only with results we can check; otherwise hand back git's conflict.
  const kind = /\.json$/i.test(file) ? 'json' : CODE.test(file) ? 'code' : CSS.test(file) ? 'css' : PROSE.test(file) ? 'prose' : null;
  const stuck = { ...line, how: 'line' };
  if (!kind) return stuck;
  if (kind === 'json') return mergeJson(base, ours, theirs) || stuck;
  const both = keepBothAdds(ours, base, theirs, kind, file); if (both) return both;
  const split = kind === 'code' ? t => splitCode(t, file) : kind === 'css' ? splitCss : splitMarkdown;
  const [B, O, T] = [base, ours, theirs].map(split);
  if (!B || !O || !T) return stuck;
  if (kind === 'prose') { // a heading both sides removed, while its text lives on in both: they both rewrote it
    const keys = side => new Set(side.map(p => p.key));
    const ko = keys(O), kt = keys(T);
    for (const p of B) {
      if (p.key === '<top>' || ko.has(p.key) || kt.has(p.key)) continue;
      const body = p.text.split('\n').slice(1).join('\n').trim();
      if (body && ours.includes(body) && theirs.includes(body)) return stuck;
    }
  }
  if (shiftsRepeats(B, O) || shiftsRepeats(B, T)) return stuck;
  const r = mergePieces(B, O, T, { prose: kind === 'prose' });
  const text = r.pieces.map(render).join('');
  const R = split(text);
  if (!r.conflicts && R && keepsOrder(O, R) && keepsOrder(T, R)) return { text, conflict: false, how: 'pieces' };
  return r.conflicts && R ? { text, conflict: true, how: 'pieces' } : stuck; // smaller, named conflicts when we have them
}
