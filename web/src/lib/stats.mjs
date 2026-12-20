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
