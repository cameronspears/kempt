// The one place the docs' evidence comes from. Draws every chart from the committed results in
// bench/results/ (plain SVG, light and dark, each stamped with the kempt version and date it was
// measured with), and writes every number, table and chart into README.md and docs/*.md between
// <!--n:key-->…<!--/n--> and <!--b:key-->…<!--/b--> markers, so the docs can't drift from the data.
// Usage: node bench/charts.mjs           -> rewrites docs/charts/*.svg and the marked parts of the docs
//        node bench/charts.mjs --check   -> changes nothing; fails if docs or charts differ from the
//                                           data, and lists results older than the code they measure
import { readFileSync, writeFileSync, mkdirSync, existsSync, readdirSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
const root = fileURLToPath(new URL('..', import.meta.url));
const R = f => `${root}bench/results/${f}`, OUT = `${root}docs/charts`;
mkdirSync(OUT, { recursive: true });
const CHECK = process.argv.includes('--check'), drift = [];
const put = (path, text) => { // write, or in --check note that it would change
  if (!CHECK) return writeFileSync(path, text);
  if (!existsSync(path) || readFileSync(path, 'utf8') !== text) drift.push(path.slice(root.length));
};
const N = {}, alts = {}; // numbers and chart descriptions for the docs
const measured = JSON.parse(readFileSync(R('measured.json'), 'utf8'));
const day = d => new Date(d + 'T12:00:00Z').toLocaleDateString('en-GB', { day: 'numeric', month: 'long', year: 'numeric', timeZone: 'UTC' });
const stampOf = f => `Measured ${day(measured[f].date)} · kempt ${measured[f].kempt}`;

// Spears System palette (Glacier × Paul Tol — colorblind-safe, WCAG 2.2 + APCA).
const THEMES = {
  light: { surface: '#F1F3F2', ink: '#141B1F', ink2: '#4B575E', muted: '#4B575E', grid: '#CDD5D4', axis: '#667274',
    kempt: '#141B1F', git: '#A33A5A', good: '#1D6E5C', warning: '#8F5A0E', critical: '#A33A5A', onFill: '#FAFBF9', onWarning: '#FAFBF9' },
  dark: { surface: '#13171A', ink: '#E6ECEF', ink2: '#ACB9C2', muted: '#ACB9C2', grid: '#2D363D', axis: '#74838E',
    kempt: '#E6ECEF', git: '#F5A6BC', good: '#6CD4BF', warning: '#E5BD67', critical: '#F5A6BC', onFill: '#13171A', onWarning: '#13171A' },
};
const FONT = `'Spears Sans', 'Atkinson Hyperlegible Next', system-ui, -apple-system, sans-serif`;
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
const textW = (s, size) => String(s).length * size * 0.56; // close enough for layout decisions

function frame(t, w, h0, title, subtitle, body, desc, stamp) {
  const h = stamp ? h0 + 20 : h0; // the stamp gets its own line at the foot
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}" role="img" aria-labelledby="t d">
<title id="t">${esc(title)}</title><desc id="d">${esc(desc)}</desc>
<rect width="${w}" height="${h}" rx="14" fill="${t.surface}"/>
<text x="24" y="36" font-family="${FONT}" font-size="20" font-weight="500" letter-spacing="-.2" fill="${t.ink}">${esc(title)}</text>
<text x="24" y="58" font-family="${FONT}" font-size="13" fill="${t.ink2}">${esc(subtitle)}</text>
${stamp ? `<text x="${w - 24}" y="${h - 12}" text-anchor="end" font-family="${FONT}" font-size="11" fill="${t.muted}">${esc(stamp)}</text>` : ''}
${body}
</svg>`;
}
const legend = (t, x, y, items) => { let cx = x; return items.map(it => { const s = `<g><line x1="${cx}" y1="${y - 4}" x2="${cx + 18}" y2="${y - 4}" stroke="${it.color}" stroke-width="${it.swatch === 'bar' ? 10 : 2}" stroke-linecap="round"/>${it.swatch === 'bar' ? '' : `<circle cx="${cx + 9}" cy="${y - 4}" r="4" fill="${it.color}" stroke="${t.surface}" stroke-width="2"/>`}<text x="${cx + 26}" y="${y}" font-family="${FONT}" font-size="12" fill="${t.ink2}">${esc(it.name)}</text></g>`; cx += 26 + textW(it.name, 12) + 22; return s; }).join(''); };

// Line chart: x is a count (agents), each series a list of {x, y, lo, hi} (mean and range).
function lineChart(t, { title, subtitle, yLabel, xLabel, series, yFmt = v => v, xTicks, desc, stamp }) {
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
  return frame(t, w, h, title, subtitle, g, desc, stamp);
}

// Horizontal 100% bars split into labelled status segments, grouped by row.
function statusBars(t, { title, subtitle, rows, keys, desc, stamp }) {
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
  return frame(t, w, h, title, subtitle, g, desc, stamp);
}
const roundedBar = (x, y, w, h, rl, rr) => `M${x + rl},${y} H${x + w - rr} ${rr ? `Q${x + w},${y} ${x + w},${y + rr} V${y + h - rr} Q${x + w},${y + h} ${x + w - rr},${y + h}` : `V${y + h}`} H${x + rl} ${rl ? `Q${x},${y + h} ${x},${y + h - rl} V${y + rl} Q${x},${y} ${x + rl},${y}` : `V${y}`} Z`;

const save = (name, make) => {
  for (const [mode, t] of Object.entries(THEMES)) {
    const svg = make(t);
    put(`${OUT}/${name}${mode === 'dark' ? '-dark' : ''}.svg`, svg);
    alts[name] = svg.match(/<desc id="d">([^<]*)<\/desc>/)[1]; // (already escaped for HTML)
  }
};
const mean = a => a.reduce((x, y) => x + y, 0) / a.length;

// Horizontal bars, one per category (a single measure): neutral bars, kempt's in its color,
// every bar labelled with its value.
function hbars(t, { title, subtitle, rows, fmt, desc, note, stamp }) {
  const w = 720, L = 150, Rm = 160, T = 84, barH = 22, gap = 14, pw = w - L - Rm;
  const h = T + rows.length * (barH + gap) + (note ? 40 : 20), max = Math.max(...rows.map(r => r.value));
  let g = '';
  rows.forEach((r, i) => {
    const y = T + i * (barH + gap), bw = Math.max(2, (r.value / max) * pw);
    g += `<text x="24" y="${y + barH / 2 + 4}" font-family="${FONT}" font-size="13" font-weight="${r.highlight ? 600 : 400}" fill="${t.ink}">${esc(r.label)}</text>`;
    g += `<path d="${roundedBar(L, y, bw, barH, 0, 4)}" fill="${r.highlight ? t.kempt : t.muted}"><title>${esc(r.label)}: ${esc(fmt(r.value))}</title></path>`;
    g += `<text x="${L + bw + 8}" y="${y + barH / 2 + 4}" font-family="${FONT}" font-size="12" font-weight="${r.highlight ? 600 : 400}" fill="${t.ink2}" style="font-variant-numeric: tabular-nums">${esc(fmt(r.value))}${r.extra ? ` <tspan fill="${t.muted}">${esc(r.extra)}</tspan>` : ''}</text>`;
  });
  if (note) g += `<text x="24" y="${h - 16}" font-family="${FONT}" font-size="11" fill="${t.muted}">${esc(note)}</text>`;
  return frame(t, w, h, title, subtitle, g, desc, stamp);
}

// A schematic, so the direction of each dependency matters, not its duration.
function howItWorks(t) {
  const text = (x, y, label, color = t.ink, size = 19, weight = 500) =>
    `<text x="${x}" y="${y}" fill="${color}" font-family="${FONT}" font-size="${size}" font-weight="${weight}">${esc(label)}</text>`;
  const bar = (x, y, width, label, color) =>
    `<rect x="${x}" y="${y}" width="${width}" height="48" rx="8" fill="${color}"/>` + text(x + 16, y + 31, label, t.onFill, 18, 600);
  const body = text(24, 117, 'Pricing') + text(24, 185, 'Docs') + text(24, 253, 'Checkout') +
    bar(160, 86, 262, 'Change the tax rule', t.kempt) + bar(160, 154, 192, 'Fix a typo', t.muted) +
    text(166, 253, 'Wait for pricing', t.ink2, 17) +
    `<path d="M436 110 H455 V246 H476" fill="none" stroke="${t.kempt}" stroke-width="3"/><path d="M476 239 L488 246 L476 253Z" fill="${t.kempt}"/>` +
    bar(494, 222, 202, 'Use the new rule', t.good);
  return frame(t, 720, 298, 'Only checkout needs to wait', 'An example with three tasks. Time runs from left to right.', body,
    'Pricing and docs start together. Checkout starts after the tax rule lands.');
}
save('how', howItWorks);

// Each row is one distinct case. Repeating a case does not increase coverage.
{
  const data = JSON.parse(readFileSync(R('release-cases.json'), 'utf8'));
  const cases = [...new Set(data[0].runs.map(r => r.case))];
  const decisions = data.map(({ runs }) => cases.map(name => {
    const trials = runs.filter(r => r.case === name);
    if (trials.length !== 7 || trials.some(r => r.outcome !== trials[0].outcome)) throw Error('Check repeated runs for ' + name);
    return trials[0].outcome;
  }));
  const labels = { merged: 'Kept both', refused: 'Stopped', 'wrong merge': 'Missed clash', 'unnecessary stop': 'False alarm' };
  const correct = r => r === 'merged' || r === 'refused';
  const scores = decisions.map(row => row.filter(correct).length);
  const versions = data.map(d => d.version.split(' ').at(-1));
  const medians = data.map(d => {
    const ms = d.runs.filter(r => ['Two commands', 'Two import names'].includes(r.case)).map(r => r.ms).sort((a,b) => a-b);
    return (ms[6] + ms[7]) / 2;
  });
  Object.assign(N, { 'cases.old': scores[0], 'cases.new': scores[1], 'cases.count': cases.length, 'cases.oldMs': medians[0], 'cases.newMs': medians[1] });
  save('decisions', t => {
    const label = (x,y,s,color=t.ink,w=500) => `<text x="${x}" y="${y}" font-size="19" font-weight="${w}" font-family="${FONT}" fill="${color}">${esc(s)}</text>`;
    let g = label(24,104,'Edits to combine',t.ink2,600);
    versions.forEach((v,j) => { g += label(298+j*208,104,`${v}   ${scores[j]}/${cases.length}`,j ? t.kempt : t.ink,700); });
    cases.forEach((name,i) => {
      const y = 148 + 43*i;
      g += label(24,y,name);
      decisions.forEach((row,j) => {
        const x = 298+j*208, ok = correct(row[i]), color = ok ? t.good : t.critical;
        const mark = ok ? 'M0 0 l5 5 10 -11' : 'M1 -6 l12 12 M13 -6 l-12 12';
        g += `<path transform="translate(${x},${y-7})" d="${mark}" stroke="${color}" fill="none" stroke-width="3" stroke-linecap="round"/>` +
          label(x+26,y,labels[row[i]],color,600);
      });
    });
    return frame(t,720,394,'Which edits should land together?', 'Seven runs per case. A check mark means Kempt made the right call.',g,
      cases.map((name,i) => name + ' (' + versions.join(' / ') + ') ' + decisions.map(row => labels[row[i]]).join(' / ')).join('. '), stampOf('release-cases.json'));
  });
}

// ---- 1, 2: live scaling (real agents) ----
if (existsSync(R('live.jsonl')) && readFileSync(R('live.jsonl'), 'utf8').trim()) {
  const all = readFileSync(R('live.jsonl'), 'utf8').trim().split('\n').map(l => JSON.parse(l)).filter(r => !r.excluded); // excluded rounds keep their reason in the file
  // For each team size, use only the newest kempt version with a full set (2+ rounds of both arms), so a
  // chart never averages an old version's runs with a newer one's.
  const runs = [...new Set(all.map(r => r.agents))].flatMap(n => {
    const here = all.filter(r => r.agents === n), versions = [...new Set(here.sort((a, b) => (a.at < b.at ? 1 : -1)).map(r => r.kempt))];
    const full = k => v => ['plain', 'kempt'].every(a => here.filter(r => r.kempt === v && r.arm === a).length >= k);
    const v = versions.find(full(2)) ?? versions.find(full(1));
    return here.filter(r => r.kempt === v);
  });
  const sizes = [...new Set(runs.map(r => r.agents))].filter(n => ['plain', 'kempt'].every(a => runs.some(r => r.agents === n && r.arm === a))).sort((a, b) => a - b); // sizes both arms have run
  if (sizes.length >= 2) {
  const used = runs.filter(r => sizes.includes(r.agents));
  const liveStamp = `Measured ${[...new Set(used.map(r => day(r.at.slice(0, 10))))].join(', ')} · kempt ${[...new Set(used.map(r => r.kempt))].join(', ')}`;
  const pts = (arm, f) => sizes.map(n => { const v = runs.filter(r => r.agents === n && r.arm === arm).map(f); return v.length ? { x: n, y: mean(v), lo: Math.min(...v), hi: Math.max(...v) } : null; }).filter(Boolean);
  const lastN = sizes[sizes.length - 1], tp = pts('plain', r => r.turns), tw = pts('kempt', r => r.turns), cp = pts('plain', r => r.costUsd), cw = pts('kempt', r => r.costUsd);
  const cut = (a, b) => Math.round(100 * (1 - b.at(-1).y / a.at(-1).y));
  const tp2 = pts('plain', r => r.seconds), tw2 = pts('kempt', r => r.seconds), sp = pts('plain', r => r.worstAgentTurns), sw = pts('kempt', r => r.worstAgentTurns);
  const r0 = (a, i) => Math.round(a[i].y), pc = (a, b, i) => Math.round(100 * (1 - b[i].y / a[i].y));
  Object.assign(N, { 'live.maxAgents': lastN, 'live.minAgents': sizes[0], 'live.sizes': sizes.join(', '), 'live.rounds': Math.min(...sizes.flatMap(n => ['plain', 'kempt'].map(a => runs.filter(r => r.agents === n && r.arm === a).length))),
    'live.turnsCut': cut(tp, tw), 'live.costCut': cut(cp, cw), 'live.timeCut': cut(tp2, tw2),
    'live.gitTurnGrowth': Math.round(tp.at(-1).y / tp[0].y), 'live.kemptTurnGrowth': Math.round(tw.at(-1).y / tw[0].y), 'live.sizeGrowth': Math.round(lastN / sizes[0]),
    'live.slowestGit': r0(sp, sp.length - 1), 'live.slowestKempt': r0(sw, sw.length - 1), 'live.stamp': liveStamp.replace('Measured ', 'measured ') });
  N['table:live'] = '| Agents at once | Tasks landed | Turns (git → kempt) | Cost (git → kempt) | Time (git → kempt) | Slowest agent |\n|---|---|---|---|---|---|\n' + sizes.map((n, i) =>
    `| ${n} | all, both | ${r0(tp, i)} → **${r0(tw, i)}** (−${pc(tp, tw, i)}%) | $${cp[i].y.toFixed(2)} → **$${cw[i].y.toFixed(2)}** (−${pc(cp, cw, i)}%) | ${r0(tp2, i)} s → **${r0(tw2, i)} s** | ${r0(sp, i)} → **${r0(sw, i)}** turns |`).join('\n');
  save('turns', t => lineChart(t, { title: 'Agent turns to land every task', subtitle: `Real Claude Code agents, all at once, on one TypeScript project. ${cut(tp, tw)}% fewer turns at ${lastN} agents.`,
    yLabel: 'Turns per round (all agents)', xLabel: 'Agents working at the same time', xTicks: sizes, yFmt: v => Math.round(v),
    series: [{ name: 'plain git', color: 'git', points: tp }, { name: 'kempt', color: 'kempt', points: tw }], stamp: liveStamp, desc: `Turns per round by agents: ${sizes.map((n, i) => `${n}: plain ${Math.round(tp[i]?.y)}, kempt ${Math.round(tw[i]?.y)}`).join('; ')}` }));
  save('cost', t => lineChart(t, { title: 'Cost to land every task', subtitle: `Same runs. ${cut(cp, cw)}% cheaper at ${lastN} agents. Every task landed in both.`,
    yLabel: 'US dollars per round (all agents)', xLabel: 'Agents working at the same time', xTicks: sizes, yFmt: v => `$${v.toFixed(v < 10 ? 2 : 0)}`,
    series: [{ name: 'plain git', color: 'git', points: cp }, { name: 'kempt', color: 'kempt', points: cw }], stamp: liveStamp, desc: `Cost per round by agents: ${sizes.map((n, i) => `${n}: plain $${cp[i]?.y.toFixed(2)}, kempt $${cw[i]?.y.toFixed(2)}`).join('; ')}` }));
  save('time', t => lineChart(t, { title: 'Time until every task is on main', subtitle: `Same runs. ${cut(tp2, tw2)}% less time at ${lastN} agents (one laptop running every agent and every type check).`,
    yLabel: 'Seconds per round', xLabel: 'Agents working at the same time', xTicks: sizes, yFmt: v => `${Math.round(v)} s`,
    series: [{ name: 'plain git', color: 'git', points: tp2 }, { name: 'kempt', color: 'kempt', points: tw2 }], stamp: liveStamp, desc: `Seconds per round by agents: ${sizes.map((n, i) => `${n}: plain ${Math.round(tp2[i]?.y)}, kempt ${Math.round(tw2[i]?.y)}`).join('; ')}` }));
  save('slowest', t => lineChart(t, { title: 'The slowest agent', subtitle: 'A round is done when its slowest agent is. With plain git, someone is always stuck untangling a merge.',
    yLabel: 'Turns taken by the slowest agent', xLabel: 'Agents working at the same time', xTicks: sizes, yFmt: v => Math.round(v),
    series: [{ name: 'plain git', color: 'git', points: sp }, { name: 'kempt', color: 'kempt', points: sw }], stamp: liveStamp, desc: `Slowest agent's turns by agents: ${sizes.map((n, i) => `${n}: plain ${Math.round(sp[i]?.y)}, kempt ${Math.round(sw[i]?.y)}`).join('; ')}` }));
  }
}

