/**
 * Pure URL routing, filter normalization, and view titles for OnShelf's SPA shell.
 * Shared by Svelte components and node:test unit tests.
 */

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

export const SHELF_FILTERS = Object.freeze(['all', 'owned', 'owned_unread', 'up_next', 'tbr', 'unowned_tbr', 'reading', 'read', 'dnf']);
export const SHELF_FORMAT_FILTERS = Object.freeze(['all', 'physical', 'audiobook']);
export const SHELF_SORTS = Object.freeze(['updated', 'title', 'author', 'rating', 'finished']);
export const SETTINGS_SECTIONS = Object.freeze(['personal', 'data', 'household']);

const SHELF_FILTER_SET = new Set(SHELF_FILTERS);
const SHELF_FORMAT_FILTER_SET = new Set(SHELF_FORMAT_FILTERS);
const SHELF_SORT_SET = new Set(SHELF_SORTS);

export const DEFAULT_SHELF_FILTERS = Object.freeze({
  q: '',
  filter: 'all',
  format: 'all',
  sort: 'updated',
  genre: '',
  author: '',
  tag: '',
  series: ''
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

function normalizeShelfFilters(raw) {
  const filter = SHELF_FILTER_SET.has(raw?.filter) ? raw.filter : DEFAULT_SHELF_FILTERS.filter;
  const rawFormat = cleanString(raw?.format).toLowerCase();
  const format = SHELF_FORMAT_FILTER_SET.has(rawFormat) ? rawFormat : DEFAULT_SHELF_FILTERS.format;
  const sort = SHELF_SORT_SET.has(raw?.sort) ? raw.sort : DEFAULT_SHELF_FILTERS.sort;
  return {
    q: cleanString(raw?.q),
    filter,
    format,
    sort,
    genre: cleanString(raw?.genre),
    author: cleanString(raw?.author),
    tag: cleanString(raw?.tag),
    series: cleanString(raw?.series)
  };
}

function shelfFiltersFromParams(params) {
  return normalizeShelfFilters({
    q: params.get('q') ?? '',
    filter: params.get('filter') ?? '',
    format: params.get('format') ?? '',
    sort: params.get('sort') ?? '',
    genre: params.get('genre') ?? '',
    author: params.get('author') ?? '',
    tag: params.get('tag') ?? '',
    series: params.get('series') ?? ''
  });
}

function appendShelfFilterParams(params, rawFilters) {
  const f = normalizeShelfFilters(rawFilters);
  if (f.q) params.set('q', f.q);
  if (f.filter !== DEFAULT_SHELF_FILTERS.filter) params.set('filter', f.filter);
  if (f.format !== DEFAULT_SHELF_FILTERS.format) params.set('format', f.format);
  if (f.sort !== DEFAULT_SHELF_FILTERS.sort) params.set('sort', f.sort);
  if (f.genre) params.set('genre', f.genre);
  if (f.author) params.set('author', f.author);
  if (f.tag) params.set('tag', f.tag);
  if (f.series) params.set('series', f.series);
}

/**
 * Parse a location-like `{ pathname, search }` object into a canonical Route.
 * Pass `{ isAdmin: false }` when the current user is known not to be an admin.
 */
export function parseRoute(location, options = {}) {
  const isAdmin = options.isAdmin !== false;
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
      settingsSection = isAdmin ? 'household' : 'personal';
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
  return { view, filters, book };
}

/**
 * Enforce role-based access on a parsed route (non-admins fall back from
 * /settings/household to /settings). Returns the same object if allowed.
 */
export function enforceRouteAccess(route, isAdmin) {
  if (route?.view === 'settings' && route.settingsSection === 'household' && !isAdmin) {
    return { ...route, settingsSection: 'personal' };
  }
  return route;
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
