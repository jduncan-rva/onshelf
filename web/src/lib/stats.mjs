/**
 * Stats view helpers: year discovery, multi-year comparison rows, and
 * latest-request-only async handling. Shared by StatsView and node unit tests.
 */
import { defaultShelfFilters, formatRoute } from './route.mjs';

/** Route object for opening Your Shelf filtered to Unowned TBR works. */
export function unownedTbrShelfRoute() {
  return {
    view: 'shelf',
    filters: { ...defaultShelfFilters(), filter: 'unowned_tbr' },
    book: null
  };
}

/** Canonical href for opening Your Shelf filtered to Unowned TBR works. */
export function unownedTbrShelfHref() {
  return formatRoute(unownedTbrShelfRoute());
}

/** Server-discovered years plus the selected/current ones, deduplicated, newest first. */
export function yearOptions(availableYears, ...extra) {
  const set = new Set([...(availableYears ?? []), ...extra].filter(Boolean));
  return [...set].sort((a, b) => (a < b ? 1 : a > b ? -1 : 0));
}

/** One row per discoverable year (newest first); years without dated completions are zero rows. */
export function yearComparisonRows(availableYears, booksByYear) {
  const byYear = new Map((booksByYear ?? []).map((y) => [y.year, y]));
  return yearOptions(availableYears, ...byYear.keys()).map((year) => {
    const y = byYear.get(year);
    return {
      year,
      books: y?.books ?? 0,
      pages: y?.pages ?? 0,
      listening_seconds: y?.listening_seconds ?? 0
    };
  });
}

/**
 * Only the most recently begun request is "latest". begin() aborts the previous
 * request; cancel() invalidates everything (component cleanup).
 */
export function createLatestRequest() {
  let seq = 0;
  let controller = null;
  return {
    begin() {
      controller?.abort();
      controller = new AbortController();
      const id = ++seq;
      return { signal: controller.signal, isLatest: () => id === seq };
    },
    cancel() {
      seq++;
      controller?.abort();
      controller = null;
    }
  };
}

/**
 * Runs fetcher(signal) as the latest request. Stale results/errors are ignored and
 * never touch loading. Callbacks: onStart, onSuccess(data), onError(err), onSettled.
 */
export async function runLatest(latest, fetcher, { onStart, onSuccess, onError, onSettled }) {
  const req = latest.begin();
  onStart?.();
  try {
    const data = await fetcher(req.signal);
    if (req.isLatest()) onSuccess?.(data);
  } catch (err) {
    if (req.isLatest()) onError?.(err);
  } finally {
    if (req.isLatest()) onSettled?.();
  }
}

/**
 * Exact 0..100 share of max, with no floor or rounding so bars stay proportional.
 * Zero, negative, non-finite values and a non-positive max all yield 0.
 */
export function proportionalPct(value, max) {
  if (!Number.isFinite(value) || !Number.isFinite(max) || value <= 0 || max <= 0) return 0;
  return Math.min(100, (value / max) * 100);
}

/** Largest count in a list (0 when empty), the common maximum for a set of bars. */
export function maxCount(counts) {
  return Math.max(0, ...(counts ?? []).filter(Number.isFinite));
}

const LENGTH_LABELS = {
  short: 'Short (<300 pages)',
  medium: 'Medium (300–499 pages)',
  long: 'Long (500+ pages)',
  unknown: 'Unknown length'
};

/**
 * Bar rows for label counts, in the input order. Labels pass through verbatim.
 * items: [{ label, count }]. pct is the exact 0..100 share of the largest count.
 */
export function labelCountRows(items) {
  if (!Array.isArray(items) || items.length === 0) return [];
  const max = Math.max(0, ...items.map((i) => i.count));
  return items.map((i) => ({
    label: i.label,
    count: i.count,
    pct: proportionalPct(i.count, max)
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
