/**
 * Pure state transitions, format defaulting, request planning, and metadata
 * formatting for the camera-first Scan & Check workflow.
 */
import { buildCreateWorkPayload, computeWorkVerdict, isPhysicalFormat } from './book_workflows.mjs';
import { classifyOwnedFormats, formatISBN, formatOwnedFormats, formatRating, isDigitalOnlyOwned, ownedFormatsLabel, statusLabel } from './format.mjs';
import { SHORT_LINK_NOTICE, copyFormatLabel, isKindleCopy, isKindleProvider, isValidKindleASIN, kindleLinkUrl, normalizeKindleASIN, parseLookupInput } from './kindle.mjs';

export const DEFAULT_LOCK_COOLDOWN_MS = 2000;

export function createScanState() {
  return {
    camera: 'idle',
    streamActive: false,
    paused: false,
    lockedCode: '',
    cooldownCode: '',
    cooldownUntil: 0
  };
}

export function setCameraStatus(state, status) {
  const base = state ?? createScanState();
  if (status === 'active') {
    return { ...base, camera: 'active' };
  }
  return {
    ...base,
    camera: status,
    streamActive: false,
    paused: false,
    lockedCode: '',
    cooldownCode: '',
    cooldownUntil: 0
  };
}

export function markStreamStarted(state) {
  return {
    ...(state ?? createScanState()),
    camera: 'active',
    streamActive: true,
    paused: false,
    lockedCode: '',
    cooldownCode: '',
    cooldownUntil: 0
  };
}

export function canDetect(state) {
  return Boolean(state && state.streamActive && !state.paused);
}

/**
 * Determines whether the BarcodeDetector frame loop should schedule another tick.
 * Rejected locks (for example, the same barcode during cooldown) keep scheduling.
 */
export function shouldContinueDetectLoop({ destroyed = false, tokenMatches = false, detectEnabled = false, lockAccepted = false } = {}) {
  return Boolean(!destroyed && tokenMatches && detectEnabled && !lockAccepted);
}

/**
 * Attempts to lock a scanned barcode value.
 * Deduplicates the most recently dismissed barcode for cooldownMs so holding the
 * same book in front of the lens does not immediately reopen the sheet, while
 * allowing a different barcode to lock right away.
 */
export function tryLockBarcode(state, rawValue, now = Date.now()) {
  const current = state ?? createScanState();
  const code = String(rawValue ?? '').trim();
  if (!code || !canDetect(current)) {
    return { accepted: false, code: '', state: current };
  }
  if (current.cooldownCode && code === current.cooldownCode && now < current.cooldownUntil) {
    return { accepted: false, code: '', state: current };
  }
  return {
    accepted: true,
    code,
    state: {
      ...current,
      paused: true,
      lockedCode: code,
      cooldownCode: '',
      cooldownUntil: 0
    }
  };
}

export function pauseDetection(state) {
  const current = state ?? createScanState();
  if (!current.streamActive) return current;
  return { ...current, paused: true };
}

export function resumeDetection(state, now = Date.now(), cooldownMs = DEFAULT_LOCK_COOLDOWN_MS) {
  const current = state ?? createScanState();
  if (!current.streamActive) return current;
  const hasCooldown = Boolean(current.lockedCode && cooldownMs > 0);
  return {
    ...current,
    paused: false,
    lockedCode: '',
    cooldownCode: hasCooldown ? current.lockedCode : '',
    cooldownUntil: hasCooldown ? now + cooldownMs : 0
  };
}

export function stopStreamState(state) {
  const current = state ?? createScanState();
  const preserved = current.camera === 'denied' || current.camera === 'no-camera' ? current.camera : 'idle';
  return {
    ...createScanState(),
    camera: preserved
  };
}

export function classifyCameraError(err) {
  const name = err && typeof err === 'object' ? String(err.name ?? '') : '';
  if (name === 'NotAllowedError' || name === 'PermissionDeniedError') {
    return {
      status: 'denied',
      message: 'Camera access is blocked. Allow camera access in your browser settings and try again, or enter an ISBN or title below.'
    };
  }
  if (name === 'NotFoundError' || name === 'DevicesNotFoundError' || name === 'OverconstrainedError') {
    return {
      status: 'no-camera',
      message: 'No camera was found on this device. Enter an ISBN or title below.'
    };
  }
  const detail = err instanceof Error && err.message ? err.message : '';
  return {
    status: 'error',
    message: detail || 'Could not start the camera. Enter an ISBN or title below.'
  };
}

export function normalizeISBN(raw) {
  return String(raw ?? '').replace(/[^0-9Xx]/g, '').toUpperCase();
}

