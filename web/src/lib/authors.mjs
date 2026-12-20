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
