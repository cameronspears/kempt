// Draws the README's charts from the committed results in bench/results/, as plain SVG, each in
// a light and a dark version (the README picks one with prefers-color-scheme).
// Usage: node bench/charts.mjs   -> writes docs/charts/*.svg
import { readFileSync, writeFileSync, mkdirSync, existsSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
const root = fileURLToPath(new URL('..', import.meta.url));
const R = f => `${root}bench/results/${f}`, OUT = `${root}docs/charts`;
mkdirSync(OUT, { recursive: true });

// Validated palette (dataviz reference): categorical slots 1-2, status, text and surfaces per mode.
const THEMES = {
  light: { surface: '#fcfcfb', ink: '#0b0b0b', ink2: '#52514e', muted: '#898781', grid: '#e1e0d9', axis: '#c3c2b7',
    weft: '#2a78d6', git: '#eb6834', good: '#0ca30c', warning: '#fab219', critical: '#d03b3b', onFill: '#ffffff', onWarning: '#0b0b0b' },
  dark: { surface: '#1a1a19', ink: '#f0efec', ink2: '#c3c2b7', muted: '#898781', grid: '#2c2c2a', axis: '#383835',
    weft: '#3987e5', git: '#d95926', good: '#0ca30c', warning: '#fab219', critical: '#d03b3b', onFill: '#ffffff', onWarning: '#0b0b0b' },
};
const FONT = `-apple-system, BlinkMacSystemFont, 'Segoe UI', Helvetica, Arial, sans-serif`;
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
const textW = (s, size) => String(s).length * size * 0.56; // close enough for layout decisions

function frame(t, w, h, title, subtitle, body, desc) {
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}" role="img" aria-labelledby="t d">
<title id="t">${esc(title)}</title><desc id="d">${esc(desc)}</desc>
<rect width="${w}" height="${h}" rx="12" fill="${t.surface}"/>
<text x="24" y="36" font-family="${FONT}" font-size="18" font-weight="600" fill="${t.ink}">${esc(title)}</text>
<text x="24" y="58" font-family="${FONT}" font-size="13" fill="${t.ink2}">${esc(subtitle)}</text>
${body}
</svg>`;
}
const legend = (t, x, y, items) => { let cx = x; return items.map(it => { const s = `<g><line x1="${cx}" y1="${y - 4}" x2="${cx + 18}" y2="${y - 4}" stroke="${it.color}" stroke-width="${it.swatch === 'bar' ? 10 : 2}" stroke-linecap="round"/>${it.swatch === 'bar' ? '' : `<circle cx="${cx + 9}" cy="${y - 4}" r="4" fill="${it.color}" stroke="${t.surface}" stroke-width="2"/>`}<text x="${cx + 26}" y="${y}" font-family="${FONT}" font-size="12" fill="${t.ink2}">${esc(it.name)}</text></g>`; cx += 26 + textW(it.name, 12) + 22; return s; }).join(''); };

// Line chart: x is a count (agents), each series a list of {x, y, lo, hi} (mean and range).
function lineChart(t, { title, subtitle, yLabel, xLabel, series, yFmt = v => v, xTicks, desc }) {
  const w = 720, h = 380, L = 64, Rm = 120, T = 96, B = 56, pw = w - L - Rm, ph = h - T - B;
  const xs = xTicks, xmin = Math.min(...xs), xmax = Math.max(...xs);
  // round-number axis: a step of 1, 2, 2.5 or 5 x 10^k, about four steps tall
  const raw = Math.max(...series.flatMap(s => s.points.map(p => p.hi ?? p.y))) * 1.05, p10 = 10 ** Math.floor(Math.log10(raw / 4));
  const step = [1, 2, 2.5, 5, 10].map(m => m * p10).find(s => raw / s <= 5), steps = Math.ceil(raw / step), ymax = step * steps;
  const X = x => L + ((x - xmin) / (xmax - xmin)) * pw, Y = y => T + ph - (y / ymax) * ph;
  let g = '';
  for (let i = 0; i <= steps; i++) { const v = step * i, y = Y(v);
    g += `<line x1="${L}" y1="${y}" x2="${L + pw}" y2="${y}" stroke="${i ? t.grid : t.axis}" stroke-width="1"/>`;
    g += `<text x="${L - 8}" y="${y + 4}" text-anchor="end" font-family="${FONT}" font-size="11" fill="${t.muted}" style="font-variant-numeric: tabular-nums">${esc(yFmt(v))}</text>`; }
  for (const x of xs) g += `<text x="${X(x)}" y="${T + ph + 20}" text-anchor="middle" font-family="${FONT}" font-size="11" fill="${t.muted}">${x}</text>`;
  g += `<text x="${L + pw / 2}" y="${h - 14}" text-anchor="middle" font-family="${FONT}" font-size="12" fill="${t.ink2}">${esc(xLabel)}</text>`;
  g += `<text x="${L}" y="${T - 14}" font-family="${FONT}" font-size="12" fill="${t.ink2}">${esc(yLabel)}</text>`;
  const ends = [];
  for (const s of series) {
    const c = t[s.color];
    for (const p of s.points) if (p.lo != null && p.hi > p.lo) g += `<line x1="${X(p.x)}" y1="${Y(p.hi)}" x2="${X(p.x)}" y2="${Y(p.lo)}" stroke="${c}" stroke-width="2" stroke-opacity="0.35" stroke-linecap="round"/>`;
    g += `<polyline points="${s.points.map(p => `${X(p.x)},${Y(p.y)}`).join(' ')}" fill="none" stroke="${c}" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"/>`;
    for (const p of s.points) g += `<circle cx="${X(p.x)}" cy="${Y(p.y)}" r="4.5" fill="${c}" stroke="${t.surface}" stroke-width="2"><title>${esc(s.name)}, ${p.x} agents: ${esc(yFmt(p.y))}</title></circle>`;
    const last = s.points[s.points.length - 1]; ends.push({ s, y: Y(last.y), v: last.y, x: X(last.x) });
  }
  ends.sort((a, b) => a.y - b.y); for (let i = 1; i < ends.length; i++) if (ends[i].y - ends[i - 1].y < 30) ends[i].y = ends[i - 1].y + 30; // keep end labels apart
  for (const e of ends) g += `<text x="${e.x + 12}" y="${e.y - 2}" font-family="${FONT}" font-size="12" font-weight="600" fill="${t.ink}">${esc(e.s.name)}</text><text x="${e.x + 12}" y="${e.y + 13}" font-family="${FONT}" font-size="12" fill="${t.ink2}" style="font-variant-numeric: tabular-nums">${esc(yFmt(e.v))}</text>`;
  g += legend(t, w - Rm - 170, 82, series.map(s => ({ name: s.name, color: t[s.color] })));
  return frame(t, w, h, title, subtitle, g, desc);
}

