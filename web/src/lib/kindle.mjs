/**
 * Shared pure helpers for Kindle ebook copies, ASIN validation, local lookup
 * input parsing (ISBN, ASIN, Amazon/Kindle URLs, share snippets, short links),
 * display labels, and server-provided Open in Kindle links.
 */
import { safeExternalUrl } from './format.mjs';

const KINDLE_ASIN_RE = /^B[0-9A-Z]{9}$/;
const AMAZON_HOST_RE = /^(?:[a-z0-9-]+\.)*amazon\.(?:[a-z]{2,3}|co\.[a-z]{2}|com\.[a-z]{2})$/;
const AMAZON_SHORT_HOST_RE = /^(?:a\.co|amzn\.com|amzn\.to|amzn\.eu|amzn\.asia|amzn\.in|z\.cn)$/;
const FULL_URL_RE = /(?:https?:\/\/|kindle:\/\/)[^\s<>]+/gi;
const BARE_AMAZON_URL_RE = /(?:^|[\s(])((?:(?:[a-z0-9-]+\.)*amazon\.(?:[a-z]{2,3}|co\.[a-z]{2}|com\.[a-z]{2})|(?:a\.co|amzn\.com|amzn\.to|amzn\.eu|amzn\.asia|amzn\.in|z\.cn))\/[^\s<>]*)/gi;
const AMAZON_PATH_CODE_RE = /\/(?:dp|gp\/product\/glance|gp\/product|gp\/aw\/d|exec\/obidos\/ASIN|o\/ASIN|product)\/([0-9A-Za-z]{10})(?:\/|$)/i;
const IGNORED_SLUG_SEGMENTS = new Set(['b', 'd', 's', 'gp', 'en', 'product', 'kindle', 'exec', 'obidos', 'aw', 'stores', 'dp']);
const TRAILING_FORMAT_RE = /(?:[-_\s]+(?:ebook|kindle[-_\s]+edition|kindle|hardcover|paperback|audiobook|mass[-_\s]+market[-_\s]+paperback))+$/i;

const LEADING_BOILERPLATE_RE = /^(?:(?:i think you(?:(?:'|’)ll| might| may| will) (?:really )?(?:enjoy|like) this book|i just (?:started|finished) reading|i(?:'|’)m (?:currently )?reading|currently reading|check out (?:this book|this title)(?: on (?:amazon|kindle))?|take a look at this book(?: on (?:amazon|kindle))?|found this on (?:amazon|kindle)|read (?:a free sample|this book|it)(?: now| here| on kindle| for free)?|start reading (?:this book|it)(?: for free)?|get (?:this book|your copy)|shared from kindle)[:\s\-–—]*)+/i;
const TRAILING_BOILERPLATE_RE = /(?:[\s.,;:\-–—]*(?:check it out(?: on (?:amazon|kindle))?|start reading(?: (?:this book|it))?(?: for free)?|read (?:a free sample|it for free|more on kindle|on kindle)|view on amazon|available on (?:amazon|kindle)|get it on (?:amazon|kindle)|get (?:this book|a sample)(?: here| now)?|read a sample|on kindle|via kindle|from kindle|sent from my kindle|shared from kindle)[\s.:!?\-–—]*)+$/i;

export const SHORT_LINK_NOTICE =
  'Short links (like a.co) are not expanded, and Amazon or Kindle pages are never fetched. Enter the book title, a full product link with an ASIN, or the ASIN instead.';

export function isbn10Check(nine) {
  let sum = 0;
  for (let i = 0; i < 9; i++) sum += (10 - i) * Number(nine[i]);
  const c = (11 - (sum % 11)) % 11;
  return c === 10 ? 'X' : String(c);
}

export function isbn13Check(twelve) {
  let sum = 0;
  for (let i = 0; i < 12; i++) sum += Number(twelve[i]) * (i % 2 === 0 ? 1 : 3);
  return String((10 - (sum % 10)) % 10);
}

/** Strips ASCII/Unicode whitespace and hyphens/dashes and uppercases check digit x. */
export function stripISBNSeparators(input) {
  return String(input ?? '').replace(/[\s\-\u2010-\u2015\u2212]/g, '').toUpperCase();
}

/**
 * Normalizes ISBN input (hyphens, spaces, lowercase x). Returns every
 * equivalent form for a valid ISBN-10/13, the raw cleaned digits for a
 * checksum-invalid 10/13-character code, or null when it is not ISBN-shaped.
 */
export function isbnForms(input) {
  const clean = stripISBNSeparators(input);
  if (/^\d{9}[\dX]$/.test(clean)) {
    if (isbn10Check(clean) !== clean[9]) return [clean];
    const twelve = `978${clean.slice(0, 9)}`;
    return [clean, twelve + isbn13Check(twelve)];
  }
  if (/^\d{13}$/.test(clean)) {
    if (isbn13Check(clean) !== clean[12]) return [clean];
    if (!clean.startsWith('978')) return [clean];
    const nine = clean.slice(3, 12);
    return [clean, nine + isbn10Check(nine)];
  }
  return null;
}

function validISBN(input) {
  const clean = stripISBNSeparators(input);
  if (/^\d{9}[\dX]$/.test(clean) && isbn10Check(clean) === clean[9]) return clean;
  if (/^\d{13}$/.test(clean) && isbn13Check(clean) === clean[12]) return clean;
  return '';
}

function cleanURLToken(token) {
  return String(token ?? '').replace(/[.,;:!?)\]}>'"]+$/, '');
}

function parseCandidateURL(token, bare = false) {
  const cleaned = cleanURLToken(token);
  if (!cleaned) return null;
  try {
    return new URL(bare ? `https://${cleaned}` : cleaned);
  } catch {
    return null;
  }
}

function hostKey(url) {
  return url.hostname.toLowerCase().replace(/\.$/, '');
}

function cleanAmazonSlug(pathname, matchIndex) {
  const segments = pathname.slice(0, matchIndex).split('/').filter(Boolean);
  if (!segments.length) return '';
  let seg = segments[segments.length - 1];
  try {
    seg = decodeURIComponent(seg);
  } catch {
    // keep raw segment if percent-encoding is malformed
  }
  const lower = seg.toLowerCase();
  if (!seg || IGNORED_SLUG_SEGMENTS.has(lower) || lower.startsWith('ref=')) return '';
  const stripped = seg.replace(TRAILING_FORMAT_RE, '').replace(/[-_]+/g, ' ').replace(/\s+/g, ' ').trim();
  return /[\p{L}\p{N}]/u.test(stripped) ? stripped : '';
}

function queryParamCaseInsensitive(url, target) {
  for (const [k, v] of url.searchParams.entries()) {
    if (k.toLowerCase() === target) return v;
  }
  return '';
}

function inspectAmazonOrKindleURL(url) {
  const host = hostKey(url);
  if (url.protocol === 'kindle:') {
    const rawAsin = queryParamCaseInsensitive(url, 'asin');
    return {
      recognized: true,
      short: false,
      asin: isValidKindleASIN(rawAsin) ? normalizeKindleASIN(rawAsin) : '',
      isbn: '',
      slug: ''
    };
  }
  if (AMAZON_SHORT_HOST_RE.test(host)) {
    return { recognized: true, short: true, asin: '', isbn: '', slug: '' };
  }
  if (!AMAZON_HOST_RE.test(host)) {
    return { recognized: false, short: false, asin: '', isbn: '', slug: '' };
  }

  let asin = '';
  let isbn = '';
  let slug = '';
  const pathMatch = url.pathname.match(AMAZON_PATH_CODE_RE);
  if (pathMatch) {
    const code = pathMatch[1];
    if (isValidKindleASIN(code)) asin = normalizeKindleASIN(code);
    else isbn = validISBN(code);
    slug = cleanAmazonSlug(url.pathname, pathMatch.index ?? 0);
  }
  if (!asin && !isbn) {
    const qAsin = queryParamCaseInsensitive(url, 'asin');
    if (isValidKindleASIN(qAsin)) asin = normalizeKindleASIN(qAsin);
    else isbn = validISBN(qAsin);
  }
  return { recognized: true, short: false, asin, isbn, slug };
}

function extractRecognizedURLs(raw) {
  const found = [];
  const stripURL = (match, token, bare) => {
    const url = parseCandidateURL(token, bare);
    if (!url) return match;
    const info = inspectAmazonOrKindleURL(url);
    if (!info.recognized) return match;
    found.push(info);
    return ' ';
  };
  let rest = raw.replace(FULL_URL_RE, (m) => stripURL(m, m, false));
  rest = rest.replace(BARE_AMAZON_URL_RE, (m, token) => stripURL(m, token, true));
  return { found, rest };
}

function stripPairedQuotes(text) {
  const pairs = [['"', '"'], ['“', '”'], ["'", "'"], ['‘', '’']];
  let s = text;
  for (const [open, close] of pairs) {
    if (s.startsWith(open) && s.endsWith(close) && s.length > 2) {
      s = s.slice(1, -1).trim();
    } else if (s.startsWith(open) && s.includes(close)) {
      const idx = s.indexOf(close, 1);
      if (idx > 1) s = `${s.slice(1, idx)} ${s.slice(idx + 1)}`.replace(/\s+/g, ' ').trim();
    }
  }
  return s;
}

function cleanShareText(raw) {
  let s = String(raw ?? '').replace(/\s+/g, ' ').trim();
  s = s.replace(LEADING_BOILERPLATE_RE, '').trim();
  s = s.replace(TRAILING_BOILERPLATE_RE, '').trim();
  s = s.replace(/^[\s:;,.\-–—]+|[\s:;,.\-–—]+$/g, '').trim();
  s = stripPairedQuotes(s);
  s = s.replace(/\s+/g, ' ').replace(/^[\s:;,.\-–—]+|[\s:;,.\-–—]+$/g, '').trim();
  return /[\p{L}\p{N}]/u.test(s) ? s : '';
}

/**
 * Local-only parser for Scan & Check / lookup input. Recognizes ISBN-10/13,
 * bare Kindle ASINs, Amazon product URLs, Kindle Cloud Reader / kindle:// links,
 * multi-line Kindle share snippets, and bare a.co / Amazon short links without
 * issuing any network requests.
 *
 * Returns { raw, kind, isbn, asin, text, notice } where kind is one of:
 *   'isbn' | 'asin' | 'kindle_link' | 'kindle_share' | 'short_link' | 'text'
 */
export function parseLookupInput(raw) {
  const trimmed = String(raw ?? '').trim();
  const base = { raw: trimmed, kind: 'text', isbn: '', asin: '', text: '', notice: '' };
  if (!trimmed) return base;

  const bareISBN = validISBN(trimmed);
  if (bareISBN) return { ...base, kind: 'isbn', isbn: bareISBN };
  if (isValidKindleASIN(trimmed)) return { ...base, kind: 'asin', asin: normalizeKindleASIN(trimmed) };

  const { found, rest } = extractRecognizedURLs(trimmed);
  if (!found.length) return { ...base, text: trimmed };

  const asin = found.find((f) => f.asin)?.asin ?? '';
  const isbn = found.find((f) => f.isbn)?.isbn ?? '';
  const slug = found.find((f) => f.slug)?.slug ?? '';
  const text = cleanShareText(rest) || slug;

  if (isbn) return { ...base, kind: 'isbn', isbn, text };
  if (asin) return { ...base, kind: 'kindle_link', asin, text };
  if (text) return { ...base, kind: 'kindle_share', text };
  return { ...base, kind: 'short_link', notice: SHORT_LINK_NOTICE };
}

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
