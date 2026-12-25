import { isbn10Check, isbn13Check, stripISBNSeparators } from './offline.mjs';

const ISBN13_RE = /^\d{13}$/;
const ISBN10_RE = /^\d{9}[\dX]$/;

/**
 * Strips ASCII/Unicode whitespace and hyphens/dashes and uppercases check digit X.
 * Returns the raw ISBN-10 or ISBN-13 string, or '' when absent or not ISBN-shaped.
 */
export function normalizeISBN(raw) {
  const clean = stripISBNSeparators(raw);
  if (ISBN13_RE.test(clean) || ISBN10_RE.test(clean)) return clean;
  return '';
}

/**
 * Selects the preferred ISBN for a work summary or detail record.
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
    const c13 = normalizeISBN(ed.isbn13);
    if (ISBN13_RE.test(c13)) {
      if (isbn13Check(c13.slice(0, 12)) === c13[12]) return c13;
      if (!fallback13) fallback13 = c13;
    }
    const c10 = normalizeISBN(ed.isbn10);
    if (ISBN10_RE.test(c10)) {
      if (!valid10 && isbn10Check(c10.slice(0, 9)) === c10[9]) valid10 = c10;
      if (!fallback10) fallback10 = c10;
    }
  }

  if (fallback13) return fallback13;
  const primary = normalizeISBN(work.primary_isbn);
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
  const value = normalizeISBN(raw);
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

export function validateSearchLink(link) {
  const errors = { label: '', url_template: '' };
  if (!link.label.trim()) errors.label = 'Enter a label.';
  const template = link.url_template.trim();
  try {
    if (!/^https?:\/\/[^\/?#\s]+/i.test(template) || /%(?![0-9a-f]{2})/i.test(template)) throw new Error();
    const url = new URL(template.replace(/\{(?:query|title|author|isbn)\}/g, 'value'));
    if (!/^https?:$/.test(url.protocol) || !url.hostname) throw new Error();
  } catch {
    errors.url_template = 'Enter an absolute HTTP or HTTPS URL.';
  }
  return errors;
}

export function expandSearchLinks(links, { title = '', author = '', isbn = '', query = '', owned = false } = {}) {
  const cleanTitle = String(title ?? '').trim();
  const cleanAuthor = String(author ?? '').trim();
  const cleanISBN = String(isbn ?? '').trim();
  const values = {
    title: cleanTitle,
    author: cleanAuthor,
    isbn: cleanISBN,
    query: cleanTitle ? [cleanTitle, cleanAuthor].filter(Boolean).join(' ') : String(query ?? '').trim()
  };
  return links.flatMap((link) => {
    const placeholders = [...link.url_template.matchAll(/\{(query|title|author|isbn)\}/g)].map((match) => match[1]);
    if (link.owned_only && !owned) return [];
    if (link.copy_isbn && !normalizeISBN(cleanISBN)) return [];
    if (!cleanISBN && placeholders.length && placeholders.every((name) => name === 'isbn')) return [];
    if (!cleanTitle && placeholders.includes('title')) return [];
    if (validateSearchLink(link).url_template) return [];
    return [{ label: link.label, copyIsbn: Boolean(link.copy_isbn), isbn: normalizeISBN(cleanISBN), url: link.url_template.replace(/\{(query|title|author|isbn)\}/g, (_, name) => encodeURIComponent(values[name])) }];
  });
}

export function scanSearchLinkInput(result) {
  if (!result) return { title: '', author: '', isbn: '', query: '' };
  const query = String(result.query ?? '').trim();
  if (result.work) {
    return {
      title: String(result.work.title ?? '').trim(),
      author: String(result.work.authors?.[0]?.name ?? '').trim(),
      isbn: String(result.work.primary_isbn ?? '').trim(),
      query
    };
  }
  if (result.candidate) {
    return {
      title: String(result.candidate.title ?? '').trim(),
      author: String(result.candidate.authors?.[0] ?? '').trim(),
      isbn: String(result.candidate.isbn13 ?? result.candidate.isbn10 ?? '').trim(),
      query
    };
  }
  return { title: '', author: '', isbn: '', query };
}

export function showScanSearchLinks({ cachedOnly, view, result }) {
  return Boolean(!cachedOnly && view === 'result' && result && !result.work?.owned && (result.work || result.candidate));
}