// Horizontal 100% bars split into labelled status segments, grouped by row.
function statusBars(t, { title, subtitle, rows, keys, desc }) {
  const hasNotes = rows.some(r => r.note);
  const w = 720, L = 170, Rm = hasNotes ? 128 : 24, T = 96, barH = 22, gapIn = 8, gapOut = 22, pw = w - L - Rm;
  const groups = [...new Set(rows.map(r => r.group))];
  const h = T + groups.length * gapOut + rows.length * (barH + gapIn) + 40;
  let g = '', y = T;
  for (const grp of groups) {
    g += `<text x="24" y="${y + 12}" font-family="${FONT}" font-size="13" font-weight="600" fill="${t.ink}">${esc(grp)}</text>`; y += 20;
    for (const r of rows.filter(r => r.group === grp)) {
      const total = keys.reduce((a, k) => a + (r.values[k.key] || 0), 0);
      g += `<text x="40" y="${y + barH / 2 + 4}" font-family="${FONT}" font-size="12" fill="${t.ink2}">${esc(r.label)}</text>`;
      let x = L;
      const segs = keys.map(k => ({ k, v: r.values[k.key] || 0 })).filter(s => s.v > 0);
      segs.forEach((s, i) => {
        const sw = (s.v / total) * pw, gap = i < segs.length - 1 ? 2 : 0, fill = t[s.k.color];
        const first = i === 0, lastSeg = i === segs.length - 1, rr = 4;
        const wDraw = Math.max(0.5, sw - gap);
        g += `<path d="${roundedBar(x, y, wDraw, barH, first ? rr : 0, lastSeg ? rr : 0)}" fill="${fill}"><title>${esc(r.label)}: ${esc(s.k.name)} ${s.v} of ${total} (${(100 * s.v / total).toFixed(1)}%)</title></path>`;
        const pct = `${(100 * s.v / total).toFixed(s.v / total < 0.1 ? 1 : 0)}%`;
        if (textW(pct, 11) + 12 < wDraw) g += `<text x="${x + wDraw / 2}" y="${y + barH / 2 + 4}" text-anchor="middle" font-family="${FONT}" font-size="11" font-weight="600" fill="${s.k.color === 'warning' ? t.onWarning : t.onFill}">${pct}</text>`;
        x += sw;
      });
      if (r.note) g += `<text x="${L + pw + 10}" y="${y + barH / 2 + 4}" font-family="${FONT}" font-size="11" fill="${t.ink2}">${esc(r.note)}</text>`;
      y += barH + gapIn;
    }
    y += gapOut - gapIn;
  }
  g += legend(t, L, 82, keys.map(k => ({ name: k.name, color: t[k.color], swatch: 'bar' })));
  return frame(t, w, h, title, subtitle, g, desc);
}
const roundedBar = (x, y, w, h, rl, rr) => `M${x + rl},${y} H${x + w - rr} ${rr ? `Q${x + w},${y} ${x + w},${y + rr} V${y + h - rr} Q${x + w},${y + h} ${x + w - rr},${y + h}` : `V${y + h}`} H${x + rl} ${rl ? `Q${x},${y + h} ${x},${y + h - rl} V${y + rl} Q${x},${y} ${x + rl},${y}` : `V${y}`} Z`;