export function isISBNLike(raw) {
  const clean = normalizeISBN(raw);
  return /^(?:\d{9}[\dX]|\d{13})$/.test(clean);
}

function physicalFormatOrNull(raw) {
  const f = String(raw ?? '').trim().toLowerCase();
  return f === 'hardcover' || f === 'paperback' ? f : null;
}

export function normalizeCopyFormat(raw) {
  const f = String(raw ?? '').trim().toLowerCase();
  if (f === 'hardcover') return 'hardcover';
  if (f === 'kindle') return 'kindle';
  return 'paperback';
}

export function hasKindleCopy(work) {
  if (!work || typeof work !== 'object') return false;
  if (Array.isArray(work.copies) && work.copies.some((c) => isKindleCopy(c))) return true;
  return Boolean(kindleLinkUrl(work));
}

function ownedFormatList(work) {
  if (Array.isArray(work?.owned_formats)) return work.owned_formats;
  if (Array.isArray(work?.copies)) {
    return work.copies.map((c) => c?.format).filter((f) => typeof f === 'string' && f !== '');
  }
  return [];
}

/**
 * Copy formats offered by Scan & Check quick-add for a CheckResult.
 * Prevents duplicate-copy traps:
 * - Unowned / tracked / family-only / new -> paperback, hardcover, kindle
 * - Print-owned without Kindle -> kindle only
 * - Print + Kindle owned -> none
 * - Digital-only with Kindle -> paperback, hardcover
 * - Digital-only without Kindle (audio / non-Kindle ebook) -> paperback, hardcover, kindle
 * - Owned with unknown formats and no Kindle copy -> none
 */
export function availableCopyFormats(result) {
  if (!result) return [];
  const w = result.work;
  if (!w || !w.owned) return ['paperback', 'hardcover', 'kindle'];

  const { physical, audio, ebook, other } = classifyOwnedFormats(ownedFormatList(w));
  const kindle = hasKindleCopy(w);

  if (physical) return kindle ? [] : ['kindle'];
  if (other) return [];
  if (!audio && !ebook && !kindle) return [];
  return kindle ? ['paperback', 'hardcover'] : ['paperback', 'hardcover', 'kindle'];
}

export function isKindleLookup(result, pendingAsin = '') {
  if (isValidKindleASIN(pendingAsin)) return true;
  if (!result) return false;
  if (result.input_kind === 'asin' || result.input_kind === 'kindle_link' || result.input_kind === 'kindle_share') {
    return true;
  }
  if (isValidKindleASIN(result.asin)) return true;
  const parsed = parseLookupInput(result.query);
  return parsed.kind === 'asin' || parsed.kind === 'kindle_link' || parsed.kind === 'kindle_share';
}

/**
 * Resolves the Kindle ASIN to attach when saving a Kindle copy (never print).
 * Precedence: explicitly retained pendingAsin -> server-extracted result.asin
 * -> selected candidate.asin -> ASIN parsed from result.query.
 */
export function resolveKindleAsin(result, pendingAsin = '') {
  for (const raw of [pendingAsin, result?.asin, result?.candidate?.asin, parseLookupInput(result?.query).asin]) {
    const clean = normalizeKindleASIN(raw);
    if (isValidKindleASIN(clean)) return clean;
  }
  return '';
}

/**
 * True when a CheckResult represents an unmatched bare ASIN or Kindle link
 * lookup with no library or catalog candidates yet.
 */
export function isBareAsinMiss(result, pendingAsin = '') {
  if (!result || result.work || result.candidate) return false;
  if (Array.isArray(result.candidates) && result.candidates.length > 0) return false;
  if (Array.isArray(result.matches) && result.matches.length > 0) return false;
  const parsed = parseLookupInput(result.query);
  const asin = normalizeKindleASIN(pendingAsin || result.asin || parsed.asin);
  if (!isValidKindleASIN(asin)) return false;
  const kind = result.input_kind || parsed.kind;
  return kind === 'asin' || kind === 'kindle_link';
}

/**
 * Local-only parsing and prefill instructions for AddBookModal's single lookup
 * input (ISBN, ASIN, Amazon/Kindle link, share snippet, or bare short link).
 */
