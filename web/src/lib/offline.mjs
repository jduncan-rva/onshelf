/**
 * Offline bookstore check: shell worker registration, the single-user
 * snapshot lifecycle, and local ISBN/ASIN/link/title matching. Pure helpers with
 * injected storage/fetchers so node tests exercise the real behavior.
 */
import {
  SHORT_LINK_NOTICE,
  isbn10Check,
  isbn13Check,
  isbnForms,
  normalizeKindleASIN,
  parseLookupInput,
  stripISBNSeparators
} from './kindle.mjs';

export { isbn10Check, isbn13Check, isbnForms, stripISBNSeparators };

export const LEGACY_SNAPSHOT_KEY = 'onshelf_offline_snapshot';
export const SNAPSHOT_KEY = 'onshelf_offline_snapshot_v2';
export const LOGOUT_PENDING_KEY = 'onshelf_logout_pending';
export const BOOTSTRAP_TIMEOUT_MS = 6000;
// The online check may consult upstream metadata, so it gets a longer bound.
export const CHECK_TIMEOUT_MS = 15000;
export const ONLINE_REFRESH_MS = 15 * 60 * 1000;
export const FOCUS_REFRESH_MS = 5 * 60 * 1000;

/* ---------- Service worker registration ---------- */

/** Registers /sw.js in production secure contexts and resolves with an honest status. */
export async function registerShellWorker({ production, win }) {
  if (!production) return { state: 'disabled', detail: 'The offline app shell is only built for production.' };
  if (!win.isSecureContext) return { state: 'unsupported', detail: 'Offline access needs HTTPS (or localhost).' };
  const sw = win.navigator.serviceWorker;
  if (!sw) return { state: 'unsupported', detail: 'This browser does not support offline web apps.' };
  try {
    const reg = await sw.register('/sw.js', { scope: '/' });
    if (!reg.active) {
      const worker = reg.installing ?? reg.waiting;
      if (!worker) return failedShell('no worker was installed');
      const activated = await new Promise((resolve) => {
        const check = () => {
          if (worker.state === 'activated') resolve(true);
          else if (worker.state === 'redundant') resolve(false);
        };
        worker.addEventListener('statechange', check);
        check();
      });
      if (!activated) return failedShell('the app files could not all be downloaded');
    }

    // The first visit is not controlled, even after activation. An old
    // network-first controller may also have served HTML from another build.
    // Only the cache-first controller can attest to serving this page.
    if (!sw.controller || !(await hasConsistentShell(sw.controller, win))) {
      return { state: 'disabled', detail: 'Reopen OnShelf after closing all OnShelf tabs to enable offline access.' };
    }
    const detail = reg.waiting
      ? 'An app update is installed and starts after all OnShelf tabs close.'
      : '';
    return { state: 'ready', detail };
  } catch (err) {
    return failedShell(err instanceof Error ? err.message : String(err));
  }
}

function hasConsistentShell(controller, win) {
  return new Promise((resolve) => {
    const channel = new win.MessageChannel();
    const finish = (ready) => {
      win.clearTimeout(timer);
      channel.port1.close();
      resolve(ready);
    };
    const timer = win.setTimeout(() => finish(false), 1000);
    channel.port1.onmessage = (event) => finish(event.data === true);
    controller.postMessage('onshelf-shell-ready', [channel.port2]);
  });
}

function failedShell(reason) {
  return { state: 'failed', detail: `The offline app shell could not be installed: ${reason}.` };
}

/* ---------- Failure classification ---------- */

/** Transport failure, timeout or server-side unavailability — not a rejected request. */
export function isConnectivityFailure(err) {
  if (!err || typeof err !== 'object') return false;
  if (typeof err.status === 'number' && err.status > 0) return err.status >= 500;
  return err.name === 'NetworkError' || err.name === 'TimeoutError' || err.name === 'AbortError' || err instanceof TypeError;
}

/* ---------- Snapshot store ---------- */

function validOptionalOwnership(w) {
  if (w.owned_formats !== undefined) {
    if (!Array.isArray(w.owned_formats) || !w.owned_formats.every((f) => typeof f === 'string')) {
      return false;
    }
  }
  if (w.audiobookshelf_url !== undefined && typeof w.audiobookshelf_url !== 'string') {
    return false;
  }
  return true;
}