const save = (name, make) => { for (const [mode, t] of Object.entries(THEMES)) writeFileSync(`${OUT}/${name}${mode === 'dark' ? '-dark' : ''}.svg`, make(t)); console.log('wrote', name); };
const mean = a => a.reduce((x, y) => x + y, 0) / a.length;

// Horizontal bars, one per category (a single measure): neutral bars, weft's in its colour,
// every bar labelled with its value.
function hbars(t, { title, subtitle, rows, fmt, desc, note }) {
  const w = 720, L = 150, Rm = 160, T = 84, barH = 22, gap = 14, pw = w - L - Rm;
  const h = T + rows.length * (barH + gap) + (note ? 40 : 20), max = Math.max(...rows.map(r => r.value));
  let g = '';
  rows.forEach((r, i) => {
    const y = T + i * (barH + gap), bw = Math.max(2, (r.value / max) * pw);
    g += `<text x="24" y="${y + barH / 2 + 4}" font-family="${FONT}" font-size="13" font-weight="${r.highlight ? 600 : 400}" fill="${t.ink}">${esc(r.label)}</text>`;
    g += `<path d="${roundedBar(L, y, bw, barH, 0, 4)}" fill="${r.highlight ? t.weft : t.muted}"><title>${esc(r.label)}: ${esc(fmt(r.value))}</title></path>`;
    g += `<text x="${L + bw + 8}" y="${y + barH / 2 + 4}" font-family="${FONT}" font-size="12" font-weight="${r.highlight ? 600 : 400}" fill="${t.ink2}" style="font-variant-numeric: tabular-nums">${esc(fmt(r.value))}${r.extra ? ` <tspan fill="${t.muted}">${esc(r.extra)}</tspan>` : ''}</text>`;
  });
  if (note) g += `<text x="24" y="${h - 16}" font-family="${FONT}" font-size="11" fill="${t.muted}">${esc(note)}</text>`;
  return frame(t, w, h, title, subtitle, g, desc);
}

