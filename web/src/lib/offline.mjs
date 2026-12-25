/**
 * Offline bookstore check: shell worker registration, the single-user
 * snapshot lifecycle, and local ISBN/title matching. Pure helpers with
 * injected storage/fetchers so node tests exercise the real behavior.
 */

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
    validOptionalWarnings(w)
  );
}

/** A complete, unexpired snapshot response, optionally for a specific user. */
export function validSnapshot(data, now, userId) {
  return Boolean(
    data &&
      typeof data.user_id === 'string' &&
      data.user_id !== '' &&
      (userId === undefined || data.user_id === userId) &&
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
      if (memory === undefined) memory = load();
      if (memory && memory.session_expires_at <= now()) store.clear();
      return memory;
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
    begin() {
      return generation;
    },
    /** Atomically replace with a complete matching-user response; returns false when superseded. */
    commit(token, data, userId) {
      if (token !== generation || storage.getItem(LOGOUT_PENDING_KEY) !== null) return false;
      if (!validSnapshot(data, now(), userId)) {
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
export async function refreshSnapshot(store, fetchSnapshot, userId) {
  const token = store.begin();
  let data;
  try {
    data = await fetchSnapshot();
  } catch (err) {
    if (err && err.status === 401) {
      store.clear();
      return 'unauthorized';
    }
    throw err;
  }
  return store.commit(token, data, userId) ? 'saved' : 'superseded';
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
    const snapshot = store.current();
    return snapshot ? { mode: 'offline', snapshot } : { mode: 'unavailable', error: err };
  }
  if (!status.authenticated || !status.user) {
    store.clear();
    return { mode: 'signed_out', status };
  }
  adoptUser(store, status.user.id);
  return { mode: 'online', status };
}

/** Drops a snapshot that belongs to a different account than the signed-in one. */
export function adoptUser(store, userId) {
  const snapshot = store.current();
  if (snapshot && snapshot.user_id !== userId) store.clear();
}

/* ---------- Local matching ---------- */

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

function fold(text) {
  return String(text ?? '')
    .normalize('NFKD')
    .replace(/[̀-ͯ]/g, '')
    .toLowerCase()
    .replace(/[^\p{L}\p{N}]+/gu, ' ')
    .trim();
}

const indexes = new WeakMap();

function indexFor(snapshot) {
  let idx = indexes.get(snapshot);
  if (idx) return idx;
  const byISBN = new Map();
  const text = [];
  for (const work of snapshot.works) {
    for (const stored of [...work.isbn13s, ...work.isbn10s]) {
      for (const form of isbnForms(stored) ?? []) {
        const list = byISBN.get(form) ?? [];
        if (!list.includes(work)) list.push(work);
        byISBN.set(form, list);
      }
    }
    const title = fold(work.title);
    text.push({ work, title, haystack: ` ${[title, ...work.authors.map((a) => fold(a.name))].join(' ')} ` });
  }
  idx = { byISBN, text };
  indexes.set(snapshot, idx);
  return idx;
}

/**
 * Matches a query against the cached snapshot. ISBN-shaped input is an exact
 * any-edition match; otherwise every word must appear in the title or an
 * author name. Results are deterministic (exact title, title prefix, then
 * title and ID order). Resolves { query, kind: 'isbn' | 'text', matches }.
 */
export function searchSnapshot(snapshot, query) {
  const q = String(query ?? '').trim();
  const idx = indexFor(snapshot);
  const forms = isbnForms(q);
  if (forms) {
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
    return { query: q, kind: 'isbn', matches: matches.sort(byTitle) };
  }
  const needle = fold(q);
  if (!needle) return { query: q, kind: 'text', matches: [] };
  const words = needle.split(' ');
  const rank = (e) => (e.title === needle ? 0 : e.title.startsWith(needle) ? 1 : 2);
  const matches = idx.text
    .filter((e) => words.every((w) => e.haystack.includes(` ${w}`)))
    .sort((a, b) => rank(a) - rank(b) || byTitle(a.work, b.work))
    .map((e) => e.work);
  return { query: q, kind: 'text', matches };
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
