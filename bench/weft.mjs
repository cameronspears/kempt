// The benchmarks' way into weft: the compiled program (build it with `go build` at the repo
// root, or point WEFT at another copy), called through `weft debug`.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, writeFileSync, openSync, closeSync } from 'node:fs';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { fileURLToPath } from 'node:url';

export const WEFT = process.env.WEFT || fileURLToPath(new URL('../weft', import.meta.url));
// The input goes through a file, not a pipe: a memory manager that pauses crowds of processes
// (Headroom does) once left a piped hand-off hanging.
const inFile = join(mkdtempSync(join(tmpdir(), 'weft-bench-')), 'in.json');
const debug = (what, input) => {
  writeFileSync(inFile, JSON.stringify(input)); const fd = openSync(inFile, 'r');
  try { return JSON.parse(execFileSync(WEFT, ['debug', what], { stdio: [fd, 'pipe', 'pipe'], encoding: 'utf8', maxBuffer: 1 << 28 })); } finally { closeSync(fd); }
};

export const merge = (path, base, ours, theirs) => debug('merge', { path, base: base ?? '', ours, theirs }); // { text, conflict, how }
export const lineMerge = (ours, base, theirs) => debug('line-merge', { ours, base, theirs }); // git's own: { text, conflict }
export const diff3 = (ours, base, theirs) => debug('diff3', { ours, base, theirs }); // weft's in-process line merge
export const lineDepths = (text, jsx = false, file = '') => debug('depths', { text, jsx, file });
export const splitCode = (text, file = '') => debug('split', { text, file });
export const breaksTogether = (repo, base, mine, main) => debug('breaks', { repo, base, mine, main });
