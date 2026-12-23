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

test('DiscoverRail renders last inside the non-empty branch without Owned badges or sparkles', () => {
  const desk = read('components/ReadingDeskView.svelte');
  assert.match(desk, /import DiscoverRail from '\.\/DiscoverRail\.svelte'/);

  const emptyIdx = desk.indexOf('{#if empty}');
  const elseIdx = desk.indexOf('{:else}', emptyIdx);
  const tbrIdx = desk.indexOf('id="desk-tbr"', elseIdx);
  const discoverIdx = desk.indexOf('<DiscoverRail', elseIdx);
  assert.ok(emptyIdx !== -1 && elseIdx !== -1 && tbrIdx !== -1 && discoverIdx !== -1);
  assert.ok(discoverIdx > elseIdx, 'DiscoverRail must be gated off in the empty-library state');
  assert.ok(discoverIdx > tbrIdx, 'DiscoverRail must render after the From Your TBR rail');

  const rail = read('components/DiscoverRail.svelte');
  assert.match(rail, /\/api\/v1\/discover/);
  assert.match(rail, /\/api\/v1\/discover\/refresh/);
  assert.match(rail, /action:\s*'wishlist'\s*\|\s*'dismiss'/);
  assert.match(rail, /\/api\/v1\/discover\/\$\{encodeURIComponent\(candidate\.id\)\}\/\$\{action\}/);
  assert.match(rail, /<BookCover\b/);
  assert.match(rail, /<CoverRail\b/);
  assert.match(rail, /applyRefreshState/);
  assert.match(rail, /removeCandidate/);
  assert.match(rail, /restoreCandidate/);
  assert.match(rail, /discoverStatusCopy/);
  assert.match(rail, /feedback\.error/);
  assert.match(rail, /min-h-11/);

  assert.doesNotMatch(rail, /\bOwned\b/);
  assert.doesNotMatch(rail, /AudiobookIndicator/);
  assert.doesNotMatch(rail, /sparkle|✨/i);
  assert.doesNotMatch(rail, /alert-error/);
  assert.doesNotMatch(rail, /#[0-9a-fA-F]{3,8}\b/);
  assert.doesNotMatch(rail, /gradient/i);
});
