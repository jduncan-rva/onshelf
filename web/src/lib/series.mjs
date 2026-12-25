export function buildSeriesStrip(series) {
  const slots = [];
  const gaps = [...series.missing_positions].sort((a, b) => a - b);
  let i = 0;
  for (const entry of series.entries) {
    while (i < gaps.length && (entry.position == null || gaps[i] < entry.position)) {
      slots.push({ kind: 'gap', pos: gaps[i++] });
    }
    slots.push({ kind: 'book', label: entry.position_label || (entry.position != null ? String(entry.position) : '—'), entry });
  }
  while (i < gaps.length) slots.push({ kind: 'gap', pos: gaps[i++] });
  return slots;
}

export function filterSeries(list, { q, missingOnly }) {
  const query = q.trim().toLowerCase();
  return list.filter((series) => series.name.toLowerCase().includes(query) && (!missingOnly || series.missing_positions.length > 0));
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
  const parts = [`${seriesName} book ${pos}`, seriesPrimaryAuthor(series)];
  return {
    seriesName,
    position: pos,
    title: String(metadata.title ?? '').trim(),
    author: String(metadata.author ?? '').trim(),
    isbn: String(metadata.isbn ?? '').trim(),
    query: parts.filter(Boolean).join(' ')
  };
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

export function scrollFadeState({ scrollLeft, scrollWidth, clientWidth }) {
  return { left: scrollLeft > 1, right: scrollWidth - clientWidth - scrollLeft > 1 };
}
