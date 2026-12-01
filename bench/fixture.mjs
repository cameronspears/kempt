// Writes a stand-in for the files parallel agents fight over: one huge class (like a
// game's main file, 600 methods) and a shared notes file every agent appends to.
import { writeFileSync } from 'node:fs';
import { join } from 'node:path';

const dir = process.argv[2] || '.';
const method = i => `  m${i}(x: number) {\n    return x * ${i};\n  }\n`;
const body = [
  '// Stand-in for a big shared file: one class that every agent ends up editing.',
  'type BuildDef = { key: string; w?: number; h?: number };',
  '',
  'export class Game {',
  '  units: number[] = [];',
  ...Array.from({ length: 300 }, (_, i) => method(i).trimEnd()),
  '  // Top-left cell for a structure centred under the mouse, and whether it may go there.',
  '  placeAt(d: BuildDef, at?: [number, number]): [number, number, boolean] {',
  '    let cx = Math.floor((at?.[0] ?? 0) / 16), cy = Math.floor((at?.[1] ?? 0) / 16), ok = true;',
  '    let explored = true;',
  '    if (!explored || !d.key) ok = false;',
  '    return [cx, cy, ok];',
  '  }',
  '  build(d: BuildDef) {',
  '    const [x, y, ok] = this.placeAt(d);',
  '    return ok ? [x, y] : null;',
  '  }',
  ...Array.from({ length: 300 }, (_, i) => method(i + 300).trimEnd()),
  '}',
  '',
  'export function helper() {',
  '  return 1;',
  '}',
  '',
].join('\n');
writeFileSync(join(dir, 'game.ts'), body);
writeFileSync(join(dir, 'NOTES.md'), '# Notes\n\n## Ideas\n\n- start small\n\n## Rules every agent follows\n\n- keep it simple\n');
