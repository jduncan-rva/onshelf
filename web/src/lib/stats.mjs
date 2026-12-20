/**
 * Pure bar math for the Stats view's multi-year comparison, shared by the Svelte UI and node unit tests.
 */

/** Minimum bar width (percent) for a non-zero value, so small years stay visible. */
const MIN_BAR_PCT = 8;

/**
 * One row per entry of books_by_year, newest year first.
 * value is the raw metric in its natural unit (books, pages, or listening seconds); the caller formats it.
 * pct is 0..100 relative to the largest value; non-zero values never drop below MIN_BAR_PCT.
 */
export function yearComparisonRows(booksByYear, metric, selectedYear) {
  if (!Array.isArray(booksByYear) || booksByYear.length === 0) return [];
  const field = metric === 'pages' ? 'pages' : metric === 'hours' ? 'listening_seconds' : 'books';
  const max = Math.max(0, ...booksByYear.map((y) => y[field]));
  return booksByYear
    .map((y) => {
      const value = y[field];
      const pct = value > 0 && max > 0 ? Math.max(MIN_BAR_PCT, Math.round((value / max) * 100)) : 0;
      return { year: y.year, value, pct, selected: y.year === selectedYear };
    })
    .sort((a, b) => b.year.localeCompare(a.year));
}

const LENGTH_LABELS = {
  under_200: 'Under 200',
  '200_349': '200–349',
  '350_499': '350–499',
  '500_plus': '500+',
  unknown: 'Unknown length'
};

/**
 * Bar rows for label counts, in the input order. Labels pass through verbatim.
 * items: [{ label, count }]. pct is 0..100 relative to the largest count; non-zero counts never drop below MIN_BAR_PCT.
 */
export function labelCountRows(items) {
  if (!Array.isArray(items) || items.length === 0) return [];
  const max = Math.max(0, ...items.map((i) => i.count));
  return items.map((i) => ({
    label: i.label,
    count: i.count,
    pct: i.count > 0 && max > 0 ? Math.max(MIN_BAR_PCT, Math.round((i.count / max) * 100)) : 0
  }));
}

/**
 * Rows for the Book lengths card, in the API's bucket order.
 * buckets is length_distribution.year or length_distribution.all_time: [{ label: API key, count }].
 */
export function lengthDistributionRows(buckets) {
  if (!Array.isArray(buckets)) return [];
  return labelCountRows(buckets.map((b) => ({ label: LENGTH_LABELS[b.label] ?? b.label, count: b.count })));
}

/**
 * Rows for the Ratings by format card, in the API's order (count desc, then label asc).
 * items: [{ label, average, count }] with average on the 0..5 scale. pct is average/5 as 0..100, clamped.
 */
export function formatRatingRows(items) {
  if (!Array.isArray(items) || items.length === 0) return [];
  return items.map((i) => ({
    label: i.label,
    average: i.average,
    count: i.count,
    pct: Math.min(100, Math.max(0, Math.round((i.average / 5) * 100)))
  }));
}

/**
 * Present-day unread backlog comparison between owned-unread works and unowned TBR works.
 * Returns both counts, their total, and integer percentage shares summing to 100 when total > 0 (0/0 when total is 0).
 */
export function backlogComparison(ownedUnread, unownedTbr) {
  const owned = Math.max(0, Number.isFinite(ownedUnread) ? Math.trunc(ownedUnread) : 0);
  const unowned = Math.max(0, Number.isFinite(unownedTbr) ? Math.trunc(unownedTbr) : 0);
  const total = owned + unowned;
  if (total === 0) {
    return { ownedUnread: 0, unownedTbr: 0, total: 0, ownedPct: 0, unownedPct: 0 };
  }
  const ownedPct = Math.round((owned / total) * 100);
  const unownedPct = 100 - ownedPct;
  return { ownedUnread: owned, unownedTbr: unowned, total, ownedPct, unownedPct };
}
