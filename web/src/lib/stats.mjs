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
 * Rows for the Book lengths card, in the API's bucket order.
 * buckets is length_distribution.year or length_distribution.all_time: [{ label: API key, count }].
 * pct is 0..100 relative to the largest count; non-zero counts never drop below MIN_BAR_PCT.
 */
export function lengthDistributionRows(buckets) {
  if (!Array.isArray(buckets) || buckets.length === 0) return [];
  const max = Math.max(0, ...buckets.map((b) => b.count));
  return buckets.map((b) => ({
    label: LENGTH_LABELS[b.label] ?? b.label,
    count: b.count,
    pct: b.count > 0 && max > 0 ? Math.max(MIN_BAR_PCT, Math.round((b.count / max) * 100)) : 0
  }));
}
