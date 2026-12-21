/**
 * Book Detail request, draft and default helpers shared by BookDetailDrawer.
 * Pure or closure-only so Node tests exercise the same code the drawer runs.
 */
import { formatRating, parseCommaList, statusLabel } from './format.mjs';

export const DRAFT_FIELDS = ['tags', 'moods', 'pace', 'review', 'notes'];

const normalizers = {
  tags: (v) => parseCommaList(v).join(', '),
  moods: (v) => parseCommaList(v).join(', '),
  pace: (v) => String(v ?? '').trim(),
  review: (v) => String(v ?? ''),
  notes: (v) => String(v ?? '')
};

/** Editable personal text fields derived from a saved user_book. */
export function personalDraftFromUserBook(userBook) {
  return {
    tags: (userBook?.tags ?? []).join(', '),
    moods: (userBook?.moods ?? []).join(', '),
    pace: userBook?.pace ?? '',
    review: userBook?.review ?? '',
    notes: userBook?.private_notes ?? ''
  };
}

function sameField(field, a, b) {
  return normalizers[field](a) === normalizers[field](b);
}

/** True when any draft field differs (after normalization) from the saved baseline. */
export function isDraftDirty(draft, baseline) {
  return DRAFT_FIELDS.some((f) => !sameField(f, draft?.[f], baseline?.[f]));
}

/** True when the saved user_book has any personal text worth showing. */
export function hasPersonalDetails(userBook) {
  const d = personalDraftFromUserBook(userBook);
  return DRAFT_FIELDS.some((f) => normalizers[f](d[f]).trim() !== '');
}

/**
 * Applies a refreshed same-work user_book to the current draft.
 * Clean fields take the new saved value; dirty fields keep the user's text unless
 * the server now holds the same value (e.g. the save just landed).
 */
export function mergeRefreshedDraft(draft, baseline, userBook) {
  const next = personalDraftFromUserBook(userBook);
  const merged = {};
  for (const f of DRAFT_FIELDS) {
    const clean = sameField(f, draft?.[f], baseline?.[f]);
    merged[f] = clean || sameField(f, draft?.[f], next[f]) ? next[f] : draft[f];
  }
  return { draft: merged, baseline: next };
}

/** Notes & details PUT body. Never carries rating so it cannot overwrite a newer rating save. */
export function buildNotesPayload(draft) {
  return {
    review: String(draft?.review ?? ''),
    private_notes: String(draft?.notes ?? ''),
    pace: String(draft?.pace ?? '').trim(),
    tags: parseCommaList(draft?.tags),
    moods: parseCommaList(draft?.moods)
  };
}

/** Rating-only PUT body: a quarter-star value, or clear_rating for null. */
export function buildRatingPayload(value) {
  return value === null || value === undefined ? { clear_rating: true } : { rating: value };
}

/** Status PUT body. An explicit Read also records a completed read in history. */
export function buildStatusPayload(status) {
  return status === 'read' ? { status: 'read', log_completion: true } : { status };
}

