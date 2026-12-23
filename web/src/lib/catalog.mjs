/**
 * Pure cross-entity Catalog search helpers.
 * Shared by CatalogMatches and node:test unit tests.
 */
import { filterAuthors } from './authors.mjs';
import { filterSeries } from './series.mjs';

function rankByPrefix(items, needle, limit) {
  const prefix = [];
  const substring = [];
  for (const item of items) {
    const name = String(item?.name ?? '').trim().toLowerCase();
    if (name.startsWith(needle)) prefix.push(item);
    else substring.push(item);
  }
  return prefix.concat(substring).slice(0, Math.max(0, limit));
}

/**
 * Returns matching authors and series for a catalog query, placing prefix matches
 * before substring matches and capping each group at `limit`.
 */
export function catalogMatches({ authors, series, q, limit = 4 } = {}) {
  const needle = typeof q === 'string' ? q.trim().toLowerCase() : '';
  if (!needle) return { authors: [], series: [] };

  const matchedAuthors = filterAuthors(Array.isArray(authors) ? authors : [], needle);
  const matchedSeries = filterSeries(Array.isArray(series) ? series : [], { q: needle, missingOnly: false });

  return {
    authors: rankByPrefix(matchedAuthors, needle, limit),
    series: rankByPrefix(matchedSeries, needle, limit)
  };
}

/**
 * Formats a concise series summary for cross-entity match rows, e.g.
 * "3 owned · Missing #2, #4" or "3 owned · complete".
 */
export function formatSeriesMatchSummary(series) {
  const owned = Number(series?.owned_books ?? 0);
  const missing = Array.isArray(series?.missing_positions)
    ? [...series.missing_positions].sort((a, b) => a - b)
    : [];
  const status = missing.length > 0 ? `Missing #${missing.join(', #')}` : 'complete';
  return `${owned} owned · ${status}`;
}
