/**
 * Client-side ThriftBooks BuyBack helpers: ISBN normalization/selection and
 * safe clipboard writes.
 */

import { isbn10Check, isbn13Check, stripISBNSeparators } from './offline.mjs';

export const THRIFTBOOKS_BUYBACK_URL = 'https://www.thriftbooks.com/buyback/';

const ISBN13_RE = /^\d{13}$/;
const ISBN10_RE = /^\d{9}[\dX]$/;

/**
 * Strips ASCII/Unicode whitespace and hyphens/dashes and uppercases check digit X.
 * Returns the raw ISBN-10 or ISBN-13 string, or '' when absent or not ISBN-shaped.
 */
export function normalizeBuyBackISBN(raw) {
  const clean = stripISBNSeparators(raw);
  if (ISBN13_RE.test(clean) || ISBN10_RE.test(clean)) return clean;
  return '';
}

/**
 * Selects the preferred BuyBack ISBN for a work summary or detail record.
 * Prefers a stored ISBN-13 across editions (checksum-valid first), then ISBN-10
 * (checksum-valid first), then falls back to `primary_isbn`.
 */
export function pickPreferredISBN(work) {
  if (!work || typeof work !== 'object') return '';
  const editions = Array.isArray(work.editions) ? work.editions : [];

  let fallback13 = '';
  let valid10 = '';
  let fallback10 = '';

  for (const ed of editions) {
    if (!ed || typeof ed !== 'object') continue;
    const c13 = normalizeBuyBackISBN(ed.isbn13);
    if (ISBN13_RE.test(c13)) {
      if (isbn13Check(c13.slice(0, 12)) === c13[12]) return c13;
      if (!fallback13) fallback13 = c13;
    }
    const c10 = normalizeBuyBackISBN(ed.isbn10);
    if (ISBN10_RE.test(c10)) {
      if (!valid10 && isbn10Check(c10.slice(0, 9)) === c10[9]) valid10 = c10;
      if (!fallback10) fallback10 = c10;
    }
  }

  if (fallback13) return fallback13;
  const primary = normalizeBuyBackISBN(work.primary_isbn);
  if (ISBN13_RE.test(primary)) return primary;
  if (valid10) return valid10;
  if (fallback10) return fallback10;
  return primary;
}

/**
 * Normalizes an ISBN and writes the raw unhyphenated value to the clipboard.
 * Never writes empty text and never swallows missing or rejected clipboard errors.
 */
export async function copyISBN(raw, nav = globalThis.navigator) {
  const value = normalizeBuyBackISBN(raw);
  if (!value) {
    return { ok: false, error: 'No ISBN available to copy.' };
  }
  const writeText = nav?.clipboard?.writeText;
  if (typeof writeText !== 'function') {
    return {
      ok: false,
      error: 'Clipboard access is unavailable in this browser. Select the raw ISBN and copy it manually.'
    };
  }
  try {
    await writeText.call(nav.clipboard, value);
    return { ok: true, value };
  } catch (cause) {
    return {
      ok: false,
      error: 'Could not copy ISBN to the clipboard. Select the raw ISBN and copy it manually.',
      cause
    };
  }
}
