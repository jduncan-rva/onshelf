// Pure helpers for the personal Up Next queue.

/** Return a copy of items with the element at `from` moved to `to`. */
export function moveItem(items, from, to) {
  if (from === to || from < 0 || to < 0 || from >= items.length || to >= items.length) {
    return items.slice();
  }
  const next = items.slice();
  const [item] = next.splice(from, 1);
  next.splice(to, 0, item);
  return next;
}

/** Move the work with `id` by `delta` positions, clamped to queue bounds. */
export function moveWorkByDelta(works, id, delta) {
  const from = works.findIndex((w) => w.id === id);
  if (from < 0) return works.slice();
  const to = Math.min(works.length - 1, Math.max(0, from + delta));
  return moveItem(works, from, to);
}

export function removeWorkFromQueue(works, id) {
  return works.filter((w) => w.id !== id);
}

export function reorderWorkIds(works) {
  return works.map((w) => w.id);
}

export function formatUpNextBadge(position) {
  return Number.isInteger(position) && position > 0 ? `Up Next #${position}` : '';
}

export function formatReorderAnnouncement(title, position, total) {
  return `${title} moved to position ${position} of ${total}`;
}

function hasFilterValue(value) {
  if (Array.isArray(value)) {
    return value.some((item) => Boolean(String(item ?? '').trim()));
  }
  return Boolean(String(value ?? '').trim());
}

/** Reordering is only valid on the full, unfiltered Up Next queue. */
export function canReorderUpNext({
  ownership = 'all',
  reading_state = 'all',
  format = 'all',
  query = '',
  title = '',
  author_name = '',
  authorName = '',
  authorId = '',
  genre = '',
  tag = '',
  seriesId = '',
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
  const normalizedOwnership = String(ownership ?? '').trim().toLowerCase() || 'all';
  const normalizedReadingState = String(reading_state ?? '').trim().toLowerCase() || 'all';
  const normalizedFormat = String(format ?? '').trim().toLowerCase() || 'all';
  if (normalizedReadingState !== 'up_next' || normalizedOwnership !== 'all' || normalizedFormat !== 'all') {
    return false;
  }
  return ![
    query,
    title,
    author_name,
    authorName,
    authorId,
    seriesId,
    genre,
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
  ].some(hasFilterValue);
}
