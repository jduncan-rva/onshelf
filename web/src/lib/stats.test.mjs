import test from 'node:test';
import assert from 'node:assert/strict';
import { yearOptions, yearComparisonRows, createLatestRequest, runLatest, lengthDistributionRows, labelCountRows, formatRatingRows, proportionalPct, maxCount, librarySnapshotItems, shelfAxesHref, shelfAxesRoute, tbrRoute } from './stats.mjs';
import { DEFAULT_SHELF_FILTERS, parseRoute } from './route.mjs';

test('yearOptions merges discovered, selected and current years newest first', () => {
  assert.deepEqual(yearOptions(['2019', '2026'], '2031', '2026'), ['2031', '2026', '2019']);
  assert.deepEqual(yearOptions(undefined, '2026', ''), ['2026']);
});

test('yearComparisonRows joins zero/missing buckets and keeps real values', () => {
  const rows = yearComparisonRows(['2026', '2025', '2010'], [
    { year: '2025', books: 3, pages: 900, listening_seconds: 7200 }
  ]);
  assert.deepEqual(rows, [
    { year: '2026', books: 0, pages: 0, listening_seconds: 0 },
    { year: '2025', books: 3, pages: 900, listening_seconds: 7200 },
    { year: '2010', books: 0, pages: 0, listening_seconds: 0 }
  ]);
  assert.deepEqual(yearComparisonRows([], []), []);
});

