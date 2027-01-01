import { test } from 'node:test';
import assert from 'node:assert/strict';
import { expandSearchLinks } from './searchLinks.mjs';
import {
  buildSeriesStrip,
  filterSeries,
  missingVolumeAddPrefill,
  missingVolumeContext,
  seriesGapPrefill,
  seriesPrimaryAuthor,
  scrollFadeState,
  SERIES_POLL_INTERVAL_MS,
  SERIES_POLL_MAX_MS,
  seriesRefreshPollStep
} from './series.mjs';

const entry = (position, author) => ({ position, work: { title: `Book ${position}`, authors: author ? [{ name: author }] : [] } });
const saga = (entries) => ({ name: 'Saga', entries, missing_positions: [2] });

test('seriesPrimaryAuthor returns the single agreed author only', () => {
  assert.equal(seriesPrimaryAuthor(saga([entry(1, 'Ann'), entry(3, 'Ann')])), 'Ann');
  assert.equal(seriesPrimaryAuthor(saga([entry(1, 'Ann'), entry(3, 'Bo')])), '');
  assert.equal(seriesPrimaryAuthor(saga([entry(1, ''), entry(3, '')])), '');
});

test('unresolved missing volume synthesizes plain "book N" query with conditional author', () => {
  assert.deepEqual(missingVolumeContext(saga([entry(1, 'Ann'), entry(3, 'Ann')]), 2), {
    seriesName: 'Saga', position: 2, title: '', author: '', isbn: '', query: 'Saga book 2 Ann'
  });
  assert.equal(missingVolumeContext(saga([entry(1, 'Ann'), entry(3, 'Bo')]), 2).query, 'Saga book 2');
});

test('resolved metadata flows through unchanged into the search and add prefill helpers', () => {
  const selection = missingVolumeContext(saga([entry(1, 'Ann')]), 2.5, { title: ' Saga Vol 2 ', author: 'Ann', isbn: '9780441172719' });
  assert.deepEqual(selection, { seriesName: 'Saga', position: 2.5, title: 'Saga Vol 2', author: 'Ann', isbn: '9780441172719', query: 'Saga book 2.5 Ann' });
  assert.deepEqual(missingVolumeAddPrefill(selection), {
    seriesName: 'Saga', seriesPosition: 2.5, title: 'Saga Vol 2', author: 'Ann', isbn: '9780441172719'
  });
});

test('strip preserves decimal order and puts trailing gaps before unpositioned books', () => {
  const entries = [1, 2, 2.5, 3, undefined].map(position => ({ position }));
  const slots = buildSeriesStrip({ entries, missing_positions: [4] });
  assert.deepEqual(slots.map(s => s.kind === 'gap' ? `gap ${s.pos}` : s.label), ['1', '2', '2.5', '3', 'gap 4', '—']);
});

test('filters by name and missing volumes without reordering', () => {
  const list = [{ name: 'Earth Sea', missing_positions: [2] }, { name: 'Earth', missing_positions: [] }, { name: 'Sky', missing_positions: [1] }];
  assert.deepEqual(filterSeries(list, { q: ' EARTH ', missingOnly: false }), list.slice(0, 2));
  assert.deepEqual(filterSeries(list, { q: '', missingOnly: true }), [list[0], list[2]]);
  assert.deepEqual(filterSeries(list, { q: 'earth', missingOnly: true }), [list[0]]);
  assert.deepEqual(filterSeries(list, { q: '', missingOnly: false }), list);
});

test('gap prefill and scroll fades', () => {
  assert.deepEqual(seriesGapPrefill({ name: 'Saga' }, 2.5), { seriesName: 'Saga', seriesPosition: 2.5 });
  for (const [scrollLeft, scrollWidth, clientWidth, expected] of [[0, 300, 100, [false, true]], [100, 300, 100, [true, true]], [200, 300, 100, [true, false]], [0, 100, 100, [false, false]], [0.5, 101, 100, [false, false]]]) {
    assert.deepEqual(scrollFadeState({ scrollLeft, scrollWidth, clientWidth }), { left: expected[0], right: expected[1] });
  }
});

