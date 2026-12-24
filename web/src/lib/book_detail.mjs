/**
 * Book Detail request and default helpers shared by BookDetailDrawer.
 * Pure or closure-only so Node tests exercise the same code the drawer runs.
 */
import { isPhysicalFormat } from './book_workflows.mjs';
import { formatRating, statusLabel } from './format.mjs';
import { hasSavedImpression, statusCleanedImpression, uniqueValues, validateImpression } from './impression.mjs';

/** Rating-only PUT body: a quarter-star value, or clear_rating for null. */
export function buildRatingPayload(value) {
  return value === null || value === undefined ? { clear_rating: true } : { rating: value };
}

/** Status PUT body. Explicit Read or DNF also records an outcome run dated today. */
export function buildStatusPayload(status) {
  return status === 'read' || status === 'dnf' ? { status, log_completion: true } : { status };
}

function sameSet(a, b) {
  if (a.length !== b.length) return false;
  const seen = new Set(a);
  return b.every((item) => seen.has(item));
}

/**
 * Returns only the impression fields that differ from the status-cleaned opening baseline,
 * or null when no impression field changed.
 */
export function diffImpressionChanges(status, draft, openingImpression) {
  const base = statusCleanedImpression(openingImpression, status);
  const nextMoods = Array.isArray(draft?.moods) ? uniqueValues(draft.moods) : base.moods;
  const nextPace = draft?.pace ?? null;
  const nextWorked = Array.isArray(draft?.worked) ? uniqueValues(draft.worked) : base.worked;
  const nextDragged = Array.isArray(draft?.dragged) ? uniqueValues(draft.dragged) : base.dragged;
  const nextDNFReason = status === 'dnf' ? (draft?.dnf_reason ?? null) : null;
  const rawKeep = draft?.keep ?? null;
  const nextKeep = status === 'dnf' && rawKeep === 'reread' ? null : rawKeep;

  const changes = {};
  if (!sameSet(nextMoods, base.moods)) changes.moods = nextMoods;
  if (nextPace !== base.pace) changes.pace = nextPace;
  if (!sameSet(nextWorked, base.worked)) changes.worked = nextWorked;
  if (!sameSet(nextDragged, base.dragged)) changes.dragged = nextDragged;
  if (nextDNFReason !== base.dnf_reason) changes.dnf_reason = nextDNFReason;
  if (nextKeep !== base.keep) changes.keep = nextKeep;
  return Object.keys(changes).length > 0 ? changes : null;
}

function sameImpressionValues(a, b) {
  return (
    sameSet(a.moods, b.moods) &&
    a.pace === b.pace &&
    sameSet(a.worked, b.worked) &&
    sameSet(a.dragged, b.dragged) &&
    a.dnf_reason === b.dnf_reason &&
    a.keep === b.keep
  );
}

/**
 * Merges only changed impression fields into a freshly fetched impression, preserving
 * summary and untouched fields (overflow remains server-owned) and validating against
 * the current status. Returns { value } (null if unchanged vs fresh), or { error }.
 */
export function mergeImpressionChanges(freshImpression, changes, freshStatus) {
  if (!changes) return { value: null };
  const base = statusCleanedImpression(freshImpression, freshStatus);
  const merged = {
    summary: base.summary,
    moods: 'moods' in changes ? uniqueValues(changes.moods) : base.moods,
    pace: 'pace' in changes ? (changes.pace ?? null) : base.pace,
    worked: 'worked' in changes ? uniqueValues(changes.worked) : base.worked,
    dragged: 'dragged' in changes ? uniqueValues(changes.dragged) : base.dragged,
    dnf_reason: 'dnf_reason' in changes ? (changes.dnf_reason ?? null) : base.dnf_reason,
    keep: 'keep' in changes ? (changes.keep ?? null) : base.keep
  };
  const error = validateImpression(merged, freshStatus);
  if (error) return { error };
  if (sameImpressionValues(merged, base)) return { value: null };
  return { value: merged };
}

function buildScalarWrapUpFields(draft, current = {}) {
  const body = {};
  const nextRating = draft?.rating ?? null;
  const prevRating = current?.rating ?? null;
  if (nextRating !== prevRating) {
    Object.assign(body, buildRatingPayload(nextRating));
  }
  const nextReflection = String(draft?.reflection ?? '');
  const prevReflection = String(current?.reflection ?? '');
  if (nextReflection !== prevReflection) {
    body.reflection = nextReflection;
  }
  return body;
}

