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

export function scrollFadeState({ scrollLeft, scrollWidth, clientWidth }) {
  return { left: scrollLeft > 1, right: scrollWidth - clientWidth - scrollLeft > 1 };
}
