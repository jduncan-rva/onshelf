/**
 * Pure URL routing, filter normalization, and view titles for OnShelf's SPA shell.
 * Shared by Svelte components and node:test unit tests.
 */
import { DNF_REASONS, FACETS, KEEP, MOODS, PACE } from './impression.mjs';

export const PRIMARY_NAV_ITEMS = Object.freeze([
  {
    id: 'shelf',
    label: 'Shelf',
    shortLabel: 'Shelf',
    path: '/shelf',
    icon: 'M4 6a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6Zm6 0a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-2a2 2 0 0 1-2-2V6Zm6.5 1.2 1.9-.5a2 2 0 0 1 2.4 1.4l2.1 8a2 2 0 0 1-1.4 2.4l-1.9.5a2 2 0 0 1-2.4-1.4l-2.1-8a2 2 0 0 1 1.4-2.4Z'
  },
  {
    id: 'scan',
    label: 'Scan & Check',
    shortLabel: 'Scan',
    path: '/scan',
    icon: 'M3 7V5a2 2 0 0 1 2-2h2m10 0h2a2 2 0 0 1 2 2v2m0 10v2a2 2 0 0 1-2 2h-2M7 21H5a2 2 0 0 1-2-2v-2M7 8v8m4-8v8m3-8v8m3-8v8'
  },
  {
    id: 'series',
    label: 'Series',
    shortLabel: 'Series',
    path: '/series',
    icon: 'M12 6.042A8.967 8.967 0 0 0 6 3.75c-1.052 0-2.062.18-3 .512v14.25A8.987 8.987 0 0 1 6 18c2.305 0 4.408.867 6 2.292m0-14.25a8.966 8.966 0 0 1 6-2.292c1.052 0 2.062.18 3 .512v14.25A8.987 8.987 0 0 0 18 18a8.967 8.967 0 0 0-6 2.292m0-14.25v14.25'
  },
  {
    id: 'authors',
    label: 'Authors',
    shortLabel: 'Authors',
    path: '/authors',
    icon: 'M15.75 6a3.75 3.75 0 1 1-7.5 0 3.75 3.75 0 0 1 7.5 0ZM4.501 20.118a7.5 7.5 0 0 1 14.998 0A17.933 17.933 0 0 1 12 21.75c-2.676 0-5.216-.584-7.499-1.632Z'
  },
  {
    id: 'stats',
    label: 'Stats',
    shortLabel: 'Stats',
    path: '/stats',
    icon: 'M3 13.125C3 12.504 3.504 12 4.125 12h2.25c.621 0 1.125.504 1.125 1.125v6.75C7.5 20.496 6.996 21 6.375 21h-2.25A1.125 1.125 0 0 1 3 19.875v-6.75ZM9.75 8.625c0-.621.504-1.125 1.125-1.125h2.25c.621 0 1.125.504 1.125 1.125v11.25c0 .621-.504 1.125-1.125 1.125h-2.25a1.125 1.125 0 0 1-1.125-1.125V8.625ZM16.5 4.125c0-.621.504-1.125 1.125-1.125h2.25C20.496 3 21 3.504 21 4.125v15.75c0 .621-.504 1.125-1.125 1.125h-2.25a1.125 1.125 0 0 1-1.125-1.125V4.125Z'
  }
]);

export const SHELF_OWNERSHIP_FILTERS = Object.freeze(['all', 'owned', 'not_owned']);
export const SHELF_READING_STATES = Object.freeze(['all', 'unread', 'tbr', 'up_next', 'reading', 'read', 'dnf']);
export const SHELF_FORMAT_FILTERS = Object.freeze(['all', 'physical', 'audiobook']);
export const SHELF_SORTS = Object.freeze(['updated', 'added', 'title', 'author', 'rating', 'finished']);
export const SHELF_IMPRESSION_FILTER_KEYS = Object.freeze(['mood', 'pace', 'worked', 'dragged', 'dnf_reason', 'keep']);
export const SETTINGS_SECTIONS = Object.freeze(['personal', 'data', 'household']);

const SHELF_OWNERSHIP_SET = new Set(SHELF_OWNERSHIP_FILTERS);
const SHELF_READING_STATE_SET = new Set(SHELF_READING_STATES);
const SHELF_FORMAT_FILTER_SET = new Set(SHELF_FORMAT_FILTERS);
const SHELF_SORT_SET = new Set(SHELF_SORTS);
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