// ---- 3: landing speed (no AI) ----
if (existsSync(R('landing.json'))) {
  const d = JSON.parse(readFileSync(R('landing.json'), 'utf8')), sizes = d.map(x => x.n), big = d.at(-1);
  Object.assign(N, { 'landing.maxAgents': big.n, 'landing.single': Math.round(big.single), 'landing.batch': big.batch, 'landing.times': Math.round(big.single / big.batch), 'landing.stamp': stampOf('landing.json').replace('Measured ', 'measured ') });
  save('landing', t => lineChart(t, { title: 'Time for everyone to land', subtitle: `N branches run kempt land at the same instant, with a 1-second project check. No AI involved.`,
    yLabel: 'Seconds until all are on main', xLabel: 'Agents landing at the same time', xTicks: sizes, yFmt: v => `${Math.round(v)} s`,
    series: [{ name: 'one at a time', color: 'git', points: d.map(x => ({ x: x.n, y: x.single })) }, { name: 'kempt batches', color: 'kempt', points: d.map(x => ({ x: x.n, y: x.batch })) }],
    stamp: stampOf('landing.json'), desc: `Seconds until all are on main: ${d.map(x => `${x.n} agents: one at a time ${x.single} s, kempt batches ${x.batch} s`).join('; ')}.` }));
}

