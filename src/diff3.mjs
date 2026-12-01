// In-process three-way line merge (what `git merge-file` does), so merging a big file
// is one function call instead of hundreds of git processes.

// Myers diff on arrays of numbers. Returns change hunks: [aStart, aEnd, bStart, bEnd).
export function diff(a, b) {
  // trim the common start and end first: most real edits are small
  let s = 0; while (s < a.length && s < b.length && a[s] === b[s]) s++;
  let ea = a.length, eb = b.length; while (ea > s && eb > s && a[ea - 1] === b[eb - 1]) { ea--; eb--; }
  const A = a.slice(s, ea), B = b.slice(s, eb), n = A.length, m = B.length, max = n + m;
  if (!n || !m) return n || m ? [[s, ea, s, eb]] : [];
  const v = new Int32Array(2 * max + 2), trace = [];
  let found = false;
  for (let d = 0; d <= max && !found; d++) {
    trace.push(v.slice());
    for (let k = -d; k <= d; k += 2) {
      let x = k === -d || (k !== d && v[max + k - 1] < v[max + k + 1]) ? v[max + k + 1] : v[max + k - 1] + 1;
      let y = x - k;
      while (x < n && y < m && A[x] === B[y]) { x++; y++; }
      v[max + k] = x;
      if (x >= n && y >= m) { found = true; break; }
    }
  }
  // walk back to recover the path, collecting runs of change
  const hunks = []; let x = n, y = m;
  for (let d = trace.length - 1; d > 0; d--) {
    const vv = trace[d], k = x - y;
    const pk = k === -d || (k !== d && vv[max + k - 1] < vv[max + k + 1]) ? k + 1 : k - 1;
    const px = vv[max + pk], py = px - pk;
    while (x > px && y > py) { x--; y--; }
    if (d > 0) hunks.push([px, x, py, y]);
    x = px; y = py;
  }
  // join neighbouring single steps into hunks
  hunks.reverse(); const out = [];
  for (const [a0, a1, b0, b1] of hunks) {
    const last = out[out.length - 1];
    if (last && last[1] === a0 && last[3] === b0) { last[1] = a1; last[3] = b1; } else out.push([a0, a1, b0, b1]);
  }
  return out.map(([a0, a1, b0, b1]) => [a0 + s, a1 + s, b0 + s, b1 + s]);
}

const splitLines = t => t.length ? t.split(/(?<=\n)/) : [];

// resolve(ro, rb, rt): optional; given a conflicting region's raw lines, return lines to use instead, or null.
export function diff3(ours, base, theirs, labels = ['ours', 'theirs'], resolve = null) {
  const O = splitLines(ours), B = splitLines(base), T = splitLines(theirs);
  const ids = new Map(), id = l => { let v = ids.get(l); if (v === undefined) ids.set(l, v = ids.size); return v; };
  const o = O.map(id), b = B.map(id), t = T.map(id);
  const hunks = [...diff(b, o).map(h => [...h, 0]), ...diff(b, t).map(h => [...h, 1])].sort((x, y) => x[0] - y[0] || x[1] - y[1]);
  const out = []; let conflict = false, at = 0; // at: next base line to copy
  // Offsets map a base position to the matching side position outside any hunk.
  const side = [o, t], lines = [O, T], hs = [hunks.filter(h => h[4] === 0), hunks.filter(h => h[4] === 1)];
  const map = (w, pos) => { let delta = 0; for (const h of hs[w]) { if (h[1] <= pos) delta = h[3] - h[1]; else break; } return pos + delta; };
  for (let i = 0; i < hunks.length;) {
    // a group: hunks whose base ranges overlap or touch (touching counts, like git)
    let lo = hunks[i][0], hi = hunks[i][1], j = i + 1, who = 1 << hunks[i][4];
    while (j < hunks.length && hunks[j][0] <= hi) { hi = Math.max(hi, hunks[j][1]); who |= 1 << hunks[j][4]; j++; }
    for (let k = at; k < lo; k++) out.push(B[k]);
    const region = w => {
      const own = hunks.slice(i, j).filter(h => h[4] === w);
      const start = own.length ? own[0][2] - (own[0][0] - lo) : map(w, lo);
      const end = own.length ? own[own.length - 1][3] + (hi - own[own.length - 1][1]) : map(w, hi);
      return lines[w].slice(start, end);
    };
    if (who !== 3) out.push(...region(who === 1 ? 0 : 1));
    else {
      const ro = region(0), rt = region(1), fix = resolve && resolve(ro, B.slice(lo, hi), rt);
      if (ro.join('') === rt.join('')) out.push(...ro);
      else if (fix) out.push(...fix);
      else { // trim lines both sides agree on, to keep the conflict small (git's "zealous" mode)
        let p = 0; while (p < ro.length && p < rt.length && ro[p] === rt[p]) p++;
        let q = 0; while (q < ro.length - p && q < rt.length - p && ro[ro.length - 1 - q] === rt[rt.length - 1 - q]) q++;
        const nl = s => (s.length && !s[s.length - 1].endsWith('\n') ? '\n' : '');
        const mo = ro.slice(p, ro.length - q), mt = rt.slice(p, rt.length - q);
        out.push(...ro.slice(0, p), `<<<<<<< ${labels[0]}\n`, ...mo, nl(mo), '=======\n', ...mt, nl(mt), `>>>>>>> ${labels[1]}\n`, ...ro.slice(ro.length - q));
        conflict = true;
      }
    }
    at = hi; i = j;
  }
  for (let k = at; k < B.length; k++) out.push(B[k]);
  return { text: out.join(''), conflict };
}