export const DEFAULT_SHELF_FILTERS = Object.freeze({
  q: '',
  ownership: 'all',
  reading_state: 'all',
  format: 'all',
  sort: '',
  genre: '',
  author: '',
  tag: '',
  series: '',
  mood: '',
  pace: '',
  worked: '',
  dragged: '',
  dnf_reason: '',
  keep: ''
});

export function defaultShelfFilters() {
  return { ...DEFAULT_SHELF_FILTERS };
}

export function defaultRoute() {
  return {
    view: 'shelf',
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

export function isWishlistFilters(filters) {
  return filters?.ownership === 'not_owned' && filters?.reading_state === 'tbr';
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

  // Copy format (Physical/Audio) is strictly scoped to Owned books.
  if (ownership === 'not_owned') {
    format = DEFAULT_SHELF_FILTERS.format;
  } else if (format !== DEFAULT_SHELF_FILTERS.format && ownership === DEFAULT_SHELF_FILTERS.ownership) {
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
    sort,
    genre: cleanString(raw?.genre),
    author: cleanString(raw?.author),
    tag: cleanString(raw?.tag),
    series: cleanString(raw?.series),
    ...impressions
  };
}

function shelfFiltersFromParams(params) {
  const impressions = {};
  for (const key of SHELF_IMPRESSION_FILTER_KEYS) {
    impressions[key] = params.get(key) ?? '';
  }
  return normalizeShelfFilters({
    q: params.get('q') ?? '',
    ownership: params.get('ownership') ?? '',
    reading_state: params.get('reading_state') ?? '',
    filter: params.get('filter') ?? '',
    format: params.get('format') ?? '',
    sort: params.get('sort') ?? '',
    genre: params.get('genre') ?? '',
    author: params.get('author') ?? '',
    tag: params.get('tag') ?? '',
    series: params.get('series') ?? '',
    ...impressions
  });
}

function appendShelfFilterParams(params, rawFilters) {
  const f = normalizeShelfFilters(rawFilters);
  if (f.q) params.set('q', f.q);
  if (f.ownership !== DEFAULT_SHELF_FILTERS.ownership) params.set('ownership', f.ownership);
  if (f.reading_state !== DEFAULT_SHELF_FILTERS.reading_state) params.set('reading_state', f.reading_state);
  if (f.format !== DEFAULT_SHELF_FILTERS.format) params.set('format', f.format);
  if (f.sort !== DEFAULT_SHELF_FILTERS.sort) params.set('sort', f.sort);
  if (f.genre) params.set('genre', f.genre);
  if (f.author) params.set('author', f.author);
  if (f.tag) params.set('tag', f.tag);
  if (f.series) params.set('series', f.series);
  for (const key of SHELF_IMPRESSION_FILTER_KEYS) {
    if (f[key]) params.set(key, f[key]);
  }
}

/**
 * Parse a location-like `{ pathname, search }` object into a canonical Route.
 */
export function parseRoute(location) {
  const path = normalizePath(location?.pathname);

  let view = 'shelf';
  let settingsSection;
  switch (path) {
    case '/':
    case '/shelf':
      view = 'shelf';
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
    default:
      view = 'shelf';
      break;
  }

  const params = new URLSearchParams(typeof location?.search === 'string' ? location.search : '');
  const book = cleanString(params.get('book')) || null;

  const filters = view === 'shelf' ? shelfFiltersFromParams(params) : defaultShelfFilters();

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
    case 'shelf':
      pathname = '/shelf';
      isShelf = true;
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

export function sameRoute(a, b) {
  return formatRoute(a) === formatRoute(b);
}

export function viewLabel(route) {
  switch (route?.view) {
    case 'shelf':
      return 'Shelf';
    case 'scan':
      return 'Scan & Check';
    case 'series':
      return 'Series';
    case 'authors':
      return 'Authors';
    case 'stats':
      return 'Stats';
    case 'settings':
      if (route?.settingsSection === 'data') return 'Import & Export';
      if (route?.settingsSection === 'household') return 'Household';
      return 'Settings';
    default:
      return 'Shelf';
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
