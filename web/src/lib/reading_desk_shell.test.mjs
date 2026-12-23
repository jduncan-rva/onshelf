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

test('Empty Up Next offers Browse TBR CTA and unread rails wire UpNextToggle without gaps', () => {
  const desk = read('components/ReadingDeskView.svelte');

  // Empty Up Next CTA wired to onOpenTbr.
  const upNextSection = desk.slice(desk.indexOf('id="desk-upnext"'), desk.indexOf('id="desk-series"'));
  assert.match(
    upNextSection,
    /\{:else if \(upNext\.data \?\? \[\]\)\.length === 0\}[\s\S]*?<button[^>]*class="btn-secondary touch-target min-h-11"[^>]*onclick=\{onOpenTbr\}[^>]*>Browse TBR<\/button>/
  );

  // Toggle imports, position map derived from upNext.data, and added/removed handling.
  assert.match(desk, /import UpNextToggle from '\.\/UpNextToggle\.svelte'/);
  assert.match(desk, /compactAfterRemoval[\s\S]*removeWorkFromQueue/);
  assert.match(desk, /let upNextPositions = \$derived\(\s*new Map\(\(upNext\.data \?\? \[\]\)\.map\(/);
  assert.match(desk, /if \(change\.kind === 'added'\)\s*\{\s*upNext\.data = change\.queue;/);
  assert.match(desk, /removeWorkFromQueue\(compactAfterRemoval\(upNext\.data \?\? \[\], change\.workId, change\.position\), change\.workId\)/);

  // UpNextToggle renders inside tile after the open-detail button (never nested or over cover).
  const tileStart = desk.indexOf('{#snippet tile(');
  const tileEnd = desk.indexOf('{/snippet}', tileStart);
  const tileBlock = desk.slice(tileStart, tileEnd);
  const closeBtnIdx = tileBlock.indexOf('</button>');
  const toggleIdx = tileBlock.indexOf('<UpNextToggle');
  assert.ok(closeBtnIdx !== -1 && toggleIdx > closeBtnIdx, 'UpNextToggle must sit outside the open-detail button');
  assert.match(tileBlock, /\{#if showUpNext\}\s*<UpNextToggle[\s\S]*?position=\{upNextPositions\.get\(work\.id\) \?\? null\}[\s\S]*?onChange=\{handleUpNextChange\}/);
  assert.doesNotMatch(tileBlock, /position=\{work\.up_next_position/);

  // Only Next in Series book tiles and From Your TBR tiles enable UpNextToggle; gap tiles never do.
  const readingSection = desk.slice(desk.indexOf('id="desk-reading"'), desk.indexOf('id="desk-upnext"'));
  assert.doesNotMatch(readingSection, /@render tile\([^)]*,\s*true\)/);
  assert.doesNotMatch(upNextSection, /@render tile\([^)]*,\s*true\)/);

  const seriesSection = desk.slice(desk.indexOf('id="desk-series"'), desk.indexOf('id="desk-tbr"'));
  const gapBranch = seriesSection.slice(seriesSection.indexOf('{:else}', seriesSection.indexOf("item.kind === 'book'")));
  assert.match(seriesSection, /\{#if item\.kind === 'book'\}\s*\{@render tile\(item\.work, '', `\$\{item\.series\.name\} #\$\{item\.label\}`, true\)\}/);
  assert.doesNotMatch(gapBranch, /UpNextToggle|@render tile/);

  const tbrSection = desk.slice(desk.indexOf('id="desk-tbr"'));
  assert.match(tbrSection, /\{@render tile\(work, '', seriesPosition\(work\), true\)\}/);
});
