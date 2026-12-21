/**
 * Shared pure helpers for BookDetailDrawer, QuarterStarPicker, ScanView, and AddBookModal.
 */
import { ownedFormatsLabel, parseCommaList } from './format.mjs';

const ALLOWED_RUN_STATUSES = new Set(['reading', 'finished', 'dnf']);

/**
 * Rounds a rating value to the nearest 0.25 step inside [0.25, 5].
 * Returns null when empty, non-numeric, or <= 0.
 */
export function clampQuarterRating(value) {
  if (value === null || value === undefined || value === '') return null;
  const n = Number(value);
  if (!Number.isFinite(n) || n <= 0) return null;
  const rounded = Math.round(n * 4) / 4;
  if (rounded <= 0) return null;
  return Math.min(5, rounded);
}

/**
 * Steps a quarter-star rating by delta (e.g. +0.25 / -0.25).
 * Returns null when stepping to <= 0.
 */
export function stepQuarterRating(current, delta) {
  const base = clampQuarterRating(current) ?? 0;
  const next = Math.round((base + Number(delta)) * 4) / 4;
  if (!Number.isFinite(next) || next <= 0) return null;
  return Math.min(5, next);
}

/**
 * Fill percentage (0 | 25 | 50 | 75 | 100) for a 1-based star index (1..5).
 */
export function starFillPercent(rating, starIndex) {
  const r = clampQuarterRating(rating) ?? 0;
  const diff = r - (starIndex - 1);
  if (diff <= 0) return 0;
  if (diff >= 1) return 100;
  return Math.round(diff * 4) * 25;
}

/**
 * Maps a 0..1 pointer x-ratio within a 1-based star index to a quarter-star rating.
 */
export function ratingFromStarRatio(starIndex, ratio) {
  const clamped = Math.max(0, Math.min(1, Number(ratio) || 0));
  const quarter = clamped <= 0.25 ? 0.25 : clamped <= 0.5 ? 0.5 : clamped <= 0.75 ? 0.75 : 1;
  return clampQuarterRating((starIndex - 1) + quarter);
}

/**
 * Rating after a slider key press, or undefined when the key is not a rating key.
 * Arrows step a quarter star; End jumps to 5; Home/Delete/Backspace clear.
 */
export function ratingForKey(current, key) {
  if (key === 'ArrowRight' || key === 'ArrowUp') return stepQuarterRating(current, 0.25);
  if (key === 'ArrowLeft' || key === 'ArrowDown') return stepQuarterRating(current, -0.25);
  if (key === 'End') return 5;
  if (key === 'Home' || key === 'Delete' || key === 'Backspace') return null;
  return undefined;
}

/**
 * Rating after picking a quarter-star position: picking the current value clears it.
 */
export function pickStarRating(current, picked) {
  const next = clampQuarterRating(picked);
  return clampQuarterRating(current) === next ? null : next;
}

/**
 * Formats listening duration seconds as '12h 30m', '45m', '3h', or '' for empty/non-positive.
 */
export function formatDuration(seconds) {
  const n = Number(seconds);
  if (seconds === null || seconds === undefined || seconds === '' || !Number.isFinite(n) || n <= 0) {
    return '';
  }
  const totalMinutes = Math.max(1, Math.round(n / 60));
  const h = Math.floor(totalMinutes / 60);
  const m = totalMinutes % 60;
  if (h > 0 && m > 0) return `${h}h ${m}m`;
  if (h > 0) return `${h}h`;
  return `${m}m`;
}

/**
 * Splits listening duration seconds into editable hours/minutes strings.
 */
export function secondsToDurationParts(seconds) {
  const n = Number(seconds);
  if (seconds === null || seconds === undefined || seconds === '' || !Number.isFinite(n) || n <= 0) {
    return { hours: '', minutes: '' };
  }
  const totalMinutes = Math.max(1, Math.round(n / 60));
  const h = Math.floor(totalMinutes / 60);
  const m = totalMinutes % 60;
  return {
    hours: h > 0 ? String(h) : '',
    minutes: m > 0 ? String(m) : ''
  };
}

/**
 * Parses editable hours and minutes strings into duration seconds.
 * Both blank -> { seconds: null }. Rejects negative, non-integer, and zero-total inputs.
 */
