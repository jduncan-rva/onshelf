/**
 * Pure URL routing, filter normalization, and view titles for OnShelf's SPA shell.
 * Shared by Svelte components and node:test unit tests.
 */
import { DNF_REASONS, FACETS, KEEP, MOODS, PACE } from './impression.mjs';

export const PRIMARY_NAV_ITEMS = Object.freeze([
  {
    id: 'reading',
    label: 'Reading',
    shortLabel: 'Reading',
    path: '/',
    icon: 'M12 6.042A8.967 8.967 0 0 0 6 3.75c-1.052 0-2.062.18-3 .512v14.25A8.987 8.987 0 0 1 6 18c2.305 0 4.408.867 6 2.292m0-14.25a8.966 8.966 0 0 1 6-2.292c1.052 0 2.062.18 3 .512v14.25A8.987 8.987 0 0 0 18 18a8.967 8.967 0 0 0-6 2.292m0-14.25v14.25'
  },
  {
    id: 'tbr',
    label: 'TBR',
    shortLabel: 'TBR',
    path: '/tbr',
    icon: 'M17.593 3.322c1.1.128 1.907 1.077 1.907 2.185V21L12 17.25 4.5 21V5.507c0-1.108.806-2.057 1.907-2.185a48.507 48.507 0 0 1 11.186 0Z'
  },
  {
    id: 'scan',
    label: 'Scan',
    shortLabel: 'Scan',
    path: '/scan',
    icon: 'M3 7V5a2 2 0 0 1 2-2h2m10 0h2a2 2 0 0 1 2 2v2m0 10v2a2 2 0 0 1-2 2h-2M7 21H5a2 2 0 0 1-2-2v-2M7 8v8m4-8v8m3-8v8m3-8v8'
  },
  {
    id: 'catalog',
    label: 'Catalog',
    shortLabel: 'Catalog',
    path: '/shelf',
    icon: 'M4 6a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6Zm6 0a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-2a2 2 0 0 1-2-2V6Zm6.5 1.2 1.9-.5a2 2 0 0 1 2.4 1.4l2.1 8a2 2 0 0 1-1.4 2.4l-1.9.5a2 2 0 0 1-2.4-1.4l-2.1-8a2 2 0 0 1 1.4-2.4Z'
  },
  {
    id: 'stats',
    label: 'Stats',
    shortLabel: 'Stats',
    path: '/stats',
    icon: 'M3 13.125C3 12.504 3.504 12 4.125 12h2.25c.621 0 1.125.504 1.125 1.125v6.75C7.5 20.496 6.996 21 6.375 21h-2.25A1.125 1.125 0 0 1 3 19.875v-6.75ZM9.75 8.625c0-.621.504-1.125 1.125-1.125h2.25c.621 0 1.125.504 1.125 1.125v11.25c0 .621-.504 1.125-1.125 1.125h-2.25a1.125 1.125 0 0 1-1.125-1.125V8.625ZM16.5 4.125c0-.621.504-1.125 1.125-1.125h2.25C20.496 3 21 3.504 21 4.125v15.75c0 .621-.504 1.125-1.125 1.125h-2.25a1.125 1.125 0 0 1-1.125-1.125V4.125Z'
  }
]);

export const CATALOG_MODES = Object.freeze([
  { view: 'shelf', label: 'Books' },
  { view: 'series', label: 'Series' },
  { view: 'authors', label: 'Authors' }
]);

const CATALOG_VIEW_SET = new Set(CATALOG_MODES.map((m) => m.view));

export function isCatalogView(view) {
  return CATALOG_VIEW_SET.has(view);
}

export function navItemIdForView(view) {
  return isCatalogView(view) ? 'catalog' : view;
}

export function catalogModeRoute(route, view) {
  const nextView = isCatalogView(view) ? view : 'shelf';
  const filters = defaultShelfFilters();
  filters.q = cleanString(route?.filters?.q);
  return { view: nextView, filters, book: null };
}

