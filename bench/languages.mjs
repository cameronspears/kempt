// Go, Python and Rust, measured the way TypeScript was: real commits of pinned public repos (and
// kempt's own history for Go), each split between two "agents" and scored against the real commit
// (bench/split.mjs, bench/stuck.mjs), plus random renames type-checked by the compiler
// (bench/renames.mjs; Python has no compiler, so there its own tests and an undefined-name scan
// are the check, run from a virtualenv made in the clones' folder). Writes bench/results/languages.json.
// Usage: node bench/languages.mjs <dir for the clones> [--no-renames]
import { execFileSync } from 'node:child_process';
import { existsSync, writeFileSync, mkdirSync, rmSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
const root = fileURLToPath(new URL('..', import.meta.url)), dir = process.argv[2];
if (!dir) { console.error('usage: node bench/languages.mjs <dir for the clones> [--no-renames]'); process.exit(1); }
mkdirSync(dir, { recursive: true });
const REPOS = { // name, url, the commit the cases come from (pinned, so they never change)
  go: [['kempt', root, '122e58f'], ['cobra', 'https://github.com/spf13/cobra', 'adbc8813901bba65827259daa8e22ff94ec1f30e'],
    ['bubbletea', 'https://github.com/charmbracelet/bubbletea', 'f1c10be822359ffdfe10c369bd33caaad9dbb0d4'],
    ['fzf', 'https://github.com/junegunn/fzf', '4ed1e6e8ce1d92845c2639cd7a6c7d8246f46238'],
    ['client_golang', 'https://github.com/prometheus/client_golang', '4d062752e5d67f8674b6c03b826bc450ac151d99'],
    ['viper', 'https://github.com/spf13/viper', '528f7416c4b56a4948673984b190bf8713f0c3c4'],
    ['hugo', 'https://github.com/gohugoio/hugo', '52d351d0f8becd504a13248f0567b0ccb6244550']],
  python: [['requests', 'https://github.com/psf/requests', '76dfda3dbbe33933fa68700320ad889a3b97aa6a'],
    ['click', 'https://github.com/pallets/click', '08b803cf32ceb2ae6a772c62d5da42757a897d44'],
    ['flask', 'https://github.com/pallets/flask', '49943b5a94413a530761350f04e896f76e8d620e'],
    ['httpx', 'https://github.com/encode/httpx', 'e347fb5e93b91f7cf63a575f595f33db8d90fe20']],
  rust: [['fd', 'https://github.com/sharkdp/fd', 'e6d20995b0a95f1133649c71d4f40e018bb9172f'],
    ['ripgrep', 'https://github.com/BurntSushi/ripgrep', '3e85c6c148fdce38a99ceeb9d2780dc7b03b4a4f'],
    ['bat', 'https://github.com/sharkdp/bat', '384e666778651a82d18f896698b2983ecdcf054a'],
    ['axum', 'https://github.com/tokio-rs/axum', '42236ec2c233195154e22a454ba76af4cf7e35ac']],
};
const KIND = { go: String.raw`\.(go)$`, python: String.raw`\.(pyi?)$`, rust: String.raw`\.(rs)$` };
const RENAMES = { go: ['kempt', 'cobra', 'fzf', 'client_golang'], rust: ['fd'], python: ['click'] }; // each rename is checked
const PATS = { go: '*.go', rust: '*.rs', python: '*.py' };
const pyCheck = clone => { // Python: no undefined names, and the project's tests pass
  const py = `${dir}/venv/bin/python`;
  if (!existsSync(py)) { run('python3', ['-m', 'venv', `${dir}/venv`]); run(py, ['-m', 'pip', 'install', '-q', 'pytest', 'pyflakes']); }
  run(py, ['-m', 'pip', 'install', '-q', '-e', clone]);
  return `! ${py} -m pyflakes . | grep 'undefined name' && ${py} -m pytest -q -x -p no:cacheprovider`;
};
const run = (cmd, args, env = {}) => execFileSync(cmd, args, { cwd: root, encoding: 'utf8', maxBuffer: 1 << 28, env: { ...process.env, ...env } });
const clone = (name, url, sha) => {
  const d = `${dir}/${name}`;
  if (!existsSync(`${d}/.git`)) run('git', ['clone', '-q', url, d]);
  run('git', ['-C', d, 'checkout', '-q', '--detach', sha]);
  return d;
};
const scenarios = { split: 'Edit different spots of a file', 'same-spot': 'Each add new code at the same spot', neighbours: 'Change neighbouring lines', 'true-clash': 'Change the same lines differently (should stop)' };
const out = {};
for (const [lang, repos] of Object.entries(REPOS)) {
  const tot = Object.fromEntries(Object.keys(scenarios).map(k => [k, { cases: 0, git: { right: 0, stuck: 0, wrong: 0 }, kempt: { right: 0, stuck: 0, wrong: 0 } }]));
  const add = (k, cases, g, w) => { tot[k].cases += cases; for (const v of ['right', 'stuck', 'wrong']) { tot[k].git[v] += g[v]; tot[k].kempt[v] += w[v]; } };
  for (const [name, url, sha] of repos) {
    const d = clone(name, url, sha);
    for (const script of ['split', 'stuck']) {
      const line = run('node', [`bench/${script}.mjs`, d, '300'], { KIND: KIND[lang] }).split('\n').find(l => l.startsWith('JSON '));
      const j = JSON.parse(line.slice(5));
      if (j.score) add('split', j.cases, j.score.git, j.score.kempt);
      if (j.res) for (const [k, r] of Object.entries(j.res)) add(k, r.cases, r.git, r.kempt);
    }
    console.log(`${lang} ${name}: scored`);
  }
  out[lang] = { repos: repos.map(r => r[0]), merges: Object.entries(tot).map(([k, v]) => ({ scenario: scenarios[k], ...v })) };
  if (RENAMES[lang] && !process.argv.includes('--no-renames')) {
    out[lang].renames = { tried: 0, renamed: 0, refused: 0, undone: 0, broken: 0, projects: RENAMES[lang] };
    for (const name of RENAMES[lang]) {
      const [, url, sha] = repos.find(r => r[0] === name), d = `${dir}/rename-${name}`;
      rmSync(d, { recursive: true, force: true });
      run('git', ['clone', '-q', clone(name, url, sha), d]); run('git', ['-C', d, 'checkout', '-q', '--detach', sha]);
      if (lang === 'python') run('git', ['-C', d, 'config', 'kempt.check', pyCheck(d)]);
      const r = JSON.parse(run('node', ['bench/renames.mjs', d, lang === 'go' ? '40' : '20'], { PATS: PATS[lang] }).split('\n')[0]);
      for (const k of ['tried', 'renamed', 'refused', 'undone', 'broken']) out[lang].renames[k] += r[k];
      console.log(`${lang} ${name}: ${r.renamed} of ${r.tried} renamed, ${r.undone} undone, ${r.broken} broken`);
    }
  }
}
writeFileSync(`${root}bench/results/languages.json`, JSON.stringify(out, null, 1) + '\n');
run('node', ['bench/measured.mjs', 'languages.json']);
console.log('wrote bench/results/languages.json');
