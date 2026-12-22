import { snapshotShelfFilters } from './shelf.mjs';

/**
 * Client-side ThriftBooks BuyBack helpers: ISBN normalization/selection,
 * safe clipboard writes, local GS1 EAN-13 barcode encoding, queue building,
 * step boundary math, and stale-async session guards.
 */

import { isbn10Check, isbn13Check, stripISBNSeparators } from './offline.mjs';

export const THRIFTBOOKS_BUYBACK_URL = 'https://www.thriftbooks.com/buyback/';

const ISBN13_RE = /^\d{13}$/;
const ISBN10_RE = /^\d{9}[\dX]$/;

const EAN13_L = [
  '0001101', '0011001', '0010011', '0111101', '0100011',
  '0110001', '0101111', '0111011', '0110111', '0001011'
];

const EAN13_G = [
  '0100111', '0110011', '0011011', '0100001', '0011101',
  '0111001', '0000101', '0010001', '0001001', '0010111'
];

const EAN13_R = [
  '1110010', '1100110', '1101100', '1000010', '1011100',
  '1001110', '1010000', '1000100', '1001000', '1110100'
];

const EAN13_PARITY = [
  'LLLLLL', 'LLGLGG', 'LLGGLG', 'LLGGGL', 'LGLLGG',
  'LGGLLG', 'LGGGLL', 'LGLGLG', 'LGLGGL', 'LGGLGL'
];

export const EAN13_QUIET_LEFT = 11;
export const EAN13_QUIET_RIGHT = 11;
export const EAN13_DATA_MODULES = 95;
export const EAN13_TOTAL_WIDTH = EAN13_QUIET_LEFT + EAN13_DATA_MODULES + EAN13_QUIET_RIGHT;
export const EAN13_BAR_HEIGHT = 50;
export const EAN13_GUARD_HEIGHT = 56;
export const EAN13_TOTAL_HEIGHT = 68;

/**
 * Strips ASCII/Unicode whitespace and hyphens/dashes and uppercases check digit X.
 * Returns the raw ISBN-10 or ISBN-13 string, or '' when absent or not ISBN-shaped.
 */
export function normalizeBuyBackISBN(raw) {
  const clean = stripISBNSeparators(raw);
  if (ISBN13_RE.test(clean) || ISBN10_RE.test(clean)) return clean;
  return '';
}

export function isValidISBN13(raw) {
  const clean = normalizeBuyBackISBN(raw);
  return ISBN13_RE.test(clean) && isbn13Check(clean.slice(0, 12)) === clean[12];
}

export function isValidISBN10(raw) {
  const clean = normalizeBuyBackISBN(raw);
  return ISBN10_RE.test(clean) && isbn10Check(clean.slice(0, 9)) === clean[9];
}

/**
 * Returns a checksum-valid 13-digit ISBN suitable for EAN-13 barcode encoding.
 * Valid ISBN-10 values are converted with the 978 prefix and recomputed check digit.
 * Returns null for missing, non-ISBN, or checksum-invalid inputs.
 */
export function toBarcodeISBN13(raw) {
  const clean = normalizeBuyBackISBN(raw);
  if (ISBN13_RE.test(clean)) {
    return isbn13Check(clean.slice(0, 12)) === clean[12] ? clean : null;
  }
  if (ISBN10_RE.test(clean)) {
    if (isbn10Check(clean.slice(0, 9)) !== clean[9]) return null;
    const twelve = `978${clean.slice(0, 9)}`;
    return twelve + isbn13Check(twelve);
  }
  return null;
}

/**
 * Selects the preferred BuyBack ISBN for a single edition (ISBN-13 over ISBN-10).
 */