// Inside a conflicting region: if each side changed different base lines (touching is fine,
// overlapping is not, and two insertions at the same point are ambiguous), apply both.
// The same rule as JetBrains' "resolve simple conflicts".
export function combineSeparate(ro, rb, rt) {
  const ids = new Map(), id = l => { let v = ids.get(l); if (v === undefined) ids.set(l, v = ids.size); return v; };
  const b = rb.map(id), ho = diff(b, ro.map(id)).map(h => [...h, ro]), ht = diff(b, rt.map(id)).map(h => [...h, rt]);
  for (const [a0, a1] of ho) for (const [b0, b1] of ht)
    if ((a0 < b1 && b0 < a1) || (a0 === b0 && (a0 === a1 || b0 === b1))) return null;
  const all = [...ho, ...ht].sort((x, y) => x[0] - y[0]), out = []; let at = 0;
  for (const [a0, a1, s0, s1, side] of all) { out.push(...rb.slice(at, a0), ...side.slice(s0, s1)); at = a1; }
  out.push(...rb.slice(at));
  return out;
}

// Two renames on one line: each side only swapped whole names (identifier -> identifier), at
// different places on the line. Apply both. Anything else on the line (a new comment, a changed
// value, an added argument) is not this shape, and stays a conflict.
const TOKENS = /[A-Za-z_$][\w$]*|\s+|[^\sA-Za-z_$]/g, NAME = /^[A-Za-z_$][\w$]*$/;
export function combineRenames(ro, rb, rt) {
  if (!rb.length) return null;
  // Line each side up with the base, treating lines that differ only by swapped names as the
  // same line. Then every side change is: a renamed line, an inserted line, or a deleted line.
  const shape = l => (l.match(TOKENS) || []).map(t => (NAME.test(t) ? '\u0001' : t)).join('');
  const ids = new Map(), id = l => { const k = shape(l); let v = ids.get(k); if (v === undefined) ids.set(k, v = ids.size); return v; };
  const align = side => { // base index -> side line (or null if deleted), and lines inserted before each base index
    const at = new Array(rb.length), ins = Array.from({ length: rb.length + 1 }, () => []);
    let bi = 0, si = 0;
    for (const [b0, b1, s0, s1] of [...diff(rb.map(id), side.map(id)), [rb.length, rb.length, side.length, side.length]]) {
      while (bi < b0) at[bi++] = side[si++];
      if (b1 > b0 && s1 > s0) return null; // a real rewrite, not renames + insertions
      for (; bi < b1; bi++) at[bi] = null;
      ins[b0].push(...side.slice(s0, s1)); si = s1;
    }
    return { at, ins };
  };
  const O = align(ro), T = align(rt); if (!O || !T) return null;
  const out = [];
  const line = (b, o, t) => { // token-level merge of one line both sides kept
    const bt = b.match(TOKENS) || [], ot = o.match(TOKENS) || [], tt = t.match(TOKENS) || [], res = [];
    if (ot.length !== bt.length || tt.length !== bt.length) return null;
    for (let k = 0; k < bt.length; k++) {
      const co = ot[k] !== bt[k], ct = tt[k] !== bt[k];
      if (co && ct && ot[k] !== tt[k]) return null;
      res.push(co ? ot[k] : ct ? tt[k] : bt[k]);
    }
    return res.join('');
  };
  for (let i = 0; i <= rb.length; i++) {
    if (O.ins[i].length && T.ins[i].length) return null; // both inserted at the same point: ambiguous
    out.push(...O.ins[i], ...T.ins[i]);
    if (i === rb.length) break;
    const o = O.at[i], t = T.at[i];
    if (o === null || t === null) { if ((o === null && t !== null && t !== rb[i]) || (t === null && o !== null && o !== rb[i])) return null; continue; } // deleted vs changed
    const l = line(rb[i], o, t); if (l === null) return null; out.push(l);
  }
  return out;
}

