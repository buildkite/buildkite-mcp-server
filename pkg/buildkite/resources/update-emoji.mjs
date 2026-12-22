// Run with Node and ImageMagick 7. The widget cannot fetch images at runtime.
import {execFileSync} from 'node:child_process';
import {mkdtempSync, readFileSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';

const version = '2.0.1049';
const dir = mkdtempSync(join(tmpdir(), 'buildkite-emojis-'));
try {
  const archive = execFileSync('npm', ['pack', `@buildkite/emojis@${version}`, '--silent', '--ignore-scripts'], {cwd: dir, encoding: 'utf8'});
  execFileSync('tar', ['xzf', archive.trim()], {cwd: dir});
  const root = join(dir, 'package');
  const catalog = kind => JSON.parse(readFileSync(join(root, `img-${kind}-64.json`), 'utf8'));
  const emoji = [];
  for (const {name, aliases, unicode} of catalog('apple')) {
    const glyph = String.fromCodePoint(...unicode.split('-').map(hex => parseInt(hex, 16)));
    emoji.push([glyph, name, ...aliases]);
  }
  for (const {name, aliases, image} of catalog('buildkite')) {
    // Keep one frame at twice the display size.
    const icon = execFileSync('magick', [join(root, image) + '[0]', '-resize', '28x28', '-strip', 'webp:-']);
    emoji.push(['data:image/webp;base64,' + icon.toString('base64'), name, ...aliases]);
  }
  const file = new URL('failure-summary.html', import.meta.url);
  const html = readFileSync(file, 'utf8');
  const rows = emoji.map(entry => JSON.stringify(entry)).join(',\n    ');
  const block = /^  const stepEmoji = [\s\S]*?;$/m;
  if (!block.test(html)) throw new Error('Cannot find the step emoji catalog');
  writeFileSync(file, html.replace(block, () => `  const stepEmoji = [\n    ${rows}\n  ];`));
} finally {
  rmSync(dir, {recursive: true});
}