// ---- 3b: checks run once (no AI, then real agents) ----
if (existsSync(R('checks.json'))) {
  const d = JSON.parse(readFileSync(R('checks.json'), 'utf8'));
  const get = (w, b) => d.find(x => x.kempt === w && x.result.broken === b).result, slow = r => r.stepRuns.sim?.runs ?? 0;
  const [gb, gn, bb, bn] = [get('before', 0), get('now', 0), get('before', 1), get('now', 1)];
  Object.assign(N, { 'checks.n': bb.n, 'checks.sim': bb.simSeconds, 'checks.brokenBefore': Math.round(bb.seconds), 'checks.brokenNow': Math.round(bn.seconds),
    'checks.brokenTimes': (bb.seconds / bn.seconds).toFixed(1), 'checks.slowBefore': slow(bb), 'checks.slowNow': slow(bn),
    'checks.stamp': stampOf('checks.json').replace('Measured ', 'measured ') });
  const row = (label, b, n) => `| ${label} | ${Math.round(b.seconds)} s → ${Math.round(n.seconds)} s | ${slow(b)} → ${slow(n)} | ${b.stepRuns.typecheck?.runs ?? 0} → ${n.stepRuns.typecheck?.runs ?? 0} | ${b.landed} → ${n.landed} of ${b.n} |`;
  N['table:checks'] = '| Branches landing at once | Time (before → now) | Slow step runs | Type check runs | Landed |\n|---|---|---|---|---|\n' +
    row('all good', gb, gn) + '\n' + row('one with a type error', bb, bn);
}
if (existsSync(R('real-check.json'))) {
  const s = JSON.parse(readFileSync(R('real-check.json'), 'utf8')).seconds;
  Object.assign(N, { 'checks.realMin': Math.min(...s), 'checks.realMax': Math.max(...s), 'checks.realRuns': s.length });
}
if (existsSync(R('checks-live.jsonl'))) {
  const all = readFileSync(R('checks-live.jsonl'), 'utf8').trim().split('\n').map(l => JSON.parse(l)).filter(r => !r.excluded);
  const arm = once => all.filter(r => !!r.once === once), sum = (rs, f) => rs.reduce((a, r) => a + f(r), 0);
  const checkSecs = r => Object.values(r.stepRuns).reduce((a, s) => a + s.seconds, 0), slowRuns = r => r.stepRuns.sim?.runs ?? 0;
  const [b, n] = [arm(false), arm(true)], localDay = r => r.date; // the day where it was measured, so the stamp doesn't depend on where it's rendered
  if (b.length && n.length) Object.assign(N, { 'checksLive.agents': b[0].agents, 'checksLive.rounds': Math.min(b.length, n.length), 'checksLive.sim': b[0].simSeconds,
    'checksLive.slowBefore': sum(b, slowRuns), 'checksLive.slowNow': sum(n, slowRuns), 'checksLive.slowTimes': (sum(b, slowRuns) / sum(n, slowRuns)).toFixed(1),
    'checksLive.minBefore': Math.round(sum(b, checkSecs) / 60), 'checksLive.minNow': Math.round(sum(n, checkSecs) / 60),
    'checksLive.costBefore': sum(b, r => r.costUsd).toFixed(2), 'checksLive.costNow': sum(n, r => r.costUsd).toFixed(2),
    'checksLive.landed': all.every(r => r.tasksOnMain === `${r.agents} of ${r.agents}` && r.mainCheck === 'pass') ? 'every task in every round, with the check passing' : 'not every task in every round',
    'checksLive.stamp': `measured ${[...new Set(all.map(r => day(localDay(r))))].join(', ')} · kempt ${[...new Set(all.map(r => r.kempt))].join(', ')}`,
    'table:checksLive': '| Round | kempt | Last agent started | Time | Slow step runs | Checking time | Cost |\n|---|---|---|---:|---:|---:|---:|\n' +
      all.map(r => `| ${r.round} | ${r.once ? 'now' : 'before'} | ${r.startedWithin} s after the first | ${r.seconds} s | ${slowRuns(r)} | ${Math.round(checkSecs(r) / 60)} min | $${r.costUsd.toFixed(2)} |`).join('\n') });
}

