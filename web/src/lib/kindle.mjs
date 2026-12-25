/**
 * Shared pure helpers for Kindle ebook copies, ASIN validation, display labels,
 * and server-provided Open in Kindle links.
 */
import { safeExternalUrl } from './format.mjs';

const KINDLE_ASIN_RE = /^B[0-9A-Z]{9}$/;

/**
 * Normalizes a Kindle ASIN candidate by trimming whitespace and uppercasing.
 */
export function normalizeKindleASIN(raw) {
  return String(raw ?? '').trim().toUpperCase();
}

/**
 * True when raw normalizes to a valid Kindle ASIN: 10 [0-9A-Z] chars,
 * starting with 'B', containing at least one digit.
 */
export function isValidKindleASIN(raw) {
  const s = normalizeKindleASIN(raw);
  return KINDLE_ASIN_RE.test(s) && /\d/.test(s);
}

/**
 * Returns a calm inline validation error for a non-empty invalid Kindle ASIN,
 * or '' when blank or valid.
 */
export function validateKindleASIN(raw) {
  const s = normalizeKindleASIN(raw);
  if (!s || isValidKindleASIN(s)) return '';
  return 'Invalid Kindle ASIN. Use 10 characters (A–Z, 0–9) starting with B with at least one digit, or leave blank.';
}

/**
 * True when provider identifies Kindle (case-insensitive).
 */
export function isKindleProvider(provider) {
  return String(provider ?? '').trim().toLowerCase() === 'kindle';
}

/**
 * True when a copy is an ebook marked with the Kindle provider.
 */
export function isKindleCopy(copy) {
  if (!copy || typeof copy !== 'object') return false;
  return String(copy.format ?? '').trim().toLowerCase() === 'ebook' && isKindleProvider(copy.provider);
}

/**
 * Human-readable copy format label (e.g. "Hardcover", "Ebook", "Ebook · Kindle").
 * Returns '' when the copy has no format.
 */
export function copyFormatLabel(copy) {
  const raw = String(copy?.format ?? '').trim();
  if (!raw) return '';
  const base = raw.charAt(0).toUpperCase() + raw.slice(1);
  return isKindleCopy(copy) ? `${base} · Kindle` : base;
}

/**
 * Returns the validated external Open in Kindle URL solely from source.kindle_url.
 * Never constructs URLs from edition ASINs or copy kindle_asin values.
 */
export function kindleLinkUrl(source) {
  if (!source || typeof source !== 'object') return '';
  return safeExternalUrl(source.kindle_url);
}