/** YYYY-MM-DD in the browser's local time zone (not UTC). */
export function localDateString(date = new Date()) {
  const pad = (n) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

/**
 * Read-run form values. A new read defaults to a finished read today with the
 * book's known page count; editing keeps the run's saved values.
 */
export function readRunFormValues(run, pageCount, today = new Date()) {
  if (run) {
    return {
      status: run.status,
      format: run.format || 'hardcover',
      started_at: run.started_at ?? '',
      finished_at: run.finished_at ?? '',
      pages_read: run.pages_read ? String(run.pages_read) : ''
    };
  }
  return {
    status: 'finished',
    format: 'hardcover',
    started_at: '',
    finished_at: localDateString(today),
    pages_read: pageCount ? String(pageCount) : ''
  };
}

// Orders loads against mutations: a load result applies only when it is the newest
// request, still for the displayed work, and no mutation for that work is in flight
// (that mutation's follow-up refresh supersedes it).
function createDetailSync() {
  let seq = 0;
  const pending = new Map();
  return {
    startLoad: (workId) => ({ seq: ++seq, workId }),
    startMutation(workId) {
      seq += 1;
      pending.set(workId, (pending.get(workId) ?? 0) + 1);
    },
    endMutation(workId) {
      const n = (pending.get(workId) ?? 1) - 1;
      if (n > 0) pending.set(workId, n);
      else pending.delete(workId);
    },
    isPending: (workId) => pending.has(workId),
    accepts: (token, currentWorkId) =>
      token.seq === seq && token.workId === currentWorkId && !pending.has(token.workId)
  };
}

// Serializes saves so rapid changes cannot land out of order: while one save is in
// flight only the newest item is kept and sent next. onSettled(item, err, superseded).
function createLatestSaver(send, onSettled) {
  let running = false;
  let queued = null;
  return async function save(item) {
    if (running) {
      queued = item;
      return;
    }
    running = true;
    let current = item;
    while (current) {
      let err = null;
      try {
        await send(current);
      } catch (e) {
        err = e;
      }
      const next = queued;
      queued = null;
      await onSettled(current, err, Boolean(next));
      current = next;
    }
    running = false;
  };
}

const errorMessage = (err, fallback) => (err instanceof Error && err.message ? err.message : fallback);

function emptyPersonal() {
  const draft = personalDraftFromUserBook(null);
  return { draft, baseline: { ...draft }, rating: null, status: 'none' };
}

/**
 * Book Detail state machine shared by the drawer and its tests.
 * request(path, init) performs API calls; onUpdate(state) receives every new snapshot;
 * onChanged() notifies parents after any mutation; notify = { success(msg), error(err) }.
 */
export function createDetailSession({ request, onUpdate, onChanged = () => {}, notify }) {
  const sync = createDetailSync();
  let state = { workId: null, detail: null, loading: false, error: '', savingNotes: false, ...emptyPersonal() };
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
    const personal = state.detail?.id === id
      ? mergeRefreshedDraft(state.draft, state.baseline, ub)
      : { draft: personalDraftFromUserBook(ub), baseline: personalDraftFromUserBook(ub) };
    set({ detail, loading: false, ...personal, rating: ub?.rating ?? null, status: ub?.status ?? 'none' });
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

  const latestUserState = () => createLatestSaver(
    (item) => tracked(item.workId, () => putUserState(item.workId, item.body)),
    async (item, err, superseded) => {
      if (err) report(item.workId, err);
      else if (!superseded) notify.success(item.success);
      if (!superseded) await settle(item.workId);
    }
  );
  const saveRating = latestUserState();
  const saveStatus = latestUserState();

  return {
    open(id) {
      const fresh = state.detail?.id === id ? {} : { detail: null, ...emptyPersonal() };
      set({ workId: id, error: '', savingNotes: false, ...fresh });
      return refresh(id);
    },
    close() {
      set({ workId: null, detail: null, loading: false, error: '', savingNotes: false, ...emptyPersonal() });
    },
    setError(message) {
      set({ error: message });
    },
    setDraftField(field, value) {
      if (!DRAFT_FIELDS.includes(field)) throw new Error(`unknown draft field: ${field}`);
      set({ draft: { ...state.draft, [field]: value } });
    },
    setRating(value) {
      const id = state.detail?.id;
      if (!id) return;
      set({ rating: value, error: '' });
      return saveRating({
        workId: id,
        body: buildRatingPayload(value),
        success: value === null ? 'Rating cleared' : `Rated ${formatRating(value)}`
      });
    },
    setStatus(status) {
      const id = state.detail?.id;
      // Read always sends: the server is idempotent and backfills history for status-only Reads.
      if (!id || (status === state.status && status !== 'read')) return;
      set({ status, error: '' });
      return saveStatus({ workId: id, body: buildStatusPayload(status), success: `Marked ${statusLabel(status)}` });
    },
    async saveNotes() {
      const id = state.detail?.id;
      if (!id || state.savingNotes || !isDraftDirty(state.draft, state.baseline)) return false;
      set({ savingNotes: true });
      const err = await mutate(id, () => putUserState(id, buildNotesPayload(state.draft)), 'Saved notes & details');
      if (id === state.workId) set({ savingNotes: false });
      return !err;
    },
    mutate
  };
}
