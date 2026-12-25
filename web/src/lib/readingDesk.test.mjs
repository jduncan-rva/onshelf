import test from 'node:test';
import assert from 'node:assert/strict';
import { nextInSeries, tbrRediscovery, yearPulse, isEmptyLibrary } from './readingDesk.mjs';

const work = (id, user_status, extra = {}) => ({ id, title: id, user_status, ...extra });
const entry = (position, id, user_status, position_label) => ({
  position,
  ...(position_label ? { position_label } : {}),
  work: work(id, user_status)
});

test('nextInSeries returns the next tbr or none volume after the highest finished position', () => {
  const s1 = {
    id: 's1',
    name: 'Earthsea',
    missing_positions: [],
    entries: [
      entry(3, 'w3', 'tbr', '3'),
      entry(1, 'w1', 'read', '1'),
      entry(2, 'w2', 'read', '2')
    ]
  };
  const s2 = {
    id: 's2',
    name: 'Dune',
    missing_positions: [],
    entries: [
      entry(1, 'd1', 'read'),
      entry(1.5, 'd1.5', 'none', '1.5'),
      entry(2, 'd2', 'tbr', '2')
    ]
  };
  const s3 = {
    id: 's3',
    name: 'Skipped DNF',
    missing_positions: [],
    entries: [
      entry(1, 'f1', 'read'),
      entry(2, 'f2', 'dnf'),
      entry(3, 'f3', 'tbr')
    ]
  };

  assert.deepEqual(nextInSeries([s1, s2, s3]), [
    { kind: 'book', series: s1, work: s1.entries[0].work, label: '3' },
    { kind: 'book', series: s2, work: s2.entries[1].work, label: '1.5' },
    { kind: 'book', series: s3, work: s3.entries[2].work, label: '3' }
  ]);
});

test('nextInSeries surfaces a missing gap after the highest finished position and ignores earlier gaps', () => {
  const withNextGap = {
    id: 's-gap',
    name: 'Broken Earth',
    missing_positions: [2],
    entries: [entry(1, 'b1', 'read'), entry(3, 'b3', 'tbr')]
  };
  const withEarlierGap = {
    id: 's-past-gap',
    name: 'Wayfarers',
    missing_positions: [1],
    entries: [entry(2, 'wf2', 'read')]
  };

  assert.deepEqual(nextInSeries([withNextGap, withEarlierGap]), [
    { kind: 'gap', series: withNextGap, position: 2 }
  ]);
});

test('nextInSeries surfaces the immediate next enriched trailing or interior volume after highest read', () => {
  const vol3 = { position: 3, title: 'Book Three', authors: ['Ann'], isbn: '9780441172719', trailing: true };
  const vol4 = { position: 4, title: 'Book Four', authors: ['Ann'], isbn: '', trailing: true };
  const withTrailing = {
    id: 's-trail',
    name: 'Trilogy Plus',
    missing_positions: [],
    missing_volumes: [vol4, vol3],
    entries: [entry(1, 't1', 'read'), entry(2, 't2', 'read')]
  };
  const vol2 = { position: 2, title: 'Missing Two', authors: ['Ann'], isbn: '9780441172726', trailing: false };
  const withInterior = {
    id: 's-int',
    name: 'Gapped',
    missing_positions: [2],
    missing_volumes: [vol2],
    entries: [entry(1, 'g1', 'read'), entry(3, 'g3', 'tbr')]
  };
  const blockedByReading = {
    id: 's-busy',
    name: 'Busy',
    missing_positions: [],
    missing_volumes: [vol3],
    entries: [entry(1, 'r1', 'read'), entry(2, 'r2', 'reading')]
  };

  assert.deepEqual(nextInSeries([withTrailing, withInterior, blockedByReading]), [
    { kind: 'gap', series: withTrailing, position: 3, volume: vol3 },
    { kind: 'gap', series: withInterior, position: 2, volume: vol2 }
  ]);
});

test('nextInSeries skips sparse enriched volumes and prefers immediate trailing #4 over unpositioned entries', () => {
  const vol4 = { position: 4, title: 'Book Four', authors: ['Ann'], isbn: '', trailing: true };
  const vol5 = { position: 5, title: 'Book Five', authors: ['Ann'], isbn: '', trailing: true };
  const sparseTrailing = {
    id: 's-sparse',
    name: 'Sparse',
    missing_positions: [],
    missing_volumes: [vol5],
    entries: [entry(1, 'sp1', 'read'), entry(2, 'sp2', 'read'), entry(3, 'sp3', 'read')]
  };
  const sparseInterior = {
    id: 's-sparse-int',
    name: 'Sparse Interior',
    missing_positions: [5],
    missing_volumes: [{ position: 5, title: 'Book Five', authors: ['Ann'], isbn: '', trailing: false }],
    entries: [entry(1, 'si1', 'read'), entry(3, 'si3', 'read'), entry(6, 'si6', 'tbr')]
  };
  const withUnpositionedTbr = {
    id: 's-unpos-tbr',
    name: 'With Unpos TBR',
    missing_positions: [],
    missing_volumes: [vol4],
    entries: [entry(1, 'ut1', 'read'), entry(2, 'ut2', 'read'), entry(3, 'ut3', 'read'), { work: work('ut-x', 'tbr') }]
  };
  const withUnpositionedReading = {
    id: 's-unpos-read',
    name: 'With Unpos Reading',
    missing_positions: [],
    missing_volumes: [vol4],
    entries: [entry(1, 'ur1', 'read'), entry(2, 'ur2', 'read'), entry(3, 'ur3', 'read'), { work: work('ur-x', 'reading') }]
  };
  const unpositionedFallback = {
    id: 's-unpos-fallback',
    name: 'Fallback Unpos',
    missing_positions: [],
    missing_volumes: [vol5],
    entries: [entry(1, 'uf1', 'read'), entry(2, 'uf2', 'read'), entry(3, 'uf3', 'read'), { work: work('uf-x', 'tbr') }]
  };

  assert.deepEqual(
    nextInSeries([sparseTrailing, sparseInterior, withUnpositionedTbr, withUnpositionedReading, unpositionedFallback]),
    [
      { kind: 'book', series: sparseInterior, work: sparseInterior.entries[2].work, label: '6' },
      { kind: 'gap', series: withUnpositionedTbr, position: 4, volume: vol4 },
      { kind: 'gap', series: withUnpositionedReading, position: 4, volume: vol4 },
      { kind: 'book', series: unpositionedFallback, work: unpositionedFallback.entries[3].work, label: '—' }
    ]
  );
});

