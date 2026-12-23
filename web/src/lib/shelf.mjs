/**
 * Pure pagination, query-building, active-filter, tag-selector, and debounce helpers for ShelfView.
 * Shared by ShelfView.svelte and node:test unit tests.
 */
import { runLatest } from './stats.mjs';
import { formatRating } from './format.mjs';
import { label as impressionValueLabel } from './impression.mjs';
import {
  DEFAULT_SHELF_FILTERS,
  SHELF_IMPRESSION_FILTER_KEYS,
  TBR_DEFAULT_SORT,
  TBR_SORTS,
  isWishlistFilters,
  normalizeFilterList,
  normalizeGenreKey,
  normalizeShelfFilters,
  normalizeTagKey
} from './route.mjs';

export { normalizeGenreKey, normalizeTagKey };

export const LENGTH_BUCKET_OPTIONS = Object.freeze([
  Object.freeze({ value: '', label: 'Any' }),
  Object.freeze({ value: 'short', label: 'Short' }),
  Object.freeze({ value: 'medium', label: 'Medium' }),
  Object.freeze({ value: 'long', label: 'Long' })
]);

export const LENGTH_LABELS = Object.freeze({
  short: 'Short',
  medium: 'Medium',
  long: 'Long'
});

export const RATED_OPTIONS = Object.freeze([
  Object.freeze({ value: '', label: 'Any' }),
  Object.freeze({ value: 'true', label: 'Rated' }),
  Object.freeze({ value: 'false', label: 'Unrated' })
]);

export const QUARTER_RATING_OPTIONS = Object.freeze(
  Array.from({ length: 20 }, (_, i) => {
    const val = (i + 1) * 0.25;
    return Object.freeze({ value: String(val), label: formatRating(val) });
  })
);

/** Human-readable explanation of StoryGraph length buckets for the active copy format. */
export function lengthBucketHint(format = 'all') {
  const f = String(format ?? '').trim().toLowerCase();
  if (f === 'physical') {
    return 'Short: <300 pp · Medium: 300–499 pp · Long: 500+ pp';
  }
  if (f === 'audiobook') {
    return 'Short: <8h · Medium: 8–<15h · Long: 15h+';
  }
  return 'Short: <300 pp or <8h · Medium: 300–499 pp or 8–<15h · Long: 500+ pp or 15h+';
}

/** Return honest validation errors for contradictory structured filter values. */
export function validateStructuredFilters(filters = {}) {
  const f = normalizeShelfFilters(filters);
  const errors = [];
  if (f.min_pages && f.max_pages && Number(f.min_pages) > Number(f.max_pages)) {
    errors.push('Minimum pages cannot exceed maximum pages.');
  }
  if (
    f.min_duration_minutes &&
    f.max_duration_minutes &&
    Number(f.min_duration_minutes) > Number(f.max_duration_minutes)
  ) {
    errors.push('Minimum audio duration cannot exceed maximum audio duration.');
  }
  if (f.min_rating && f.max_rating && Number(f.min_rating) > Number(f.max_rating)) {
    errors.push('Minimum rating cannot exceed maximum rating.');
  }
  if (f.rated === 'false' && (f.min_rating || f.max_rating)) {
    errors.push('Unrated cannot be combined with a minimum or maximum rating.');
  }
  return errors;
}

/** True when any structured filter added beyond basic axes/facets is active. */
export function hasStructuredShelfFilters(filters = {}) {
  const f = normalizeShelfFilters(filters);
  return Boolean(
    f.title ||
    f.author_name ||
    f.length ||
    f.min_pages ||
    f.max_pages ||
    f.min_duration_minutes ||
    f.max_duration_minutes ||
    f.min_rating ||
    f.max_rating ||
    f.rated
  );
}

/** Add `value` to a deduplicated filter list using `keyFn` equality. */
export function addFilterListValue(list, value, keyFn = normalizeGenreKey) {
  return normalizeFilterList([...(Array.isArray(list) ? list : list ? [list] : []), value], keyFn);
}

