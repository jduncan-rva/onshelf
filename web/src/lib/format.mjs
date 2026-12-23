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

/**
 * Validates that raw is an http: or https: URL and returns the trimmed string, else ''.
 */
export function safeExternalUrl(raw) {
  if (typeof raw !== 'string') return '';
  const trimmed = raw.trim();
  if (!trimmed) return '';
  try {
    const parsed = new URL(trimmed);
    return parsed.protocol === 'http:' || parsed.protocol === 'https:' ? trimmed : '';
  } catch {
    return '';
  }
}

/**
 * Mirrors Go classifyOwnedFormats in internal/library/ownership.go.
 */
export function classifyOwnedFormats(formats) {
  let physical = false;
  let audio = false;
  let ebook = false;
  let other = false;
  if (!Array.isArray(formats)) {
    return { physical, audio, ebook, other };
  }
  for (const f of formats) {
    switch (f) {
      case 'hardcover':
      case 'paperback':
        physical = true;
        break;
      case 'audiobook':
        audio = true;
        break;
      case 'ebook':
        ebook = true;
        break;
      default:
        if (typeof f === 'string' && f !== '') other = true;
        break;
    }
  }
  return { physical, audio, ebook, other };
}

export function hasOwnedAudiobook(ownedFormats) {
  return classifyOwnedFormats(ownedFormats).audio;
}

/**
 * True only when a work is owned exclusively in audiobook and/or ebook formats
 * (no physical copy and no unknown/other format).
 */
export function isDigitalOnlyOwned(work) {
  if (!work?.owned) return false;
  const formats = Array.isArray(work.owned_formats)
    ? work.owned_formats
    : Array.isArray(work.copies)
      ? work.copies.map((c) => c?.format).filter((f) => typeof f === 'string' && f !== '')
      : [];
  const { physical, audio, ebook, other } = classifyOwnedFormats(formats);
  return !physical && !other && (audio || ebook);
}

/**
 * Formats a SeriesContext returned by CheckBook into a concise one-line cue,
 * or '' when no other volumes are owned. Only reports a gap for a whole-number
 * position in 1..1000.
 */
export function formatSeriesContext(ctx) {
  if (!ctx || typeof ctx !== 'object') return '';
  const name = String(ctx.name ?? '').trim();
  const owned = Number(ctx.owned_volumes ?? 0);
  if (!name || !Number.isFinite(owned) || owned <= 0) return '';
  const count = Math.trunc(owned);
  const ownedText = count === 1 ? '1 other volume owned' : `${count} other volumes owned`;
  const hasPos = ctx.position !== undefined && ctx.position !== null && ctx.position !== '';
  const posNum = hasPos ? Number(ctx.position) : NaN;
  const posText = String(ctx.position_label ?? '').trim() || (Number.isFinite(posNum) ? String(posNum) : '');
  const label = posText ? `${name} #${posText}` : name;
  const fillsGap = Boolean(ctx.fills_gap && hasPos && Number.isInteger(posNum) && posNum >= 1 && posNum <= 1000);
  return fillsGap ? `${label} · ${ownedText} · Fills gap` : `${label} · ${ownedText}`;
}

/**
 * Returns the validated external Audiobookshelf URL only when the work has an owned audiobook.
 */
export function audiobookLinkUrl(work) {
  if (!work || !hasOwnedAudiobook(work.owned_formats)) return '';
  return safeExternalUrl(work.audiobookshelf_url);
}

function ownedFormatParts(formats) {
  const { physical, audio, ebook, other } = classifyOwnedFormats(formats);
  const parts = [];
  if (physical) parts.push('print');
  if (audio) parts.push('audiobook');
  if (ebook) parts.push('ebook');
  if (parts.length > 0 && other) parts.push('other');
  return { parts, audioOnly: audio && !physical && !ebook && !other };
}

function joinFormatParts(parts) {
  if (parts.length === 1) return parts[0];
  return `${parts.slice(0, -1).join(', ')} + ${parts[parts.length - 1]}`;
}

/**
 * Compact display string for owned formats (e.g. "print", "audiobook", "print + audiobook"),
 * or '' when no formats are provided.
 */
export function formatOwnedFormats(formats) {
  const { parts } = ownedFormatParts(formats);
  return parts.length === 0 ? '' : joinFormatParts(parts);
}

/**
 * Mirrors Go ownedLabel in internal/library/ownership.go.
 */
export function ownedFormatsLabel(formats) {
  const { parts, audioOnly } = ownedFormatParts(formats);
  if (audioOnly) return 'Owned (audiobook only)';
  if (parts.length === 0) return 'Owned';
  return `Owned (${joinFormatParts(parts)})`;
}

export function formatOfflineOwnership(work) {
  const copies = Number(work?.owned_copies ?? 0);
  if (copies <= 0) return 'No copy in your library';
  const base = copies === 1 ? 'You own 1 copy' : `You own ${copies} copies`;
  const { parts, audioOnly } = ownedFormatParts(work?.owned_formats);
  if (audioOnly) return `${base} (audiobook only)`;
  if (parts.length === 0) return base;
  return `${base} (${joinFormatParts(parts)})`;
}

function ownedFormatCategory(formats) {
  const { physical, audio, ebook, other } = classifyOwnedFormats(formats);
  if (physical) return 'physical';
  if (other) return 'other';
  if (audio && ebook) return 'digital_only';
  if (audio) return 'audio_only';
  if (ebook) return 'ebook_only';
  return 'unknown';
}

function ownedUnreadHint(category) {
  if (category === 'audio_only') {
    return 'Owned as an audiobook (not in print) — skip buying a duplicate unless you want a physical copy.';
  }
  if (category === 'ebook_only') {
    return 'Owned as an ebook (not in print) — skip buying a duplicate unless you want a physical copy.';
  }
  if (category === 'digital_only') {
    return 'Owned digitally (not in print) — skip buying a duplicate unless you want a physical copy.';
  }
  if (category === 'physical') {
    return 'Already on your shelf at home — skip buying a duplicate.';
  }
  return 'Already in your library — skip buying a duplicate.';
}

function ownedReadingHint(category) {
  if (category === 'audio_only') return 'You own the audiobook and are currently reading or listening to it.';
  if (category === 'ebook_only') return 'You own the ebook and are currently reading it.';
  if (category === 'digital_only') return 'You own a digital copy and are currently reading it.';
  return 'You own a copy and are currently reading it.';
}

function ownedReadHint(category) {
  if (category === 'audio_only') return 'You own the audiobook and have already finished it.';
  if (category === 'ebook_only') return 'You own the ebook and have already read it.';
  if (category === 'digital_only') return 'You own a digital copy and have already read it.';
  return 'Already owned and read.';
}

export function verdictActionHint(verdict, ownedFormats = []) {
  const category = ownedFormatCategory(ownedFormats);
  switch (verdict) {
    case 'owned_unread':
      return ownedUnreadHint(category);
    case 'owned_reading':
      return ownedReadingHint(category);
    case 'owned_read':
      return ownedReadHint(category);
    case 'not_owned_tbr':
      return 'On your TBR list, and you do not own a copy yet.';
    case 'not_owned_read':
      return 'You have read this before, but do not own a copy.';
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