export function planAddBookLookup(raw) {
  const parsed = parseLookupInput(raw);
  if (parsed.kind === 'short_link') {
    return { action: 'short_link', query: parsed.raw, isbn: '', asin: '', kindle: false, notice: parsed.notice || SHORT_LINK_NOTICE };
  }
  if (parsed.kind === 'asin' || parsed.kind === 'kindle_link' || parsed.kind === 'kindle_share') {
    return { action: 'lookup', query: parsed.raw, isbn: '', asin: parsed.asin, kindle: true, notice: '' };
  }
  if (parsed.kind === 'isbn') {
    return { action: 'lookup', query: parsed.isbn || parsed.raw, isbn: parsed.isbn, asin: '', kindle: false, notice: '' };
  }
  return { action: 'lookup', query: parsed.raw, isbn: '', asin: '', kindle: false, notice: '' };
}

export function matchingEdition(result) {
  const editions = result?.work?.editions;
  if (!Array.isArray(editions) || editions.length === 0) return null;

  const queryISBN = isISBNLike(result?.query) ? normalizeISBN(result.query) : '';
  if (queryISBN) {
    const byQuery = editions.find(
      (ed) => normalizeISBN(ed.isbn13) === queryISBN || normalizeISBN(ed.isbn10) === queryISBN
    );
    if (byQuery) return byQuery;
  }

  const primaryISBN = normalizeISBN(result?.work?.primary_isbn);
  if (primaryISBN) {
    const byPrimary = editions.find(
      (ed) => normalizeISBN(ed.isbn13) === primaryISBN || normalizeISBN(ed.isbn10) === primaryISBN
    );
    if (byPrimary) return byPrimary;
  }

  return editions[0];
}

/**
 * Defaults the copy format selector among allowed formats: Kindle for
 * ASIN/Amazon/Kindle link/share lookups or retained pendingAsin; otherwise the
 * candidate or matching edition paperback/hardcover format, else paperback.
 */
export function defaultCopyFormat(result, pendingAsin = '') {
  const allowed = result ? availableCopyFormats(result) : ['paperback', 'hardcover', 'kindle'];
  if (allowed.length === 1) return allowed[0];
  if (allowed.includes('kindle') && isKindleLookup(result, pendingAsin)) return 'kindle';

  const fromCandidate = physicalFormatOrNull(result?.candidate?.format);
  if (fromCandidate && allowed.includes(fromCandidate)) return fromCandidate;
  const fromEdition = physicalFormatOrNull(matchingEdition(result)?.format);
  if (fromEdition && allowed.includes(fromEdition)) return fromEdition;
  if (allowed.includes('paperback')) return 'paperback';
  return allowed[0] ?? 'paperback';
}

function candidateOrQueryISBN(result) {
  const c = result?.candidate;
  if (c?.isbn13) return String(c.isbn13).trim();
  if (c?.isbn10) return String(c.isbn10).trim();
  if (isISBNLike(result?.query)) return normalizeISBN(result.query);
  return parseLookupInput(result?.query).isbn;
}

/**
 * True when the sheet offers at least one quick-add copy format.
 */
export function canAddToLibraryForResult(result, { cachedOnly = false } = {}) {
  if (cachedOnly || !result) return false;
  return availableCopyFormats(result).length > 0;
}

/**
 * True when the sheet should offer adding the book to the caller's TBR: any
 * online result whose caller status is not already TBR, owned or not.
 */
export function canAddToTBRForResult(result, { cachedOnly = false } = {}) {
  return Boolean(!cachedOnly && result && result.work?.user_status !== 'tbr');
}

/**
 * Formats Bookstore Check household_activity entries for the separate family
 * ownership alert (owner name, owned formats, and compact read/unread status).
 */
export function buildFamilyOwnershipItems(activity) {
  if (!Array.isArray(activity)) return [];
  return activity
    .filter((m) => m && typeof m === 'object' && String(m.display_name ?? '').trim() !== '')
    .map((m) => ({
      userId: String(m.user_id ?? ''),
      name: String(m.display_name).trim(),
      formats: formatOwnedFormats(m.owned_formats),
      status: m.status === 'read' ? 'Read' : 'Unread'
    }));
}

function hasCallerPersonalState(w) {
  const status = w.user_status ?? w.user_book?.status ?? 'none';
  if (status && status !== 'none') return true;
  const rating = w.user_rating ?? w.user_book?.rating;
  if (rating !== undefined && rating !== null && Number(rating) > 0) return true;
  if (String(w.user_book?.reflection ?? '').trim()) return true;
  if (w.user_book?.tags?.length || w.user_book?.impression) return true;
  return Boolean(Number(w.read_count ?? 0) > 0 || w.read_runs?.length || w.up_next_position);
}

/**
 * True only when the matched work belongs to the caller's own library so
 * GET /api/v1/works/{id} can load it without returning 404.
 */
export function canOpenRecordForResult(result, { cachedOnly = false } = {}) {
  if (cachedOnly || !result?.work) return false;
  const w = result.work;
  if (w.owned || Number(w.owned_copies ?? 0) > 0 || w.copies?.length) return true;
  return hasCallerPersonalState(w);
}