/**
 * Builds the minimal PUT /user-state body for the unified Wrap-Up / Impression sheet.
 * Only changed fields are included so untouched impressions remain unlocked
 * for background extraction and untouched ratings/notes/summaries are never clobbered.
 * Returns null when nothing changed.
 */
export function buildWrapUpPayload(status, draft, current = {}) {
  const body = buildScalarWrapUpFields(draft, current);
  const changes = diffImpressionChanges(status, draft, current?.impression);
  if (changes) {
    const merged = mergeImpressionChanges(current?.impression, changes, status);
    if (merged.value) body.impression = merged.value;
  }
  return Object.keys(body).length > 0 ? body : null;
}

/** Commit a disposition and open the wrap-up sheet only after Read/DNF and today's outcome run succeed. */
export async function chooseStatus(session, status) {
  const opensSheet = status === 'read' || status === 'dnf';
  // The wrap-up sheet itself confirms Read/DNF so a redundant bottom toast doesn't overlap it.
  const pending = session.setStatus(status, { toast: !opensSheet });
  if (!opensSheet || !pending) return null;
  const err = await pending;
  return err ? null : status;
}

/** YYYY-MM-DD in the browser's local time zone (not UTC). */
export function localDateString(date = new Date()) {
  const pad = (n) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

/**
 * Read-run form values. A new read is a finished read with blank dates and an
 * unspecified format; editing loads the run's saved dates and format.
 */
export function readRunFormValues(run) {
  if (run) {
    return {
      status: run.status,
      format: run.format ?? '',
      started_at: run.started_at ?? '',
      finished_at: run.finished_at ?? ''
    };
  }
  return { status: 'finished', format: '', started_at: '', finished_at: '' };
}

// Orders loads against mutations per work: a load result applies only when it is
// that work's newest request, still for the displayed work, and no mutation for that
// work is queued or in flight (its follow-up refresh supersedes it).
function createDetailSync() {
  const seqs = new Map();
  const pending = new Map();
  const bump = (workId) => {
    const n = (seqs.get(workId) ?? 0) + 1;
    seqs.set(workId, n);
    return n;
  };
  return {
    startLoad: (workId) => ({ seq: bump(workId), workId }),
    startMutation(workId) {
      bump(workId);
      pending.set(workId, (pending.get(workId) ?? 0) + 1);
    },
    endMutation(workId) {
      const n = (pending.get(workId) ?? 1) - 1;
      if (n > 0) pending.set(workId, n);
      else pending.delete(workId);
    },
    isPending: (workId) => pending.has(workId),
    accepts: (token, currentWorkId) =>
      token.workId === currentWorkId && token.seq === seqs.get(token.workId) && !pending.has(token.workId)
  };
}

const errorMessage = (err, fallback) => (err instanceof Error && err.message ? err.message : fallback);

function isManualPhysicalCopy(copy, viewerUserId) {
  if (!copy || !isPhysicalFormat(copy.format)) return false;
  if (String(copy.audiobookshelf_url ?? '').trim()) return false;
  const ownerId = String(copy.owner_user_id ?? '').trim();
  return viewerUserId ? ownerId === viewerUserId : true;
}

/**
 * Returns the caller's displayed manual hardcover/paperback copies in the
 * exact shape expected by POST /api/v1/works/{id}/leave-tbr.
 */
export function manualPhysicalCopies(detail) {
  const copies = Array.isArray(detail?.copies) ? detail.copies : [];
  const viewerUserId = String(detail?.user_book?.user_id ?? '').trim();
  return copies
    .filter((copy) => isManualPhysicalCopy(copy, viewerUserId))
    .map((copy) => ({
      id: copy.id,
      format: copy.format,
      quantity: Number(copy.quantity ?? 1)
    }));
}

function joinNaturalList(items) {
  if (items.length <= 1) return items[0] ?? '';
  if (items.length === 2) return `${items[0]} and ${items[1]}`;
  return `${items.slice(0, -1).join(', ')}, and ${items[items.length - 1]}`;
}

function hasPersonalHistoryOrAnnotations(detail) {
  const ub = detail?.user_book;
  if (Array.isArray(detail?.read_runs) && detail.read_runs.length > 0) return true;
  if (ub?.rating !== undefined && ub?.rating !== null) return true;
  if (String(ub?.reflection ?? '').trim()) return true;
  if (Array.isArray(ub?.tags) && ub.tags.length > 0) return true;
  return hasSavedImpression(ub);
}

function formatCopyItem(copy) {
  return copy.quantity > 1 ? `${copy.format} ×${copy.quantity}` : copy.format;
}

/**
 * Builds the shared in-app confirmation copy and confirmed print inventory
 * for taking an active TBR book off TBR.
 */
export function buildLeaveTBRConfirm(detail) {
  const copies = manualPhysicalCopies(detail);
  const workTitle = String(detail?.title ?? '').trim() || 'this book';
  const confirmLabel = 'Remove from TBR';
  const title = 'Remove from TBR?';

  if (copies.length > 0) {
    const noun = copies.length === 1 ? 'copy' : 'copies';
    const list = joinNaturalList(copies.map(formatCopyItem));
    return {
      title,
      message: `Taking “${workTitle}” off TBR will clear its TBR status and remove your ${list} ${noun}. Digital copies, managed audiobooks, and other users’ copies are kept.`,
      confirmLabel,
      copies
    };
  }

  const allCopies = Array.isArray(detail?.copies) ? detail.copies : [];
  if (allCopies.length > 0) {
    return {
      title,
      message: `Taking “${workTitle}” off TBR will clear its TBR status. Your digital and managed audiobook copies are kept.`,
      confirmLabel,
      copies
    };
  }

  if (hasPersonalHistoryOrAnnotations(detail)) {
    return {
      title,
      message: `Taking “${workTitle}” off TBR will clear its TBR status while keeping your reading history, rating, notes, impression, and tags.`,
      confirmLabel,
      copies
    };
  }

  return {
    title,
    message: `Taking “${workTitle}” off TBR will clear its TBR status and remove it from your Wishlist and Shelf. Shared catalog data and other users’ entries are kept.`,
    confirmLabel,
    copies
  };
}

/**
 * Book Detail state machine shared by the drawer and its tests.
 * request(path, init) performs API calls; onUpdate(state) receives every new snapshot;
 * onChanged() notifies parents after any mutation; onDisappeared(workId) notifies when
 * a leave-TBR removes the displayed work from the caller's Shelf; notify = { success(msg), error(err) }.
 */
export function createDetailSession({ request, onUpdate, onChanged = () => {}, onDisappeared = () => {}, notify }) {
  const sync = createDetailSync();
  let state = { workId: null, detail: null, loading: false, error: '', rating: null, status: 'none' };
  const set = (patch) => {
    state = { ...state, ...patch };
    onUpdate(state);
  };
  const userStatePath = (id) => `/api/v1/works/${encodeURIComponent(id)}/user-state`;
  const putUserState = (id, body) => request(userStatePath(id), { method: 'PUT', body: JSON.stringify(body) });

  async function refresh(id) {
    const token = sync.startLoad(id);
    if (id === state.workId) set({ loading: true });
    let detail;
    try {
      detail = await request(`/api/v1/works/${encodeURIComponent(id)}`);
    } catch (err) {
      if (sync.accepts(token, state.workId)) set({ loading: false, error: errorMessage(err, 'Could not load book') });
      return;
    }
    if (!sync.accepts(token, state.workId)) return;
    const ub = detail.user_book;
    set({ detail, loading: false, rating: ub?.rating ?? null, status: ub?.status ?? 'none' });
  }

  function report(id, err) {
    if (id === state.workId) set({ error: errorMessage(err, 'Request failed') });
    else notify.error(err);
  }

  async function settle(id, { refresh: shouldRefresh = true } = {}) {
    if (shouldRefresh && id === state.workId && !sync.isPending(id)) await refresh(id);
    onChanged();
  }

  async function tracked(id, action) {
    sync.startMutation(id);
    try {
      await action();
    } finally {
      sync.endMutation(id);
    }
  }

  /** Runs a mutation, then refreshes the work and notifies parents. Returns the error, if any. */
  async function mutate(id, action, success, { report: inline = true } = {}) {
    if (inline && id === state.workId) set({ error: '' });
    let failure = null;
    try {
      await tracked(id, action);
    } catch (err) {
      failure = err;
    }
    if (failure && inline) report(id, failure);
    else if (!failure && success) notify.success(success);
    await settle(id);
    return failure;
  }

  // Personal user-state writes run in a per-work FIFO so they land in click order and an
  // explicit Read is never coalesced away. Each counts as pending from the moment it is
  // queued, so no refresh can restore an older value over a newer optimistic choice.
  const queues = new Map();
  const queuedKinds = new Map();
  function enqueue(id, kind, task, { success, onSuccess = () => {}, inline = true, showToast = true } = {}) {
    const kindKey = `${id}:${kind}`;
    sync.startMutation(id);
    queuedKinds.set(kindKey, (queuedKinds.get(kindKey) ?? 0) + 1);
    const send = async () => {
      let err = null;
      let result = null;
      try {
        result = await task();
      } catch (e) {
        err = e;
      }
      sync.endMutation(id);
      const laterSameKind = queuedKinds.get(kindKey) - 1;
      if (laterSameKind > 0) queuedKinds.set(kindKey, laterSameKind);
      else queuedKinds.delete(kindKey);
      let skipRefresh = false;
      if (err && inline) report(id, err);
      else if (!err) {
        skipRefresh = onSuccess(result) === false;
        if (result !== null && showToast && !laterSameKind) notify.success(success);
      }
      return { err, skipRefresh };
    };
    // Send at once when idle; otherwise wait behind this work's earlier saves.
    const prev = queues.get(id);
    const run = prev ? prev.then(send) : send();
    queues.set(id, run);
    return run.then(async ({ err, skipRefresh }) => {
      if (queues.get(id) === run) queues.delete(id);
      await settle(id, { refresh: !skipRefresh });
      return err;
    });
  }
  function enqueueUserState(id, kind, body, success, onSuccess = () => {}, inline = true, showToast = true) {
    return enqueue(
      id,
      kind,
      async () => {
        const sent = typeof body === 'function' ? await body() : body;
        if (sent !== null) await putUserState(id, sent);
        return sent;
      },
      { success, onSuccess, inline, showToast }
    );
  }

  return {
    open(id) {
      const fresh = state.detail?.id === id ? {} : { detail: null, rating: null, status: 'none' };
      set({ workId: id, error: '', ...fresh });
      return refresh(id);
    },
    close() {
      set({ workId: null, detail: null, loading: false, error: '', rating: null, status: 'none' });
    },
    setError(message) {
      set({ error: message });
    },
    setRating(value) {
      const id = state.detail?.id;
      if (!id) return;
      set({ rating: value, error: '' });
      return enqueueUserState(id, 'rating', buildRatingPayload(value), value === null ? 'Rating cleared' : `Rated ${formatRating(value)}`);
    },
    setStatus(status, { toast = true } = {}) {
      const id = state.detail?.id;
      // Read and DNF always send: the server is idempotent and backfills history for legacy status-only entries.
      if (!id || (status === state.status && status !== 'read' && status !== 'dnf')) return;
      set({ status, error: '' });
      const label = statusLabel(status);
      return enqueueUserState(id, 'status', buildStatusPayload(status), label ? `Marked ${label}` : 'Status cleared', () => {}, true, toast);
    },
    leaveTBR(copies = [], { workId: targetId = state.detail?.id } = {}) {
      const id = targetId;
      if (!id) return Promise.resolve(null);
      const payload = {
        copies: copies.map((copy) => ({
          id: copy.id,
          format: copy.format,
          quantity: Number(copy.quantity ?? 1)
        }))
      };
      return enqueue(
        id,
        'leave_tbr',
        () => request(`/api/v1/works/${encodeURIComponent(id)}/leave-tbr`, {
          method: 'POST',
          body: JSON.stringify(payload)
        }),
        {
          success: 'Removed from TBR',
          inline: false,
          onSuccess: (res) => {
            if (res?.visible === false) {
              if (id === state.workId) onDisappeared(id);
              return false;
            }
            return true;
          }
        }
      );
    },
    saveWrapUp(status, draft, openingImpression) {
      const id = state.detail?.id;
      if (!id) return Promise.resolve(null);
      const scalarBody = buildScalarWrapUpFields(draft, {
        rating: state.rating,
        reflection: state.detail?.user_book?.reflection ?? ''
      });
      const baseImpression = openingImpression !== undefined ? openingImpression : state.detail?.user_book?.impression;
      const changes = diffImpressionChanges(status, draft, baseImpression);
      if (!changes && Object.keys(scalarBody).length === 0) return Promise.resolve(null);

      const resolveBody = changes
        ? async () => {
            const fresh = await request(`/api/v1/works/${encodeURIComponent(id)}`);
            const freshStatus = fresh?.user_book?.status ?? status;
            const merged = mergeImpressionChanges(fresh?.user_book?.impression, changes, freshStatus);
            if (merged.error) throw new Error(merged.error);
            const payload = merged.value ? { ...scalarBody, impression: merged.value } : scalarBody;
            return Object.keys(payload).length > 0 ? payload : null;
          }
        : scalarBody;

      return enqueueUserState(id, 'wrapup', resolveBody, 'Saved', (sent) => {
        if (!sent || state.workId !== id) return;
        const done = { error: '' };
        if (('rating' in sent || 'clear_rating' in sent) && !queuedKinds.has(`${id}:rating`)) {
          done.rating = draft?.rating ?? null;
        }
        set(done);
      }, false);
    },
    mutate
  };
}
