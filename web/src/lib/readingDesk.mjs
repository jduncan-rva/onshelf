/**
 * Pure helpers for the Reading Desk landing view (/), shared by Svelte
 * components and node unit tests.
 */

import { goalProgressRows } from './goals.mjs';
import { buildSeriesStrip } from './series.mjs';

function compareEntryPosition(a, b) {
  const aPos = Number.isFinite(a?.position) ? a.position : Infinity;
  const bPos = Number.isFinite(b?.position) ? b.position : Infinity;
  if (aPos === bPos) return 0;
  return aPos < bPos ? -1 : 1;
}

function highestReadPosition(entries) {
  let highest = -Infinity;
  for (const entry of entries) {
    if (entry?.work?.user_status === 'read' && Number.isFinite(entry.position)) {
      highest = Math.max(highest, entry.position);
    }
  }
  return highest === -Infinity ? null : highest;
}

function slotPosition(slot) {
  return slot.kind === 'gap' ? slot.pos : slot.entry?.position;
}

function isNonImmediateVolumeGap(slot, highestRead) {
  return slot.kind === 'gap' && Boolean(slot.volume) && slot.pos !== Math.floor(highestRead) + 1;
}

function nextSlotItem(series, slot, highestRead) {
  if (slot.kind === 'gap') {
    if (slot.pos <= highestRead || isNonImmediateVolumeGap(slot, highestRead)) return null;
    return slot.volume
      ? { kind: 'gap', series, position: slot.pos, volume: slot.volume }
      : { kind: 'gap', series, position: slot.pos };
  }
  const pos = slot.entry?.position;
  if (Number.isFinite(pos) && pos <= highestRead) return null;
  const work = slot.entry?.work;
  if (!work) return null;
  if (work.user_status === 'reading') return 'reading';
  if (work.user_status === 'tbr' || work.user_status === 'none' || !work.user_status) {
    return { kind: 'book', series, work, label: slot.label };
  }
  return null;
}

function nextItemForSeries(series) {
  const entries = Array.isArray(series?.entries) ? [...series.entries].sort(compareEntryPosition) : [];
  const highestRead = highestReadPosition(entries);
  if (highestRead === null) return null;

  const missing_positions = Array.isArray(series.missing_positions) ? series.missing_positions : [];
  const missing_volumes = Array.isArray(series.missing_volumes) ? series.missing_volumes : [];
  const slots = buildSeriesStrip({ entries, missing_positions, missing_volumes });
  // Check numbered slots before unpositioned entries so strip ordering of trailing volumes cannot be shadowed.
  const numbered = slots.filter((slot) => Number.isFinite(slotPosition(slot))).sort((a, b) => slotPosition(a) - slotPosition(b));
  const unpositioned = slots.filter((slot) => !Number.isFinite(slotPosition(slot)));
  for (const slot of [...numbered, ...unpositioned]) {
    const item = nextSlotItem(series, slot, highestRead);
    if (item === 'reading') return null;
    if (item) return item;
  }
  return null;
}

/**
 * For each series where the caller has finished at least one positioned volume,
 * returns the single next item after the highest finished position: either
 * { kind: 'book', series, work, label } or { kind: 'gap', series, position }.
 * Omits series with nothing next and never duplicates works currently 'reading'.
 */
export function nextInSeries(seriesList) {
  if (!Array.isArray(seriesList)) return [];
  const out = [];
  for (const series of seriesList) {
    const item = nextItemForSeries(series);
    if (item) out.push(item);
  }
  return out;
}

/**
 * Returns up to `limit` TBR works not already in Up Next, stably ordering
 * owned works first while preserving relative input order.
 */
export function tbrRediscovery(tbrWorks, upNextWorks, limit) {
  if (!Array.isArray(tbrWorks)) return [];
  const max = limit == null ? tbrWorks.length : Math.max(0, Math.trunc(Number(limit) || 0));
  if (max === 0) return [];
  const upNextIds = new Set(
    Array.isArray(upNextWorks) ? upNextWorks.map((w) => w?.id).filter(Boolean) : []
  );
  return tbrWorks
    .filter((work) => work?.id && !upNextIds.has(work.id))
    .sort((a, b) => Number(Boolean(b.owned)) - Number(Boolean(a.owned)))
    .slice(0, max);
}

/**
 * Short single-line status summary for the current year and active goal,
 * or null when there are zero current-year finishes and no goal.
 */
export function yearPulse(stats) {
  if (!stats?.summary) return null;
  const read = Number.isFinite(stats.summary.read_this_year) ? stats.summary.read_this_year : 0;
  const goalRows = goalProgressRows(stats);
  if (read <= 0 && goalRows.length === 0) return null;

  const parts = [];
  if (read > 0) {
    parts.push(`${read} ${read === 1 ? 'book' : 'books'} finished this year`);
  }
  if (goalRows.length > 0) {
    parts.push(`goal ${goalRows[0].text}`);
  }
  return parts.join(' · ');
}

/** True only when stats.summary.total_works === 0. */
export function isEmptyLibrary(stats) {
  return stats?.summary?.total_works === 0;
}