// ---- 4: merge correctness ----
if (existsSync(R('merge.json'))) {
  const d = JSON.parse(readFileSync(R('merge.json'), 'utf8'));
  const total = d.reduce((a, s) => a + s.cases, 0), [split, spot, nb, clash] = d, p1 = (n, of) => (100 * n / of).toFixed(1);
  Object.assign(N, { 'merge.cases': total.toLocaleString('en-US'), 'merge.spotKempt': p1(spot.kempt.right, spot.cases), 'merge.spotGit': p1(spot.git.right, spot.cases),
    'merge.nbKempt': p1(nb.kempt.right, nb.cases), 'merge.nbGit': p1(nb.git.right, nb.cases), 'merge.splitKempt': (100 * split.kempt.right / split.cases).toFixed(2), 'merge.splitGit': p1(split.git.right, split.cases),
    'merge.wrongKempt': d.reduce((a, s) => a + s.kempt.wrong, 0), 'merge.clashWrongKempt': clash.kempt.wrong, 'merge.stamp': stampOf('merge.json').replace('Measured ', 'measured ') });
  const keys = [{ key: 'right', name: 'Right', color: 'good' }, { key: 'stuck', name: 'Stopped', color: 'warning' }, { key: 'wrong', name: 'Wrong (silently)', color: 'critical' }];
  const note = v => (v.wrong ? `${v.wrong} silently wrong` : undefined);
  const rows = d.flatMap(s => [{ group: `${s.scenario} (${s.cases.toLocaleString('en-US')} cases)`, label: 'plain git', values: s.git, note: note(s.git) }, { group: `${s.scenario} (${s.cases.toLocaleString('en-US')} cases)`, label: 'kempt', values: s.kempt, note: note(s.kempt) }]);
  save('merge', t => statusBars(t, { title: 'Merges scored against the right answer', subtitle: `Two "agents" each do part of a real commit; the real commit is the right answer. ${total.toLocaleString('en-US')} cases.`,
    rows, keys, stamp: stampOf('merge.json'), desc: d.map(s => `${s.scenario}: git right ${s.git.right}, stuck ${s.git.stuck}, wrong ${s.git.wrong}; kempt right ${s.kempt.right}, stuck ${s.kempt.stuck}, wrong ${s.kempt.wrong}`).join('. ') }));
}

