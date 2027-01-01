import { fold } from './searchText.mjs';

function collectMissingVolumes(series) {
  const volumeByPos = new Map();
  const trailing = [];
  const gapSet = new Set(Array.isArray(series.missing_positions) ? series.missing_positions : []);
  for (const vol of Array.isArray(series.missing_volumes) ? series.missing_volumes : []) {
    if (!Number.isFinite(vol?.position)) continue;
    volumeByPos.set(vol.position, vol);
    if (vol.trailing) trailing.push(vol);
    else gapSet.add(vol.position);
  }
  trailing.sort((a, b) => a.position - b.position);
  return { volumeByPos, trailing, gapSet, gaps: [...gapSet].sort((a, b) => a - b) };
}

export function buildSeriesStrip(series) {
  const slots = [];
  const { volumeByPos, trailing, gapSet, gaps } = collectMissingVolumes(series);
  const makeGap = (pos) => {
    const volume = volumeByPos.get(pos);
    return volume ? { kind: 'gap', pos, volume } : { kind: 'gap', pos };
  };
  let i = 0;
  for (const entry of series.entries) {
    while (i < gaps.length && (entry.position == null || gaps[i] < entry.position)) {
      slots.push(makeGap(gaps[i++]));
    }
    slots.push({ kind: 'book', label: entry.position_label || (entry.position != null ? String(entry.position) : '—'), entry });
  }
  while (i < gaps.length) slots.push(makeGap(gaps[i++]));
  for (const vol of trailing) {
    if (!gapSet.has(vol.position)) slots.push({ kind: 'gap', pos: vol.position, volume: vol });
  }
  return slots;
}

export function filterSeries(list, { q, missingOnly }) {
  const query = fold(q);
  return list.filter((series) => {
    if (missingOnly && series.missing_positions.length === 0) return false;
    if (!query || fold(series.name).includes(query)) return true;
    return (series.entries ?? []).some(({ work }) =>
      fold(work?.title).includes(query) || (work?.authors ?? []).some((author) => fold(author.name).includes(query))
    );
  });
}

export function seriesGapPrefill(series, pos) {
  return { seriesName: series.name, seriesPosition: pos };
}

/** Returns the first author shared by every visible entry, or '' when entries disagree or name none. */
export function seriesPrimaryAuthor(series) {
  const names = new Set();
  for (const entry of series.entries) {
    const name = String(entry.work?.authors?.[0]?.name ?? '').trim();
    if (name) names.add(name);
  }
  return names.size === 1 ? [...names][0] : '';
}

/**
 * Builds the search/add context for a missing volume. Resolved metadata (title, author, isbn)
 * flows through unchanged; otherwise the query is synthesized as "<series> book <pos>".
 */
export function missingVolumeContext(series, pos, metadata = {}) {
  const seriesName = String(series.name ?? '').trim();
  const title = String(metadata?.title ?? '').trim();
  const authorFromList = Array.isArray(metadata?.authors)
    ? metadata.authors.map((a) => String(a ?? '').trim()).filter(Boolean).join(', ')
    : '';
  const author = String(metadata?.author ?? '').trim() || authorFromList;
  const isbn = String(metadata?.isbn ?? '').trim();
  const parts = [`${seriesName} book ${pos}`, seriesPrimaryAuthor(series) || author];
  const ctx = {
    seriesName,
    position: pos,
    title,
    author,
    isbn,
    query: parts.filter(Boolean).join(' ')
  };
  const seriesId = String(series.id ?? '').trim();
  if (seriesId) ctx.seriesId = seriesId;
  if (Number.isFinite(metadata?.first_published_year)) ctx.firstPublishedYear = metadata.first_published_year;
  if (typeof metadata?.trailing === 'boolean') ctx.trailing = metadata.trailing;
  return ctx;
}

export function missingVolumeAddPrefill(selection) {
  return {
    seriesName: selection.seriesName,
    seriesPosition: selection.position,
    title: selection.title,
    author: selection.author,
    isbn: selection.isbn
  };
}

export const SERIES_POLL_INTERVAL_MS = 2500;
export const SERIES_POLL_MAX_MS = 60000;

/**
 * Decides the next step after polling a series refresh.
 * Returns { action: 'continue' | 'done' | 'failed' | 'timeout', message: string }.
 */
export function seriesRefreshPollStep(status, elapsedMs, maxMs = SERIES_POLL_MAX_MS) {
  if (status === 'failed') {
    return { action: 'failed', message: 'Series lookup failed; try again later.' };
  }
  if (status !== 'pending') {
    return { action: 'done', message: '' };
  }
  if (elapsedMs >= maxMs) {
    return { action: 'timeout', message: 'Series lookup is still running; check back shortly.' };
  }
  return { action: 'continue', message: 'Refreshing series volumes…' };
}

export function scrollFadeState({ scrollLeft, scrollWidth, clientWidth }) {
  return { left: scrollLeft > 1, right: scrollWidth - clientWidth - scrollLeft > 1 };
}