/**
 * Resolves a re-checked match against either the top-level work or a returned
 * candidate (including family-only matches that GET /works/{id} cannot load).
 */
export function resolveSelectedCheckMatch(checked, matchId, existingMatches) {
  if (!checked || !matchId) return null;
  if (checked.work?.id === matchId) {
    return { ...checked, matches: existingMatches ?? checked.matches };
  }
  if (Array.isArray(checked.candidates)) {
    const idx = checked.candidates.findIndex((entry) => entry?.work?.id === matchId);
    if (idx >= 0) {
      return {
        ...selectCheckCandidate(checked, idx),
        matches: existingMatches ?? checked.matches
      };
    }
  }
  return null;
}

/**
 * Selects one upstream CheckCandidate without carrying over stale verdict,
 * work, household_activity, series_context, or content-warning fields from the previous choice.
 */
export function selectCheckCandidate(result, index) {
  if (!result || !Array.isArray(result.candidates)) return result;
  const idx = Number(index);
  if (!Number.isInteger(idx) || idx < 0 || idx >= result.candidates.length) return result;
  const entry = result.candidates[idx];
  if (!entry || !entry.candidate) return result;
  const next = {
    query: result.query,
    matched_by: entry.matched_by,
    verdict: entry.verdict,
    headline: entry.headline,
    work: entry.work,
    household_activity: entry.household_activity,
    series_context: entry.series_context,
    content_warnings: entry.content_warnings,
    content_warning_status: entry.content_warning_status,
    candidate: entry.candidate,
    candidates: result.candidates,
    lookup_error: result.lookup_error
  };
  if (result.asin !== undefined) next.asin = result.asin;
  if (result.input_kind !== undefined) next.input_kind = result.input_kind;
  if (result.input_notice !== undefined) next.input_notice = result.input_notice;
  return next;
}

/**
 * Key for resetting per-result form controls when the selected book changes,
 * including switches between candidates that share no ISBN.
 */
export function resultSelectionKey(result, candidateIndex = 0) {
  if (!result) return '';
  const hasCandidates = Array.isArray(result.candidates) && result.candidates.length > 0;
  const candPart = hasCandidates
    ? `idx:${candidateIndex}`
    : (result.candidate?.openlibrary_work_key || result.candidate?.isbn13 || result.candidate?.isbn10 || result.candidate?.title || '');
  return `${result.work?.id ?? ''}|${candPart}|${result.query}`;
}

/**
 * Builds display fields for one selectable upstream candidate row.
 */
export function buildCandidateSummary(entry) {
  const c = entry?.candidate ?? {};
  const authors = Array.isArray(c.authors)
    ? c.authors.map((a) => String(a ?? '').trim()).filter(Boolean)
    : [];
  const rawISBN = String(c.isbn13 || c.isbn10 || '').trim();
  const rawASIN = normalizeKindleASIN(c.asin);
  const yearNum = Number(c.first_published_year);
  const year = Number.isFinite(yearNum) && yearNum > 0 ? Math.trunc(yearNum) : null;
  let ownershipLabel = 'Not in library';
  if (entry?.work?.owned) {
    ownershipLabel = ownedFormatsLabel(entry.work.owned_formats);
  } else if (entry?.verdict === 'not_owned_tbr') {
    ownershipLabel = 'TBR';
  } else if (entry?.verdict === 'not_owned_read') {
    ownershipLabel = 'Read · not owned';
  }
  const familyOwners = buildFamilyOwnershipItems(entry?.household_activity);
  const familyLabel = familyOwners.length === 1
    ? `Family: ${familyOwners[0].name}`
    : familyOwners.length > 1
      ? `Family: ${familyOwners.length} own`
      : '';
  return {
    title: String(c.title ?? '').trim() || 'Untitled',
    authors,
    authorText: authors.join(', '),
    coverUrl: String(c.cover_url ?? '').trim(),
    year,
    isbn: rawISBN ? formatISBN(rawISBN) : '',
    asin: isValidKindleASIN(rawASIN) ? rawASIN : '',
    ownershipLabel,
    familyLabel
  };
}

/**
 * Updates one entry in a CheckResult's candidate list so switching away and
 * back after a committed write never revives stale ownership or gap state.
 */
