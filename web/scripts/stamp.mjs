// Writes dist/source.sha256: a hash of every file the build reads, and dist/dist.sha256: a hash of every file the
// build wrote. web/fresh_test.go computes the same hashes, so a source change with no rebuild, or a hand-edited file
// in dist, fails the Go tests.
import { createHash } from 'node:crypto';
import { readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

function walk(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory() ? walk(join(dir, e.name)) : [join(dir, e.name)],
  );
}

const files = [
  'index.html',
  'package.json',
  'package-lock.json',
  'vite.config.ts',
  'tsconfig.json',
  ...walk('src').filter((p) => !p.startsWith('src/test/') && !p.includes('.test.')),
].sort();

function hashOf(list) {
  const h = createHash('sha256');
  for (const f of list) {
    const sum = createHash('sha256').update(readFileSync(f)).digest('hex');
    h.update(`${f}\0${sum}\n`);
  }
  return h.digest('hex');
}

const built = walk('dist')
  .map((p) => p.split('\\').join('/'))
  .filter((p) => p !== 'dist/source.sha256' && p !== 'dist/dist.sha256')
  .sort();

writeFileSync(join('dist', 'source.sha256'), `${hashOf(files)}\n`);
writeFileSync(join('dist', 'dist.sha256'), `${hashOf(built)}\n`);
