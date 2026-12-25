import { test } from 'node:test';
import assert from 'node:assert/strict';
import { expandSearchLinks } from './searchLinks.mjs';
import { buildSeriesStrip, filterSeries, missingVolumeAddPrefill, missingVolumeContext, seriesGapPrefill, seriesPrimaryAuthor, scrollFadeState } from './series.mjs';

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