// ---- 0: how weft works (a flow diagram, not data) ----
function howItWorks(t) {
  const w = 720, h = 330;
  const box = (x, y, bw, bh, stroke, fill = t.surface, sw = 1.5) => `<rect x="${x}" y="${y}" width="${bw}" height="${bh}" rx="10" fill="${fill}" stroke="${stroke}" stroke-width="${sw}"/>`;
  const txt = (x, y, s, size = 13, weight = 400, color = t.ink, anchor = 'start') => `<text x="${x}" y="${y}" font-family="${FONT}" font-size="${size}" font-weight="${weight}" fill="${color}" text-anchor="${anchor}">${esc(s)}</text>`;
  const arrow = (x1, y1, x2, y2) => `<line x1="${x1}" y1="${y1}" x2="${x2 - 6}" y2="${y2}" stroke="${t.muted}" stroke-width="1.5"/><path d="M${x2},${y2} l-8,-4.5 v9 z" fill="${t.muted}"/>`;
  let g = '';
  // agents
  const ay = [104, 170, 236];
  ['Agent 1', 'Agent 2', 'Agent 3'].forEach((a, i) => { g += box(24, ay[i] - 24, 128, 48, t.axis) + txt(88, ay[i] - 3, a, 13, 600, t.ink, 'middle') + txt(88, ay[i] + 14, 'its own copy', 11, 400, t.ink2, 'middle') + arrow(152, ay[i], 196, ay[i]); });
  // weft
  g += box(196, 80, 352, 236, t.weft, t.surface, 2) + txt(214, 104, 'weft', 15, 700, t.ink);
  const steps = ['Warns before two agents clash', 'Renames things everywhere, safely', 'Combines changes by function, not by line', 'Checks the combined pieces still fit', 'Puts everyone’s work on main together'];
  steps.forEach((s, i) => { const y = 132 + i * 38; g += `<circle cx="226" cy="${y - 4}" r="11" fill="${t.weft}"/>` + txt(226, y, String(i + 1), 12, 700, t.onFill, 'middle') + txt(246, y, s, 13, 400, t.ink); });
  // main
  g += arrow(548, 198, 592, 198) + box(592, 158, 104, 80, t.good, t.surface, 2) + txt(644, 192, 'main', 15, 700, t.ink, 'middle') + txt(644, 211, 'always works', 11, 400, t.ink2, 'middle');
  return frame(t, w, h, 'How weft works', 'Each agent works alone. weft sits between them and main, the shared copy everyone builds on.', g,
    'Three agents, each working in its own copy, send their work through weft, which warns before clashes, renames safely, combines changes by function, checks the combined pieces fit, and puts everyone’s work on main together. Main always works.');
}
save('how', howItWorks);

// ---- 1, 2: live scaling (real agents) ----
if (existsSync(R('live.jsonl')) && readFileSync(R('live.jsonl'), 'utf8').trim()) {
  const all = readFileSync(R('live.jsonl'), 'utf8').trim().split('\n').map(l => JSON.parse(l)).filter(r => !r.excluded); // excluded rounds keep their reason in the file
  // For each team size, use only the newest weft version with a full set (2+ rounds of both arms), so a
  // chart never averages an old version's runs with a newer one's.
  const runs = [...new Set(all.map(r => r.agents))].flatMap(n => {
    const here = all.filter(r => r.agents === n), versions = [...new Set(here.sort((a, b) => (a.at < b.at ? 1 : -1)).map(r => r.weft))];
    const full = k => v => ['plain', 'weft'].every(a => here.filter(r => r.weft === v && r.arm === a).length >= k);
    const v = versions.find(full(2)) ?? versions.find(full(1));
    return here.filter(r => r.weft === v);
  });
  const sizes = [...new Set(runs.map(r => r.agents))].filter(n => ['plain', 'weft'].every(a => runs.some(r => r.agents === n && r.arm === a))).sort((a, b) => a - b); // sizes both arms have run
  if (sizes.length >= 2) {
  const pts = (arm, f) => sizes.map(n => { const v = runs.filter(r => r.agents === n && r.arm === arm).map(f); return v.length ? { x: n, y: mean(v), lo: Math.min(...v), hi: Math.max(...v) } : null; }).filter(Boolean);
  const lastN = sizes[sizes.length - 1], tp = pts('plain', r => r.turns), tw = pts('weft', r => r.turns), cp = pts('plain', r => r.costUsd), cw = pts('weft', r => r.costUsd);
  const cut = (a, b) => Math.round(100 * (1 - b.at(-1).y / a.at(-1).y));
  save('turns', t => lineChart(t, { title: 'Agent turns to land every task', subtitle: `Real Claude Code agents, all at once, on one TypeScript project. ${cut(tp, tw)}% fewer turns at ${lastN} agents.`,
    yLabel: 'Turns per round (all agents)', xLabel: 'Agents working at the same time', xTicks: sizes, yFmt: v => Math.round(v),
    series: [{ name: 'plain git', color: 'git', points: tp }, { name: 'weft', color: 'weft', points: tw }], desc: `Turns per round by agents: ${sizes.map((n, i) => `${n}: plain ${Math.round(tp[i]?.y)}, weft ${Math.round(tw[i]?.y)}`).join('; ')}` }));
  save('cost', t => lineChart(t, { title: 'Cost to land every task', subtitle: `Same runs. ${cut(cp, cw)}% cheaper at ${lastN} agents. Every task landed in both.`,
    yLabel: 'US dollars per round (all agents)', xLabel: 'Agents working at the same time', xTicks: sizes, yFmt: v => `$${v.toFixed(v < 10 ? 2 : 0)}`,
    series: [{ name: 'plain git', color: 'git', points: cp }, { name: 'weft', color: 'weft', points: cw }], desc: `Cost per round by agents: ${sizes.map((n, i) => `${n}: plain $${cp[i]?.y.toFixed(2)}, weft $${cw[i]?.y.toFixed(2)}`).join('; ')}` }));
  const tp2 = pts('plain', r => r.seconds), tw2 = pts('weft', r => r.seconds);
  save('time', t => lineChart(t, { title: 'Time until every task is on main', subtitle: `Same runs. ${cut(tp2, tw2)}% less time at ${lastN} agents (one laptop running every agent and every type check).`,
    yLabel: 'Seconds per round', xLabel: 'Agents working at the same time', xTicks: sizes, yFmt: v => `${Math.round(v)} s`,
    series: [{ name: 'plain git', color: 'git', points: tp2 }, { name: 'weft', color: 'weft', points: tw2 }], desc: `Seconds per round by agents: ${sizes.map((n, i) => `${n}: plain ${Math.round(tp2[i]?.y)}, weft ${Math.round(tw2[i]?.y)}`).join('; ')}` }));
  const sp = pts('plain', r => r.worstAgentTurns), sw = pts('weft', r => r.worstAgentTurns);
  save('slowest', t => lineChart(t, { title: 'The slowest agent', subtitle: 'A round is done when its slowest agent is. With plain git, someone is always stuck untangling a merge.',
    yLabel: 'Turns taken by the slowest agent', xLabel: 'Agents working at the same time', xTicks: sizes, yFmt: v => Math.round(v),
    series: [{ name: 'plain git', color: 'git', points: sp }, { name: 'weft', color: 'weft', points: sw }], desc: `Slowest agent's turns by agents: ${sizes.map((n, i) => `${n}: plain ${Math.round(sp[i]?.y)}, weft ${Math.round(sw[i]?.y)}`).join('; ')}` }));
  }
}