export function parseDurationParts(hoursRaw, minutesRaw) {
  const hStr = String(hoursRaw ?? '').trim();
  const mStr = String(minutesRaw ?? '').trim();
  if (!hStr && !mStr) return { seconds: null };

  const parsePart = (raw, label) => {
    if (!raw) return { value: 0 };
    if (!/^-?\d+$/.test(raw)) return { error: `${label} must be a whole number.` };
    const n = Number(raw);
    if (!Number.isSafeInteger(n) || n < 0) return { error: `${label} must be zero or positive.` };
    return { value: n };
  };

  const h = parsePart(hStr, 'Hours');
  if (h.error) return { error: h.error };
  const m = parsePart(mStr, 'Minutes');
  if (m.error) return { error: m.error };

  const totalSeconds = (h.value * 60 + m.value) * 60;
  if (totalSeconds <= 0) return { error: 'Duration must be greater than zero.' };
  return { seconds: totalSeconds };
}

/**
 * Validates and builds a copy create/update payload, preserving existingCopy.acquired_at on PATCH.
 */
export function buildCopyPayload(draft, existingCopy = null) {
  const qtyRaw = String(draft?.quantity ?? '').trim();
  if (!/^\d+$/.test(qtyRaw) || Number(qtyRaw) < 1) {
    return { error: 'Quantity must be a whole number of at least 1.' };
  }
  return {
    payload: {
      format: String(draft?.format ?? 'paperback').trim() || 'paperback',
      quantity: Number(qtyRaw),
      lent_to: String(draft?.lent_to ?? '').trim(),
      notes: String(draft?.notes ?? '').trim(),
      acquired_at: existingCopy?.acquired_at ?? String(draft?.acquired_at ?? '')
    }
  };
}

/**
 * Validates and builds a read-run create/update payload.
 */
export function buildReadRunPayload(draft, existingRun = null) {
  const status = String(draft?.status ?? '').trim();
  if (!ALLOWED_RUN_STATUSES.has(status)) {
    return { error: 'Status must be reading, finished, or dnf.' };
  }

  let pagesRead = null;
  const pagesRaw = String(draft?.pages_read ?? '').trim();
  const savedPages = existingRun?.pages_read;
  if (savedPages !== null && savedPages !== undefined && pagesRaw === String(savedPages)) {
    // An unchanged saved value (even an imported 0) is kept as stored.
    pagesRead = savedPages;
  } else if (pagesRaw !== '') {
    if (!/^\d+$/.test(pagesRaw) || Number(pagesRaw) < 1) {
      return { error: 'Pages read must be a positive whole number.' };
    }
    pagesRead = Number(pagesRaw);
  }

  const dur = parseDurationParts(draft?.duration_hours, draft?.duration_minutes);
  if (dur.error) return { error: dur.error };

  const originalDuration = secondsToDurationParts(existingRun?.duration_seconds);
  const durationUnchanged = existingRun &&
    String(draft?.duration_hours ?? '') === originalDuration.hours &&
    String(draft?.duration_minutes ?? '') === originalDuration.minutes;

  return {
    payload: {
      status,
      format: String(draft?.format ?? '').trim(),
      started_at: String(draft?.started_at ?? '').trim(),
      finished_at: String(draft?.finished_at ?? '').trim(),
      pages_read: pagesRead,
      duration_seconds: durationUnchanged ? (existingRun.duration_seconds ?? null) : dur.seconds
    }
  };
}

/**
 * True for physical print formats (hardcover, paperback).
 */
export function isPhysicalFormat(format) {
  const f = String(format ?? '').trim().toLowerCase();
  return f === 'hardcover' || f === 'paperback';
}

/**
 * Computes the default value of "We own a physical copy" when changing format.
 * Digital formats always return false; physical formats respect user choice or default to true.
 */
export function defaultOwnedForFormat(format, currentOwned, userTouchedOwned) {
  if (!isPhysicalFormat(format)) return false;
  return userTouchedOwned ? Boolean(currentOwned) : true;
}

function parseOptionalInt(raw) {
  const s = String(raw ?? '').trim();
  if (!s) return undefined;
  const n = Number(s);
  return Number.isFinite(n) && n > 0 ? Math.trunc(n) : undefined;
}

function parseOptionalFloat(raw) {
  const s = String(raw ?? '').trim();
  if (!s) return undefined;
  const n = Number(s);
  return Number.isFinite(n) ? n : undefined;
}

/**
 * Builds an exact POST /api/v1/works payload matching Go library.CreateWorkInput (DisallowUnknownFields).
 * Never emits unknown keys such as genres, source, or cover_url.
 */