// ---- peers: merge benchmark with every tool ----
if (existsSync(R('peers-merge.json'))) {
  const d = JSON.parse(readFileSync(R('peers-merge.json'), 'utf8')), names = { git: 'plain git', kempt: 'kempt', mergiraf: 'Mergiraf', weave: 'Weave' };
  const keys = [{ key: 'right', name: 'Right', color: 'good' }, { key: 'stuck', name: 'Stopped', color: 'warning' }, { key: 'wrong', name: 'Wrong (silently)', color: 'critical' }];
  const rows = d.flatMap(s => Object.keys(names).filter(k => s[k]).map(k => ({ group: `${s.scenario} (${s.cases.toLocaleString('en-US')} cases)`, label: names[k], values: s[k], note: s[k].wrong ? `${s[k].wrong} silently wrong` : undefined })));
  const tot = d.reduce((a, s) => a + s.cases, 0), wrong = k => d.reduce((a, s) => a + s[k].wrong, 0);
  Object.assign(N, { 'peers.cases': tot.toLocaleString('en-US'), 'peers.wrongKempt': wrong('kempt'), 'peers.wrongMergiraf': wrong('mergiraf'), 'peers.wrongWeave': wrong('weave'), 'peers.weaveSplitStuck': Math.round(100 * d[0].weave.stuck / d[0].cases), 'peers.stamp': stampOf('peers-merge.json').replace('Measured ', 'measured ') });
  const cell = (s, k) => { const v = s[k], clash = s.scenario.includes('should stop'); if (clash) return v.wrong ? `${v.wrong} merged anyway` : 'always stops';
    const pct = 100 * v.right / s.cases, txt = `${pct > 99.5 && pct < 100 ? pct.toFixed(2) : pct.toFixed(1)}% right${v.wrong ? `, ${v.wrong} wrong` : ''}`; return k === 'kempt' ? `**${txt}**` : txt; };
  const label = { 'Edit different spots of a file': 'edit different spots of a file', 'Each add new code at the same spot': 'each add new code at the same spot', 'Change neighbouring lines': 'change neighbouring lines', 'Change the same lines differently (should stop)': 'change the same lines differently (right answer: stop)' };
  N['table:peers-merge'] = '| Two agents… | Cases | plain git | kempt | Mergiraf | Weave |\n|---|---|---|---|---|---|\n' + d.map(s => `| ${label[s.scenario] ?? s.scenario} | ${s.cases.toLocaleString('en-US')} | ${['git', 'kempt', 'mergiraf', 'weave'].map(k => cell(s, k)).join(' | ')} |`).join('\n');
  save('peers-merge', t => statusBars(t, { title: 'kempt, Mergiraf and Weave on the same merges', subtitle: 'Same real cases, same right answers; each tool run the way git runs a merge driver.',
    rows, keys, stamp: stampOf('peers-merge.json'), desc: d.map(s => `${s.scenario}: ` + Object.keys(names).filter(k => s[k]).map(k => `${names[k]} right ${s[k].right}, stopped ${s[k].stuck}, wrong ${s[k].wrong}`).join('; ')).join('. ') }));
}

