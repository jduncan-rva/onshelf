import test from 'node:test';
import assert from 'node:assert/strict';
import { catalogMatches, formatSeriesMatchSummary } from './catalog.mjs';

const sampleAuthors = [
  { id: 'a1', name: 'Anne McCaffrey' },
  { id: 'a2', name: 'Frank Herbert' },
  { id: 'a3', name: 'Herbert George Wells' },
  { id: 'a4', name: 'Brian Herbert' },
  { id: 'a5', name: 'Herbert Mason' },
  { id: 'a6', name: 'herbert Simon' },
  { id: 'a7', name: 'James Herbert' }
];

const sampleSeries = [
  { id: 's1', name: 'Tales of Earthsea', owned_books: 3, missing_positions: [2, 4] },
  { id: 's2', name: 'Earthsea Cycle', owned_books: 4, missing_positions: [] },
  { id: 's3', name: 'earthbound', owned_books: 1, missing_positions: [2] },
  { id: 's4', name: 'Middle-earth', owned_books: 3, missing_positions: [] },
  { id: 's5', name: 'Earth Chronicles', owned_books: 2, missing_positions: [3] },
  { id: 's6', name: 'Earthling', owned_books: 1, missing_positions: [] }
];

test('catalogMatches returns empty lists for blank or whitespace queries', () => {
  assert.deepEqual(catalogMatches({ authors: sampleAuthors, series: sampleSeries, q: '' }), {
    authors: [],
    series: []
  });
  assert.deepEqual(catalogMatches({ authors: sampleAuthors, series: sampleSeries, q: '   ' }), {
    authors: [],
    series: []
  });
  assert.deepEqual(catalogMatches({ q: 'earth' }), {
    authors: [],
    series: []
  });
});

test('catalogMatches places prefix matches before substring matches and enforces default limit of 4', () => {
  const result = catalogMatches({
    authors: sampleAuthors,
    series: sampleSeries,
    q: '  HERBERT  '
  });
  assert.deepEqual(
    result.authors.map((a) => a.id),
    ['a3', 'a5', 'a6', 'a2']
  );
  assert.deepEqual(result.series, []);

  const earth = catalogMatches({
    authors: sampleAuthors,
    series: sampleSeries,
    q: 'earth'
  });
  assert.deepEqual(earth.authors, []);
  assert.deepEqual(
    earth.series.map((s) => s.id),
    ['s2', 's3', 's5', 's6']
  );
});

test('catalogMatches fills remaining slots with substring matches and honors custom limit', () => {
  const capped = catalogMatches({
    authors: sampleAuthors,
    series: sampleSeries,
    q: 'earth',
    limit: 5
  });
  assert.deepEqual(
    capped.series.map((s) => s.id),
    ['s2', 's3', 's5', 's6', 's1']
  );

  const two = catalogMatches({
    authors: sampleAuthors,
    series: sampleSeries,
    q: 'herbert',
    limit: 2
  });
  assert.deepEqual(
    two.authors.map((a) => a.id),
    ['a3', 'a5']
  );

  const zero = catalogMatches({
    authors: sampleAuthors,
    series: sampleSeries,
    q: 'herbert',
    limit: 0
  });
  assert.deepEqual(zero, { authors: [], series: [] });
});

test('formatSeriesMatchSummary formats owned counts, sorted gaps, and complete series', () => {
  assert.equal(
    formatSeriesMatchSummary({ owned_books: 3, missing_positions: [4, 2] }),
    '3 owned · Missing #2, #4'
  );
  assert.equal(
    formatSeriesMatchSummary({ owned_books: 3, missing_positions: [] }),
    '3 owned · complete'
  );
  assert.equal(
    formatSeriesMatchSummary({ owned_books: 0, missing_positions: [1] }),
    '0 owned · Missing #1'
  );
  assert.equal(formatSeriesMatchSummary({}), '0 owned · complete');
});

test('catalog ranks folded display-name prefixes ahead of visible entry matches, stably and within caps', () => {
  const authors = [{ name: 'Other Émile' }, { name: 'Émile O’Neil' }, { name: 'Emile O-Neil Smith' }];
  const series = [
    { name: 'Other', entries: [{ work: { title: 'Émile O Neil', authors: [] } }], missing_positions: [] },
    { name: 'Émile O’Neil stories', entries: [], missing_positions: [] },
    { name: 'Emile O-Neil tales', entries: [], missing_positions: [] },
    { name: 'Last', entries: [{ work: { title: '', authors: [{ name: 'Emile O Neil' }] } }], missing_positions: [] }
  ];
  const result = catalogMatches({ authors, series, q: 'émile  o-neil', limit: 3 });
  assert.deepEqual(result.authors, authors.slice(1));
  assert.deepEqual(result.series, [series[1], series[2], series[0]]);
  assert.deepEqual(catalogMatches({ authors, series, q: '!!!' }), { authors: [], series: [] });
});