/** Remove `value` from a filter list using `keyFn` equality. */
export function removeFilterListValue(list, value, keyFn = normalizeGenreKey) {
  const target = keyFn(value);
  return normalizeFilterList(list, keyFn).filter((item) => keyFn(item) !== target);
}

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
 * Switching Rated to 'false' clears rating bounds; setting a rating bound clears 'false'.
 */
export function applyShelfFilterPatch(current, patch = {}) {
  const next = {
    q: current?.q ?? '',
    title: current?.title ?? '',
    author_name: current?.author_name ?? '',
    ownership: current?.ownership ?? 'all',
    reading_state: current?.reading_state ?? 'all',
    format: current?.format ?? 'all',
    sort: current?.sort ?? '',
    genre: current?.genre ?? [],
    author: current?.author ?? '',
    tag: current?.tag ?? [],
    series: current?.series ?? '',
    length: current?.length ?? '',
    min_pages: current?.min_pages ?? '',
    max_pages: current?.max_pages ?? '',
    min_duration_minutes: current?.min_duration_minutes ?? '',
    max_duration_minutes: current?.max_duration_minutes ?? '',
    min_rating: current?.min_rating ?? '',
    max_rating: current?.max_rating ?? '',
    rated: current?.rated ?? '',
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
  if ('rated' in patch && patch.rated === 'false') {
    if (!('min_rating' in patch)) next.min_rating = '';
    if (!('max_rating' in patch)) next.max_rating = '';
  }
  if (('min_rating' in patch || 'max_rating' in patch) && !('rated' in patch)) {
    if (next.rated === 'false' && (next.min_rating || next.max_rating)) {
      next.rated = '';
    }
  }
  return normalizeShelfFilters(next);
}

const FACET_ENDPOINTS = Object.freeze({
  genres: '/api/v1/genres',
  tags: '/api/v1/tags'
});

/**
 * Build a /api/v1/genres or /api/v1/tags URL with optional reading_state and ownership scoping.
 * Uses the same parameter names and values as /api/v1/works and omits 'all'.
 */
export function buildFacetUrl(facet, { reading_state = 'all', ownership = 'all' } = {}) {
  const path = FACET_ENDPOINTS[facet];
  if (!path) {
    throw new Error(`Unknown facet endpoint: ${facet}`);
  }
  const f = normalizeShelfFilters({ reading_state, ownership });
  const p = new URLSearchParams();
  if (f.reading_state !== 'all') p.set('reading_state', f.reading_state);
  if (f.ownership !== 'all') p.set('ownership', f.ownership);
  const qs = p.toString();
  return qs ? `${path}?${qs}` : path;
}

/**
 * Select honest empty-state copy for the TBR view based on active filters.
 * Distinguishes empty TBR, empty Wishlist (ownership=not_owned), and filtered no-matches.
 */
export function tbrEmptyState(filters = {}) {
  const f = normalizeShelfFilters({ ...filters, reading_state: 'tbr' });
  const hasSecondaryFilters = Boolean(
    f.q ||
    f.format !== 'all' ||
    f.genre.length > 0 ||
    f.tag.length > 0
  );
  if (!hasSecondaryFilters && f.ownership === 'all') {
    return {
      kind: 'empty_tbr',
      title: 'Your TBR is empty',
      description: 'Mark a book as TBR from Catalog or Scan & Check to build your reading list.',
      ctaLabel: '+ Add a book'
    };
  }
  if (!hasSecondaryFilters && f.ownership === 'not_owned') {
    return {
      kind: 'empty_wishlist',
      title: 'No wishlist books',
      description: 'Books you mark TBR without owning a copy appear here.',
      ctaLabel: ''
    };
  }
  return {
    kind: 'no_matches',
    title: 'No TBR books match these filters',
    description: 'Try adjusting or clearing your search, ownership, format, genre, or tag filters.',
    ctaLabel: 'Clear filters'
  };
}

/**
 * Build the /api/v1/works URL for a Shelf view request with explicit limit and offset.
 * Filtered Up Next views always request sort=up_next.
 */
export function buildWorksUrl({
  q = '',
  title = '',
  author_name = '',
  authorName = '',
  ownership = 'all',
  reading_state = 'all',
  format = 'all',
  sort = '',
  genre = [],
  authorId = '',
  seriesId = '',
  tag = [],
  length = '',
  min_pages = '',
  max_pages = '',
  min_duration_minutes = '',
  max_duration_minutes = '',
  min_rating = '',
  max_rating = '',
  rated = '',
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
    title,
    author_name: author_name || authorName,
    ownership,
    reading_state,
    format,
    sort,
    genre,
    author: authorId,
    series: seriesId,
    tag,
    length,
    min_pages,
    max_pages,
    min_duration_minutes,
    max_duration_minutes,
    min_rating,
    max_rating,
    rated,
    mood,
    pace,
    worked,
    dragged,
    dnf_reason,
    keep
  });
  const p = new URLSearchParams();

  if (f.q) p.set('q', f.q);
  if (f.title) p.set('title', f.title);
  if (f.author_name) p.set('author', f.author_name);
  if (f.ownership !== 'all') p.set('ownership', f.ownership);
  if (f.reading_state !== 'all') p.set('reading_state', f.reading_state);
  if (f.format !== 'all') p.set('format', f.format);
  if (f.author) p.set('author_id', f.author);
  if (f.series) p.set('series_id', f.series);
  for (const g of f.genre) p.append('genre', g);
  for (const t of f.tag) p.append('tag', t);
  if (f.length) p.set('length', f.length);
  if (f.min_pages) p.set('min_pages', f.min_pages);
  if (f.max_pages) p.set('max_pages', f.max_pages);
  if (f.min_duration_minutes) p.set('min_duration_minutes', f.min_duration_minutes);
  if (f.max_duration_minutes) p.set('max_duration_minutes', f.max_duration_minutes);
  if (f.min_rating) p.set('min_rating', f.min_rating);
  if (f.max_rating) p.set('max_rating', f.max_rating);
  if (f.rated) p.set('rated', f.rated);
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

/** Format the honest subtitle count for the current Shelf or TBR state. */
export function formatShelfCount(loadedCount, total, { queueMode = false, loading = false, error = '', variant = 'shelf' } = {}) {
  if (loading) return 'Loading books…';
  if (error) return variant === 'tbr' ? 'Could not load TBR count' : 'Could not load shelf count';
  const count = Math.max(0, Number(total) || 0);
  const noun = count === 1 ? 'book' : 'books';
  if (queueMode) {
    return `${count} ${noun} in Up Next`;
  }
  const loaded = Math.max(0, Number(loadedCount) || 0);
  if (loaded < count) {
    return variant === 'tbr' ? `Showing ${loaded} of ${count}` : `Showing ${loaded} of ${count} ${noun}`;
  }
  return variant === 'tbr' ? `${count} ${noun} on your TBR` : `${count} ${noun}`;
}

/** Resolve an active author ID against the caller-scoped /api/v1/authors list. */
export function resolveAuthorName(authors, authorId) {
  const target = String(authorId ?? '').trim();
  if (!target || !Array.isArray(authors)) return '';
  const match = authors.find((a) => a && a.id === target);
  return typeof match?.name === 'string' ? match.name : '';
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

function buildMultiFacetState({
  items = [],
  activeValues = [],
  loading = false,
  loaded = false,
  error = '',
  keyFn,
  noun,
  emptyText
}) {
  const normalizedActive = normalizeFilterList(activeValues, keyFn);
  const errorMessage = typeof error === 'string' ? error.trim() : '';

  let status = 'loading';
  if (loading) status = 'loading';
  else if (errorMessage) status = 'error';
  else if (!loaded) status = 'loading';
  else if (!Array.isArray(items) || items.length === 0) status = 'empty';
  else status = 'ready';

  const safeItems = status === 'ready' ? items : [];
  const byKey = new Map(safeItems.map((item) => [keyFn(item.label), item]));
  const selectedKeys = new Set(normalizedActive.map(keyFn));

  const selectedItems = normalizedActive.map((val) => {
    const k = keyFn(val);
    const matched = byKey.get(k) ?? null;
    if (matched) {
      return { value: val, label: matched.label, unavailable: false, reason: '', text: matched.label };
    }
    if (status === 'loading') {
      return { value: val, label: val, unavailable: false, reason: 'loading', text: `${val} (loading…)` };
    }
    if (status === 'error') {
      return { value: val, label: val, unavailable: false, reason: 'error', text: `${val} (unverified)` };
    }
    return { value: val, label: val, unavailable: true, reason: 'unavailable', text: `${val} (unavailable)` };
  });

  const availableOptions = safeItems
    .filter((item) => !selectedKeys.has(keyFn(item.label)))
    .map((item) => ({
      value: item.label,
      label: item.label,
      count: item.count,
      text: `${item.label} (${item.count})`
    }));

  const labelByKey = {};
  const unavailableMap = {};
  for (const s of selectedItems) {
    const k = keyFn(s.value);
    labelByKey[k] = s.label;
    unavailableMap[k] = s.unavailable;
  }

  const hasUnavailable = selectedItems.some((s) => s.unavailable);
  let statusMessage = '';
  if (status === 'loading') statusMessage = `Loading ${noun}s…`;
  else if (status === 'error') statusMessage = `Could not load ${noun}s`;
  else if (status === 'empty') statusMessage = emptyText;
  else if (hasUnavailable) statusMessage = `Selected ${noun} unavailable`;

  return {
    status,
    statusMessage,
    error: status === 'error' ? errorMessage : '',
    availableOptions,
    selectedItems,
    labelByKey,
    unavailableMap,
    hasUnavailable
  };
}

/** Multi-select view model for Shelf's tag picker (AND semantics). */
export function buildMultiTagSelectorState({
  tags = [],
  activeTags = [],
  loading = false,
  loaded = false,
  error = ''
} = {}) {
  return buildMultiFacetState({
    items: tags,
    activeValues: activeTags,
    loading,
    loaded,
    error,
    keyFn: normalizeTagKey,
    noun: 'tag',
    emptyText: 'No tags indexed yet'
  });
}

/** Multi-select view model for Shelf's genre picker (OR semantics). */
export function buildMultiGenreSelectorState({
  genres = [],
  activeGenres = [],
  loading = false,
  loaded = false,
  error = ''
} = {}) {
  return buildMultiFacetState({
    items: genres,
    activeValues: activeGenres,
    loading,
    loaded,
    error,
    keyFn: normalizeGenreKey,
    noun: 'genre',
    emptyText: 'No genres yet'
  });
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
  title = '',
  author_name = '',
  ownership = 'all',
  reading_state = 'all',
  format = 'all',
  genre = [],
  author = '',
  tag = [],
  series = '',
  length = '',
  min_pages = '',
  max_pages = '',
  min_duration_minutes = '',
  max_duration_minutes = '',
  min_rating = '',
  max_rating = '',
  rated = '',
  mood = '',
  pace = '',
  worked = '',
  dragged = '',
  dnf_reason = '',
  keep = ''
} = {}) {
  const f = normalizeShelfFilters({
    q,
    title,
    author_name,
    ownership,
    reading_state,
    format,
    genre,
    author,
    tag,
    series,
    length,
    min_pages,
    max_pages,
    min_duration_minutes,
    max_duration_minutes,
    min_rating,
    max_rating,
    rated,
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
    f.genre.length > 0 ||
    f.author ||
    f.series ||
    f.tag.length > 0 ||
    hasStructuredShelfFilters(f) ||
    SHELF_IMPRESSION_FILTER_KEYS.some((key) => f[key])
  );
}

/**
 * Returns a clean, immutable snapshot of all committed Shelf filters and sort.
 * Filtered or unfiltered Up Next views always use sort=up_next.
 */
export function snapshotShelfFilters({
  q = '',
  title = '',
  author_name = '',
  authorName = '',
  ownership = 'all',
  reading_state = 'all',
  format = 'all',
  sort = '',
  genre = [],
  authorId = '',
  seriesId = '',
  tag = [],
  length = '',
  min_pages = '',
  max_pages = '',
  min_duration_minutes = '',
  max_duration_minutes = '',
  min_rating = '',
  max_rating = '',
  rated = '',
  mood = '',
  pace = '',
  worked = '',
  dragged = '',
  dnf_reason = '',
  keep = ''
} = {}) {
  const f = normalizeShelfFilters({
    q,
    title,
    author_name: author_name || authorName,
    ownership,
    reading_state,
    format,
    sort,
    genre,
    author: authorId,
    series: seriesId,
    tag,
    length,
    min_pages,
    max_pages,
    min_duration_minutes,
    max_duration_minutes,
    min_rating,
    max_rating,
    rated,
    mood,
    pace,
    worked,
    dragged,
    dnf_reason,
    keep
  });
  return Object.freeze({
    q: f.q,
    title: f.title,
    author_name: f.author_name,
    ownership: f.ownership,
    reading_state: f.reading_state,
    format: f.format,
    sort: f.reading_state === 'up_next' ? 'up_next' : f.sort,
    genre: Object.freeze(f.genre),
    authorId: f.author,
    seriesId: f.series,
    tag: Object.freeze(f.tag),
    length: f.length,
    min_pages: f.min_pages,
    max_pages: f.max_pages,
    min_duration_minutes: f.min_duration_minutes,
    max_duration_minutes: f.max_duration_minutes,
    min_rating: f.min_rating,
    max_rating: f.max_rating,
    rated: f.rated,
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
  year: 'Published year',
  up_next: 'Queue order'
};

export const TBR_SORT_LABELS = Object.freeze(
  Object.fromEntries(TBR_SORTS.map((key) => [key, SORT_LABELS[key]]))
);

export const TBR_SORT_OPTIONS = Object.freeze(
  TBR_SORTS.map((value) => Object.freeze({ value, label: SORT_LABELS[value] }))
);

function makeChip(key, label, value, clearPatch, { ariaLabel, mode = 'push', serif = false, unavailable = false } = {}) {
  return {
    key,
    label,
    value,
    ariaLabel: ariaLabel ?? `Clear ${label.toLowerCase()} filter ${value}`,
    clearPatch,
    mode,
    serif,
    unavailable
  };
}

function appendStructuredChips(chips, f) {
  let count = 0;
  if (f.title) {
    chips.push(makeChip('title', 'Title', `“${f.title}”`, { title: '' }, { ariaLabel: `Clear title filter ${f.title}`, serif: true }));
    count += 1;
  }
  if (f.author_name) {
    chips.push(makeChip('author_name', 'Author', f.author_name, { author_name: '' }, { serif: true }));
    count += 1;
  }
  return count;
}

function appendLengthChips(chips, f) {
  let count = 0;
  if (f.length) {
    chips.push(makeChip('length', 'Length', LENGTH_LABELS[f.length] ?? f.length, { length: '' }));
    count += 1;
  }
  const rangeSpecs = [
    ['min_pages', 'Min pages', f.min_pages, `Clear minimum pages filter ${f.min_pages}`],
    ['max_pages', 'Max pages', f.max_pages, `Clear maximum pages filter ${f.max_pages}`],
    ['min_duration_minutes', 'Min audio', f.min_duration_minutes ? `${f.min_duration_minutes} min` : '', `Clear minimum audio duration filter ${f.min_duration_minutes} minutes`],
    ['max_duration_minutes', 'Max audio', f.max_duration_minutes ? `${f.max_duration_minutes} min` : '', `Clear maximum audio duration filter ${f.max_duration_minutes} minutes`]
  ];
  for (const [key, label, value, ariaLabel] of rangeSpecs) {
    if (!value) continue;
    chips.push(makeChip(key, label, value, { [key]: '' }, { ariaLabel }));
    count += 1;
  }
  return count;
}

function appendRatingChips(chips, f) {
  let count = 0;
  if (f.rated) {
    const value = f.rated === 'true' ? 'Rated' : 'Unrated';
    chips.push(makeChip('rated', 'Rating', value, { rated: '' }, { ariaLabel: `Clear rating filter ${value}` }));
    count += 1;
  }
  if (f.min_rating) {
    const value = formatRating(Number(f.min_rating));
    chips.push(makeChip('min_rating', 'Min rating', value, { min_rating: '' }, { ariaLabel: `Clear minimum rating filter ${value}` }));
    count += 1;
  }
  if (f.max_rating) {
    const value = formatRating(Number(f.max_rating));
    chips.push(makeChip('max_rating', 'Max rating', value, { max_rating: '' }, { ariaLabel: `Clear maximum rating filter ${value}` }));
    count += 1;
  }
  return count;
}

function appendMultiChips(chips, values, { prefix, label, keyFn, labelByKey, unavailableMap }) {
  for (const raw of values) {
    const k = keyFn(raw);
    const value = String(labelByKey?.[k] ?? '').trim() || raw;
    const isUnavailable = Boolean(unavailableMap?.[k]);
    const clearPatch = { [prefix]: removeFilterListValue(values, raw, keyFn) };
    const ariaLabel = isUnavailable
      ? `Clear unavailable ${label.toLowerCase()} filter ${value}`
      : `Clear ${label.toLowerCase()} filter ${value}`;
    chips.push(makeChip(`${prefix}:${k}`, label, value, clearPatch, { ariaLabel, unavailable: isUnavailable }));
  }
  return values.length;
}

function appendAxisChips(chips, f, wishlist) {
  if (wishlist) {
    chips.push(makeChip('wishlist', 'View', 'Wishlist', { ownership: 'all', reading_state: 'all' }, { ariaLabel: 'Clear Wishlist filter' }));
    return 1;
  }
  let count = 0;
  if (f.reading_state !== 'all') {
    const value = shelfReadingStateLabel(f.reading_state);
    chips.push(makeChip('reading_state', 'Reading', value, { reading_state: 'all' }, { ariaLabel: `Clear reading state filter ${value}` }));
    count += 1;
  }
  if (f.ownership !== 'all') {
    const value = shelfOwnershipLabel(f.ownership);
    chips.push(makeChip('ownership', 'Ownership', value, { ownership: 'all' }));
    count += 1;
  }
  return count;
}

/**
 * Derive unified active-chip descriptors, Filters disclosure badge count, total active count,
 * and clean reset patch for Shelf's toolbar.
 * Queue order always overrides sort in Up Next, so explicit sort is neither counted nor chipped there.
 */
export function buildShelfFilterState({
  q = '',
  title = '',
  author_name = '',
  ownership = 'all',
  reading_state = 'all',
  format = 'all',
  sort = '',
  genre = [],
  genreLabels = {},
  genreUnavailable = {},
  authorId = '',
  authorLabel = '',
  seriesId = '',
  seriesLabel = '',
  tag = [],
  tagLabel = '',
  tagLabels = {},
  tagUnavailable = false,
  length = '',
  min_pages = '',
  max_pages = '',
  min_duration_minutes = '',
  max_duration_minutes = '',
  min_rating = '',
  max_rating = '',
  rated = '',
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
    title,
    author_name,
    ownership,
    reading_state,
    format,
    sort,
    genre,
    author: authorId,
    series: seriesId,
    tag,
    length,
    min_pages,
    max_pages,
    min_duration_minutes,
    max_duration_minutes,
    min_rating,
    max_rating,
    rated,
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
    chips.push(makeChip('q', 'Search', `“${f.q}”`, { q: '' }, { ariaLabel: `Clear search filter ${f.q}`, mode: 'replace' }));
  }
  const wishlist = isWishlistFilters(f);
  const axisPanelCount = appendAxisChips(chips, f, wishlist);
  const structuredCount = appendStructuredChips(chips, f);
  if (f.author) {
    const value = String(authorLabel ?? '').trim() || f.author;
    chips.push(makeChip('author', 'Author', value, { author: '' }, { serif: true }));
  }
  if (f.series) {
    const value = String(seriesLabel ?? '').trim() || f.series;
    chips.push(makeChip('series', 'Series', value, { series: '' }, { serif: true }));
  }
  if (f.format !== 'all') {
    chips.push(makeChip('format', 'Format', FORMAT_LABELS[f.format] ?? f.format, { format: 'all' }));
  }
  const genreCount = appendMultiChips(chips, f.genre, {
    prefix: 'genre',
    label: 'Genre',
    keyFn: normalizeGenreKey,
    labelByKey: genreLabels,
    unavailableMap: genreUnavailable
  });
  const resolvedTagLabels = { ...tagLabels };
  const resolvedTagUnavail = typeof tagUnavailable === 'boolean' ? {} : { ...tagUnavailable };
  if (f.tag.length === 1) {
    const onlyKey = normalizeTagKey(f.tag[0]);
    if (tagLabel && !resolvedTagLabels[onlyKey]) resolvedTagLabels[onlyKey] = tagLabel;
    if (typeof tagUnavailable === 'boolean') resolvedTagUnavail[onlyKey] = tagUnavailable;
  }
  const tagCount = appendMultiChips(chips, f.tag, {
    prefix: 'tag',
    label: 'Tag',
    keyFn: normalizeTagKey,
    labelByKey: resolvedTagLabels,
    unavailableMap: resolvedTagUnavail
  });
  const lengthCount = appendLengthChips(chips, f);
  const ratingCount = appendRatingChips(chips, f);

  let impressionActiveCount = 0;
  for (const field of IMPRESSION_FILTER_FIELDS) {
    if (!f[field.key]) continue;
    impressionActiveCount += 1;
    const value = formatImpressionLabel(f[field.key]);
    const isUnavailable = Boolean(impressionUnavailable?.[field.key]);
    const lowerLabel = field.label.toLowerCase();
    chips.push(makeChip(field.key, field.label, value, { [field.key]: '' }, {
      ariaLabel: isUnavailable ? `Clear unavailable ${lowerLabel} filter ${value}` : `Clear ${lowerLabel} filter ${value}`,
      unavailable: isUnavailable
    }));
  }
  if (safeSort) {
    const value = SORT_LABELS[safeSort] ?? safeSort;
    chips.push(makeChip('sort', 'Sort', value, { sort: '' }, { ariaLabel: `Clear sort ${value}` }));
  }

  const panelActiveCount =
    axisPanelCount +
    structuredCount +
    (f.format !== 'all' ? 1 : 0) +
    genreCount +
    tagCount +
    lengthCount +
    ratingCount +
    impressionActiveCount +
    (safeSort ? 1 : 0);

  return {
    chips,
    panelActiveCount,
    activeCount: chips.length,
    hasChips: chips.length > 0,
    showClearAll: chips.length > 1,
    resetPatch: { ...DEFAULT_SHELF_FILTERS, genre: [], tag: [] }
  };
}

/** Label for the automatic (omitted-param) sort option depending on whether a text search is active. */
export function defaultSortLabel(query = '', { variant = 'shelf' } = {}) {
  if (String(query ?? '').trim()) return 'Relevance (default)';
  return variant === 'tbr' ? `${SORT_LABELS[TBR_DEFAULT_SORT]} (default)` : 'Recently updated (default)';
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
  if (s.title) parts.push(`Title: “${s.title}”`);
  if (s.author_name) parts.push(`Author: ${s.author_name}`);
  if (s.authorId) parts.push(`Author: ${authorName || s.authorId}`);
  if (s.seriesId) parts.push(`Series: ${seriesName || s.seriesId}`);
  if (s.genre.length > 0) parts.push(`Genre: ${s.genre.join(', ')}`);
  if (s.tag.length > 0) parts.push(`Tag: ${s.tag.join(', ')}`);
  if (s.length) parts.push(`Length: ${LENGTH_LABELS[s.length] ?? s.length}`);
  if (s.min_pages) parts.push(`Min pages: ${s.min_pages}`);
  if (s.max_pages) parts.push(`Max pages: ${s.max_pages}`);
  if (s.min_duration_minutes) parts.push(`Min audio: ${s.min_duration_minutes} min`);
  if (s.max_duration_minutes) parts.push(`Max audio: ${s.max_duration_minutes} min`);
  if (s.rated) parts.push(`Rating: ${s.rated === 'true' ? 'Rated' : 'Unrated'}`);
  if (s.min_rating) parts.push(`Min rating: ${formatRating(Number(s.min_rating))}`);
  if (s.max_rating) parts.push(`Max rating: ${formatRating(Number(s.max_rating))}`);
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