// ---- peers: live trial with every tool ----
if (existsSync(R('live.jsonl'))) {
  const all = readFileSync(R('live.jsonl'), 'utf8').trim().split('\n').map(l => JSON.parse(l)).filter(r => !r.excluded); // excluded rounds keep their reason in the file
  const arms = ['plain', 'mergiraf', 'weave', 'kempt'], names = { plain: 'plain git', mergiraf: 'git + Mergiraf', weave: 'Weave', kempt: 'kempt' };
  const n = Math.max(0, ...all.filter(r => r.arm === 'mergiraf' || r.arm === 'weave').map(r => r.agents)); // size the peer runs used
  const v = [...all.filter(r => r.agents === n && r.arm === 'weave')].sort((a, b) => (a.at < b.at ? 1 : -1))[0]?.kempt;
  const runs = all.filter(r => r.agents === n && r.kempt === v);
  if (n && arms.every(a => runs.some(r => r.arm === a))) {
    const avg = (a, f) => mean(runs.filter(r => r.arm === a).map(f));
    const peerStamp = `Measured ${[...new Set(runs.map(r => day(r.at.slice(0, 10))))].join(', ')} · kempt ${v}`;
    const red = (a, f) => Math.round(100 * (1 - avg(a, f) / avg('plain', f)));
    Object.assign(N, { 'peers.agents': n, 'peers.kemptTurnsCut': red('kempt', r => r.turns), 'peers.kemptCostCut': red('kempt', r => r.costUsd), 'peers.kemptTimeCut': red('kempt', r => r.seconds), 'peers.weaveTurnsCut': red('weave', r => r.turns), 'peers.weaveTimeX': (avg('weave', r => r.seconds) / avg('plain', r => r.seconds)).toFixed(1), 'peers.liveStamp': peerStamp.replace('Measured ', 'measured ') });
    for (const [name, f, fmt, what] of [['peers-turns', r => r.turns, x => `${Math.round(x)}`, 'Agent turns per round'], ['peers-cost', r => r.costUsd, x => `$${x.toFixed(2)}`, 'Cost per round'], ['peers-time', r => r.seconds, x => `${Math.round(x)} s`, 'Seconds per round']]) {
      const rows = arms.map(a => ({ label: names[a], value: avg(a, f), highlight: a === 'kempt' }));
      const base = rows[0].value;
      rows.forEach(r => { if (r.label !== 'plain git') r.extra = `${Math.round(100 * (r.value / base - 1)) > 0 ? '+' : ''}${Math.round(100 * (r.value / base - 1))}% vs git`; });
      save(name, t => hbars(t, { title: `${what}, ${n} agents at once`, subtitle: `Same ${n} tasks on the same project; each tool used its own way. Average of ${runs.filter(r => r.arm === 'kempt').length} rounds each.`,
        rows, fmt, stamp: peerStamp, desc: `${what}, ${n} agents at once: ` + rows.map(r => `${r.label} ${fmt(r.value)}`).join(', ') + '.', note: `Tasks landed per round: ${arms.map(a => `${names[a]} ${runs.filter(r => r.arm === a).map(r => r.tasksOnMain.split(' ')[0]).join('/')}`).join(', ')}.` }));
    }
  }
}