test('nextInSeries omits series with no finished volume, nothing next, or a reading next volume', () => {
  const unread = {
    id: 's-unread',
    name: 'Unread',
    missing_positions: [],
    entries: [entry(1, 'u1', 'tbr'), entry(2, 'u2', 'tbr')]
  };
  const unpositionedRead = {
    id: 's-unpos',
    name: 'Unpositioned',
    missing_positions: [],
    entries: [{ work: work('p1', 'read') }, entry(2, 'p2', 'tbr')]
  };
  const complete = {
    id: 's-done',
    name: 'Done',
    missing_positions: [],
    entries: [entry(1, 'c1', 'read'), entry(2, 'c2', 'read')]
  };
  const currentlyReading = {
    id: 's-reading',
    name: 'Active',
    missing_positions: [],
    entries: [entry(1, 'r1', 'read'), entry(2, 'r2', 'reading'), entry(3, 'r3', 'tbr')]
  };

  assert.deepEqual(nextInSeries([unread, unpositionedRead, complete, currentlyReading]), []);
  assert.deepEqual(nextInSeries(null), []);
});

test('tbrRediscovery excludes Up Next works, keeps owned first stably, and applies limit', () => {
  const tbr = [
    work('u1', 'tbr', { owned: false }),
    work('q1', 'tbr', { owned: true }),
    work('o1', 'tbr', { owned: true }),
    work('u2', 'tbr', { owned: false }),
    work('o2', 'tbr', { owned: true }),
    work('o3', 'tbr', { owned: true })
  ];
  const upNext = [{ id: 'q1' }];

  assert.deepEqual(
    tbrRediscovery(tbr, upNext, 3).map((w) => w.id),
    ['o1', 'o2', 'o3']
  );
  assert.deepEqual(
    tbrRediscovery(tbr, upNext, 5).map((w) => w.id),
    ['o1', 'o2', 'o3', 'u1', 'u2']
  );
  assert.deepEqual(tbrRediscovery(tbr, [], 0), []);
  assert.deepEqual(tbrRediscovery(null, upNext, 4), []);
});

test('yearPulse handles null, no-goal, and active goal states honestly', () => {
  const makeStats = (read_this_year, goal, extra = {}) => ({
    goal,
    summary: { read_this_year, pages_this_year: 0, listening_seconds_this_year: 0, ...extra }
  });

  assert.equal(yearPulse(null), null);
  assert.equal(yearPulse({}), null);
  assert.equal(yearPulse(makeStats(0, undefined)), null);
  assert.equal(yearPulse(makeStats(0, { year: '2026' })), null);

  assert.equal(yearPulse(makeStats(1, undefined)), '1 book finished this year');
  assert.equal(yearPulse(makeStats(7, undefined)), '7 books finished this year');

  assert.equal(
    yearPulse(makeStats(12, { year: '2026', books: 30 })),
    '12 books finished this year · goal 12 / 30 books'
  );
  assert.equal(
    yearPulse(makeStats(0, { year: '2026', books: 30 })),
    'goal 0 / 30 books'
  );
  assert.equal(
    yearPulse(makeStats(3, { year: '2026', pages: 5000 }, { pages_this_year: 1200 })),
    '3 books finished this year · goal 1200 / 5000 pages'
  );
});

test('isEmptyLibrary is true only when stats.summary.total_works === 0', () => {
  assert.equal(isEmptyLibrary({ summary: { total_works: 0 } }), true);
  assert.equal(isEmptyLibrary({ summary: { total_works: 1 } }), false);
  assert.equal(isEmptyLibrary({ summary: { total_works: '0' } }), false);
  assert.equal(isEmptyLibrary({ summary: { total_works: null } }), false);
  assert.equal(isEmptyLibrary({ summary: {} }), false);
  assert.equal(isEmptyLibrary({}), false);
  assert.equal(isEmptyLibrary(null), false);
  assert.equal(isEmptyLibrary(undefined), false);
});
