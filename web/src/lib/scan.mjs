/**
 * Pure state transitions, format defaulting, request planning, and metadata
 * formatting for the camera-first Scan & Check workflow.
 */
import { buildCreateWorkPayload, computeWorkVerdict } from './book_workflows.mjs';
import { formatISBN, formatRating, statusLabel } from './format.mjs';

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
  return String(raw ?? '').trim().toLowerCase() === 'hardcover' ? 'hardcover' : 'paperback';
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
 * Defaults the copy format selector to the candidate or matching edition format
 * when it is paperback or hardcover; otherwise paperback.
 */
export function defaultCopyFormat(result) {
  const fromCandidate = physicalFormatOrNull(result?.candidate?.format);
  if (fromCandidate) return fromCandidate;
  const fromEdition = physicalFormatOrNull(matchingEdition(result)?.format);
  if (fromEdition) return fromEdition;
  return 'paperback';
}

function candidateOrQueryISBN(result) {
  const c = result?.candidate;
  if (c?.isbn13) return String(c.isbn13).trim();
  if (c?.isbn10) return String(c.isbn10).trim();
  return isISBNLike(result?.query) ? normalizeISBN(result.query) : '';
}

/**
 * Plans the REST writes for "Add to library" given a CheckResult, chosen format,
 * and optional Read checkbox state. Returns null when the work is already owned.
 */
export function planAddToLibrary(result, { format, markRead = false } = {}) {
  if (!result || result.work?.owned) return null;

  const copyFormat = normalizeCopyFormat(format ?? defaultCopyFormat(result));
  const read = Boolean(markRead);

  if (result.work) {
    const requests = [
      {
        method: 'POST',
        path: `/api/v1/works/${result.work.id}/copies`,
        body: { format: copyFormat, quantity: 1 }
      }
    ];
    if (read && result.work.user_status !== 'read') {
      requests.push({
        method: 'PUT',
        path: `/api/v1/works/${result.work.id}/user-state`,
        body: { status: 'read' }
      });
    }
    return {
      kind: 'add_copy',
      requests,
      toast: read ? 'Added to library and marked read' : 'Added to library'
    };
  }

  const c = result.candidate ?? null;
  const payload = buildCreateWorkPayload(
    {
      title: c?.title || result.query,
      authors: c?.authors || [],
      isbn: candidateOrQueryISBN(result),
      format: copyFormat,
      owned: true,
      status: read ? 'read' : 'none'
    },
    c
  );
  return {
    kind: 'create_work',
    requests: [{ method: 'POST', path: '/api/v1/works', body: payload }],
    toast: read ? 'Added to library and marked read' : 'Added to library'
  };
}

/**
 * Plans the REST write for the secondary "Add to TBR" action.
 * Returns null when the work is already owned or already on TBR.
 */
export function planAddToTBR(result, { format } = {}) {
  if (!result || result.work?.owned || result.work?.user_status === 'tbr') return null;

  if (result.work) {
    return {
      kind: 'update_status',
      requests: [
        {
          method: 'PUT',
          path: `/api/v1/works/${result.work.id}/user-state`,
          body: { status: 'tbr' }
        }
      ],
      toast: 'Added to TBR'
    };
  }

  const copyFormat = normalizeCopyFormat(format ?? defaultCopyFormat(result));
  const c = result.candidate ?? null;
  const payload = buildCreateWorkPayload(
    {
      title: c?.title || result.query,
      authors: c?.authors || [],
      isbn: candidateOrQueryISBN(result),
      format: copyFormat,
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
export function buildResultMetadata(result) {
  if (!result) {
    return {
      title: '',
      authors: [],
      coverUrl: '',
      isbn: '',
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

  const title = String(w?.title || c?.title || result.query || '').trim();
  const authors = w?.authors?.length
    ? w.authors.map((a) => String(a.name ?? '').trim()).filter(Boolean)
    : Array.isArray(c?.authors)
      ? c.authors.map((a) => String(a ?? '').trim()).filter(Boolean)
      : [];
  const coverUrl = String(w?.cover_url || c?.cover_url || '').trim();

  const rawISBN = w?.primary_isbn || ed?.isbn13 || ed?.isbn10 || c?.isbn13 || c?.isbn10 || (isISBNLike(result.query) ? result.query : '');
  const isbn = rawISBN ? formatISBN(rawISBN) : '';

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

  return { title, authors, coverUrl, isbn, year, pageCount, publisher, editionFormat, series, details };
}

export function formatCopySummary(copy) {
  const label = formatLabel(copy?.format) || 'Copy';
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
  const status = work.user_status ?? work.user_book?.status ?? 'none';
  items.push({ label: 'Your status', value: statusLabel(status), mono: false });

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
export function applyCommittedMutation(result, { method, path, response } = {}) {
  if (!result || !response || typeof response !== 'object') return result;

  if (method === 'POST' && path === '/api/v1/works') {
    const work = response;
    return {
      ...result,
      matched_by: 'selection',
      work,
      ...computeWorkVerdict(work)
    };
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
    return {
      ...result,
      work,
      ...computeWorkVerdict(work)
    };
  }

  if (method === 'PUT' && /^\/api\/v1\/works\/[^/]+\/user-state$/.test(String(path ?? ''))) {
    const userBook = response;
    const status = userBook.status ?? result.work.user_status ?? 'none';
    const work = {
      ...result.work,
      user_book: userBook,
      user_status: status
    };
    return {
      ...result,
      work,
      ...computeWorkVerdict(work)
    };
  }

  return result;
}

/**
 * Executes a write plan sequentially and reconciles every committed mutation,
 * reporting partial success distinctly when a later step fails.
 */
export async function executeWriteRequests(plan, { result, callApi }) {
  let latestResult = result;
  let committedCount = 0;
  let copySaved = false;
  let targetWorkId = result?.work?.id ?? '';

  for (const req of plan?.requests ?? []) {
    try {
      const response = await callApi(req);
      committedCount += 1;
      latestResult = applyCommittedMutation(latestResult, { ...req, response });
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
          ? `Copy was saved to your library, but marking it read failed: ${detail}. Open the record to update your reading status.`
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
    toast: plan?.toast ?? '',
    error: ''
  };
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
