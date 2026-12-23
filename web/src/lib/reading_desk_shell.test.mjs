import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const read = (p) => readFileSync(fileURLToPath(new URL(`../${p}`, import.meta.url)), 'utf8');

test('App routes view "reading" to ReadingDeskView with navigation callbacks', () => {
  const app = read('App.svelte');
  assert.match(app, /type PrimaryView = 'reading'/);
  assert.match(app, /route\.view === 'reading'\s*\}[\s\S]*?<ReadingDeskView/);
  assert.match(app, /onSelectWork=\{openBook\}/);
  assert.match(app, /onOpenStats=\{\(\) => navigateView\('stats'\)\}/);
  assert.match(app, /onOpenImport=\{\(\) => navigateSettings\('data'\)\}/);
});

test('Reading Desk reuses UpNextQueue behind Reorder and its helpers', () => {
  const desk = read('components/ReadingDeskView.svelte');
  assert.match(desk, /import UpNextQueue/);
  assert.match(desk, /\{:else if reorder\}\s*<UpNextQueue/);
  assert.match(desk, /\{reorder \? 'Done' : 'Reorder'\}/);
  for (const fn of ['nextInSeries', 'tbrRediscovery', 'yearPulse', 'isEmptyLibrary', 'formatUpNextBadge']) {
    assert.match(desk, new RegExp(fn));
  }
  assert.match(desk, /\+ Add your first book/);
  assert.match(desk, /See all TBR →/);
  assert.match(read('components/CoverRail.svelte'), /scrollFadeState/);
});
