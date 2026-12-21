/**
 * Pure pagination, query-building, active-filter, and debounce helpers for ShelfView.
 * Shared by ShelfView.svelte and node:test unit tests.
 */

export const SHELF_PAGE_SIZE = 60;
export const MAX_SHELF_PAGE_SIZE = 500;
export const SEARCH_DEBOUNCE_MS = 300;

function clampPageLimit(limit) {
  const n = Math.floor(Number(limit));
  if (!Number.isFinite(n) || n <= 0) return SHELF_PAGE_SIZE;
  return Math.min(MAX_SHELF_PAGE_SIZE, n);
}

/**
 * Build the /api/v1/works URL for a Shelf view request with explicit limit and offset.
 * Filtered Up Next views always request sort=up_next.
 */
export function buildWorksUrl({
  q = '',
  filter = 'all',
  format = 'all',
  sort = 'updated',
  genre = '',
  authorId = '',
  seriesId = '',
  tag = '',
  limit = SHELF_PAGE_SIZE,
  offset = 0
} = {}) {
  const p = new URLSearchParams();
  const trimmedQ = String(q ?? '').trim();
  const trimmedFormat = String(format ?? '').trim().toLowerCase();
  const trimmedGenre = String(genre ?? '').trim();
  const trimmedAuthor = String(authorId ?? '').trim();
  const trimmedTag = String(tag ?? '').trim();

  if (trimmedQ) p.set('q', trimmedQ);
  if (filter && filter !== 'all') p.set('filter', filter);
  if (trimmedFormat === 'physical' || trimmedFormat === 'audiobook') p.set('format', trimmedFormat);
  if (trimmedAuthor) p.set('author_id', trimmedAuthor);
  if (seriesId) p.set('series_id', seriesId);
  if (trimmedGenre) p.set('genre', trimmedGenre);
  if (trimmedTag) p.set('tag', trimmedTag);
  if (filter === 'up_next') p.set('sort', 'up_next');
  else if (sort) p.set('sort', sort);

  const safeLimit = clampPageLimit(limit);
  const safeOffset = Math.max(0, Math.floor(Number(offset) || 0));
  p.set('limit', String(safeLimit));
  p.set('offset', String(safeOffset));
  return `/api/v1/works?${p.toString()}`;
}

/**
 * Merge a fetched page of works into the current list.
 * Offset 0 replaces the list; positive offsets append without duplicating IDs.
 */
export function mergeWorksPage(existing, incoming, offset = 0) {
  const next = Array.isArray(incoming) ? incoming : [];
  if (offset <= 0) return next.slice();
  const base = Array.isArray(existing) ? existing : [];
  const seen = new Set(base.map((w) => w.id));
  const merged = base.slice();
  for (const w of next) {
    if (!seen.has(w.id)) {
      seen.add(w.id);
      merged.push(w);
    }
  }
  return merged;
}

export function hasMoreWorks(loadedCount, total) {
  const loaded = Math.max(0, Number(loadedCount) || 0);
  const expected = Math.max(0, Number(total) || 0);
  return loaded < expected;
}

/** Format the honest subtitle count for the current Shelf state. */
export function formatShelfCount(loadedCount, total, { queueMode = false, loading = false, error = '' } = {}) {
  if (loading) return 'Loading books…';
  if (error) return 'Could not load shelf count';
  const count = Math.max(0, Number(total) || 0);
  const noun = count === 1 ? 'book' : 'books';
  if (queueMode) {
    return `${count} ${noun} in Up Next`;
  }
  const loaded = Math.max(0, Number(loadedCount) || 0);
  if (loaded < count) {
    return `Showing ${loaded} of ${count} ${noun}`;
  }
  return `${count} ${noun} matching this view`;
}

/** Resolve an active author ID against the caller-scoped /api/v1/authors list. */
export function resolveAuthorName(authors, authorId) {
  const target = String(authorId ?? '').trim();
  if (!target || !Array.isArray(authors)) return '';
  const match = authors.find((a) => a && a.id === target);
  return typeof match?.name === 'string' ? match.name : '';
}

export function hasActiveShelfFilters({ q = '', filter = 'all', format = 'all', genre = '', author = '', tag = '', series = '' } = {}) {
  const trimmedFormat = String(format ?? '').trim().toLowerCase();
  return Boolean(
    String(q ?? '').trim() ||
    (filter && filter !== 'all') ||
    (trimmedFormat && trimmedFormat !== 'all') ||
    String(genre ?? '').trim() ||
    String(author ?? '').trim() ||
    String(series ?? '').trim() ||
    String(tag ?? '').trim()
  );
}

/**
 * Single-slot debouncer for live search input.
 * Accepts optional `{ setTimeout, clearTimeout }` for deterministic unit testing.
 */
export function createDebouncer(callback, delayMs = SEARCH_DEBOUNCE_MS, timers = globalThis) {
  let timer = null;
  return {
    schedule(value) {
      if (timer !== null) timers.clearTimeout(timer);
      timer = timers.setTimeout(() => {
        timer = null;
        callback(value);
      }, delayMs);
    },
    cancel() {
      if (timer !== null) {
        timers.clearTimeout(timer);
        timer = null;
      }
    },
    pending() {
      return timer !== null;
    }
  };
}