const VALID_CONTENT_WARNING_STATUSES = new Set(['has_warnings', 'verified_none', 'unreviewed']);

function validOfflineWarning(item) {
  if (!item || typeof item !== 'object' || typeof item.label !== 'string') return false;
  if (item.severity !== undefined && typeof item.severity !== 'string') return false;
  if (item.spoiler !== undefined && typeof item.spoiler !== 'boolean') return false;
  return true;
}

function validOptionalWarnings(w) {
  if (w.content_warnings !== undefined) {
    if (!Array.isArray(w.content_warnings) || !w.content_warnings.every(validOfflineWarning)) {
      return false;
    }
  }
  if (
    w.content_warning_status !== undefined &&
    (typeof w.content_warning_status !== 'string' || !VALID_CONTENT_WARNING_STATUSES.has(w.content_warning_status))
  ) {
    return false;
  }
  return true;
}

function validOptionalASINs(w) {
  if (w.asins !== undefined) {
    if (!Array.isArray(w.asins) || !w.asins.every((a) => typeof a === 'string')) {
      return false;
    }
  }
  return true;
}

function validWork(w) {
  return (
    w &&
    typeof w.id === 'string' &&
    typeof w.title === 'string' &&
    Array.isArray(w.authors) &&
    Array.isArray(w.series) &&
    Array.isArray(w.isbn10s) &&
    Array.isArray(w.isbn13s) &&
    typeof w.owned_copies === 'number' &&
    typeof w.user_status === 'string' &&
    typeof w.verdict === 'string' &&
    typeof w.headline === 'string' &&
    validOptionalOwnership(w) &&
    validOptionalASINs(w) &&
    validOptionalWarnings(w)
  );
}

function matchesUser(snapshot, user) {
  return user && snapshot.family_id === user.family_id && snapshot.user_id === user.id;
}

/** A complete, unexpired snapshot response. */
export function validSnapshot(data, now) {
  return Boolean(
    data &&
      typeof data.user_id === 'string' &&
      data.user_id !== '' &&
      typeof data.family_id === 'string' &&
      data.family_id !== '' &&
      Number.isFinite(data.session_expires_at) &&
      data.session_expires_at > now &&
      Number.isFinite(data.synced_at) &&
      Array.isArray(data.works) &&
      data.works.every(validWork)
  );
}

/**
 * One active user's snapshot, persisted in `storage` (localStorage) and memory.
 * Every invalidation bumps a generation so a refresh that started earlier can
 * never repopulate the store afterwards.
 */
export function createSnapshotStore({ storage, now = Date.now }) {
  let generation = 0;
  let memory;
  let identity;

  function purgeLegacy() {
    if (storage.getItem(LEGACY_SNAPSHOT_KEY) !== null) {
      storage.removeItem(LEGACY_SNAPSHOT_KEY);
    }
  }

  function load() {
    purgeLegacy();
    const raw = storage.getItem(SNAPSHOT_KEY);
    if (raw === null) return null;
    try {
      const data = JSON.parse(raw);
      if (validSnapshot(data, now())) return data;
    } catch {
      // corrupt entry: purged below
    }
    storage.removeItem(SNAPSHOT_KEY);
    return null;
  }

  const store = {
    /** The valid snapshot or null; purges an expired or corrupt one. */
    current() {
      if (storage.getItem(LOGOUT_PENDING_KEY) !== null) return null;
      if (memory === undefined) memory = load();
      if (memory && memory.session_expires_at <= now()) store.clear();
      // A sibling tab may have switched accounts; only an authenticated
      // status can confirm whether to adopt or remove its replacement.
      return memory && (!identity || matchesUser(memory, identity)) ? memory : null;
    },
    clear() {
      generation += 1;
      memory = null;
      storage.removeItem(SNAPSHOT_KEY);
      purgeLegacy();
    },
    /** Drop memory after another tab changed storage; the next current() rereads it. */
    forget() {
      generation += 1;
      memory = undefined;
    },
    /** Keep the last-known pair pinned if this tab starts offline. */
    restoreOffline() {
      const snapshot = store.current();
      if (snapshot && !identity) {
        identity = { family_id: snapshot.family_id, id: snapshot.user_id };
      }
      return snapshot;
    },
    /** Bind to the confirmed user even when there is no cached snapshot. */
    adoptUser(user) {
      generation += 1;
      identity = { family_id: user.family_id, id: user.id };
      memory = load();
      if (memory && !matchesUser(memory, identity)) store.clear();
      return store.current();
    },
    begin() {
      return generation;
    },
    /** Atomically replace with a complete matching-user response; returns false when superseded. */
    commit(token, data, user) {
      if (token !== generation || storage.getItem(LOGOUT_PENDING_KEY) !== null) return false;
      if (!validSnapshot(data, now()) || !matchesUser(data, user) || (identity && !matchesUser(data, identity))) {
        throw new Error('The offline snapshot response was incomplete or not for this account.');
      }
      storage.setItem(SNAPSHOT_KEY, JSON.stringify(data));
      memory = data;
      return true;
    }
  };
  return store;
}