// ---- 3: landing speed (no AI) ----
if (existsSync(R('landing.json'))) {
  const d = JSON.parse(readFileSync(R('landing.json'), 'utf8')), sizes = d.map(x => x.n);
  save('landing', t => lineChart(t, { title: 'Time for everyone to land', subtitle: `N branches run weft land at the same instant, with a 1-second project check. No AI involved.`,
    yLabel: 'Seconds until all are on main', xLabel: 'Agents landing at the same time', xTicks: sizes, yFmt: v => `${Math.round(v)} s`,
    series: [{ name: 'one at a time', color: 'git', points: d.map(x => ({ x: x.n, y: x.single })) }, { name: 'weft batches', color: 'weft', points: d.map(x => ({ x: x.n, y: x.batch })) }],
    desc: d.map(x => `${x.n}: one at a time ${x.single}s, batches ${x.batch}s`).join('; ') }));
}

// ---- 4: merge correctness ----
if (existsSync(R('merge.json'))) {
  const d = JSON.parse(readFileSync(R('merge.json'), 'utf8'));
  const keys = [{ key: 'right', name: 'Right', color: 'good' }, { key: 'stuck', name: 'Stopped', color: 'warning' }, { key: 'wrong', name: 'Wrong (silently)', color: 'critical' }];
  const note = v => (v.wrong ? `${v.wrong} silently wrong` : undefined);
  const rows = d.flatMap(s => [{ group: `${s.scenario} (${s.cases.toLocaleString('en-US')} cases)`, label: 'plain git', values: s.git, note: note(s.git) }, { group: `${s.scenario} (${s.cases.toLocaleString('en-US')} cases)`, label: 'weft', values: s.weft, note: note(s.weft) }]);
  save('merge', t => statusBars(t, { title: 'Merges scored against the right answer', subtitle: 'Two "agents" each do part of a real commit; the real commit is the right answer. 3 repos, 604 commits.',
    rows, keys, desc: d.map(s => `${s.scenario}: git right ${s.git.right}, stuck ${s.git.stuck}, wrong ${s.git.wrong}; weft right ${s.weft.right}, stuck ${s.weft.stuck}, wrong ${s.weft.wrong}`).join('. ') }));
}