export function reconcileCandidateList(targetResult, candidates, candidateIndex, selectedCandidate = undefined) {
  if (!targetResult || !Array.isArray(candidates) || candidates.length === 0) return targetResult;
  const idx = Number(candidateIndex);
  if (!Number.isInteger(idx) || idx < 0 || idx >= candidates.length) {
    return { ...targetResult, candidates };
  }
  const current = candidates[idx];
  const updatedCandidates = candidates.map((entry, i) =>
    i !== idx
      ? entry
      : {
          candidate: selectedCandidate ?? current.candidate,
          matched_by: targetResult.matched_by,
          verdict: targetResult.verdict,
          headline: targetResult.headline,
          work: targetResult.work,
          household_activity: targetResult.household_activity,
          series_context: targetResult.series_context,
          content_warnings: targetResult.content_warnings ?? current.content_warnings,
          content_warning_status: targetResult.content_warning_status ?? current.content_warning_status
        }
  );
  return {
    ...targetResult,
    candidate: selectedCandidate ?? targetResult.candidate ?? current.candidate,
    candidates: updatedCandidates
  };
}

function resolveCandidateIndex(result, candidateIndex) {
  if (!Array.isArray(result?.candidates) || result.candidates.length === 0) return -1;
  if (Number.isInteger(candidateIndex) && candidateIndex >= 0 && candidateIndex < result.candidates.length) {
    return candidateIndex;
  }
  if (!result.candidate) return -1;
  return result.candidates.findIndex((entry) => entry?.candidate === result.candidate);
}

/**
 * Plans the REST writes for "Add to library" / "Add physical copy" /
 * "Add Kindle copy" given a CheckResult, chosen format, optional Read checkbox,
 * and optional retained pendingAsin. Returns null when the chosen format is
 * disallowed by duplicate-copy rules.
 */
export function planAddToLibrary(result, { format, markRead = false, pendingAsin = '' } = {}) {
  const allowed = availableCopyFormats(result);
  if (allowed.length === 0) return null;

  const copyFormat = normalizeCopyFormat(format ?? defaultCopyFormat(result, pendingAsin));
  if (!allowed.includes(copyFormat)) return null;

  const isKindle = copyFormat === 'kindle';
  const kindleAsin = isKindle ? resolveKindleAsin(result, pendingAsin) : '';
  const read = Boolean(markRead);
  const addingPhysicalToDigital = Boolean(!isKindle && result.work && isDigitalOnlyOwned(result.work));

  if (result.work) {
    const copyBody = isKindle
      ? { format: 'ebook', quantity: 1, provider: 'kindle', ...(kindleAsin ? { kindle_asin: kindleAsin } : {}) }
      : { format: copyFormat, quantity: 1 };
    const requests = [
      {
        method: 'POST',
        path: `/api/v1/works/${encodeURIComponent(result.work.id)}/copies`,
        body: copyBody
      }
    ];
    if (read && result.work.user_status !== 'read') {
      requests.push({
        method: 'PUT',
        path: `/api/v1/works/${encodeURIComponent(result.work.id)}/user-state`,
        body: { status: 'read' }
      });
    }
    const toast = isKindle
      ? (read ? 'Kindle copy added and marked read' : 'Kindle copy added')
      : addingPhysicalToDigital
        ? (read ? 'Physical copy added and marked read' : 'Physical copy added')
        : (read ? 'Added to library and marked read' : 'Added to library');
    return {
      kind: 'add_copy',
      requests,
      toast
    };
  }

  const c = result.candidate ?? null;
  const payload = buildCreateWorkPayload(
    {
      title: c?.title || result.query,
      authors: c?.authors || [],
      isbn: candidateOrQueryISBN(result),
      format: isKindle ? 'ebook' : copyFormat,
      provider: isKindle ? 'kindle' : '',
      asin: kindleAsin,
      owned: true,
      status: read ? 'read' : 'none'
    },
    c
  );
  return {
    kind: 'create_work',
    requests: [{ method: 'POST', path: '/api/v1/works', body: payload }],
    toast: isKindle
      ? (read ? 'Kindle copy added and marked read' : 'Kindle copy added')
      : (read ? 'Added to library and marked read' : 'Added to library')
  };
}

/**
 * Plans the REST write for the secondary "Add to TBR" action. Only the caller's
 * user-state changes; copies are never touched and ASINs are never attached.
 * Returns null when the caller is already on TBR.
 */