test('missing-volume selection drives search-link expansion with resolved and unresolved values', () => {
  const links = [{ label: 'Title', url_template: 'https://example.com/?t={title}&a={author}' }, { label: 'ISBN', url_template: 'https://example.com/{isbn}', copy_isbn: true }];
  const unresolved = missingVolumeContext(saga([entry(1, 'Ann')]), 2);
  assert.deepEqual(expandSearchLinks(links, unresolved), []);
  const resolved = missingVolumeContext(saga([entry(1, 'Ann')]), 2, { title: 'Saga Vol 2', author: 'Ann', isbn: '9780441172719' });
  assert.deepEqual(expandSearchLinks(links, resolved).map((l) => l.url), [
    'https://example.com/?t=Saga%20Vol%202&a=Ann',
    'https://example.com/9780441172719'
  ]);
});

test('strip interleaves enriched interior gaps and appends trailing volumes at the right end', () => {
  const interior = { position: 2, title: 'The Second', authors: ['Ann'], isbn: '9780441172719', trailing: false };
  const trailing4 = { position: 4, title: 'The Fourth', authors: ['Ann'], isbn: '9780441172726', trailing: true };
  const trailing5 = { position: 5, title: 'The Fifth', authors: ['Ann'], isbn: '', trailing: true };
  const entries = [1, 3, undefined].map((position) => ({ position }));
  const slots = buildSeriesStrip({
    entries,
    missing_positions: [2],
    missing_volumes: [trailing5, interior, trailing4]
  });
  assert.deepEqual(
    slots.map((s) => (s.kind === 'gap' ? `gap ${s.pos}${s.volume ? (s.volume.trailing ? ' trailing' : ' enriched') : ''}` : s.label)),
    ['1', 'gap 2 enriched', '3', '—', 'gap 4 trailing', 'gap 5 trailing']
  );
  assert.equal(slots[1].volume, interior);
  assert.equal(slots[4].volume, trailing4);
  assert.equal(slots[5].volume, trailing5);
});

test('strip deduplicates a trailing volume if its position is already in missing_positions and keeps Gaps only on missing_positions', () => {
  const dup = { position: 4, title: 'Four', authors: ['Ann'], isbn: '', trailing: true };
  const slots = buildSeriesStrip({
    entries: [{ position: 1 }, { position: 2 }],
    missing_positions: [4],
    missing_volumes: [dup]
  });
  assert.deepEqual(slots.map((s) => (s.kind === 'gap' ? `gap ${s.pos}` : s.label)), ['1', '2', 'gap 4']);
  assert.equal(slots[2].volume, dup);

  const list = [
    { name: 'Trailing only', missing_positions: [], missing_volumes: [dup] },
    { name: 'Interior gap', missing_positions: [2], missing_volumes: [] }
  ];
  assert.deepEqual(filterSeries(list, { q: '', missingOnly: true }).map((s) => s.name), ['Interior gap']);
});

