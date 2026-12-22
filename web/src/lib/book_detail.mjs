/**
 * Book Detail request and default helpers shared by BookDetailDrawer.
 * Pure or closure-only so Node tests exercise the same code the drawer runs.
 */
import { formatRating, statusLabel } from './format.mjs';
import { statusCleanedImpression, uniqueValues, validateImpression } from './impression.mjs';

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
 * Read-run form values. A new read defaults to a finished read today with the
 * book's known page count and an unspecified format; editing keeps the run's
 * saved values, including an unspecified format.
 */
export function readRunFormValues(run, pageCount, today = new Date()) {
  if (run) {
    return {
      status: run.status,
      format: run.format ?? '',
      started_at: run.started_at ?? '',
      finished_at: run.finished_at ?? '',
      pages_read: run.pages_read === null || run.pages_read === undefined ? '' : String(run.pages_read)
    };
  }
  return {
    status: 'finished',
    format: '',
    started_at: '',
    finished_at: localDateString(today),
    pages_read: pageCount ? String(pageCount) : ''
  };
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

/**
 * Book Detail state machine shared by the drawer and its tests.
 * request(path, init) performs API calls; onUpdate(state) receives every new snapshot;
 * onChanged() notifies parents after any mutation; notify = { success(msg), error(err) }.
 */
export function createDetailSession({ request, onUpdate, onChanged = () => {}, notify }) {
  const sync = createDetailSync();
  let state = { workId: null, detail: null, loading: false, error: '', rating: null, status: 'none' };
  const set = (patch) => {
    state = { ...state, ...patch };
    onUpdate(state);
  };
  const userStatePath = (id) => `/api/v1/works/${id}/user-state`;
  const putUserState = (id, body) => request(userStatePath(id), { method: 'PUT', body: JSON.stringify(body) });

  async function refresh(id) {
    const token = sync.startLoad(id);
    if (id === state.workId) set({ loading: true });
    let detail;
    try {
      detail = await request(`/api/v1/works/${id}`);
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

  async function settle(id) {
    if (id === state.workId && !sync.isPending(id)) await refresh(id);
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

  // Personal user-state PUTs run in a per-work FIFO so they land in click order and an
  // explicit Read is never coalesced away. Each counts as pending from the moment it is
  // queued, so no refresh can restore an older value over a newer optimistic choice.
  const queues = new Map();
  const queuedKinds = new Map();
  function enqueueUserState(id, kind, body, success, onSuccess = () => {}, inline = true, showToast = true) {
    const kindKey = `${id}:${kind}`;
    sync.startMutation(id);
    queuedKinds.set(kindKey, (queuedKinds.get(kindKey) ?? 0) + 1);
    const send = async () => {
      let err = null;
      let sent = null;
      try {
        sent = typeof body === 'function' ? await body() : body;
        if (sent !== null) await putUserState(id, sent);
      } catch (e) {
        err = e;
      }
      sync.endMutation(id);
      const laterSameKind = queuedKinds.get(kindKey) - 1;
      if (laterSameKind > 0) queuedKinds.set(kindKey, laterSameKind);
      else queuedKinds.delete(kindKey);
      if (err && inline) report(id, err);
      else if (!err) {
        onSuccess(sent);
        if (sent !== null && showToast && !laterSameKind) notify.success(success);
      }
      return err;
    };
    // Send at once when idle; otherwise wait behind this work's earlier saves.
    const prev = queues.get(id);
    const run = prev ? prev.then(send) : send();
    queues.set(id, run);
    return run.then(async (err) => {
      if (queues.get(id) === run) queues.delete(id);
      await settle(id);
      return err;
    });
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
      return enqueueUserState(id, 'status', buildStatusPayload(status), `Marked ${statusLabel(status)}`, () => {}, true, toast);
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
            const fresh = await request(`/api/v1/works/${id}`);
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