export function planAddToTBR(result, { format } = {}) {
  if (!result || result.work?.user_status === 'tbr') return null;

  if (result.work) {
    return {
      kind: 'update_status',
      requests: [
        {
          method: 'PUT',
          path: `/api/v1/works/${encodeURIComponent(result.work.id)}/user-state`,
          body: { status: 'tbr' }
        }
      ],
      toast: 'Added to TBR'
    };
  }

  const copyFormat = normalizeCopyFormat(format ?? defaultCopyFormat(result));
  const apiFormat = copyFormat === 'kindle' ? 'ebook' : copyFormat;
  const c = result.candidate ?? null;
  const payload = buildCreateWorkPayload(
    {
      title: c?.title || result.query,
      authors: c?.authors || [],
      isbn: candidateOrQueryISBN(result),
      format: apiFormat,
      owned: false,
      status: 'tbr'
    },
    c
  );
  return {
    kind: 'create_work',
    requests: [{ method: 'POST', path: '/api/v1/works', body: payload }],
    toast: 'Added to TBR'
  };
}

function formatSeriesEntry(name, position, positionLabel) {
  const cleanName = String(name ?? '').trim();
  if (!cleanName) return '';
  const pos = String(positionLabel ?? '').trim() || (position !== undefined && position !== null ? String(position) : '');
  return pos ? `${cleanName} #${pos}` : cleanName;
}

function formatLabel(raw) {
  const s = String(raw ?? '').trim();
  if (!s) return '';
  return s.charAt(0).toUpperCase() + s.slice(1);
}

/**
 * Builds structured metadata for the verdict sheet strictly from returned fields.
 * Never fabricates default values.
 */
export function buildResultMetadata(result, pendingAsin = '') {
  if (!result) {
    return {
      title: '',
      authors: [],
      coverUrl: '',
      isbn: '',
      asin: '',
      year: null,
      pageCount: null,
      publisher: '',
      editionFormat: '',
      series: [],
      details: []
    };
  }

  const w = result.work ?? null;
  const c = result.candidate ?? null;
  const ed = matchingEdition(result);
  const parsed = parseLookupInput(result.query);

  const title = String(w?.title || c?.title || result.query || '').trim();
  const authors = w?.authors?.length
    ? w.authors.map((a) => String(a.name ?? '').trim()).filter(Boolean)
    : Array.isArray(c?.authors)
      ? c.authors.map((a) => String(a ?? '').trim()).filter(Boolean)
      : [];
  const coverUrl = String(w?.cover_url || c?.cover_url || '').trim();

  const rawISBN = w?.primary_isbn || ed?.isbn13 || ed?.isbn10 || c?.isbn13 || c?.isbn10 || (isISBNLike(result.query) ? result.query : '') || parsed.isbn;
  const isbn = rawISBN ? formatISBN(rawISBN) : '';
  const asin = resolveKindleAsin(result, pendingAsin) || (isValidKindleASIN(ed?.asin) ? normalizeKindleASIN(ed.asin) : '');

  const yearRaw = w?.first_published_year || ed?.published_year || c?.first_published_year;
  const year = Number.isFinite(Number(yearRaw)) && Number(yearRaw) > 0 ? Math.trunc(Number(yearRaw)) : null;

  const pagesRaw = w?.page_count || ed?.page_count || c?.page_count;
  const pageCount = Number.isFinite(Number(pagesRaw)) && Number(pagesRaw) > 0 ? Math.trunc(Number(pagesRaw)) : null;

  const publisher = String(ed?.publisher || c?.publisher || '').trim();
  const editionFormat = formatLabel(ed?.format || c?.format || '');

  const series = w?.series?.length
    ? w.series.map((s) => formatSeriesEntry(s.name, s.position, s.position_label)).filter(Boolean)
    : c?.series_name
      ? [formatSeriesEntry(c.series_name, c.series_position, '')].filter(Boolean)
      : [];

  const details = [];
  if (series.length) details.push({ label: 'Series', value: series.join(', '), mono: false });
  if (year) details.push({ label: 'Published', value: String(year), mono: true });
  if (pageCount) details.push({ label: 'Pages', value: `${pageCount}`, mono: true });
  if (publisher) details.push({ label: 'Publisher', value: publisher, mono: false });
  if (editionFormat) details.push({ label: 'Format', value: editionFormat, mono: false });
  if (isbn) details.push({ label: 'ISBN', value: isbn, mono: true });
  if (asin) details.push({ label: 'ASIN', value: asin, mono: true });

  return { title, authors, coverUrl, isbn, asin, year, pageCount, publisher, editionFormat, series, details };
}

export function formatCopySummary(copy) {
  const label = copyFormatLabel(copy) || 'Copy';
  const qty = Number(copy?.quantity ?? 1);
  return {
    label: qty > 1 ? `${label} ×${qty}` : label,
    lentTo: String(copy?.lent_to ?? '').trim(),
    notes: String(copy?.notes ?? '').trim()
  };
}

/**
 * Concise caller reading summary items for a matched work (status, rating, reads).
 */
