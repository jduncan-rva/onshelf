/**
 * Pure helpers for the Reading Desk Discover rail, shared by
 * DiscoverRail.svelte and node unit tests.
 */

export function normalizeDiscoverRail(data) {
  return {
    status: data?.status ?? 'unavailable',
    generated_at: data?.generated_at ?? null,
    candidates: Array.isArray(data?.candidates) ? data.candidates : []
  };
}

/**
 * Calm single-line status copy for the Discover rail, or '' when no line
 * is needed (ready with cached candidates). Never returns error-banner copy.
 */
export function discoverStatusCopy(status, candidateCount = 0) {
  const hasItems = candidateCount > 0;
  switch (status) {
    case 'pending':
      return hasItems
        ? 'Refreshing suggestions in the background…'
        : 'Gathering a few suggestions from outside your library…';
    case 'insufficient_history':
      return hasItems
        ? ''
        : 'Finish or rate a few books and suggestions will appear here.';
    case 'unavailable':
      return hasItems
        ? 'Refresh unavailable right now. Showing your last saved suggestions.'
        : 'Suggestions are unavailable right now.';
    case 'ready':
      return hasItems ? '' : 'No new suggestions right now.';
    default:
      return '';
  }
}

/**
 * Transitions the rail to 'pending' while preserving any cached candidates
 * so manual refresh never blanks the shelf.
 */
export function applyRefreshState(rail) {
  return {
    status: 'pending',
    generated_at: rail?.generated_at ?? null,
    candidates: Array.isArray(rail?.candidates) ? rail.candidates : []
  };
}

/**
 * Optimistically removes the candidate with `id` and records its original
 * index so a failed request can restore it in place.
 */
export function removeCandidate(candidates, id) {
  const list = Array.isArray(candidates) ? candidates : [];
  const index = list.findIndex((item) => item?.id === id);
  if (index === -1) {
    return { next: list, removed: null, index: -1 };
  }
  const removed = list[index];
  const next = [...list.slice(0, index), ...list.slice(index + 1)];
  return { next, removed, index };
}

/**
 * Restores a previously removed candidate at its original position
 * (clamped to current list bounds) without duplicating by id.
 */
export function restoreCandidate(candidates, removed, index) {
  const list = Array.isArray(candidates) ? candidates : [];
  if (!removed?.id) return list;
  if (list.some((item) => item?.id === removed.id)) return list;
  const pos = Number.isFinite(index) ? Math.max(0, Math.min(Math.trunc(index), list.length)) : list.length;
  return [...list.slice(0, pos), removed, ...list.slice(pos)];
}

export function formatDiscoverAuthor(candidate) {
  if (!Array.isArray(candidate?.authors)) return '';
  return candidate.authors.filter(Boolean).join(', ');
}
