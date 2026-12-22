/**
 * Pure pagination, query-building, active-filter, tag-selector, and debounce helpers for ShelfView.
 * Shared by ShelfView.svelte and node:test unit tests.
 */
import { runLatest } from './stats.mjs';
import { label as impressionValueLabel } from './impression.mjs';
import { DEFAULT_SHELF_FILTERS, SHELF_IMPRESSION_FILTER_KEYS, isWishlistFilters, normalizeShelfFilters } from './route.mjs';

export const SHELF_PAGE_SIZE = 60;
export const MAX_SHELF_PAGE_SIZE = 500;
export const SEARCH_DEBOUNCE_MS = 300;

function clampPageLimit(limit) {
  const n = Math.floor(Number(limit));
  if (!Number.isFinite(n) || n <= 0) return SHELF_PAGE_SIZE;
  return Math.min(MAX_SHELF_PAGE_SIZE, n);
}

export const IMPRESSION_FILTER_FIELDS = Object.freeze([
  Object.freeze({ key: 'mood', label: 'Mood', allText: 'All moods', emptyText: 'No moods recorded yet' }),
  Object.freeze({ key: 'pace', label: 'Pace', allText: 'All paces', emptyText: 'No pace recorded yet' }),
  Object.freeze({ key: 'worked', label: 'Worked', allText: 'All worked facets', emptyText: 'No worked facets recorded yet' }),
  Object.freeze({ key: 'dragged', label: 'Dragged', allText: 'All dragged facets', emptyText: 'No dragged facets recorded yet' }),
  Object.freeze({ key: 'dnf_reason', label: 'DNF reason', allText: 'All DNF reasons', emptyText: 'No DNF reasons recorded yet' }),
  Object.freeze({ key: 'keep', label: 'Keep', allText: 'All keep verdicts', emptyText: 'No keep verdicts recorded yet' })
]);

function pickImpressionFilters(source) {
  const out = {};
  for (const key of SHELF_IMPRESSION_FILTER_KEYS) {
    out[key] = source?.[key] ?? '';
  }
  return out;
}

/** Format a canonical impression enum value for human-readable UI labels and chips. */
export function formatImpressionLabel(value) {
  const text = impressionValueLabel(String(value ?? '').trim());
  if (!text) return '';
  return text.charAt(0).toUpperCase() + text.slice(1);
}

/** Empty facet buckets matching GET /api/v1/impression-facets. */
export function emptyImpressionFacets() {
  const out = {};
  for (const key of SHELF_IMPRESSION_FILTER_KEYS) {
    out[key] = [];
  }
  return out;
}

function parseLabelCounts(list, errorMessage) {
  if (!Array.isArray(list)) {
    throw new Error(errorMessage);
  }
  return list.map((item) => {
    if (
      !item ||
      typeof item !== 'object' ||
      typeof item.label !== 'string' ||
      !item.label.trim() ||
      typeof item.count !== 'number' ||
      !Number.isFinite(item.count) ||
      item.count < 0
    ) {
      throw new Error(errorMessage);
    }
    return {
      label: item.label.trim(),
      count: Math.floor(item.count)
    };
  });
}

/**
 * Apply a partial filter patch to the current Shelf filters.
 * Changing Ownership away from 'owned' clears any format filter so it is never stranded;
 * selecting Physical/Audio promotes Ownership to 'owned' via normalizeShelfFilters.
 */
export function applyShelfFilterPatch(current, patch = {}) {
  const next = {
    q: current?.q ?? '',
    ownership: current?.ownership ?? 'all',
    reading_state: current?.reading_state ?? 'all',
    format: current?.format ?? 'all',
    sort: current?.sort ?? '',
    genre: current?.genre ?? '',
    author: current?.author ?? '',
    tag: current?.tag ?? '',
    series: current?.series ?? '',
    ...pickImpressionFilters(current),
    ...patch
  };
  if ('ownership' in patch && patch.ownership !== 'owned' && !('format' in patch)) {
    next.format = 'all';
  }
  if ('format' in patch && !('ownership' in patch)) {
    const rawFormat = String(patch.format ?? '').trim().toLowerCase();
    if (rawFormat === 'physical' || rawFormat === 'audiobook') {
      next.ownership = 'owned';
    }
  }
  return normalizeShelfFilters(next);
}