export function buildCallerReadSummary(work) {
  if (!work) return [];
  const items = [];
  const status = statusLabel(work.user_status ?? work.user_book?.status ?? 'none');
  if (status) {
    items.push({ label: 'Your status', value: status, mono: false });
  }

  const rating = work.user_rating ?? work.user_book?.rating;
  if (rating !== undefined && rating !== null && Number(rating) > 0) {
    items.push({ label: 'Rating', value: `★ ${formatRating(rating)}`, mono: true });
  }

  const readCount = Number(work.read_count ?? 0);
  if (readCount > 0) {
    items.push({ label: 'Reads', value: readCount === 1 ? '1 read' : `${readCount} reads`, mono: true });
  }

  const lastFinished = String(work.last_finished_at ?? '').trim();
  if (lastFinished) {
    items.push({ label: 'Last finished', value: lastFinished, mono: true });
  }

  return items;
}

function mergeOwnedFormats(prevFormats, copies) {
  const seen = new Set();
  if (Array.isArray(prevFormats)) {
    for (const f of prevFormats) {
      if (typeof f === 'string' && f !== '') seen.add(f);
    }
  }
  for (const c of copies) {
    if (typeof c?.format === 'string' && c.format !== '') seen.add(c.format);
  }
  return [...seen].sort();
}

/**
 * Reconciles a CheckResult with a single committed REST write response so partial
 * successes and refresh failures never leave a stale unowned verdict on screen.
 */
export function applyCommittedMutation(result, { method, path, response, candidateIndex } = {}) {
  if (!result || !response || typeof response !== 'object') return result;

  const candIdx = resolveCandidateIndex(result, candidateIndex);
  const finalize = (next) =>
    candIdx >= 0 ? reconcileCandidateList(next, result.candidates, candIdx, next.candidate) : next;

  if (method === 'POST' && path === '/api/v1/works') {
    const work = response;
    return finalize({
      ...result,
      matched_by: 'selection',
      work,
      series_context: undefined,
      ...computeWorkVerdict(work)
    });
  }

  if (!result.work) return result;

  if (method === 'POST' && /^\/api\/v1\/works\/[^/]+\/copies$/.test(String(path ?? ''))) {
    const copy = response;
    const prevCopies = Array.isArray(result.work.copies) ? result.work.copies : [];
    const exists = copy.id && prevCopies.some((c) => c.id === copy.id);
    const copies = exists ? prevCopies : [...prevCopies, copy];
    const addedQty = Number(copy.quantity ?? 1);
    const prevTotal = Number(result.work.owned_copies ?? 0);
    const ownedCopies = exists
      ? prevTotal
      : prevTotal > 0
        ? prevTotal + (Number.isFinite(addedQty) && addedQty > 0 ? addedQty : 1)
        : copies.reduce((sum, c) => sum + (Number(c.quantity) > 0 ? Number(c.quantity) : 1), 0);
    const ownedFormats = mergeOwnedFormats(result.work.owned_formats, copies);
    const work = {
      ...result.work,
      copies,
      owned_copies: ownedCopies,
      owned: ownedCopies > 0,
      owned_formats: ownedFormats
    };
    const seriesContext =
      result.series_context && work.owned && result.series_context.fills_gap
        ? { ...result.series_context, fills_gap: false }
        : result.series_context;
    return finalize({
      ...result,
      work,
      series_context: seriesContext,
      ...computeWorkVerdict(work)
    });
  }

  if (method === 'PUT' && /^\/api\/v1\/works\/[^/]+\/user-state$/.test(String(path ?? ''))) {
    const userBook = response;
    const status = userBook.status ?? result.work.user_status ?? 'none';
    const work = {
      ...result.work,
      user_book: userBook,
      user_status: status
    };
    return finalize({
      ...result,
      work,
      ...computeWorkVerdict(work)
    });
  }

  return result;
}

/**
 * Executes a write plan sequentially and reconciles every committed mutation,
 * reporting partial success distinctly when a later step fails.
 */
