/**
 * Authors directory helpers: filtering, sorting, and sort-header toggling.
 * Shared by AuthorsView and node unit tests.
 */

const nameCollator = new Intl.Collator(undefined, { sensitivity: 'base' });

export const AUTHOR_SORT_KEYS = /** @type {const} */ ([
  'name',
  'total_works',
  'owned_works',
  'read_works'
]);

/**
 * Filters authors by trimmed, case-insensitive substring match on name.
 * Does not mutate the input array.
 */
export function filterAuthors(list, q) {
  if (!Array.isArray(list)) return [];
  const needle = typeof q === 'string' ? q.trim().toLowerCase() : '';
  if (!needle) return [...list];
  return list.filter((a) => (a.name ?? '').toLowerCase().includes(needle));
}

/**
 * Sorts authors by key ('name' | 'total_works' | 'owned_works' | 'read_works')
 * and dir ('asc' | 'desc'). Name sorting is locale-aware and case-insensitive.
 * Numeric ties always break by name ascending. Does not mutate the input array.
 */
export function sortAuthors(list, key = 'name', dir = 'asc') {
  if (!Array.isArray(list)) return [];
  const factor = dir === 'desc' ? -1 : 1;
  return [...list].sort((a, b) => {
    if (key === 'name') {
      return factor * nameCollator.compare(a.name ?? '', b.name ?? '');
    }
    const diff = (a[key] ?? 0) - (b[key] ?? 0);
    if (diff !== 0) {
      return factor * diff;
    }
    return nameCollator.compare(a.name ?? '', b.name ?? '');
  });
}

/**
 * Computes the next sort state when clicking a column header.
 * Re-clicking the active column toggles direction; switching to a numeric
 * column starts descending, while switching to 'name' starts ascending.
 */
export function nextAuthorSort(currentKey, currentDir, clickedKey) {
  if (currentKey === clickedKey) {
    return { key: clickedKey, dir: currentDir === 'asc' ? 'desc' : 'asc' };
  }
  return { key: clickedKey, dir: clickedKey === 'name' ? 'asc' : 'desc' };
}

/**
 * Computes 1-2 uppercase initials for an author headshot monogram fallback.
 */
export function authorInitials(name) {
  const parts = String(name ?? '')
    .trim()
    .split(/\s+/)
    .map((p) => p.replace(/^[^A-Za-z0-9\p{L}]+|[^A-Za-z0-9\p{L}]+$/gu, ''))
    .filter(Boolean);
  if (parts.length === 0) return '?';
  if (parts.length === 1) return parts[0].slice(0, 1).toUpperCase();
  return (parts[0][0] + parts[parts.length - 1][0]).toUpperCase();
}

function extractYear(raw) {
  const match = String(raw ?? '').match(/\b(1[4-9]\d{2}|20\d{2}|21\d{2})\b/);
  return match ? match[1] : '';
}

/**
 * Formats an author's birth/death lifespan string (e.g. "1920–1986" or "b. 1966").
 */
export function formatAuthorLifespan(birthDate, deathDate) {
  const birth = extractYear(birthDate);
  const death = extractYear(deathDate);
  if (birth && death) return `${birth}–${death}`;
  if (birth) return `b. ${birth}`;
  if (death) return `d. ${death}`;
  return '';
}

/**
 * Formats concise book data for an author row: "3 books · 2 owned · 1 read".
 */
export function formatAuthorBookSummary(author) {
  const total = Number(author?.total_works ?? 0);
  const owned = Number(author?.owned_works ?? 0);
  const read = Number(author?.read_works ?? 0);
  return `${total} ${total === 1 ? 'book' : 'books'} · ${owned} owned · ${read} read`;
}