export const SHELF_OWNERSHIP_FILTERS = Object.freeze(['all', 'owned', 'not_owned']);
export const SHELF_READING_STATES = Object.freeze(['all', 'unread', 'tbr', 'up_next', 'reading', 'read', 'dnf']);
export const SHELF_FORMAT_FILTERS = Object.freeze(['all', 'physical', 'ebook', 'audiobook']);
export const SHELF_PROVIDER_FILTERS = Object.freeze(['all', 'kindle']);
export const SHELF_SORTS = Object.freeze(['updated', 'added', 'title', 'author', 'rating', 'finished', 'year']);
export const TBR_SORTS = Object.freeze(['added', 'title', 'author', 'updated', 'year']);
export const TBR_DEFAULT_SORT = 'added';
export const SHELF_LENGTH_BUCKETS = Object.freeze(['short', 'medium', 'long']);
export const SHELF_RATED_FILTERS = Object.freeze(['true', 'false']);
export const SHELF_IMPRESSION_FILTER_KEYS = Object.freeze(['mood', 'pace', 'worked', 'dragged', 'dnf_reason', 'keep']);
export const SETTINGS_SECTIONS = Object.freeze(['personal', 'data', 'household', 'instance']);

const SHELF_OWNERSHIP_SET = new Set(SHELF_OWNERSHIP_FILTERS);
const SHELF_READING_STATE_SET = new Set(SHELF_READING_STATES);
const SHELF_FORMAT_FILTER_SET = new Set(SHELF_FORMAT_FILTERS);
const SHELF_PROVIDER_FILTER_SET = new Set(SHELF_PROVIDER_FILTERS);
const SHELF_SORT_SET = new Set(SHELF_SORTS);
const TBR_SORT_SET = new Set(TBR_SORTS);
const SHELF_LENGTH_SET = new Set(SHELF_LENGTH_BUCKETS);
const SHELF_RATED_SET = new Set(SHELF_RATED_FILTERS);
const SHELF_IMPRESSION_SETS = Object.freeze({
  mood: new Set(MOODS),
  pace: new Set(PACE),
  worked: new Set(FACETS),
  dragged: new Set(FACETS),
  dnf_reason: new Set(DNF_REASONS),
  keep: new Set(KEEP)
});

const LEGACY_FILTER_AXES = Object.freeze({
  all: { ownership: 'all', reading_state: 'all' },
  owned: { ownership: 'owned', reading_state: 'all' },
  owned_unread: { ownership: 'owned', reading_state: 'unread' },
  up_next: { ownership: 'all', reading_state: 'up_next' },
  tbr: { ownership: 'all', reading_state: 'tbr' },
  unowned_tbr: { ownership: 'not_owned', reading_state: 'tbr' },
  reading: { ownership: 'all', reading_state: 'reading' },
  read: { ownership: 'all', reading_state: 'read' },
  dnf: { ownership: 'all', reading_state: 'dnf' }
});

const EMPTY_LIST = Object.freeze([]);

export const DEFAULT_SHELF_FILTERS = Object.freeze({
  q: '',
  title: '',
  author_name: '',
  ownership: 'all',
  reading_state: 'all',
  format: 'all',
  provider: 'all',
  sort: '',
  genre: EMPTY_LIST,
  author: '',
  tag: EMPTY_LIST,
  series: '',
  length: '',
  min_pages: '',
  max_pages: '',
  min_duration_minutes: '',
  max_duration_minutes: '',
  min_rating: '',
  max_rating: '',
  rated: '',
  mood: '',
  pace: '',
  worked: '',
  dragged: '',
  dnf_reason: '',
  keep: ''
});

export function defaultShelfFilters() {
  return { ...DEFAULT_SHELF_FILTERS, genre: [], tag: [] };
}

export function defaultRoute() {
  return {
    view: 'reading',
    filters: defaultShelfFilters(),
    book: null
  };
}

function normalizePath(pathname) {
  if (typeof pathname !== 'string') return '/';
  const trimmed = pathname.trim();
  if (!trimmed) return '/';
  return trimmed.replace(/\/+$/, '') || '/';
}