export function pickEditionISBN(edition) {
  if (!edition || typeof edition !== 'object') return '';
  return normalizeBuyBackISBN(edition.isbn13) || normalizeBuyBackISBN(edition.isbn10);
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

function isGuardModule(i) {
  return i < 3 || (i >= 45 && i < 50) || i >= 92;
}

/**
 * Encodes a valid ISBN-13 (or valid ISBN-10 converted with 978 prefix) into a
 * local GS1 EAN-13 module geometry with generous bright quiet zones.
 * Merges adjacent dark modules of the same bar height to avoid subpixel seams.
 */
export function encodeEAN13(raw) {
  const cleanInput = normalizeBuyBackISBN(raw);
  const isbn13 = toBarcodeISBN13(cleanInput);
  if (!isbn13) return null;

  const convertedFromISBN10 = ISBN10_RE.test(cleanInput);
  const parity = EAN13_PARITY[Number(isbn13[0])];

  let bits = '101';
  for (let i = 0; i < 6; i++) {
    const digit = Number(isbn13[i + 1]);
    bits += parity[i] === 'L' ? EAN13_L[digit] : EAN13_G[digit];
  }
  bits += '01010';
  for (let i = 0; i < 6; i++) {
    const digit = Number(isbn13[i + 7]);
    bits += EAN13_R[digit];
  }
  bits += '101';

  const bars = [];
  let i = 0;
  while (i < bits.length) {
    if (bits[i] !== '1') {
      i += 1;
      continue;
    }
    const guard = isGuardModule(i);
    let end = i + 1;
    while (end < bits.length && bits[end] === '1' && isGuardModule(end) === guard) {
      end += 1;
    }
    bars.push({
      x: EAN13_QUIET_LEFT + i,
      width: end - i,
      guard
    });
    i = end;
  }

  return {
    isbn13,
    convertedFromISBN10,
    bits,
    bars,
    quietLeft: EAN13_QUIET_LEFT,
    quietRight: EAN13_QUIET_RIGHT,
    width: EAN13_TOTAL_WIDTH,
    height: EAN13_TOTAL_HEIGHT,
    barHeight: EAN13_BAR_HEIGHT,
    guardHeight: EAN13_GUARD_HEIGHT,
    digits: {
      lead: isbn13[0],
      left: isbn13.slice(1, 7),
      right: isbn13.slice(7, 13)
    }
  };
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

/**
 * Filters a complete shelf snapshot into BuyBack stepper items while explicitly
 * counting books skipped for lacking an ISBN.
 */
export function buildBuyBackQueue(works) {
  const list = Array.isArray(works) ? works : [];
  const items = [];
  let skippedCount = 0;

  for (const work of list) {
    const isbn = pickPreferredISBN(work);
    if (!isbn) {
      skippedCount += 1;
      continue;
    }
    items.push({
      work,
      isbn,
      barcode: encodeEAN13(isbn)
    });
  }

  return {
    items,
    skippedCount,
    matchedCount: list.length
  };
}

/** Honest step boundary metadata for the BuyBack stepper. */
export function stepBounds(index, total) {
  const safeTotal = Math.max(0, Math.floor(Number(total) || 0));
  if (safeTotal === 0) {
    return {
      index: 0,
      canPrev: false,
      canNext: false,
      isFirst: true,
      isLast: true,
      progressLabel: '0 / 0'
    };
  }
  const clamped = Math.min(safeTotal - 1, Math.max(0, Math.floor(Number(index) || 0)));
  return {
    index: clamped,
    canPrev: clamped > 0,
    canNext: clamped < safeTotal - 1,
    isFirst: clamped === 0,
    isLast: clamped === safeTotal - 1,
    progressLabel: `${clamped + 1} / ${safeTotal}`
  };
}

/**
 * Monotonic session & copy generation guard so late page loads or clipboard
 * completions cannot corrupt a reopened or navigated stepper.
 */
export function createStepperGuard() {
  let sessionId = 0;
  let copyId = 0;

  return {
    beginSession() {
      const id = ++sessionId;
      copyId += 1;
      return {
        sessionId: id,
        isCurrent: () => id === sessionId
      };
    },
    closeSession() {
      sessionId += 1;
      copyId += 1;
    },
    beginCopy() {
      const sId = sessionId;
      const cId = ++copyId;
      return {
        sessionId: sId,
        copyId: cId,
        isCurrent: () => sId === sessionId && cId === copyId
      };
    },
    invalidateCopy() {
      copyId += 1;
    }
  };
}

/**
 * Shared BuyBackStepper copy (and optional advance) transition.
 * Calls `copy(isbn)` synchronously before awaiting so browser clipboard gestures stay intact.
 * Returns null when out of bounds or superseded by navigation/session close/reopen.
 */
export async function executeCopyStep({
  isbn,
  index,
  total,
  advance = false,
  guard,
  copy = copyISBN
}) {
  const bounds = stepBounds(index, total);
  if (total <= 0 || (advance && !bounds.canNext)) return null;

  const token = guard.beginCopy();
  const res = await copy(isbn);
  if (!token.isCurrent()) return null;

  if (!res.ok) {
    return {
      ok: false,
      error: res.error,
      nextIndex: bounds.index,
      advanced: false
    };
  }
  const advanced = Boolean(advance && bounds.canNext);
  return {
    ok: true,
    value: res.value,
    nextIndex: advanced ? bounds.index + 1 : bounds.index,
    advanced
  };
}

/** Build a caller-scoped snapshot for owned physical copies. */
export function buyBackScopeSnapshot({ unread = false, tag = '' } = {}) {
  return snapshotShelfFilters({
    ownership: 'owned',
    reading_state: unread ? 'unread' : 'all',
    format: 'physical',
    tag
  });
}