test('missingVolumeContext maps SeriesVolume metadata for search links, wishlist id, and add prefill without coverUrl', () => {
  const series = { id: 'ser_1', name: 'Earthsea', entries: [entry(1, 'Ursula'), entry(2, 'Other')], missing_positions: [] };
  const volume = {
    position: 3,
    title: 'The Farthest Shore',
    authors: ['Ursula K. Le Guin', 'Editor Name'],
    isbn: '9780689845345',
    cover_url: 'https://covers.example/3.jpg',
    first_published_year: 1972,
    trailing: true
  };
  const ctx = missingVolumeContext(series, 3, volume);
  assert.deepEqual(ctx, {
    seriesId: 'ser_1',
    seriesName: 'Earthsea',
    position: 3,
    title: 'The Farthest Shore',
    author: 'Ursula K. Le Guin, Editor Name',
    isbn: '9780689845345',
    query: 'Earthsea book 3 Ursula K. Le Guin, Editor Name',
    firstPublishedYear: 1972,
    trailing: true
  });
  assert.equal('coverUrl' in ctx, false);
  assert.deepEqual(missingVolumeAddPrefill(ctx), {
    seriesName: 'Earthsea',
    seriesPosition: 3,
    title: 'The Farthest Shore',
    author: 'Ursula K. Le Guin, Editor Name',
    isbn: '9780689845345'
  });
  const links = [{ label: 'Lib', url_template: 'https://lib.example/?q={title}&i={isbn}', copy_isbn: true }];
  assert.deepEqual(expandSearchLinks(links, ctx).map((l) => l.url), [
    'https://lib.example/?q=The%20Farthest%20Shore&i=9780689845345'
  ]);
});

test('seriesRefreshPollStep handles continue, done, failed, and bounded timeout', () => {
  assert.ok(SERIES_POLL_INTERVAL_MS > 0 && SERIES_POLL_INTERVAL_MS <= 5000);
  assert.ok(SERIES_POLL_MAX_MS > 45000);

  assert.deepEqual(seriesRefreshPollStep('pending', 0), {
    action: 'continue',
    message: 'Refreshing series volumes…'
  });
  assert.equal(seriesRefreshPollStep('pending', SERIES_POLL_MAX_MS - 1).action, 'continue');

  const timedOut = seriesRefreshPollStep('pending', SERIES_POLL_MAX_MS);
  assert.equal(timedOut.action, 'timeout');
  assert.equal(timedOut.message, 'Series lookup is still running; check back shortly.');

  assert.deepEqual(seriesRefreshPollStep('ready', 5000), { action: 'done', message: '' });
  assert.deepEqual(seriesRefreshPollStep('ready', SERIES_POLL_MAX_MS), { action: 'done', message: '' });
  assert.deepEqual(seriesRefreshPollStep('empty', 5000), { action: 'done', message: '' });
  assert.deepEqual(seriesRefreshPollStep(undefined, 5000), { action: 'done', message: '' });

  assert.deepEqual(seriesRefreshPollStep('failed', 5000), {
    action: 'failed',
    message: 'Series lookup failed; try again later.'
  });
  assert.deepEqual(seriesRefreshPollStep('failed', SERIES_POLL_MAX_MS), {
    action: 'failed',
    message: 'Series lookup failed; try again later.'
  });

  assert.equal(seriesRefreshPollStep('pending', 999, 1000).action, 'continue');
  assert.equal(seriesRefreshPollStep('pending', 1000, 1000).action, 'timeout');
});

test('series search folds visible names, titles and individual coauthors, not missing metadata', () => {
  const list = [
    { name: 'Étoile-Saga', missing_positions: [2], missing_volumes: [{ title: 'Hidden Volume', authors: ['Secret Author'] }], entries: [
      { work: { title: 'The Café O’Clock', authors: [{ name: 'First Author' }, { name: 'Zoë O’Neil-Smith' }] } }
    ] },
    { name: 'Etoile Saga', missing_positions: [], entries: [{ work: { title: 'The Cafe O Clock', authors: [{ name: 'Zoe O Neil Smith' }] } }] }
  ];
  for (const q of ['éTOILE saga', 'cafe   o-clock', 'CAFÉ O’CLOCK', 'zoe o neil', 'ZOË O-NEIL']) {
    assert.deepEqual(filterSeries(list, { q, missingOnly: false }), list);
    assert.deepEqual(filterSeries(list, { q, missingOnly: true }), [list[0]]);
  }
  for (const q of ['hidden volume', 'secret author', 'author zoe']) {
    assert.deepEqual(filterSeries(list, { q, missingOnly: false }), []);
  }
});