function cleanString(value) {
  return typeof value === 'string' ? value.trim() : '';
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

/** Normalize a genre label for case-insensitive deduplication. */
export function normalizeGenreKey(genre) {
  return String(genre ?? '').trim().toLowerCase();
}

/** Accept a single string or array of strings, returning trimmed, deduplicated values (first spelling wins). */
export function normalizeFilterList(raw, keyFn = normalizeGenreKey) {
  const items = Array.isArray(raw) ? raw : typeof raw === 'string' ? [raw] : [];
  const seen = new Set();
  const out = [];
  for (const item of items) {
    const val = cleanString(item);
    if (!val) continue;
    const key = keyFn(val);
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(val);
  }
  return out;
}

/** Parse a non-negative integer filter string, returning canonical digits or '' when invalid. */
export function normalizeNonNegativeInt(raw) {
  const text = typeof raw === 'number' && Number.isFinite(raw) ? String(raw) : cleanString(raw);
  if (!/^\d+$/.test(text)) return '';
  const n = Number(text);
  return Number.isSafeInteger(n) && n >= 0 ? String(n) : '';
}

/** Parse a quarter-star rating in [0.25, 5.0], returning a canonical string or '' when invalid. */
export function normalizeQuarterRating(raw) {
  const text = typeof raw === 'number' && Number.isFinite(raw) ? String(raw) : cleanString(raw);
  if (!/^(?:\d+(?:\.\d+)?|\.\d+)$/.test(text)) return '';
  const n = Number(text);
  if (!Number.isFinite(n) || n < 0.25 || n > 5 || !Number.isInteger(n * 4)) return '';
  return String(n);
}

export function isWishlistFilters(filters) {
  return filters?.ownership === 'not_owned' && filters?.reading_state === 'tbr';
}

function normalizeStructuredAxes(raw) {
  const rawLength = cleanString(raw?.length).toLowerCase();
  const rawRated = cleanString(raw?.rated).toLowerCase();
  return {
    title: cleanString(raw?.title),
    author_name: cleanString(raw?.author_name),
    genre: normalizeFilterList(raw?.genre, normalizeGenreKey),
    tag: normalizeFilterList(raw?.tag, normalizeTagKey),
    length: SHELF_LENGTH_SET.has(rawLength) ? rawLength : DEFAULT_SHELF_FILTERS.length,
    min_pages: normalizeNonNegativeInt(raw?.min_pages),
    max_pages: normalizeNonNegativeInt(raw?.max_pages),
    min_duration_minutes: normalizeNonNegativeInt(raw?.min_duration_minutes),
    max_duration_minutes: normalizeNonNegativeInt(raw?.max_duration_minutes),
    min_rating: normalizeQuarterRating(raw?.min_rating),
    max_rating: normalizeQuarterRating(raw?.max_rating),
    rated: SHELF_RATED_SET.has(rawRated) ? rawRated : DEFAULT_SHELF_FILTERS.rated
  };
}

export function normalizeShelfFilters(raw) {
  const rawLegacy = cleanString(raw?.filter).toLowerCase();
  const legacy = Object.hasOwn(LEGACY_FILTER_AXES, rawLegacy) ? LEGACY_FILTER_AXES[rawLegacy] : null;

  const rawOwnership = cleanString(raw?.ownership).toLowerCase();
  const rawReadingState = cleanString(raw?.reading_state).toLowerCase();

  let ownership = rawOwnership
    ? (SHELF_OWNERSHIP_SET.has(rawOwnership) ? rawOwnership : DEFAULT_SHELF_FILTERS.ownership)
    : (legacy ? legacy.ownership : DEFAULT_SHELF_FILTERS.ownership);

  const reading_state = rawReadingState
    ? (SHELF_READING_STATE_SET.has(rawReadingState) ? rawReadingState : DEFAULT_SHELF_FILTERS.reading_state)
    : (legacy ? legacy.reading_state : DEFAULT_SHELF_FILTERS.reading_state);

  const rawFormat = cleanString(raw?.format).toLowerCase();
  let format = SHELF_FORMAT_FILTER_SET.has(rawFormat) ? rawFormat : DEFAULT_SHELF_FILTERS.format;

  const rawProvider = cleanString(raw?.provider).toLowerCase();
  let provider = SHELF_PROVIDER_FILTER_SET.has(rawProvider) ? rawProvider : DEFAULT_SHELF_FILTERS.provider;

  // Copy format and provider are strictly scoped to Owned books.
  if (ownership === 'not_owned') {
    format = DEFAULT_SHELF_FILTERS.format;
    provider = DEFAULT_SHELF_FILTERS.provider;
  } else if (
    (format !== DEFAULT_SHELF_FILTERS.format || provider !== DEFAULT_SHELF_FILTERS.provider) &&
    ownership === DEFAULT_SHELF_FILTERS.ownership
  ) {
    ownership = 'owned';
  }

  const sort = SHELF_SORT_SET.has(raw?.sort) ? raw.sort : DEFAULT_SHELF_FILTERS.sort;
  const impressions = {};
  for (const key of SHELF_IMPRESSION_FILTER_KEYS) {
    const val = cleanString(raw?.[key]).toLowerCase();
    impressions[key] = SHELF_IMPRESSION_SETS[key].has(val) ? val : DEFAULT_SHELF_FILTERS[key];
  }
  return {
    q: cleanString(raw?.q),
    ownership,
    reading_state,
    format,
    provider,
    sort,
    author: cleanString(raw?.author),
    series: cleanString(raw?.series),
    ...normalizeStructuredAxes(raw),
    ...impressions
  };
}

/**
 * Resolve the effective API sort for the TBR view.
 * When browsing without a search query, defaults to 'added'.
 * When searching without an explicit sort, returns '' so backend FTS relevance takes over.
 */
export function effectiveTbrSort(sort = '', q = '') {
  const s = cleanString(sort).toLowerCase();
  if (TBR_SORT_SET.has(s)) return s;
  return cleanString(q) ? '' : TBR_DEFAULT_SORT;
}

/**
 * Normalize filters for the dedicated `/tbr` view.
 * Forces `reading_state = 'tbr'`, restricts to TBR-allowed params/sorts,
 * and omits `sort='added'` when no search query is active (since it is the default).
 */
export function normalizeTbrFilters(raw) {
  const base = normalizeShelfFilters({
    q: raw?.q,
    ownership: raw?.ownership,
    reading_state: 'tbr',
    format: raw?.format,
    provider: raw?.provider,
    sort: raw?.sort,
    genre: raw?.genre,
    tag: raw?.tag
  });
  const rawSort = cleanString(raw?.sort).toLowerCase();
  let sort = TBR_SORT_SET.has(rawSort) ? rawSort : '';
  if (sort === TBR_DEFAULT_SORT && !base.q) {
    sort = '';
  }
  return {
    ...defaultShelfFilters(),
    q: base.q,
    ownership: base.ownership,
    reading_state: 'tbr',
    format: base.format,
    provider: base.provider,
    sort,
    genre: base.genre,
    tag: base.tag
  };
}

function tbrFiltersFromParams(params) {
  return normalizeTbrFilters({
    q: params.get('q') ?? '',
    ownership: params.get('ownership') ?? '',
    format: params.get('format') ?? '',
    provider: params.get('provider') ?? '',
    sort: params.get('sort') ?? '',
    genre: params.getAll('genre'),
    tag: params.getAll('tag')
  });
}

function appendTbrFilterParams(params, rawFilters) {
  const f = normalizeTbrFilters(rawFilters);
  if (f.q) params.set('q', f.q);
  if (f.ownership !== DEFAULT_SHELF_FILTERS.ownership) params.set('ownership', f.ownership);
  if (f.format !== DEFAULT_SHELF_FILTERS.format) params.set('format', f.format);
  if (f.provider !== DEFAULT_SHELF_FILTERS.provider) params.set('provider', f.provider);
  if (f.sort) params.set('sort', f.sort);
  for (const g of f.genre) params.append('genre', g);
  for (const t of f.tag) params.append('tag', t);
}

function shelfFiltersFromParams(params) {
  const impressions = {};
  for (const key of SHELF_IMPRESSION_FILTER_KEYS) {
    impressions[key] = params.get(key) ?? '';
  }
  return normalizeShelfFilters({
    q: params.get('q') ?? '',
    title: params.get('title') ?? '',
    author_name: params.get('author_name') ?? '',
    ownership: params.get('ownership') ?? '',
    reading_state: params.get('reading_state') ?? '',
    filter: params.get('filter') ?? '',
    format: params.get('format') ?? '',
    provider: params.get('provider') ?? '',
    sort: params.get('sort') ?? '',
    genre: params.getAll('genre'),
    author: params.get('author') ?? '',
    tag: params.getAll('tag'),
    series: params.get('series') ?? '',
    length: params.get('length') ?? '',
    min_pages: params.get('min_pages') ?? '',
    max_pages: params.get('max_pages') ?? '',
    min_duration_minutes: params.get('min_duration_minutes') ?? '',
    max_duration_minutes: params.get('max_duration_minutes') ?? '',
    min_rating: params.get('min_rating') ?? '',
    max_rating: params.get('max_rating') ?? '',
    rated: params.get('rated') ?? '',
    ...impressions
  });
}

function appendShelfFilterParams(params, rawFilters) {
  const f = normalizeShelfFilters(rawFilters);
  if (f.q) params.set('q', f.q);
  if (f.title) params.set('title', f.title);
  if (f.author_name) params.set('author_name', f.author_name);
  if (f.ownership !== DEFAULT_SHELF_FILTERS.ownership) params.set('ownership', f.ownership);
  if (f.reading_state !== DEFAULT_SHELF_FILTERS.reading_state) params.set('reading_state', f.reading_state);
  if (f.format !== DEFAULT_SHELF_FILTERS.format) params.set('format', f.format);
  if (f.provider !== DEFAULT_SHELF_FILTERS.provider) params.set('provider', f.provider);
  if (f.sort !== DEFAULT_SHELF_FILTERS.sort) params.set('sort', f.sort);
  for (const g of f.genre) params.append('genre', g);
  if (f.author) params.set('author', f.author);
  for (const t of f.tag) params.append('tag', t);
  if (f.series) params.set('series', f.series);
  if (f.length) params.set('length', f.length);
  if (f.min_pages) params.set('min_pages', f.min_pages);
  if (f.max_pages) params.set('max_pages', f.max_pages);
  if (f.min_duration_minutes) params.set('min_duration_minutes', f.min_duration_minutes);
  if (f.max_duration_minutes) params.set('max_duration_minutes', f.max_duration_minutes);
  if (f.min_rating) params.set('min_rating', f.min_rating);
  if (f.max_rating) params.set('max_rating', f.max_rating);
  if (f.rated) params.set('rated', f.rated);
  for (const key of SHELF_IMPRESSION_FILTER_KEYS) {
    if (f[key]) params.set(key, f[key]);
  }
}

/**
 * Parse a location-like `{ pathname, search }` object into a canonical Route.
 */
export function parseRoute(location) {
  const path = normalizePath(location?.pathname);

  let view = 'reading';
  let settingsSection;
  switch (path) {
    case '/':
      view = 'reading';
      break;
    case '/shelf':
      view = 'shelf';
      break;
    case '/tbr':
      view = 'tbr';
      break;
    case '/scan':
      view = 'scan';
      break;
    case '/series':
      view = 'series';
      break;
    case '/authors':
      view = 'authors';
      break;
    case '/stats':
      view = 'stats';
      break;
    case '/settings':
      view = 'settings';
      settingsSection = 'personal';
      break;
    case '/settings/data':
      view = 'settings';
      settingsSection = 'data';
      break;
    case '/settings/household':
      view = 'settings';
      settingsSection = 'household';
      break;
    case '/settings/instance':
      view = 'settings';
      settingsSection = 'instance';
      break;
    default:
      view = 'reading';
      break;
  }

  const params = new URLSearchParams(typeof location?.search === 'string' ? location.search : '');
  const book = cleanString(params.get('book')) || null;

  const filters =
    view === 'shelf'
      ? shelfFiltersFromParams(params)
      : view === 'tbr'
        ? tbrFiltersFromParams(params)
        : isCatalogView(view) || view === 'scan'
          ? { ...defaultShelfFilters(), q: cleanString(params.get('q')) }
          : defaultShelfFilters();

  if (view === 'settings') {
    return { view, settingsSection, filters, book };
  }
  if (view === 'authors') {
    const author = cleanString(params.get('author')) || null;
    if (author) {
      return { view, filters, book, author };
    }
  }
  return { view, filters, book };
}

/**
 * Format a Route back into its canonical path + query string.
 * Default shelf filter values and empty parameters are omitted.
 */
export function formatRoute(route) {
  const view = route?.view;
  let pathname = '/shelf';
  let isShelf = true;

  switch (view) {
    case 'reading':
      pathname = '/';
      isShelf = false;
      break;
    case 'shelf':
      pathname = '/shelf';
      isShelf = true;
      break;
    case 'tbr':
      pathname = '/tbr';
      isShelf = false;
      break;
    case 'scan':
      pathname = '/scan';
      isShelf = false;
      break;
    case 'series':
      pathname = '/series';
      isShelf = false;
      break;
    case 'authors':
      pathname = '/authors';
      isShelf = false;
      break;
    case 'stats':
      pathname = '/stats';
      isShelf = false;
      break;
    case 'settings':
      isShelf = false;
      if (route?.settingsSection === 'data') pathname = '/settings/data';
      else if (route?.settingsSection === 'household') pathname = '/settings/household';
      else if (route?.settingsSection === 'instance') pathname = '/settings/instance';
      else pathname = '/settings';
      break;
    default:
      pathname = '/shelf';
      isShelf = true;
      break;
  }

  const params = new URLSearchParams();
  if (isShelf && route?.filters) {
    appendShelfFilterParams(params, route.filters);
  } else if (view === 'tbr' && route?.filters) {
    appendTbrFilterParams(params, route.filters);
  } else if (isCatalogView(view) || view === 'scan') {
    const q = cleanString(route?.filters?.q);
    if (q) params.set('q', q);
  }
  if (view === 'authors') {
    const author = cleanString(route?.author);
    if (author) params.set('author', author);
  }

  const book = cleanString(route?.book);
  if (book) params.set('book', book);

  const qs = params.toString();
  return qs ? `${pathname}?${qs}` : pathname;
}

/**
 * Enforce role-based access on a parsed route: non-family-admins fall back from
 * /settings/household and non-instance-admins fall back from /settings/instance
 * to /settings (Personal), preserving `book`.
 * Returns the same object when access is allowed.
 */
export function enforceRouteAccess(route, isAdmin, isInstanceAdmin = false) {
  if (route?.view !== 'settings') return route;
  if (route.settingsSection === 'household' && !isAdmin) {
    return { ...route, settingsSection: 'personal' };
  }
  if (route.settingsSection === 'instance' && isInstanceAdmin !== true) {
    return { ...route, settingsSection: 'personal' };
  }
  return route;
}

/**
 * Normalize a Route for views with implicit scope constraints.
 * For view `'tbr'`, applies `normalizeTbrFilters`; other views are returned unchanged.
 */
export function normalizeRoute(route) {
  if (route?.view === 'tbr') {
    return { ...route, filters: normalizeTbrFilters(route.filters) };
  }
  return route;
}

export function sameRoute(a, b) {
  return formatRoute(a) === formatRoute(b);
}

/**
 * Advance the one-shot `/scan?q=` auto-check state.
 * Tracks `filled` (last query copied into the input) separately from
 * `executed` (last query whose check actually ran) so an unseen query loaded
 * while paused waits until Scan becomes active and runs once — while closing
 * Book Detail after an already-executed check never repeats it.
 */
export function stepIncomingScanQuery(prev, rawQuery, paused = false) {
  const incoming = cleanString(rawQuery);
  if (!incoming) {
    return { state: { filled: '', executed: '' }, fill: false, run: false, query: '' };
  }
  const fill = incoming !== (prev?.filled ?? '');
  const alreadyExecuted = incoming === (prev?.executed ?? '');
  const run = !paused && !alreadyExecuted;
  const executed = run || alreadyExecuted ? incoming : '';
  return {
    state: { filled: incoming, executed },
    fill,
    run,
    query: incoming
  };
}

export function viewLabel(route) {
  switch (route?.view) {
    case 'reading':
      return 'Reading';
    case 'shelf':
    case 'series':
    case 'authors':
      return 'Catalog';
    case 'tbr':
      return 'TBR';
    case 'scan':
      return 'Scan & Check';
    case 'stats':
      return 'Stats';
    case 'settings':
      if (route?.settingsSection === 'data') return 'Import & Export';
      if (route?.settingsSection === 'household') return 'Household';
      if (route?.settingsSection === 'instance') return 'Instance';
      return 'Settings';
    default:
      return 'Reading';
  }
}

export function viewTitle(route) {
  return `${viewLabel(route)} · OnShelf`;
}

export function isEditableTarget(target) {
  if (!target || typeof target !== 'object') return false;
  const tag = typeof target.tagName === 'string' ? target.tagName.toUpperCase() : '';
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
  if (target.isContentEditable) return true;
  if (typeof target.closest === 'function' && target.closest('[contenteditable=""], [contenteditable="true"]')) {
    return true;
  }
  return false;
}
