/**
 * Stats view helpers: year discovery, multi-year comparison rows, and
 * latest-request-only async handling. Shared by StatsView and node unit tests.
 */
import { defaultShelfFilters, formatRoute } from './route.mjs';
import { label as impressionLabel } from './impression.mjs';
import { formatRating } from './format.mjs';

/** Route object for opening Your Shelf filtered to an Ownership × Reading State combination. */
export function shelfAxesRoute({ ownership = 'all', reading_state = 'all' } = {}) {
  return {
    view: 'shelf',
    filters: { ...defaultShelfFilters(), ownership, reading_state },
    book: null
  };
}

/** Route object for opening TBR filtered by ownership. */
export function tbrRoute({ ownership = 'all' } = {}) {
  return {
    view: 'tbr',
    filters: { ...defaultShelfFilters(), ownership, reading_state: 'tbr' },
    book: null
  };
}

/** Canonical href for opening Your Shelf filtered to an Ownership × Reading State combination. */
export function shelfAxesHref(axes) {
  return formatRoute(shelfAxesRoute(axes));
}

function safeCount(value) {
  return Math.max(0, Number.isFinite(value) ? Math.trunc(value) : 0);
}

/**
 * Present-day library snapshot counts and exact Shelf navigation links.
 * Independent of the selected year; uses existing StatsResponse.summary fields.
 */
export function librarySnapshotItems(summary) {
  const owned = safeCount(summary?.owned_works);
  const copies = safeCount(summary?.owned_copies);
  const tbr = safeCount(summary?.tbr_count);
  const wishlist = safeCount(summary?.unowned_tbr);
  const ownedUnread = safeCount(summary?.owned_unread);

  return [
    {
      key: 'owned',
      label: 'Owned',
      value: owned,
      sub: `${copies} ${copies === 1 ? 'copy' : 'copies'}`,
      route: shelfAxesRoute({ ownership: 'owned', reading_state: 'all' }),
      href: shelfAxesHref({ ownership: 'owned', reading_state: 'all' }),
      ariaLabel: `View ${owned} owned ${owned === 1 ? 'book' : 'books'} on Your Shelf`
    },
    {
      key: 'tbr',
      label: 'TBR',
      value: tbr,
      sub: 'on your reading list',
      route: tbrRoute(),
      href: formatRoute(tbrRoute()),
      ariaLabel: `View ${tbr} TBR ${tbr === 1 ? 'book' : 'books'} on TBR`
    },
    {
      key: 'wishlist',
      label: 'Wishlist',
      value: wishlist,
      sub: 'TBR, not owned',
      route: tbrRoute({ ownership: 'not_owned' }),
      href: formatRoute(tbrRoute({ ownership: 'not_owned' })),
      ariaLabel: `View ${wishlist} wishlist ${wishlist === 1 ? 'book' : 'books'} on TBR`
    },
    {
      key: 'owned_unread',
      label: 'Owned & Unread',
      value: ownedUnread,
      sub: 'owned, unread by you',
      route: shelfAxesRoute({ ownership: 'owned', reading_state: 'unread' }),
      href: shelfAxesHref({ ownership: 'owned', reading_state: 'unread' }),
      ariaLabel: `View ${ownedUnread} owned and unread ${ownedUnread === 1 ? 'book' : 'books'} on Your Shelf`
    }
  ];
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

/** Finished-run impression rows in API order, with absent ratings kept explicit. */
export function impressionRatingRows(items) {
  if (!Array.isArray(items)) return [];
  return items.map((item) => ({
    label: impressionLabel(item.label), count: item.count,
    average: item.average_rating == null ? 'No ratings' : formatRating(item.average_rating)
  }));
}

/** Join scoped historical runs with the independent current-work snapshot. */
export function dnfReasonRows(historical, current) {
  const runs = new Map((historical ?? []).map((item) => [item.label, item.count]));
  const works = new Map((current ?? []).map((item) => [item.label, item.count]));
  return [...new Set([...runs.keys(), ...works.keys()])].sort().map((key) => {
    const route = { view: 'shelf', filters: { ...defaultShelfFilters(), reading_state: 'dnf', dnf_reason: key }, book: null };
    return { label: impressionLabel(key), runs: runs.get(key) ?? 0, works: works.get(key) ?? 0, route, href: formatRoute(route) };
  });
}