export async function executeWriteRequests(plan, { result, candidateIndex, callApi }) {
  let latestResult = result;
  let committedCount = 0;
  let copySaved = false;
  let targetWorkId = result?.work?.id ?? '';

  for (const req of plan?.requests ?? []) {
    try {
      const response = await callApi(req);
      committedCount += 1;
      latestResult = applyCommittedMutation(latestResult, { ...req, response, candidateIndex });
      if (req.method === 'POST' && req.path === '/api/v1/works' && response?.id) {
        targetWorkId = response.id;
      }
      if (req.method === 'POST' && /^\/api\/v1\/works\/[^/]+\/copies$/.test(String(req.path ?? ''))) {
        copySaved = true;
      }
    } catch (err) {
      const detail = err instanceof Error && err.message ? err.message : 'Could not save changes';
      const error =
        committedCount > 0 && copySaved
          ? `Copy was saved to your library, but updating your reading status failed: ${detail}. Open the record to update your reading status.`
          : detail;
      return {
        ok: false,
        committedCount,
        copySaved,
        targetWorkId,
        result: latestResult,
        toast: '',
        error
      };
    }
  }

  return {
    ok: true,
    committedCount,
    copySaved,
    targetWorkId,
    result: latestResult,
    toast: resolveOutcomeToast(plan, latestResult),
    error: ''
  };
}

function resolveOutcomeToast(plan, latestResult) {
  const base = plan?.toast ?? '';
  const createdTbrEligible = plan?.requests?.some(
    (req) =>
      req.method === 'POST' &&
      req.path === '/api/v1/works' &&
      req.body?.owned &&
      (isPhysicalFormat(req.body?.format) || (req.body?.format === 'ebook' && isKindleProvider(req.body?.provider))) &&
      req.body?.status === 'none'
  );
  const committedStatus = latestResult?.work?.user_book?.status ?? latestResult?.work?.user_status;
  return createdTbrEligible && committedStatus === 'tbr' ? `${base} and added to TBR` : base;
}

function mergeRefreshedResult(refreshed, { matches, candidates, candidateIndex, selectedCandidate }) {
  if (matches?.length) return { ...refreshed, matches };
  if (candidates?.length) return reconcileCandidateList(refreshed, candidates, candidateIndex, selectedCandidate);
  return refreshed;
}

function refreshFailureMessage(outcome, err) {
  const detail = err instanceof Error && err.message ? err.message : 'Could not refresh book details';
  if (outcome.copySaved) {
    return `Copy was saved to your library, but refreshing your reading status failed: ${detail}. Open the record to check its status.`;
  }
  return `Saved to your library, but refreshing details failed: ${detail}.`;
}

/**
 * Refreshes a CheckResult after a committed write, falling back to a direct
 * work read when check fails or returns a different work. Keeps outcome.result
 * intact and returns an honest error when refresh fails.
 */
export async function refreshAfterWrite(
  outcome,
  { query, matches, candidates, candidateIndex, fetchCheck, fetchWork }
) {
  const reconciledCandidates = outcome.result.candidates ?? candidates;
  const mergeOpts = {
    matches,
    candidates: reconciledCandidates,
    candidateIndex,
    selectedCandidate: outcome.result.candidate
  };
  const targetId = outcome.targetWorkId;
  let refreshErr = null;

  try {
    const refreshed = await fetchCheck(query);
    if (!targetId || refreshed?.work?.id === targetId) {
      return { ok: true, result: mergeRefreshedResult(refreshed, mergeOpts), error: '' };
    }
  } catch (err) {
    refreshErr = err;
  }

  if (!targetId) {
    return { ok: false, result: outcome.result, error: refreshFailureMessage(outcome, refreshErr) };
  }

  try {
    const work = await fetchWork(targetId);
    const fallbackResult = {
      query,
      matched_by: 'selection',
      work,
      household_activity: outcome.result.household_activity,
      series_context: outcome.result.series_context,
      content_warnings: work?.content_warnings ?? outcome.result.content_warnings,
      content_warning_status: work?.content_warning_status ?? outcome.result.content_warning_status,
      matches,
      candidate: outcome.result.candidate,
      candidates: reconciledCandidates,
      lookup_error: outcome.result.lookup_error,
      ...computeWorkVerdict(work)
    };
    if (outcome.result.asin !== undefined) fallbackResult.asin = outcome.result.asin;
    if (outcome.result.input_kind !== undefined) fallbackResult.input_kind = outcome.result.input_kind;
    if (outcome.result.input_notice !== undefined) fallbackResult.input_notice = outcome.result.input_notice;
    return { ok: true, result: mergeRefreshedResult(fallbackResult, mergeOpts), error: '' };
  } catch (err) {
    return { ok: false, result: outcome.result, error: refreshFailureMessage(outcome, err ?? refreshErr) };
  }
}

/**
 * Chooses which body the verdict sheet renders.
 */
export function resolveSheetView({ cachedOnly = false, loading = false, result = null, local = null } = {}) {
  if (cachedOnly) return 'offline';
  if (result) return 'result';
  if (loading && local?.match?.matches?.length > 0) return 'local_pending';
  if (loading) return 'loading';
  if (local) return 'offline';
  return 'error';
}
