import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const read = (p) => readFileSync(fileURLToPath(new URL(`../${p}`, import.meta.url)), 'utf8');

test('Book Detail Up Next button sits in Your reading state as a secondary button', () => {
  const drawer = read('components/BookDetailDrawer.svelte');
  const start = drawer.indexOf('id="reading-state-label"');
  assert.ok(start !== -1, 'reading state heading must exist');
  const section = drawer.slice(drawer.lastIndexOf('<section', start), drawer.indexOf('</section>', start));
  assert.match(section, /onclick=\{toggleUpNext\}/);
  assert.match(section, /disabled=\{upNextBusy\}/);
  assert.match(section, /aria-pressed=\{Boolean\(detail\.up_next_position\)\}/);
  assert.match(section, /class="btn-secondary min-h-11 px-3 text-sm"/);
  assert.match(section, /'Add to Up Next'/);
  assert.match(section, /`\$\{formatUpNextBadge\(detail\.up_next_position\)\} · Remove`/);
  assert.doesNotMatch(section, /'\+ Up Next'/);
  assert.doesNotMatch(section, /btn-quiet/);
});

test('Book Detail Up Next toggle keeps the queue mutation flow', () => {
  const drawer = read('components/BookDetailDrawer.svelte');
  assert.match(drawer, /async function toggleUpNext\(\)/);
  assert.match(drawer, /api\(`\/api\/v1\/up-next\/\$\{encodeURIComponent\(id\)\}`, \{ method: 'DELETE' \}\)/);
  assert.match(drawer, /api\('\/api\/v1\/up-next', \{ method: 'POST', body: JSON\.stringify\(\{ work_id: id \}\) \}\)/);
});