// ---- peers: merge benchmark with every tool ----
if (existsSync(R('peers-merge.json'))) {
  const d = JSON.parse(readFileSync(R('peers-merge.json'), 'utf8')), names = { git: 'plain git', weft: 'weft', mergiraf: 'Mergiraf', weave: 'Weave' };
  const keys = [{ key: 'right', name: 'Right', color: 'good' }, { key: 'stuck', name: 'Stopped', color: 'warning' }, { key: 'wrong', name: 'Wrong (silently)', color: 'critical' }];
  const rows = d.flatMap(s => Object.keys(names).filter(k => s[k]).map(k => ({ group: `${s.scenario} (${s.cases.toLocaleString('en-US')} cases)`, label: names[k], values: s[k], note: s[k].wrong ? `${s[k].wrong} silently wrong` : undefined })));
  save('peers-merge', t => statusBars(t, { title: 'weft, Mergiraf and Weave on the same merges', subtitle: 'Same real cases, same right answers; each tool run the way git runs a merge driver.',
    rows, keys, desc: d.map(s => `${s.scenario}: ` + Object.keys(names).filter(k => s[k]).map(k => `${names[k]} right ${s[k].right}, stopped ${s[k].stuck}, wrong ${s[k].wrong}`).join('; ')).join('. ') }));
}

// ---- peers: live trial with every tool ----
if (existsSync(R('live.jsonl'))) {
  const all = readFileSync(R('live.jsonl'), 'utf8').trim().split('\n').map(l => JSON.parse(l)).filter(r => !r.excluded); // excluded rounds keep their reason in the file
  const arms = ['plain', 'mergiraf', 'weave', 'weft'], names = { plain: 'plain git', mergiraf: 'git + Mergiraf', weave: 'Weave', weft: 'weft' };
  const n = Math.max(0, ...all.filter(r => r.arm === 'mergiraf' || r.arm === 'weave').map(r => r.agents)); // size the peer runs used
  const v = [...all.filter(r => r.agents === n && r.arm === 'weave')].sort((a, b) => (a.at < b.at ? 1 : -1))[0]?.weft;
  const runs = all.filter(r => r.agents === n && r.weft === v);
  if (n && arms.every(a => runs.some(r => r.arm === a))) {
    const avg = (a, f) => mean(runs.filter(r => r.arm === a).map(f));
    for (const [name, f, fmt, what] of [['peers-turns', r => r.turns, x => `${Math.round(x)}`, 'Agent turns per round'], ['peers-cost', r => r.costUsd, x => `$${x.toFixed(2)}`, 'Cost per round'], ['peers-time', r => r.seconds, x => `${Math.round(x)} s`, 'Seconds per round']]) {
      const rows = arms.map(a => ({ label: names[a], value: avg(a, f), highlight: a === 'weft' }));
      const base = rows[0].value;
      rows.forEach(r => { if (r.label !== 'plain git') r.extra = `${Math.round(100 * (r.value / base - 1)) > 0 ? '+' : ''}${Math.round(100 * (r.value / base - 1))}% vs git`; });
      save(name, t => hbars(t, { title: `${what}, ${n} agents at once`, subtitle: `Same ${n} tasks on the same project; each tool used its own way. Average of ${runs.filter(r => r.arm === 'weft').length} rounds each.`,
        rows, fmt, desc: rows.map(r => `${r.label}: ${fmt(r.value)}`).join('; '), note: `Tasks landed per round: ${arms.map(a => `${names[a]} ${runs.filter(r => r.arm === a).map(r => r.tasksOnMain.split(' ')[0]).join('/')}`).join(', ')}.` }));
    }
  }
}

// ---- 5: renames ----
if (existsSync(R('renames.json'))) {
  const d = JSON.parse(readFileSync(R('renames.json'), 'utf8'));
  const keys = [{ key: 'renamed', name: 'Renamed, checks pass', color: 'good' }, { key: 'undone', name: 'Undone safely', color: 'warning' }, { key: 'broken', name: 'Left broken', color: 'critical' }];
  save('renames', t => statusBars(t, { title: 'weft rename on random names', subtitle: 'Random functions, methods, classes and constants, each renamed on a clean copy and type-checked.',
    rows: d.map(p => ({ group: p.project, label: `${p.tried} renames`, values: p, note: `${p.broken} left broken` })), keys, desc: d.map(p => `${p.project}: ${p.renamed} of ${p.tried} renamed, ${p.undone} undone, ${p.broken} broken`).join('. ') }));
}