export function buildCreateWorkPayload(form, candidate = null) {
  const f = form ?? {};
  const c = candidate ?? null;

  const title = String(f.title ?? c?.title ?? '').trim();
  const authors = Array.isArray(f.authors)
    ? f.authors.map((a) => String(a).trim()).filter(Boolean)
    : typeof f.authors === 'string' && f.authors.trim()
      ? parseCommaList(f.authors)
      : Array.isArray(c?.authors)
        ? c.authors.map((a) => String(a).trim()).filter(Boolean)
        : [];

  const format = String(f.format ?? c?.format ?? 'paperback').trim() || 'paperback';
  const isbn = String(f.isbn ?? c?.isbn13 ?? c?.isbn10 ?? '').trim();
  const description = String(f.description ?? c?.description ?? '').trim();
  const publisher = String(f.publisher ?? c?.publisher ?? '').trim();
  const language = String(f.language ?? c?.language ?? '').trim();
  const openlibraryWorkKey = String(f.openlibrary_work_key ?? c?.openlibrary_work_key ?? '').trim();
  const seriesName = String(f.series_name ?? c?.series_name ?? '').trim();
  const coverSourceURL = String(f.cover_source_url ?? c?.cover_url ?? '').trim();

  const firstPublishedYear = f.first_published_year !== undefined && String(f.first_published_year ?? '').trim() !== ''
    ? parseOptionalInt(f.first_published_year)
    : c?.first_published_year;
  const hardcoverBookID = f.hardcover_book_id !== undefined && String(f.hardcover_book_id ?? '').trim() !== ''
    ? parseOptionalInt(f.hardcover_book_id)
    : c?.hardcover_book_id;
  const seriesPosition = f.series_position !== undefined && String(f.series_position ?? '').trim() !== ''
    ? parseOptionalFloat(f.series_position)
    : c?.series_position;
  const pageCount = f.page_count !== undefined && String(f.page_count ?? '').trim() !== ''
    ? parseOptionalInt(f.page_count)
    : c?.page_count;

  const payload = {
    title,
    authors,
    description,
    openlibrary_work_key: openlibraryWorkKey,
    series_name: seriesName,
    isbn,
    format,
    publisher,
    language,
    cover_source_url: coverSourceURL,
    owned: Boolean(f.owned),
    status: String(f.status ?? 'none').trim() || 'none'
  };

  if (firstPublishedYear !== undefined) payload.first_published_year = firstPublishedYear;
  if (hardcoverBookID !== undefined) payload.hardcover_book_id = hardcoverBookID;
  if (seriesPosition !== undefined) payload.series_position = seriesPosition;
  if (pageCount !== undefined) payload.page_count = pageCount;

  return payload;
}

function ownedFormatsFromWork(work) {
  if (Array.isArray(work?.owned_formats)) return work.owned_formats;
  if (Array.isArray(work?.copies)) {
    return work.copies.map((c) => c?.format).filter((f) => typeof f === 'string' && f !== '');
  }
  return [];
}

function ownedVerdict(label, status) {
  switch (status) {
    case 'reading':
      return { verdict: 'owned_reading', headline: `${label} · Currently reading` };
    case 'read':
      return { verdict: 'owned_read', headline: `${label} · Already read` };
    case 'dnf':
      return { verdict: 'owned_unread', headline: `${label} · Marked DNF` };
    case 'tbr':
      return { verdict: 'owned_unread', headline: `${label} · Unread (on your TBR)` };
    default:
      return { verdict: 'owned_unread', headline: `${label} · Unread` };
  }
}

function unownedVerdict(status) {
  switch (status) {
    case 'tbr':
      return { verdict: 'not_owned_tbr', headline: 'Not owned · On your TBR' };
    case 'reading':
      return { verdict: 'not_owned_tbr', headline: 'Not owned · Currently reading' };
    case 'read':
      return { verdict: 'not_owned_read', headline: 'Not owned · Already read' };
    case 'dnf':
      return { verdict: 'not_owned_read', headline: 'Not owned · Marked DNF' };
    default:
      return { verdict: 'not_in_library', headline: 'Not owned · Not on your shelf' };
  }
}

/**
 * Mirrors Go verdictForOwnership in internal/library/ownership.go.
 */
export function computeWorkVerdict(work) {
  if (!work) {
    return { verdict: 'not_in_library', headline: 'Not in your library' };
  }
  const status = work.user_book?.status ?? work.user_status ?? 'none';
  if (work.owned) {
    return ownedVerdict(ownedFormatsLabel(ownedFormatsFromWork(work)), status);
  }
  return unownedVerdict(status);
}