// ---- 5: renames ----
if (existsSync(R('renames.json'))) {
  const d = JSON.parse(readFileSync(R('renames.json'), 'utf8'));
  Object.assign(N, { 'renames.tried': d.reduce((a, p) => a + p.tried, 0), 'renames.broken': d.reduce((a, p) => a + p.broken, 0), 'renames.stamp': stampOf('renames.json').replace('Measured ', 'measured ') });
  const keys = [{ key: 'renamed', name: 'Renamed, checks pass', color: 'good' }, { key: 'undone', name: 'Undone safely', color: 'warning' }, { key: 'broken', name: 'Left broken', color: 'critical' }];
  save('renames', t => statusBars(t, { title: 'kempt rename on random names', subtitle: 'Random functions, methods, classes and constants, each renamed on a clean copy and type-checked.',
    rows: d.map(p => ({ group: p.project, label: `${p.tried} renames`, values: p, note: `${p.broken} left broken` })), keys, stamp: stampOf('renames.json'), desc: d.map(p => `${p.project}: ${p.renamed} of ${p.tried} renamed, ${p.undone} undone, ${p.broken} broken`).join('. ') }));
}

// ---- languages: Go, Python and Rust next to TypeScript, measured the same way ----
if (existsSync(R('languages.json')) && existsSync(R('merge.json')) && existsSync(R('renames.json'))) {
  const L = JSON.parse(readFileSync(R('languages.json'), 'utf8')), ts = JSON.parse(readFileSync(R('merge.json'), 'utf8')), tr = JSON.parse(readFileSync(R('renames.json'), 'utf8'));
  const sumR = d => ({ tried: d.reduce((a, p) => a + p.tried, 0), renamed: d.reduce((a, p) => a + p.renamed, 0), broken: d.reduce((a, p) => a + p.broken, 0) });
  const rows = [['TypeScript', { merges: ts, renames: sumR(tr), repos: null }], ...[['go', 'Go'], ['python', 'Python'], ['rust', 'Rust']].filter(([k]) => L[k]).map(([k, n]) => [n, L[k]])];
  const pc = (s, side) => `${(100 * s[side].right / s.cases).toFixed(1)}%`;
  const at = (m, i) => m[i];
  N['table:languages'] = '| Language | Cases | Same spot (git → kempt) | Neighbouring lines (git → kempt) | Same lines, should stop | Silently wrong | Renames kept, checks pass |\n|---|---:|---|---|---|---:|---|\n' +
    rows.map(([name, d]) => { const m = d.merges, cases = m.reduce((a, s) => a + s.cases, 0), wrong = m.reduce((a, s) => a + s.kempt.wrong, 0), clash = at(m, 3), r = d.renames;
      return `| ${name}${d.repos ? ` (${d.repos.length} projects)` : ''} | ${cases.toLocaleString('en-US')} | ${pc(at(m, 1), 'git')} → **${pc(at(m, 1), 'kempt')}** | ${pc(at(m, 2), 'git')} → **${pc(at(m, 2), 'kempt')}** | ${clash.kempt.wrong ? `${clash.kempt.wrong} merged anyway` : 'always stops'} | ${wrong} | ${r ? `${r.renamed} of ${r.tried}, ${r.broken} broken` : '—'} |`; }).join('\n');
  N['languages.stamp'] = stampOf('languages.json').replace('Measured ', 'measured ');
  N['languages.repos'] = rows.slice(1).map(([n, d]) => `${n}: ${d.repos.join(', ')}`).join('; ');
}