/**
 * Fetches and stores the caller's snapshot. A 401 clears it (authoritative);
 * other failures leave the previous snapshot untouched and are thrown.
 * Resolves 'saved', 'superseded' (invalidated meanwhile) or 'unauthorized'.
 */
export async function refreshSnapshot(store, fetchSnapshot, user) {
  const token = store.begin();
  let data;
  try {
    data = await fetchSnapshot();
  } catch (err) {
    if (token !== store.begin()) return 'superseded';
    if (err && err.status === 401) {
      store.clear();
      return 'unauthorized';
    }
    throw err;
  }
  return store.commit(token, data, user) ? 'saved' : 'superseded';
}

export function snapshotStale(snapshot, now, maxAgeMs) {
  return !snapshot || now - snapshot.synced_at >= maxAgeMs;
}

/** True when a storage event from another tab changed offline state. */
export function offlineStorageChanged(event) {
  return event.key === null || event.key === SNAPSHOT_KEY || event.key === LOGOUT_PENDING_KEY;
}

/* ---------- Sign-out and bootstrap ---------- */

/** Clears local state immediately; server logout failure leaves a persisted pending marker. */
export async function signOut({ store, storage, postLogout }) {
  storage.setItem(LOGOUT_PENDING_KEY, String(Date.now()));
  store.clear();
  return settleLogout({ storage, postLogout });
}

/** Retries a pending server logout. Resolves { pending } and never throws. */
export async function settleLogout({ storage, postLogout }) {
  if (storage.getItem(LOGOUT_PENDING_KEY) === null) return { pending: false };
  try {
    await postLogout();
  } catch (err) {
    if (isConnectivityFailure(err)) return { pending: true };
    // Any other answer came from the server; the logout endpoint always clears the cookie.
  }
  storage.removeItem(LOGOUT_PENDING_KEY);
  return { pending: false };
}

/**
 * Network-first auth bootstrap. Restores the cached snapshot only when the
 * server is unreachable/unavailable; a rejected or unauthenticated answer
 * clears it. Resolves one of:
 *   { mode: 'online', status } | { mode: 'signed_out', status, pending? }
 *   { mode: 'offline', snapshot } | { mode: 'unavailable', error }
 */
export async function bootstrap({ store, storage, fetchStatus, postLogout }) {
  const logout = await settleLogout({ storage, postLogout });
  if (logout.pending) {
    store.clear();
    return { mode: 'signed_out', status: null, pending: true };
  }
  let status;
  try {
    status = await fetchStatus();
  } catch (err) {
    if (!isConnectivityFailure(err)) throw err;
    const snapshot = store.restoreOffline();
    return snapshot ? { mode: 'offline', snapshot } : { mode: 'unavailable', error: err };
  }
  if (!status.authenticated || !status.user) {
    store.clear();
    return { mode: 'signed_out', status };
  }
  store.adoptUser(status.user);
  return { mode: 'online', status };
}

/* ---------- Local matching ---------- */

function fold(text) {
  return String(text ?? '')
    .normalize('NFKD')
    .replace(/[̀-ͯ]/g, '')
    .toLowerCase()
    .replace(/[^\p{L}\p{N}]+/gu, ' ')
    .trim();
}

const indexes = new WeakMap();

function addToIndex(map, key, work) {
  const list = map.get(key) ?? [];
  if (!list.includes(work)) list.push(work);
  map.set(key, list);
}

