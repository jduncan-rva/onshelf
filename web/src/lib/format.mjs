/**
 * Shared formatting and cover-color helpers used by the Svelte UI and node unit tests.
 */

export function formatRating(rating) {
  if (rating === null || rating === undefined || Number.isNaN(Number(rating))) return '';
  const n = Number(rating);
  return Number.isInteger(n) ? `${n}.0` : n.toFixed(2).replace(/0$/, '');
}

export function formatISBN(raw) {
  const clean = String(raw ?? '').replace(/[^0-9Xx]/g, '').toUpperCase();
  if (clean.length === 13) {
    return `${clean.slice(0, 3)}-${clean.slice(3, 4)}-${clean.slice(4, 9)}-${clean.slice(9, 12)}-${clean.slice(12)}`;
  }
  if (clean.length === 10) {
    return `${clean.slice(0, 1)}-${clean.slice(1, 5)}-${clean.slice(5, 9)}-${clean.slice(9)}`;
  }
  return String(raw ?? '').trim();
}

export function statusLabel(status) {
  switch (status) {
    case 'tbr':
      return 'TBR';
    case 'reading':
      return 'Reading';
    case 'read':
      return 'Read';
    case 'dnf':
      return 'DNF';
    default:
      return 'Unlisted';
  }
}

export function verdictTone(verdict) {
  switch (verdict) {
    case 'owned_unread':
    case 'owned_reading':
    case 'owned_read':
      return 'pine';
    case 'not_owned_tbr':
      return 'brass';
    case 'not_owned_read':
      return 'read';
    default:
      return 'neutral';
  }
}

export function verdictActionHint(verdict) {
  switch (verdict) {
    case 'owned_unread':
      return 'Already on your shelf at home — skip buying a duplicate.';
    case 'owned_reading':
      return 'You own a copy and are currently reading it.';
    case 'owned_read':
      return 'Already owned and read.';
    case 'not_owned_tbr':
      return 'On your TBR list, and you do not own a copy yet.';
    case 'not_owned_read':
      return 'You have read this before, but do not own a physical copy.';
    default:
      return 'Not in your library yet — safe to bring home if it catches your eye.';
  }
}

export function clothPaletteForTitle(title) {
  const palettes = [
    { bg: '#214E3E', fg: '#F5EFE2', accent: '#C89B3C' }, // Bookcloth Pine
    { bg: '#2F4658', fg: '#F4EFE6', accent: '#D0A85B' }, // Slate Folio
    { bg: '#5B3A2E', fg: '#F6F0E4', accent: '#D4B06A' }, // Saddle Umber
    { bg: '#3E4B3A', fg: '#F3EFE4', accent: '#C89E4A' }, // Olive Linen
    { bg: '#4E3746', fg: '#F5EFF2', accent: '#D2AE68' }, // Plum Buckram
    { bg: '#3C352D', fg: '#F4EEE2', accent: '#C99C42' }  // Archival Charcoal
  ];
  let hash = 0;
  const s = String(title ?? '');
  for (let i = 0; i < s.length; i++) {
    hash = (hash * 31 + s.charCodeAt(i)) >>> 0;
  }
  return palettes[hash % palettes.length];
}

/**
 * Splits a comma-separated input into trimmed, non-empty values, deduplicated case-insensitively (first spelling wins).
 */
export function parseCommaList(str) {
  const seen = new Set();
  const out = [];
  for (const part of String(str ?? '').split(',')) {
    const value = part.trim();
    if (!value) continue;
    const key = value.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(value);
  }
  return out;
}

/**
 * Returns the genres to send in a PATCH, or undefined when the user left the genres draft untouched.
 * Compares the raw draft with its initial joined value first, because a catalog label may itself contain
 * a comma (e.g. "Science fiction, American") and re-parsing an untouched draft would split it.
 */
export function changedGenres(draft, initialDraft, currentGenres) {
  if (draft === initialDraft) return undefined;
  const next = parseCommaList(draft);
  const same = next.length === currentGenres.length && next.every((g, i) => g === currentGenres[i]);
  return same ? undefined : next;
}

/**
 * Whole seconds as decimal hours rounded to one decimal place (e.g. 45000 -> 12.5).
 */
export function roundHours(seconds) {
  return Math.round(seconds / 360) / 10;
}

/**
 * Listening total label with one decimal place and a unit, e.g. "12.5 h" or "0.0 h".
 */
export function formatHours(seconds) {
  return `${roundHours(seconds).toFixed(1)} h`;
}

export function formatBookCount(count) {
  return count === 1 ? '1 book' : `${count} books`;
}

export function monthShortLabel(ym) {
  const months = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  const parts = String(ym ?? '').split('-');
  if (parts.length !== 2) return String(ym ?? '');
  const idx = Number(parts[1]) - 1;
  return months[idx] ?? parts[1];
}