/**
 * Build the /api/v1/works URL for a Shelf view request with explicit limit and offset.
 * Filtered Up Next views always request sort=up_next.
 */
export function buildWorksUrl({
  q = '',
  ownership = 'all',
  reading_state = 'all',
  format = 'all',
  sort = '',
  genre = '',
  authorId = '',
  seriesId = '',
  tag = '',
  mood = '',
  pace = '',
  worked = '',
  dragged = '',
  dnf_reason = '',
  keep = '',
  limit = SHELF_PAGE_SIZE,
  offset = 0
} = {}) {
  const f = normalizeShelfFilters({
    q,
    ownership,
    reading_state,
    format,
    sort,
    genre,
    author: authorId,
    series: seriesId,
    tag,
    mood,
    pace,
    worked,
    dragged,
    dnf_reason,
    keep
  });
  const p = new URLSearchParams();

  if (f.q) p.set('q', f.q);
  if (f.ownership !== 'all') p.set('ownership', f.ownership);
  if (f.reading_state !== 'all') p.set('reading_state', f.reading_state);
  if (f.format !== 'all') p.set('format', f.format);
  if (f.author) p.set('author_id', f.author);
  if (f.series) p.set('series_id', f.series);
  if (f.genre) p.set('genre', f.genre);
  if (f.tag) p.set('tag', f.tag);
  for (const key of SHELF_IMPRESSION_FILTER_KEYS) {
    if (f[key]) p.set(key, f[key]);
  }
  if (f.reading_state === 'up_next') p.set('sort', 'up_next');
  else if (f.sort) p.set('sort', f.sort);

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

/**
 * Guard pagination appends so they never cancel a pending in-place refresh
 * and append from a stale offset.
 */
export function canStartShelfAppend({
  queueMode = false,
  loading = false,
  loadingMore = false,
  refreshing = false,
  loadError = '',
  loadedCount = 0,
  total = 0
} = {}) {
  return (
    !queueMode &&
    !loading &&
    !loadingMore &&
    !refreshing &&
    !loadError &&
    hasMoreWorks(loadedCount, total)
  );
}

/**
 * Compute how many works to fetch on an in-place Shelf refresh.
 * Always requests at least one page and keeps every already-loaded item.
 */
export function shelfRefreshTarget(loadedCount, pageSize = SHELF_PAGE_SIZE) {
  const minPage = clampPageLimit(pageSize);
  const loaded = Math.max(0, Math.floor(Number(loadedCount) || 0));
  return Math.max(minPage, loaded);
}

/**
 * Fetch matching works from offset 0 up to `targetCount` (or server total, whichever is smaller),
 * paging in chunks of at most MAX_SHELF_PAGE_SIZE so in-place refreshes preserve deep pagination.
 */
export async function fetchWorksUpTo(
  filters,
  targetCount,
  fetchPage,
  { signal, pageSize = MAX_SHELF_PAGE_SIZE } = {}
) {
  if (typeof fetchPage !== 'function') {
    throw new Error('fetchWorksUpTo requires a fetchPage function');
  }
  const snapshot = snapshotShelfFilters(filters);
  const desired = shelfRefreshTarget(targetCount);
  const chunkCap = clampPageLimit(pageSize);
  let collected = [];
  let offset = 0;
  let total = null;

  while (collected.length < desired && (total === null || offset < total)) {
    if (signal?.aborted) throw abortError();
    const limit = Math.min(chunkCap, desired - collected.length);
    const url = buildWorksUrl({ ...snapshot, limit, offset });
    const res = await fetchPage(url, { signal });
    if (signal?.aborted) throw abortError();

    if (!res || !Array.isArray(res.works) || !Number.isFinite(res.total) || res.total < 0) {
      throw new Error('Received an incomplete response while refreshing shelf books. Try again.');
    }

    total = Math.floor(res.total);
    if (res.works.length === 0) break;

    collected = mergeWorksPage(collected, res.works, offset);
    offset += res.works.length;
  }

  return {
    works: collected,
    total: total ?? 0
  };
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
  return `${count} ${noun}`;
}

/** Resolve an active author ID against the caller-scoped /api/v1/authors list. */
export function resolveAuthorName(authors, authorId) {
  const target = String(authorId ?? '').trim();
  if (!target || !Array.isArray(authors)) return '';
  const match = authors.find((a) => a && a.id === target);
  return typeof match?.name === 'string' ? match.name : '';
}

/**
 * Normalize a tag label for equality matching using the same trim and ASCII case-folding
 * semantics as the backend's SQLite `lower(trim(...))` tag filter.
 */
export function normalizeTagKey(tag) {
  return String(tag ?? '')
    .trim()
    .replace(/[A-Z]/g, (ch) => String.fromCharCode(ch.charCodeAt(0) + 32));
}

/**
 * Validate and normalize a GET /api/v1/tags response `{ tags: [{ label, count }] }`.
 * Fails loudly on malformed payloads so failures are never shown as "no tags".
 */
export function parseTagsResponse(payload) {
  if (!payload || typeof payload !== 'object') {
    throw new Error('Received an invalid tags response');
  }
  return parseLabelCounts(payload.tags, 'Received an invalid tags response');
}

/**
 * Validate and normalize a GET /api/v1/impression-facets response.
 * Fails loudly on malformed payloads so failures are never shown as empty facets.
 */
export function parseImpressionFacetsResponse(payload) {
  const errorMessage = 'Received an invalid impression facets response';
  if (!payload || typeof payload !== 'object') {
    throw new Error(errorMessage);
  }
  const out = {};
  for (const key of SHELF_IMPRESSION_FILTER_KEYS) {
    out[key] = parseLabelCounts(payload[key], errorMessage);
  }
  return out;
}

/**
 * Derive honest state, options, selected value, and status copy for one impression filter selector.
 * Fetched facets from GET /api/v1/impression-facets are the sole source of selectable options.
 */
export function buildImpressionSelectorState(
  field,
  { facets = null, activeValue = '', loading = false, loaded = false, error = '' } = {}
) {
  const trimmedActive = String(activeValue ?? '').trim().toLowerCase();
  const errorMessage = typeof error === 'string' ? error.trim() : '';
  const items = Array.isArray(facets?.[field.key]) ? facets[field.key] : [];

  let status = 'loading';
  if (loading) status = 'loading';
  else if (errorMessage) status = 'error';
  else if (!loaded) status = 'loading';
  else if (items.length === 0) status = 'empty';
  else status = 'ready';

  const safeItems = status === 'ready' ? items : [];
  const options = safeItems.map((item) => {
    const formatted = formatImpressionLabel(item.label);
    return {
      value: item.label,
      label: formatted,
      count: item.count,
      text: `${formatted} (${item.count})`
    };
  });

  const matched =
    status === 'ready' && trimmedActive
      ? options.find((opt) => opt.value === trimmedActive) ?? null
      : null;

  const activeUnavailable = Boolean(trimmedActive) && (status === 'empty' || (status === 'ready' && !matched));
  const formattedActive = formatImpressionLabel(trimmedActive);

  let unavailableOption = null;
  if (trimmedActive && !matched) {
    if (status === 'loading') {
      unavailableOption = { value: trimmedActive, text: `${formattedActive} (loading…)`, reason: 'loading' };
    } else if (status === 'error') {
      unavailableOption = { value: trimmedActive, text: `${formattedActive} (unverified)`, reason: 'error' };
    } else {
      unavailableOption = { value: trimmedActive, text: `${formattedActive} (unavailable)`, reason: 'unavailable' };
    }
  }

  let statusMessage = '';
  if (status === 'loading') statusMessage = 'Loading…';
  else if (status === 'error') statusMessage = 'Could not load';
  else if (status === 'empty') statusMessage = field.emptyText;
  else if (activeUnavailable) statusMessage = 'Selected value unavailable';

  return {
    key: field.key,
    label: field.label,
    selectId: `shelf-${field.key}`,
    status,
    clearOption: { value: '', text: field.allText },
    options,
    selectValue: matched ? matched.value : trimmedActive,
    activeValue: trimmedActive,
    matched,
    activeUnavailable,
    unavailableOption,
    activeChipLabel: matched ? matched.label : formattedActive,
    statusMessage,
    error: status === 'error' ? errorMessage : ''
  };
}

/**
 * Derive selector view models and aggregate status for all 6 impression filter dimensions.
 */
export function buildImpressionSelectorsState({
  facets = null,
  filters = {},
  loading = false,
  loaded = false,
  error = ''
} = {}) {
  const selectors = IMPRESSION_FILTER_FIELDS.map((field) =>
    buildImpressionSelectorState(field, {
      facets,
      activeValue: filters?.[field.key] ?? '',
      loading,
      loaded,
      error
    })
  );
  const unavailable = {};
  for (const s of selectors) {
    unavailable[s.key] = s.activeUnavailable;
  }
  const errorMessage = typeof error === 'string' ? error.trim() : '';
  const hasAny = selectors.some((s) => s.options.length > 0);
  let status = 'loading';
  if (loading) status = 'loading';
  else if (errorMessage) status = 'error';
  else if (!loaded) status = 'loading';
  else if (!hasAny) status = 'empty';
  else status = 'ready';

  return {
    status,
    hasAny,
    selectors,
    unavailable,
    error: status === 'error' ? errorMessage : ''
  };
}

/**
 * Fetch the signed-in user's impression facets via `runLatest`.
 * Clears prior facet options on start and on error so stale or cross-session options cannot linger.
 */
export function loadImpressionFacets(latest, fetchFacets, onState) {
  return runLatest(
    latest,
    async (signal) => parseImpressionFacetsResponse(await fetchFacets(signal)),
    {
      onStart: () => {
        onState({ facets: emptyImpressionFacets(), loading: true, loaded: false, error: '' });
      },
      onSuccess: (facets) => {
        onState({ facets, loading: false, loaded: true, error: '' });
      },
      onError: (err) => {
        const message = err instanceof Error && err.message ? err.message : 'Unexpected error';
        onState({ facets: emptyImpressionFacets(), loading: false, loaded: false, error: message });
      }
    }
  );
}

/**
 * Derive honest state, options, selected value, and chip copy for Shelf's personal tag selector.
 * Fetched tags from GET /api/v1/tags are the sole source of selectable tag choices.
 */
export function buildTagSelectorState({
  tags = [],
  activeTag = '',
  loading = false,
  loaded = false,
  error = ''
} = {}) {
  const trimmedActive = String(activeTag ?? '').trim();
  const errorMessage = typeof error === 'string' ? error.trim() : '';

  let status = 'loading';
  if (loading) status = 'loading';
  else if (errorMessage) status = 'error';
  else if (!loaded) status = 'loading';
  else if (!Array.isArray(tags) || tags.length === 0) status = 'empty';
  else status = 'ready';

  const safeTags = status === 'ready' ? tags : [];
  const options = safeTags.map((t) => ({
    value: t.label,
    label: t.label,
    count: t.count,
    text: `${t.label} (${t.count})`
  }));

  const activeKey = normalizeTagKey(trimmedActive);
  const matchedTag =
    status === 'ready' && activeKey
      ? safeTags.find((t) => normalizeTagKey(t.label) === activeKey) ?? null
      : null;

  const activeUnavailable = Boolean(trimmedActive) && (status === 'empty' || (status === 'ready' && !matchedTag));

  let unavailableOption = null;
  if (trimmedActive && !matchedTag) {
    if (status === 'loading') {
      unavailableOption = { value: trimmedActive, text: `${trimmedActive} (loading…)`, reason: 'loading' };
    } else if (status === 'error') {
      unavailableOption = { value: trimmedActive, text: `${trimmedActive} (unverified)`, reason: 'error' };
    } else {
      unavailableOption = { value: trimmedActive, text: `${trimmedActive} (unavailable)`, reason: 'unavailable' };
    }
  }

  let statusMessage = '';
  if (status === 'loading') statusMessage = 'Loading tags…';
  else if (status === 'error') statusMessage = 'Could not load tags';
  else if (status === 'empty') statusMessage = 'No tags indexed yet';
  else if (activeUnavailable) statusMessage = 'Selected tag unavailable';

  return {
    status,
    clearOption: { value: '', text: 'All tags' },
    options,
    selectValue: matchedTag ? matchedTag.label : trimmedActive,
    activeTag: trimmedActive,
    matchedTag,
    activeUnavailable,
    unavailableOption,
    activeChipLabel: matchedTag ? matchedTag.label : trimmedActive,
    statusMessage,
    error: status === 'error' ? errorMessage : ''
  };
}

/**
 * Fetch the signed-in user's personal tags via `runLatest`.
 * Clears prior tag options on start and on error so stale or cross-session options cannot linger.
 */
export function loadPersonalTags(latest, fetchTags, onState) {
  return runLatest(
    latest,
    async (signal) => parseTagsResponse(await fetchTags(signal)),
    {
      onStart: () => {
        onState({ tags: [], loading: true, loaded: false, error: '' });
      },
      onSuccess: (tags) => {
        onState({ tags, loading: false, loaded: true, error: '' });
      },
      onError: (err) => {
        const message = err instanceof Error && err.message ? err.message : 'Unexpected error';
        onState({ tags: [], loading: false, loaded: false, error: message });
      }
    }
  );
}

export function hasActiveShelfFilters({
  q = '',
  ownership = 'all',
  reading_state = 'all',
  format = 'all',
  genre = '',
  author = '',
  tag = '',
  series = '',
  mood = '',
  pace = '',
  worked = '',
  dragged = '',
  dnf_reason = '',
  keep = ''
} = {}) {
  const f = normalizeShelfFilters({
    q,
    ownership,
    reading_state,
    format,
    genre,
    author,
    tag,
    series,
    mood,
    pace,
    worked,
    dragged,
    dnf_reason,
    keep
  });
  return Boolean(
    f.q ||
    f.ownership !== 'all' ||
    f.reading_state !== 'all' ||
    f.format !== 'all' ||
    f.genre ||
    f.author ||
    f.series ||
    f.tag ||
    SHELF_IMPRESSION_FILTER_KEYS.some((key) => f[key])
  );
}

/**
 * Returns a clean, immutable snapshot of all committed Shelf filters and sort.
 * Filtered or unfiltered Up Next views always use sort=up_next.
 */
export function snapshotShelfFilters({
  q = '',
  ownership = 'all',
  reading_state = 'all',
  format = 'all',
  sort = '',
  genre = '',
  authorId = '',
  seriesId = '',
  tag = '',
  mood = '',
  pace = '',
  worked = '',
  dragged = '',
  dnf_reason = '',
  keep = ''
} = {}) {
  const f = normalizeShelfFilters({
    q,
    ownership,
    reading_state,
    format,
    sort,
    genre,
    author: authorId,
    series: seriesId,
    tag,
    mood,
    pace,
    worked,
    dragged,
    dnf_reason,
    keep
  });
  return Object.freeze({
    q: f.q,
    ownership: f.ownership,
    reading_state: f.reading_state,
    format: f.format,
    sort: f.reading_state === 'up_next' ? 'up_next' : f.sort,
    genre: f.genre,
    authorId: f.author,
    seriesId: f.series,
    tag: f.tag,
    ...pickImpressionFilters(f)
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

export const OWNERSHIP_LABELS = Object.freeze({
  all: 'All',
  owned: 'Owned',
  not_owned: 'Not owned'
});

export const READING_STATE_LABELS = Object.freeze({
  all: 'All',
  unread: 'Unread',
  tbr: 'TBR',
  up_next: 'Up Next',
  reading: 'Reading',
  read: 'Read',
  dnf: 'DNF'
});

/** Human-readable label for a shelf ownership value. */
export function shelfOwnershipLabel(ownership) {
  return OWNERSHIP_LABELS[ownership] ?? ownership;
}

/** Human-readable label for a shelf reading state value. */
export function shelfReadingStateLabel(readingState) {
  return READING_STATE_LABELS[readingState] ?? readingState;
}

const FORMAT_LABELS = {
  physical: 'Physical',
  audiobook: 'Audio'
};

const SORT_LABELS = {
  updated: 'Recently updated',
  added: 'Date added',
  title: 'Title (A–Z)',
  author: 'Author (A–Z)',
  rating: 'Highest rated',
  finished: 'Recently finished',
  up_next: 'Queue order'
};

/**
 * Derive unified active-chip descriptors, Filters disclosure badge count, total active count,
 * and clean reset patch for Shelf's toolbar.
 * Queue order always overrides sort in Up Next, so explicit sort is neither counted nor chipped there.
 */
export function buildShelfFilterState({
  q = '',
  ownership = 'all',
  reading_state = 'all',
  format = 'all',
  sort = '',
  genre = '',
  authorId = '',
  authorLabel = '',
  seriesId = '',
  seriesLabel = '',
  tag = '',
  tagLabel = '',
  tagUnavailable = false,
  mood = '',
  pace = '',
  worked = '',
  dragged = '',
  dnf_reason = '',
  keep = '',
  impressionUnavailable = {}
} = {}) {
  const f = normalizeShelfFilters({
    q,
    ownership,
    reading_state,
    format,
    sort,
    genre,
    author: authorId,
    series: seriesId,
    tag,
    mood,
    pace,
    worked,
    dragged,
    dnf_reason,
    keep
  });
  const safeSort = f.reading_state === 'up_next' ? '' : f.sort;

  const chips = [];
  if (f.q) {
    chips.push({
      key: 'q',
      label: 'Search',
      value: `“${f.q}”`,
      ariaLabel: `Clear search filter ${f.q}`,
      clearPatch: { q: '' },
      mode: 'replace',
      serif: false,
      unavailable: false
    });
  }
  const wishlist = isWishlistFilters(f);
  if (wishlist) {
    chips.push({
      key: 'wishlist',
      label: 'View',
      value: 'Wishlist',
      ariaLabel: 'Clear Wishlist filter',
      clearPatch: { ownership: 'all', reading_state: 'all' },
      mode: 'push',
      serif: false,
      unavailable: false
    });
  } else {
    if (f.reading_state !== 'all') {
      const value = shelfReadingStateLabel(f.reading_state);
      chips.push({
        key: 'reading_state',
        label: 'Reading',
        value,
        ariaLabel: `Clear reading state filter ${value}`,
        clearPatch: { reading_state: 'all' },
        mode: 'push',
        serif: false,
        unavailable: false
      });
    }
    if (f.ownership !== 'all') {
      const value = shelfOwnershipLabel(f.ownership);
      chips.push({
        key: 'ownership',
        label: 'Ownership',
        value,
        ariaLabel: `Clear ownership filter ${value}`,
        clearPatch: { ownership: 'all' },
        mode: 'push',
        serif: false,
        unavailable: false
      });
    }
  }
  if (f.author) {
    const value = String(authorLabel ?? '').trim() || f.author;
    chips.push({
      key: 'author',
      label: 'Author',
      value,
      ariaLabel: `Clear author filter ${value}`,
      clearPatch: { author: '' },
      mode: 'push',
      serif: true,
      unavailable: false
    });
  }
  if (f.series) {
    const value = String(seriesLabel ?? '').trim() || f.series;
    chips.push({
      key: 'series',
      label: 'Series',
      value,
      ariaLabel: `Clear series filter ${value}`,
      clearPatch: { series: '' },
      mode: 'push',
      serif: true,
      unavailable: false
    });
  }
  if (f.format !== 'all') {
    const value = FORMAT_LABELS[f.format] ?? f.format;
    chips.push({
      key: 'format',
      label: 'Format',
      value,
      ariaLabel: `Clear format filter ${value}`,
      clearPatch: { format: 'all' },
      mode: 'push',
      serif: false,
      unavailable: false
    });
  }
  if (f.genre) {
    chips.push({
      key: 'genre',
      label: 'Genre',
      value: f.genre,
      ariaLabel: `Clear genre filter ${f.genre}`,
      clearPatch: { genre: '' },
      mode: 'push',
      serif: false,
      unavailable: false
    });
  }
  if (f.tag) {
    const value = String(tagLabel ?? '').trim() || f.tag;
    const isUnavailable = Boolean(tagUnavailable);
    chips.push({
      key: 'tag',
      label: 'Tag',
      value,
      ariaLabel: isUnavailable
        ? `Clear unavailable tag filter ${value}`
        : `Clear tag filter ${value}`,
      clearPatch: { tag: '' },
      mode: 'push',
      serif: false,
      unavailable: isUnavailable
    });
  }
  let impressionActiveCount = 0;
  for (const field of IMPRESSION_FILTER_FIELDS) {
    if (!f[field.key]) continue;
    impressionActiveCount += 1;
    const value = formatImpressionLabel(f[field.key]);
    const isUnavailable = Boolean(impressionUnavailable?.[field.key]);
    const lowerLabel = field.label.toLowerCase();
    chips.push({
      key: field.key,
      label: field.label,
      value,
      ariaLabel: isUnavailable
        ? `Clear unavailable ${lowerLabel} filter ${value}`
        : `Clear ${lowerLabel} filter ${value}`,
      clearPatch: { [field.key]: '' },
      mode: 'push',
      serif: false,
      unavailable: isUnavailable
    });
  }
  if (safeSort) {
    const value = SORT_LABELS[safeSort] ?? safeSort;
    chips.push({
      key: 'sort',
      label: 'Sort',
      value,
      ariaLabel: `Clear sort ${value}`,
      clearPatch: { sort: '' },
      mode: 'push',
      serif: false,
      unavailable: false
    });
  }

  const axisPanelCount = wishlist
    ? 1
    : (f.ownership !== 'all' ? 1 : 0) + (f.reading_state !== 'all' ? 1 : 0);
  const panelActiveCount =
    axisPanelCount +
    (f.format !== 'all' ? 1 : 0) +
    (f.genre ? 1 : 0) +
    (f.tag ? 1 : 0) +
    impressionActiveCount +
    (safeSort ? 1 : 0);

  const activeCount = chips.length;

  return {
    chips,
    panelActiveCount,
    activeCount,
    hasChips: chips.length > 0,
    showClearAll: chips.length > 1,
    resetPatch: { ...DEFAULT_SHELF_FILTERS }
  };
}

/** Label for the automatic (omitted-param) sort option depending on whether a text search is active. */
export function defaultSortLabel(query = '') {
  return String(query ?? '').trim() ? 'Relevance (default)' : 'Recently updated (default)';
}

/** Concise human-readable description of a committed shelf filter snapshot. */
export function describeShelfFilters(snapshot, { authorName = '', seriesName = '' } = {}) {
  const s = snapshotShelfFilters(snapshot);
  const parts = [];
  if (isWishlistFilters(s)) {
    parts.push('Wishlist');
  } else if (s.ownership === 'all' && s.reading_state === 'all') {
    parts.push('All books');
  } else {
    if (s.ownership !== 'all') parts.push(OWNERSHIP_LABELS[s.ownership] ?? s.ownership);
    if (s.reading_state !== 'all') parts.push(READING_STATE_LABELS[s.reading_state] ?? s.reading_state);
  }
  if (s.format !== 'all') parts.push(FORMAT_LABELS[s.format] ?? s.format);
  if (s.q) parts.push(`Search: “${s.q}”`);
  if (s.authorId) parts.push(`Author: ${authorName || s.authorId}`);
  if (s.seriesId) parts.push(`Series: ${seriesName || s.seriesId}`);
  if (s.genre) parts.push(`Genre: ${s.genre}`);
  if (s.tag) parts.push(`Tag: ${s.tag}`);
  for (const field of IMPRESSION_FILTER_FIELDS) {
    if (s[field.key]) parts.push(`${field.label}: ${formatImpressionLabel(s[field.key])}`);
  }
  if (s.sort && s.reading_state !== 'up_next') {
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
