import test from 'node:test';
import assert from 'node:assert/strict';
import { backlogComparison, yearComparisonRows, lengthDistributionRows, labelCountRows, formatRatingRows } from './stats.mjs';

const byYear = [
  { year: '2023', books: 4, pages: 1200, listening_seconds: 36000 },
  { year: '2025', books: 8, pages: 2400, listening_seconds: 108000 },
  { year: '2024', books: 2, pages: 600, listening_seconds: 0 }
];

test('yearComparisonRows sorts newest year first without mutating input', () => {
  const rows = yearComparisonRows(byYear, 'books', '2025');
  assert.deepEqual(rows.map((r) => r.year), ['2025', '2024', '2023']);
  assert.deepEqual(byYear.map((y) => y.year), ['2023', '2025', '2024']);
});

test('yearComparisonRows scales pct to the largest value with a floor for non-zero', () => {
  const rows = yearComparisonRows(byYear, 'books', '2025');
  assert.deepEqual(rows.map((r) => r.pct), [100, 25, 50]);
  const skewed = yearComparisonRows(
    [
      { year: '2020', books: 1, pages: 0, listening_seconds: 0 },
      { year: '2021', books: 1000, pages: 0, listening_seconds: 0 }
    ],
    'books',
    '2021'
  );
  assert.equal(skewed[1].pct, 8);
  assert.equal(skewed[0].pct, 100);
});

test('yearComparisonRows gives zero values zero width and handles an all-zero metric', () => {
  const rows = yearComparisonRows(byYear, 'hours', '2025');
  assert.deepEqual(rows.map((r) => r.pct), [100, 0, 33]);
  const zero = yearComparisonRows([{ year: '2024', books: 0, pages: 0, listening_seconds: 0 }], 'pages', '2024');
  assert.deepEqual(zero, [{ year: '2024', value: 0, pct: 0, selected: true }]);
});

test('yearComparisonRows marks only the selected year', () => {
  const rows = yearComparisonRows(byYear, 'pages', '2024');
  assert.deepEqual(rows.map((r) => r.selected), [false, true, false]);
  assert.deepEqual(rows.map((r) => r.value), [2400, 600, 1200]);
});

test('yearComparisonRows reads listening seconds for the hours metric', () => {
  const rows = yearComparisonRows(byYear, 'hours', '2023');
  assert.deepEqual(rows.map((r) => r.value), [108000, 0, 36000]);
});

test('yearComparisonRows returns [] for empty or missing input', () => {
  assert.deepEqual(yearComparisonRows([], 'books', '2026'), []);
  assert.deepEqual(yearComparisonRows(undefined, 'books', '2026'), []);
  assert.deepEqual(yearComparisonRows(null, 'pages', '2026'), []);
});

test('lengthDistributionRows maps API keys to labels and preserves order', () => {
  const rows = lengthDistributionRows([
    { label: 'under_200', count: 3 },
    { label: '200_349', count: 6 },
    { label: '350_499', count: 0 },
    { label: '500_plus', count: 1 },
    { label: 'unknown', count: 2 }
  ]);
  assert.deepEqual(rows.map((r) => r.label), ['Under 200', '200–349', '350–499', '500+', 'Unknown length']);
  assert.deepEqual(rows.map((r) => r.count), [3, 6, 0, 1, 2]);
});

test('lengthDistributionRows scales pct to the largest count with a non-zero floor', () => {
  const rows = lengthDistributionRows([
    { label: 'under_200', count: 1 },
    { label: '200_349', count: 100 },
    { label: '350_499', count: 0 },
    { label: '500_plus', count: 50 },
    { label: 'unknown', count: 0 }
  ]);
  assert.deepEqual(rows.map((r) => r.pct), [8, 100, 0, 50, 0]);
});

test('lengthDistributionRows returns zero pct for an all-zero distribution', () => {
  const rows = lengthDistributionRows([
    { label: 'under_200', count: 0 },
    { label: 'unknown', count: 0 }
  ]);
  assert.deepEqual(rows.map((r) => r.pct), [0, 0]);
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

test('labelCountRows applies the non-zero floor when scaling', () => {
  const rows = labelCountRows([
    { label: 'Big', count: 1000 },
    { label: 'Small', count: 1 }
  ]);
  assert.deepEqual(rows.map((r) => r.pct), [100, 8]);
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
