import test from 'node:test';
import assert from 'node:assert/strict';
import { backlogComparison, yearOptions, yearComparisonRows, createLatestRequest, runLatest, lengthDistributionRows, labelCountRows, formatRatingRows, proportionalPct, maxCount, unownedTbrShelfHref, unownedTbrShelfRoute } from './stats.mjs';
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

test('backlogComparison computes counts, total, and integer percentage shares summing to 100', () => {
  assert.deepEqual(backlogComparison(3, 1), {
    ownedUnread: 3,
    unownedTbr: 1,
    total: 4,
    ownedPct: 75,
    unownedPct: 25
  });
  const third = backlogComparison(1, 2);
  assert.deepEqual(third, {
    ownedUnread: 1,
    unownedTbr: 2,
    total: 3,
    ownedPct: 33,
    unownedPct: 67
  });
  assert.equal(third.ownedPct + third.unownedPct, 100);
});

test('backlogComparison handles single-sided totals', () => {
  assert.deepEqual(backlogComparison(4, 0), {
    ownedUnread: 4,
    unownedTbr: 0,
    total: 4,
    ownedPct: 100,
    unownedPct: 0
  });
  assert.deepEqual(backlogComparison(0, 5), {
    ownedUnread: 0,
    unownedTbr: 5,
    total: 5,
    ownedPct: 0,
    unownedPct: 100
  });
});

test('backlogComparison returns 0/0 shares with no NaN for zero or invalid totals', () => {
  assert.deepEqual(backlogComparison(0, 0), {
    ownedUnread: 0,
    unownedTbr: 0,
    total: 0,
    ownedPct: 0,
    unownedPct: 0
  });
  assert.deepEqual(backlogComparison(-2, Number.NaN), {
    ownedUnread: 0,
    unownedTbr: 0,
    total: 0,
    ownedPct: 0,
    unownedPct: 0
  });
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

test('unownedTbrShelfRoute and unownedTbrShelfHref build the Stats to Shelf unowned_tbr link', () => {
  const route = unownedTbrShelfRoute();
  assert.deepEqual(route, {
    view: 'shelf',
    filters: { ...DEFAULT_SHELF_FILTERS, filter: 'unowned_tbr' },
    book: null
  });
  const href = unownedTbrShelfHref();
  assert.equal(href, '/shelf?filter=unowned_tbr');
  const parsed = new URL(href, 'https://onshelf.local');
  assert.deepEqual(parseRoute({ pathname: parsed.pathname, search: parsed.search }), route);
});
