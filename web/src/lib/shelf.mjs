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
  sort = '',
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
  const trimmedSort = String(sort ?? '').trim();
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
  else if (trimmedSort) p.set('sort', trimmedSort);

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
 * Returns a clean, immutable snapshot of all committed Shelf filters and sort.
 * Filtered or unfiltered Up Next views always use sort=up_next.
 */
export function snapshotShelfFilters({
  q = '',
  filter = 'all',
  format = 'all',
  sort = '',
  genre = '',
  authorId = '',
  seriesId = '',
  tag = ''
} = {}) {
  const safeFilter = String(filter ?? 'all').trim() || 'all';
  const safeFormat = String(format ?? 'all').trim().toLowerCase();
  return Object.freeze({
    q: String(q ?? '').trim(),
    filter: safeFilter,
    format: safeFormat === 'physical' || safeFormat === 'audiobook' ? safeFormat : 'all',
    sort: safeFilter === 'up_next' ? 'up_next' : String(sort ?? '').trim(),
    genre: String(genre ?? '').trim(),
    authorId: String(authorId ?? '').trim(),
    seriesId: String(seriesId ?? '').trim(),
    tag: String(tag ?? '').trim()
  });
}

function abortError() {
  const err = new Error('Loading cancelled');
  err.name = 'AbortError';
  return err;
}

/**
 * Fetches every page matching `filters` from /api/v1/works using the caller-scoped `fetchPage(url, { signal })`.
 * Rejects loudly on invalid payloads, empty mid-stream pages, or total drift so partial loads are never presented as complete.
 */
export async function fetchAllWorksPages(
  filters,
  fetchPage,
  { signal, pageSize = MAX_SHELF_PAGE_SIZE, onProgress } = {}
) {
  if (typeof fetchPage !== 'function') {
    throw new Error('fetchAllWorksPages requires a fetchPage function');
  }
  const snapshot = snapshotShelfFilters(filters);
  const limit = clampPageLimit(pageSize);
  let all = [];
  let offset = 0;
  let expectedTotal = null;
  let pagesFetched = 0;

  while (expectedTotal === null || offset < expectedTotal) {
    if (signal?.aborted) throw abortError();
    const url = buildWorksUrl({ ...snapshot, limit, offset });
    const res = await fetchPage(url, { signal });
    if (signal?.aborted) throw abortError();

    if (!res || !Array.isArray(res.works) || !Number.isFinite(res.total) || res.total < 0) {
      throw new Error('Received an incomplete response while loading shelf books. Try again.');
    }
    pagesFetched += 1;

    const pageTotal = Math.floor(res.total);
    if (expectedTotal === null) {
      expectedTotal = pageTotal;
    } else if (pageTotal !== expectedTotal) {
      throw new Error(`The shelf changed while loading (${expectedTotal} → ${pageTotal} books). Retry to load a complete snapshot.`);
    }

    if (res.works.length === 0) {
      if (offset < expectedTotal) {
        throw new Error(`Loaded ${all.length} of ${expectedTotal} matching books before the server stopped returning pages. Try again.`);
      }
      break;
    }

    const existingIds = new Set(all.map((w) => w.id));
    const pageIds = new Set();
    for (const w of res.works) {
      const id = w?.id;
      if (existingIds.has(id) || pageIds.has(id)) {
        throw new Error('The shelf order changed while loading (overlapping books detected). Retry to load a complete snapshot.');
      }
      pageIds.add(id);
    }

    all = mergeWorksPage(all, res.works, offset);
    offset += res.works.length;
    onProgress?.({ loaded: all.length, expectedTotal, page: pagesFetched });

    if (expectedTotal === 0) break;
  }

  if (all.length !== (expectedTotal ?? 0)) {
    throw new Error(`Loaded ${all.length} of ${expectedTotal ?? 0} unique matching books. Retry to load a complete snapshot.`);
  }

  return {
    works: all,
    total: expectedTotal ?? 0,
    filters: snapshot,
    pagesFetched
  };
}

const FILTER_LABELS = {
  all: 'All books',
  owned: 'Owned',
  owned_unread: 'Owned & Unread',
  up_next: 'Up Next',
  tbr: 'TBR',
  unowned_tbr: 'Unowned TBR',
  reading: 'Reading',
  read: 'Read',
  dnf: 'DNF'
};

/** Human-readable label for a shelf filter enum value. */
export function shelfFilterLabel(filter) {
  return FILTER_LABELS[filter] ?? filter;
}

const FORMAT_LABELS = {
  physical: 'Physical',
  audiobook: 'Audio'
};

const SORT_LABELS = {
  updated: 'Recently updated',
  title: 'Title (A–Z)',
  author: 'Author (A–Z)',
  rating: 'Highest rated',
  finished: 'Recently finished',
  up_next: 'Queue order'
};

/** Label for the automatic (omitted-param) sort option depending on whether a text search is active. */
export function defaultSortLabel(query = '') {
  return String(query ?? '').trim() ? 'Relevance (default)' : 'Recently updated (default)';
}

/** Concise human-readable description of a committed shelf filter snapshot. */
export function describeShelfFilters(snapshot, { authorName = '', seriesName = '' } = {}) {
  const s = snapshotShelfFilters(snapshot);
  const parts = [];
  parts.push(FILTER_LABELS[s.filter] ?? s.filter);
  if (s.format !== 'all') parts.push(FORMAT_LABELS[s.format] ?? s.format);
  if (s.q) parts.push(`Search: “${s.q}”`);
  if (s.authorId) parts.push(`Author: ${authorName || s.authorId}`);
  if (s.seriesId) parts.push(`Series: ${seriesName || s.seriesId}`);
  if (s.genre) parts.push(`Genre: ${s.genre}`);
  if (s.tag) parts.push(`Tag: ${s.tag}`);
  if (s.sort && s.filter !== 'up_next') {
    parts.push(`Sort: ${SORT_LABELS[s.sort] ?? s.sort}`);
  }
  return parts.join(' · ');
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