function deferred() {
  let resolve, reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

function harness() {
  const state = { data: null, error: null, loading: false };
  const latest = createLatestRequest();
  const run = (d) =>
    runLatest(latest, () => d.promise, {
      onStart: () => { state.loading = true; state.error = null; },
      onSuccess: (x) => { state.data = x; },
      onError: (e) => { state.error = e.message; },
      onSettled: () => { state.loading = false; }
    });
  return { state, latest, run };
}

test('stale success cannot overwrite latest or dismiss loading', async () => {
  const { state, run } = harness();
  const a = deferred(), b = deferred();
  const pa = run(a), pb = run(b);
  a.resolve('old');
  await pa;
  assert.equal(state.data, null);
  assert.equal(state.loading, true);
  b.resolve('new');
  await pb;
  assert.equal(state.data, 'new');
  assert.equal(state.loading, false);
});

test('stale error is ignored; latest failure surfaces and retry recovers', async () => {
  const { state, run } = harness();
  const a = deferred(), b = deferred(), c = deferred();
  const pa = run(a), pb = run(b);
  b.reject(new Error('latest failed'));
  await pb;
  a.reject(new Error('stale failed'));
  await pa;
  assert.equal(state.error, 'latest failed');
  assert.equal(state.loading, false);
  const pc = run(c);
  assert.equal(state.error, null);
  c.resolve('ok');
  await pc;
  assert.equal(state.data, 'ok');
  assert.equal(state.error, null);
});

test('cancel invalidates in-flight requests', async () => {
  const { state, latest, run } = harness();
  const a = deferred();
  const p = run(a);
  latest.cancel();
  a.resolve('late');
  await p;
  assert.equal(state.data, null);
});

test('lengthDistributionRows maps API keys to labels and preserves order', () => {
  const rows = lengthDistributionRows([
    { label: 'short', count: 3 },
    { label: 'medium', count: 6 },
    { label: 'long', count: 0 },
    { label: 'unknown', count: 2 }
  ]);
  assert.deepEqual(rows.map((r) => r.label), [
    'Short (<300 pages)',
    'Medium (300–499 pages)',
    'Long (500+ pages)',
    'Unknown length'
  ]);
  assert.deepEqual(rows.map((r) => r.count), [3, 6, 0, 2]);
});

test('lengthDistributionRows preserves non-default order and passes unrecognized keys through', () => {
  const rows = lengthDistributionRows([
    { label: 'unknown', count: 1 },
    { label: 'long', count: 4 },
    { label: 'custom', count: 2 }
  ]);
  assert.deepEqual(rows.map((r) => r.label), ['Unknown length', 'Long (500+ pages)', 'custom']);
  assert.deepEqual(rows.map((r) => r.count), [1, 4, 2]);
});

test('lengthDistributionRows scales pct to the largest count exactly', () => {
  const rows = lengthDistributionRows([
    { label: 'short', count: 1 },
    { label: 'medium', count: 100 },
    { label: 'long', count: 50 },
    { label: 'unknown', count: 0 }
  ]);
  assert.deepEqual(rows.map((r) => r.pct), [1, 100, 50, 0]);
});

test('lengthDistributionRows handles unknown-only history without treating it as empty', () => {
  const rows = lengthDistributionRows([
    { label: 'short', count: 0 },
    { label: 'medium', count: 0 },
    { label: 'long', count: 0 },
    { label: 'unknown', count: 3 }
  ]);
  assert.deepEqual(rows, [
    { label: 'Short (<300 pages)', count: 0, pct: 0 },
    { label: 'Medium (300–499 pages)', count: 0, pct: 0 },
    { label: 'Long (500+ pages)', count: 0, pct: 0 },
    { label: 'Unknown length', count: 3, pct: 100 }
  ]);
});

test('lengthDistributionRows returns zero pct for an all-zero distribution', () => {
  const rows = lengthDistributionRows([
    { label: 'short', count: 0 },
    { label: 'medium', count: 0 },
    { label: 'long', count: 0 },
    { label: 'unknown', count: 0 }
  ]);
  assert.deepEqual(rows.map((r) => r.pct), [0, 0, 0, 0]);
});

test('lengthDistributionRows returns [] for empty or missing input', () => {
  assert.deepEqual(lengthDistributionRows([]), []);
  assert.deepEqual(lengthDistributionRows(undefined), []);
  assert.deepEqual(lengthDistributionRows(null), []);
});

test('labelCountRows passes labels through verbatim in input order', () => {
  const rows = labelCountRows([
    { label: 'Fantasy', count: 5 },
    { label: 'unknown', count: 2 },
    { label: 'Essays', count: 0 }
  ]);
  assert.deepEqual(rows, [
    { label: 'Fantasy', count: 5, pct: 100 },
    { label: 'unknown', count: 2, pct: 40 },
    { label: 'Essays', count: 0, pct: 0 }
  ]);
});

test('labelCountRows scales tiny counts without a floor', () => {
  const rows = labelCountRows([
    { label: 'Big', count: 1000 },
    { label: 'Small', count: 1 }
  ]);
  assert.deepEqual(rows.map((r) => r.pct), [100, 0.1]);
});

test('labelCountRows returns [] for empty or missing input', () => {
  assert.deepEqual(labelCountRows([]), []);
  assert.deepEqual(labelCountRows(undefined), []);
  assert.deepEqual(labelCountRows(null), []);
});

test('formatRatingRows keeps API order and carries average and count', () => {
  const rows = formatRatingRows([
    { label: 'ebook', average: 4.5, count: 3 },
    { label: 'paperback', average: 3.25, count: 1 }
  ]);
  assert.deepEqual(rows, [
    { label: 'ebook', average: 4.5, count: 3, pct: 90 },
    { label: 'paperback', average: 3.25, count: 1, pct: 65 }
  ]);
});

test('formatRatingRows scales 5.0 to 100 and clamps out-of-range averages', () => {
  const rows = formatRatingRows([
    { label: 'audiobook', average: 5, count: 2 },
    { label: 'hardcover', average: 5.4, count: 1 },
    { label: 'unknown', average: -1, count: 1 }
  ]);
  assert.deepEqual(rows.map((r) => r.pct), [100, 100, 0]);
});

test('formatRatingRows returns [] for empty or missing input', () => {
  assert.deepEqual(formatRatingRows([]), []);
  assert.deepEqual(formatRatingRows(undefined), []);
  assert.deepEqual(formatRatingRows(null), []);
});

test('librarySnapshotItems returns distinct Owned, TBR, Wishlist and Owned & Unread counts with exact routes and links', () => {
  const items = librarySnapshotItems({
    owned_works: 42,
    owned_copies: 47,
    tbr_count: 15,
    unowned_tbr: 9,
    owned_unread: 11
  });
  assert.deepEqual(
    items.map((item) => [item.key, item.label, item.value, item.href]),
    [
      ['owned', 'Owned', 42, '/shelf?ownership=owned'],
      ['tbr', 'TBR', 15, '/tbr'],
      ['wishlist', 'Wishlist', 9, '/tbr?ownership=not_owned'],
      ['owned_unread', 'Owned & Unread', 11, '/shelf?ownership=owned&reading_state=unread']
    ]
  );
  assert.equal(items[0].sub, '47 copies');
  for (const item of items) {
    assert.doesNotMatch(item.label, /Unowned TBR/i);
    assert.doesNotMatch(item.sub, /Unowned TBR|Wanted, not owned|no household copy/i);
    const parsed = new URL(item.href, 'https://onshelf.local');
    assert.deepEqual(parseRoute({ pathname: parsed.pathname, search: parsed.search }), item.route);
  }
});

test('librarySnapshotItems preserves clickable exact links for zero and invalid counts', () => {
  const items = librarySnapshotItems({
    owned_works: 0,
    owned_copies: 1,
    tbr_count: 0,
    unowned_tbr: -3,
    owned_unread: Number.NaN
  });
  assert.deepEqual(
    items.map((item) => [item.key, item.value, item.href]),
    [
      ['owned', 0, '/shelf?ownership=owned'],
      ['tbr', 0, '/tbr'],
      ['wishlist', 0, '/tbr?ownership=not_owned'],
      ['owned_unread', 0, '/shelf?ownership=owned&reading_state=unread']
    ]
  );
  assert.equal(items[0].sub, '1 copy');
  assert.equal(items[2].ariaLabel, 'View 0 wishlist books on TBR');
  assert.deepEqual(tbrRoute(), { view: 'tbr', filters: { ...DEFAULT_SHELF_FILTERS, reading_state: 'tbr' }, book: null });
  assert.deepEqual(tbrRoute({ ownership: 'not_owned' }), { view: 'tbr', filters: { ...DEFAULT_SHELF_FILTERS, ownership: 'not_owned', reading_state: 'tbr' }, book: null });
});

test('shelfAxesRoute and shelfAxesHref round-trip exact axis combinations', () => {
  const route = shelfAxesRoute({ ownership: 'not_owned', reading_state: 'tbr' });
  assert.deepEqual(route, {
    view: 'shelf',
    filters: { ...DEFAULT_SHELF_FILTERS, ownership: 'not_owned', reading_state: 'tbr' },
    book: null
  });
  assert.equal(shelfAxesHref({ ownership: 'not_owned', reading_state: 'tbr' }), '/shelf?ownership=not_owned&reading_state=tbr');
  assert.equal(shelfAxesHref({ ownership: 'owned', reading_state: 'unread' }), '/shelf?ownership=owned&reading_state=unread');
  assert.equal(shelfAxesHref({ ownership: 'owned' }), '/shelf?ownership=owned');
  assert.equal(shelfAxesHref({ reading_state: 'tbr' }), '/shelf?reading_state=tbr');
});

test('proportionalPct is exact for unequal, tiny, zero and all-zero data', () => {
  assert.equal(proportionalPct(50, 200), 25);
  assert.equal(proportionalPct(200, 200), 100);
  assert.equal(proportionalPct(1, 10000), 0.01);
  assert.equal(proportionalPct(0, 10), 0);
  assert.equal(proportionalPct(0, 0), 0);
  assert.equal(proportionalPct(3, 0), 0);
  assert.equal(proportionalPct(NaN, 5), 0);
});

test('maxCount gives the common maximum, 0 for empty data', () => {
  assert.equal(maxCount([2, 9, 4]), 9);
  assert.equal(maxCount([0, 0]), 0);
  assert.equal(maxCount([]), 0);
  assert.equal(maxCount(undefined), 0);
});

test('monthly books/pages and rating counts scale against one common maximum in order', () => {
  const months = [
    { month: '2026-01', books: 1, pages: 5000 },
    { month: '2026-02', books: 0, pages: 0 },
    { month: '2026-03', books: 4, pages: 10 }
  ];
  for (const [key, expected] of [['books', [25, 0, 100]], ['pages', [100, 0, 0.2]]]) {
    const vals = months.map((m) => m[key]);
    const max = maxCount(vals);
    assert.deepEqual(vals.map((v) => proportionalPct(v, max)), expected);
  }
  const ratings = [{ label: '0.5', count: 0 }, { label: '4', count: 3 }, { label: '5', count: 1 }];
  const max = maxCount(ratings.map((r) => r.count));
  assert.deepEqual(ratings.map((r) => r.label), ['0.5', '4', '5']);
  assert.deepEqual(ratings.map((r) => proportionalPct(r.count, max)), [0, 100, (1 / 3) * 100]);
});

test('impression rows preserve counts and format nullable average ratings', async () => {
  const { impressionRatingRows } = await import('./stats.mjs');
  assert.deepEqual(impressionRatingRows([
    { label: 'lighthearted', count: 3, average_rating: 4 },
    { label: 'dark', count: 2, average_rating: 3.25 },
    { label: 'funny', count: 1, average_rating: null }
  ]), [
    { label: 'lighthearted', count: 3, average: '4.0' },
    { label: 'dark', count: 2, average: '3.25' },
    { label: 'funny', count: 1, average: 'No ratings' }
  ]);
  assert.deepEqual(impressionRatingRows([]), []);
  assert.deepEqual(impressionRatingRows(undefined), []);
});

test('DNF reasons join historical runs to the independent current snapshot and link only to current works', async () => {
  const { dnfReasonRows } = await import('./stats.mjs');
  const rows = dnfReasonRows([{ label: 'wrong_time', count: 3 }, { label: 'pacing', count: 2 }], [{ label: 'wrong_time', count: 1 }, { label: 'content', count: 4 }]);
  assert.deepEqual(rows.map(({ label, runs, works }) => [label, runs, works]), [['content', 0, 4], ['pacing', 2, 0], ['wrong time', 3, 1]]);
  for (const row of rows) {
    const url = new URL(row.href, 'https://onshelf.local');
    assert.deepEqual(parseRoute(url), row.route);
    assert.equal(url.searchParams.get('reading_state'), 'dnf');
    assert.equal(url.searchParams.get('dnf_reason'), row.label.replaceAll(' ', '_'));
  }
  assert.deepEqual(dnfReasonRows([], []), []);
  assert.deepEqual(dnfReasonRows(undefined, undefined), []);
});