function indexFor(snapshot) {
  let idx = indexes.get(snapshot);
  if (idx) return idx;
  const byISBN = new Map();
  const byASIN = new Map();
  const text = [];
  for (const work of snapshot.works) {
    for (const stored of [...work.isbn13s, ...work.isbn10s]) {
      for (const form of isbnForms(stored) ?? []) {
        addToIndex(byISBN, form, work);
      }
    }
    for (const stored of Array.isArray(work.asins) ? work.asins : []) {
      const asin = normalizeKindleASIN(stored);
      if (asin) addToIndex(byASIN, asin, work);
    }
    const title = fold(work.title);
    text.push({ work, title, haystack: ` ${[title, ...work.authors.map((a) => fold(a.name))].join(' ')} ` });
  }
  idx = { byISBN, byASIN, text };
  indexes.set(snapshot, idx);
  return idx;
}

function matchISBN(idx, raw) {
  const forms = isbnForms(raw);
  if (!forms) return null;
  const seen = new Set();
  const matches = [];
  for (const form of forms) {
    for (const work of idx.byISBN.get(form) ?? []) {
      if (!seen.has(work.id)) {
        seen.add(work.id);
        matches.push(work);
      }
    }
  }
  return matches.sort(byTitle);
}

function matchText(idx, raw, dropBy = false) {
  const needle = fold(raw);
  if (!needle) return [];
  const allWords = needle.split(' ');
  const filtered = dropBy ? allWords.filter((w) => w !== 'by') : allWords;
  const words = filtered.length ? filtered : allWords;
  const rank = (e) => (e.title === needle ? 0 : e.title.startsWith(needle) ? 1 : 2);
  return idx.text
    .filter((e) => words.every((w) => e.haystack.includes(` ${w}`)))
    .sort((a, b) => rank(a) - rank(b) || byTitle(a.work, b.work))
    .map((e) => e.work);
}

/**
 * Matches a query against the cached snapshot. ISBN-shaped input is an exact
 * any-edition match; ASINs and Kindle/Amazon links match stored ASINs first
 * and fall back to parsed title/share text on ASIN miss; bare short links
 * return kind 'short_link' with guidance and zero matches; otherwise every
 * word must appear in the title or an author name. Results are deterministic
 * (exact title, title prefix, then title and ID order).
 */
export function searchSnapshot(snapshot, query) {
  const q = String(query ?? '').trim();
  const idx = indexFor(snapshot);
  const parsed = parseLookupInput(q);
  if (parsed.kind === 'short_link') {
    return { query: q, kind: 'short_link', matches: [], notice: parsed.notice || SHORT_LINK_NOTICE };
  }
  if (parsed.kind === 'isbn') {
    return { query: parsed.isbn, kind: 'isbn', matches: matchISBN(idx, parsed.isbn) ?? [] };
  }
  if (parsed.kind === 'asin' || parsed.kind === 'kindle_link') {
    const asinMatches = [...(idx.byASIN.get(parsed.asin) ?? [])].sort(byTitle);
    if (asinMatches.length > 0) {
      return { query: q, kind: 'asin', asin: parsed.asin, matches: asinMatches };
    }
    if (parsed.text) {
      const textMatches = matchText(idx, parsed.text, true);
      if (textMatches.length > 0) {
        return { query: parsed.text, kind: 'text', asin: parsed.asin, matches: textMatches };
      }
    }
    return { query: q, kind: 'asin', asin: parsed.asin, matches: [] };
  }
  if (parsed.kind === 'kindle_share') {
    return { query: parsed.text, kind: 'text', matches: matchText(idx, parsed.text, true) };
  }
  const rawISBNMatches = matchISBN(idx, q);
  if (rawISBNMatches) {
    return { query: q, kind: 'isbn', matches: rawISBNMatches };
  }
  return { query: q, kind: 'text', matches: matchText(idx, q) };
}

function byTitle(a, b) {
  const t = a.title.localeCompare(b.title, 'en', { sensitivity: 'base' });
  if (t !== 0) return t;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

/** Largest delay setTimeout honors; longer values fire immediately. */
export const MAX_TIMER_MS = 2 ** 31 - 1;

/** Delay before the next expiry check: remaining time clamped to [0, MAX_TIMER_MS]. */
export function expiryDelay(expiresAt, now = Date.now()) {
  return Math.min(Math.max(0, expiresAt - now), MAX_TIMER_MS);
}