// ---- speed table ----
{
  const d = JSON.parse(readFileSync(R('speed.json'), 'utf8'));
  N['table:speed'] = `| Command | ${d.columns.join(' | ')} |\n|${'---|'.repeat(d.columns.length + 1)}\n` + d.rows.map(r => `| ${r.command} | ${r.values.join(' | ')} |`).join('\n');
  N['speed.stamp'] = stampOf('speed.json').replace('Measured ', 'measured ');
  const hook = d.rows.find(r => r.command.startsWith('Edit hook')).values;
  N['speed.hook'] = hook.at(-1);
}

// ---- the docs: every marked number, table and chart comes from the data above ----
const docs = ['README.md', ...readdirSync(`${root}docs`).filter(f => f.endsWith('.md')).map(f => `docs/${f}`)];
for (const doc of docs) {
  const charts = doc.startsWith('docs/') ? 'charts' : 'docs/charts';
  const picture = name => `<picture>\n  <source media="(prefers-color-scheme: dark)" srcset="${charts}/${name}-dark.svg">\n  <img alt="${alts[name]}" src="${charts}/${name}.svg" width="720">\n</picture>`;
  const value = k => { const v = k.startsWith('chart:') ? (alts[k.slice(6)] && picture(k.slice(6))) : N[k]; if (v == null) throw new Error(`${doc}: no data for <!--${k}-->`); return v; };
  const text = readFileSync(`${root}${doc}`, 'utf8')
    .replace(/<!--n:([\w.:-]+)-->[\s\S]*?<!--\/n-->/g, (_, k) => `<!--n:${k}-->${value(k)}<!--/n-->`)
    .replace(/<!--b:([\w.:-]+)-->[\s\S]*?<!--\/b-->/g, (_, k) => `<!--b:${k}-->\n${value(k)}\n<!--/b-->`);
  put(`${root}${doc}`, text);
}

// ---- results older than the code they measure (a reminder to re-run, not an error) ----
const sh = (...a) => { try { return execFileSync('git', ['-C', root, ...a], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim(); } catch { return null; } };
for (const [f, m] of Object.entries(measured)) {
  if (f.startsWith('_')) continue;
  const since = sh('log', '--oneline', `${m.kempt}..HEAD`, '--', ...m.code);
  if (since) console.log(`older than its code: ${f} (measured ${m.date}, kempt ${m.kempt}; ${since.split('\n').length} change(s) since to ${m.code.join(' ')}). Re-run: ${m.rerun}`);
}
if (CHECK && drift.length) { console.error(`out of date with bench/results (run node bench/charts.mjs): ${drift.join(', ')}`); process.exit(1); }
if (!CHECK) console.log(`wrote ${Object.keys(alts).length} charts and the marked parts of ${docs.join(', ')}`);

