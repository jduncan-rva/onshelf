import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildNotesPayload,
  buildRatingPayload,
  buildStatusPayload,
  buildWrapUpPayload,
  chooseStatus,
  createDetailSession,
  diffImpressionChanges,
  hasPersonalDetails,
  isDraftDirty,
  localDateString,
  mergeImpressionChanges,
  mergeRefreshedDraft,
  personalDraftFromUserBook,
  readRunFormValues
} from './book_detail.mjs';
import { buildReadRunPayload } from './book_workflows.mjs';

function deferred() {
  let resolve, reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

function work(id, userBook = {}, extra = {}) {
  return {
    id,
    title: `Book ${id}`,
    page_count: 320,
    user_book: { status: 'none', reflection: '', tags: [], ...userBook },
    read_runs: [],
    ...extra
  };
}

// Harness: every request is held until the test resolves it, so ordering is explicit.
function harness() {
  const calls = [];
  const toasts = [];
  const errors = [];
  let changed = 0;
  let state;
  const session = createDetailSession({
    request: (path, init = {}) => {
      const d = deferred();
      calls.push({ path, method: init.method ?? 'GET', body: init.body ? JSON.parse(init.body) : undefined, ...d });
      return d.promise;
    },
    onUpdate: (s) => { state = s; },
    onChanged: () => { changed += 1; },
    notify: { success: (m) => toasts.push(m), error: (e) => errors.push(e.message) }
  });
  const flush = () => new Promise((r) => setImmediate(r));
  const pending = (method, path) => calls.find((c) => !c.done && c.method === method && (!path || c.path === path));
  async function answer(method, path, value) {
    const call = pending(method, path);
    assert.ok(call, `no pending ${method} ${path ?? ''}; calls: ${calls.map((c) => `${c.done ? 'x' : ''}${c.method} ${c.path}`).join(', ')}`);
    call.done = true;
    if (value instanceof Error) call.reject(value);
    else call.resolve(value);
    await flush();
    return call;
  }
  return { session, calls, toasts, errors, get state() { return state; }, get changed() { return changed; }, answer, flush };
}

test('payload builders keep rating, notes and status saves separate', () => {
  assert.deepEqual(buildRatingPayload(3.75), { rating: 3.75 });
  assert.deepEqual(buildRatingPayload(null), { clear_rating: true });
  assert.deepEqual(buildStatusPayload('read'), { status: 'read', log_completion: true });
  assert.deepEqual(buildStatusPayload('reading'), { status: 'reading' });
  const notes = buildNotesPayload({ tags: 'cozy, Cozy, re-read ', reflection: 'Loved it' });
  assert.deepEqual(notes, { reflection: 'Loved it', tags: ['cozy', 're-read'] });
  assert.equal('rating' in notes || 'clear_rating' in notes, false);
});

test('draft dirtiness normalizes lists and merge keeps only dirty user text', () => {
  const saved = { tags: ['cozy'], reflection: 'Old' };
  const baseline = personalDraftFromUserBook(saved);
  assert.equal(isDraftDirty({ ...baseline, tags: 'cozy ,' }, baseline), false);
  assert.equal(hasPersonalDetails(saved), true);
  assert.equal(hasPersonalDetails({ tags: [], reflection: '' }), false);
  const draft = { ...baseline, reflection: 'New thoughts' };
  const refreshed = { tags: ['new'], reflection: 'Old' };
  const merged = mergeRefreshedDraft(draft, baseline, refreshed);
  assert.equal(merged.draft.reflection, 'New thoughts');
  assert.equal(merged.draft.tags, 'new');
  assert.equal(isDraftDirty(merged.draft, merged.baseline), true);
  assert.equal(isDraftDirty(mergeRefreshedDraft(draft, baseline, { ...saved, reflection: 'New thoughts' }).draft, { ...baseline, reflection: 'New thoughts' }), false);

});

test('new read form defaults to local today and page count; edits keep saved values', () => {
  const lateEvening = new Date(2026, 11, 31, 23, 30);
  assert.equal(localDateString(lateEvening), '2026-12-31');
  assert.deepEqual(readRunFormValues(null, 412, lateEvening), {
    status: 'finished', format: '', started_at: '', finished_at: '2026-12-31', pages_read: '412'
  });
  assert.equal(readRunFormValues(null, undefined, lateEvening).pages_read, '');
  const completion = { status: 'finished', format: '', started_at: '', finished_at: '2026-12-01', pages_read: 0 };
  const form = readRunFormValues(completion, 412, lateEvening);
  assert.equal(form.format, '', 'auto-logged run keeps an unspecified format');
  assert.equal(form.pages_read, '0');
  const { payload } = buildReadRunPayload({ ...form, finished_at: '2026-11-30', duration_hours: '', duration_minutes: '' }, completion);
  assert.deepEqual(payload, { status: 'finished', format: '', started_at: '', finished_at: '2026-11-30', pages_read: 0, duration_seconds: null });
  assert.deepEqual(readRunFormValues({ status: 'dnf', format: 'ebook', started_at: '2025-01-02', finished_at: '', pages_read: 40 }, 412, lateEvening), {
    status: 'dnf', format: 'ebook', started_at: '2025-01-02', finished_at: '', pages_read: '40'
  });
});

test('rating saves immediately, clears via clear_rating, and never touches dirty notes', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', '/api/v1/works/w1', work('w1', { reflection: 'Saved review' }));
  h.session.setDraftField('tags', 'typing…');

  h.session.setRating(4.25);
  assert.equal(h.state.rating, 4.25);
  const put = h.calls.at(-1);
  assert.deepEqual([put.method, put.path, put.body], ['PUT', '/api/v1/works/w1/user-state', { rating: 4.25 }]);
  await h.answer('PUT', undefined, {});
  h.session.setDraftField('reflection', 'Edited during refresh');
  await h.answer('GET', '/api/v1/works/w1', work('w1', { rating: 4.25, reflection: 'Saved review' }));
  assert.deepEqual(h.toasts, ['Rated 4.25']);
  assert.equal(h.state.draft.tags, 'typing…');
  assert.equal(h.state.draft.reflection, 'Edited during refresh');
  assert.equal(h.changed, 1);

  h.session.setRating(null);
  assert.deepEqual(h.calls.at(-1).body, { clear_rating: true });
});

test('rapid ratings run in click order and only the last success toasts', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1'));
  h.session.setRating(1);
  h.session.setRating(2);
  h.session.setRating(3.5);
  assert.equal(h.calls.filter((c) => c.method === 'PUT').length, 1, 'later values wait for the in-flight save');
  await h.answer('PUT', undefined, {});
  await h.answer('PUT', undefined, {});
  await h.answer('PUT', undefined, {});
  assert.deepEqual(h.calls.filter((c) => c.method === 'PUT').map((c) => c.body.rating), [1, 2, 3.5]);
  assert.equal(h.calls.filter((c) => c.method === 'GET').length, 2, 'one refresh after the queue drains');
  await h.answer('GET', undefined, work('w1', { rating: 3.5 }));
  assert.equal(h.state.rating, 3.5);
  assert.deepEqual(h.toasts, ['Rated 3.5']);
});

test('a rating or status chosen during the follow-up refresh is sent and not reverted', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1'));
  h.session.setRating(2);
  await h.answer('PUT', undefined, {});
  const followUp = h.calls.at(-1);
  assert.equal(followUp.method, 'GET');

  h.session.setRating(4);
  h.session.setStatus('read');
  await h.answer('GET', followUp.path, work('w1', { rating: 2 }));
  assert.equal(h.state.rating, 4, 'stale follow-up refresh does not revert the newer choice');
  assert.equal(h.state.status, 'read');
  await h.answer('PUT', undefined, {});
  await h.answer('PUT', undefined, {});
  const puts = h.calls.filter((c) => c.method === 'PUT').map((c) => c.body);
  assert.deepEqual(puts, [{ rating: 2 }, { rating: 4 }, { status: 'read', log_completion: true }]);
  await h.answer('GET', undefined, work('w1', { rating: 4, status: 'read' }));
  assert.equal(h.state.rating, 4);
  assert.equal(h.state.status, 'read');
});

test('queued saves on one work and the load of another both survive', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', '/api/v1/works/w1', work('w1'));
  h.session.setRating(1);
  h.session.setStatus('read');
  h.session.open('w2');
  await h.answer('PUT', '/api/v1/works/w1/user-state', {});
  assert.deepEqual(h.calls.filter((c) => c.method === 'PUT').map((c) => c.body), [{ rating: 1 }, { status: 'read', log_completion: true }], 'queued Read on w1 still sent');
  await h.answer('GET', '/api/v1/works/w2', work('w2', { rating: 5 }));
  assert.equal(h.state.detail.id, 'w2', 'w1 queue activity does not invalidate the w2 load');
  h.session.setRating(4.5);
  await h.answer('PUT', '/api/v1/works/w1/user-state', {});
  await h.answer('PUT', '/api/v1/works/w2/user-state', {});
  assert.deepEqual(h.toasts, ['Rated 1.0', 'Marked Read', 'Rated 4.5']);
  assert.equal(h.calls.filter((c) => c.path === '/api/v1/works/w1').length, 1, 'no refresh for the closed work');
});

test('failed rating reports inline and the refresh restores the saved value', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1', { rating: 2 }));
  h.session.setRating(5);
  await h.answer('PUT', undefined, new Error('server down'));
  assert.equal(h.state.error, 'server down');
  assert.deepEqual(h.toasts, []);
  await h.answer('GET', undefined, work('w1', { rating: 2 }));
  assert.equal(h.state.rating, 2);
});

test('status Read logs completion and a stale load cannot overwrite the newer state', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1', { status: 'tbr' }));
  h.session.setStatus('tbr');
  assert.equal(h.calls.length, 1, 're-selecting the current status is a no-op');

  h.session.mutate('w1', () => Promise.resolve(), null); // e.g. an earlier quick action refreshing
  await h.flush();
  const staleLoad = h.calls.at(-1);
  h.session.setStatus('read');
  assert.equal(h.state.status, 'read');
  assert.deepEqual(h.calls.at(-1).body, { status: 'read', log_completion: true });
  await h.answer('GET', staleLoad.path, work('w1', { status: 'tbr' }));
  assert.equal(h.state.status, 'read', 'load started before the status save is ignored');
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'read' }, { read_runs: [{ id: 'r1', status: 'finished' }] }));
  assert.equal(h.state.detail.read_runs.length, 1);
  assert.deepEqual(h.toasts, ['Marked Read']);

  h.session.setStatus('read');
  assert.deepEqual(h.calls.at(-1).body, { status: 'read', log_completion: true }, 'Read re-activation still sends so legacy Reads gain history');
});

test('notes save omits rating, keeps typing done mid-request, and stays dirty on failure', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1', { rating: 4 }));
  assert.equal(await h.session.saveNotes(), false, 'clean draft does not save');

  h.session.setDraftField('reflection', 'First');
  const saving = h.session.saveNotes();
  assert.equal(h.state.savingNotes, true);
  const put = h.calls.at(-1);
  assert.equal('rating' in put.body || 'clear_rating' in put.body, false);
  h.session.setDraftField('tags', 'typed while saving');
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { rating: 4, reflection: 'First' }));
  assert.equal(await saving, true);
  assert.equal(h.state.draft.reflection, 'First');
  assert.equal(h.state.draft.tags, 'typed while saving');
  assert.equal(isDraftDirty(h.state.draft, h.state.baseline), true);

  const failing = h.session.saveNotes();
  await h.answer('PUT', undefined, new Error('nope'));
  await h.answer('GET', undefined, work('w1', { rating: 4, reflection: 'First' }));
  assert.equal(await failing, false);
  assert.equal(h.state.error, 'nope');
  assert.equal(h.state.draft.tags, 'typed while saving');
});

test('notes typed back to the old value while saving stay dirty; cross-work completion is ignored', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1', { reflection: 'Old' }));
  h.session.setDraftField('reflection', 'New');
  const saving = h.session.saveNotes();
  h.session.setDraftField('reflection', 'Old');
  h.session.setRating(3); // keeps the work pending so the refresh is delayed
  await h.answer('PUT', undefined, {});
  assert.equal(h.state.baseline.reflection, 'New', 'submitted snapshot is acknowledged as saved');
  assert.equal(isDraftDirty(h.state.draft, h.state.baseline), true);
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { reflection: 'New', rating: 3 }));
  assert.equal(await saving, true);
  assert.equal(h.state.draft.reflection, 'Old', 'later edit back to the former value survives');

  h.session.setDraftField('tags', 'w1 note');
  const other = h.session.saveNotes();
  h.session.open('w2');
  await h.answer('PUT', '/api/v1/works/w1/user-state', {});
  await h.answer('GET', '/api/v1/works/w2', work('w2'));
  assert.equal(await other, true);
  assert.equal(h.state.detail.id, 'w2');
  assert.deepEqual(h.state.baseline, personalDraftFromUserBook(work('w2').user_book), 'w1 acknowledgement does not touch w2');
});

test('failed notes save keeps the original baseline and draft', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1', { reflection: 'Old' }));
  h.session.setDraftField('reflection', 'New');
  const saving = h.session.saveNotes();
  await h.answer('PUT', undefined, new Error('nope'));
  assert.equal(h.state.baseline.reflection, 'Old');
  await h.answer('GET', undefined, work('w1', { reflection: 'Old' }));
  assert.equal(await saving, false);
  assert.equal(h.state.draft.reflection, 'New');
});

test('responses for a previous work never leak into the newly opened one', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', '/api/v1/works/w1', work('w1'));
  h.session.setDraftField('tags', 'w1 draft');
  h.session.setRating(3);

  h.session.open('w2');
  assert.equal(h.state.detail, null);
  assert.equal(h.state.draft.tags, '', 'draft is not carried to another record');
  await h.answer('PUT', '/api/v1/works/w1/user-state', new Error('w1 failed'));
  assert.deepEqual(h.errors, ['w1 failed'], 'other-work failures toast instead of showing inline');
  assert.equal(h.state.error, '');
  assert.equal(h.calls.filter((c) => c.path === '/api/v1/works/w1').length, 1, 'no refresh for a closed work');

  await h.answer('GET', '/api/v1/works/w2', work('w2', { tags: ['w2 saved'], rating: 1 }));
  assert.equal(h.state.detail.id, 'w2');
  assert.equal(h.state.draft.tags, 'w2 saved');
  assert.equal(h.state.rating, 1);
});


test('buildWrapUpPayload sends only changed fields, skips status-implied cleanup, and preserves summary and overflow', () => {
  const existing = { summary: 'Loved it', moods: ['reflective', 'dark'], pace: 'medium', worked: ['writing'], dragged: [], dnf_reason: null, keep: 'reread' };
  const baseDraft = { rating: 4, reflection: 'Old note', moods: ['reflective', 'dark'], pace: 'medium', worked: ['writing'], dragged: [], dnf_reason: null, keep: 'reread' };
  const current = { rating: 4, reflection: 'Old note', impression: existing, impression_overflow: { moods: ['bittersweet'], pace: null } };

  assert.equal(buildWrapUpPayload('read', baseDraft, current), null, 'unchanged draft is a no-op');
  assert.equal(buildWrapUpPayload('read', { ...baseDraft, moods: ['dark', 'reflective', 'dark'] }, current), null, 'reordered or duplicated identical moods do not lock');
  assert.deepEqual(buildWrapUpPayload('read', { ...baseDraft, rating: 4.5 }, current), { rating: 4.5 }, 'rating-only omits impression and reflection');
  assert.deepEqual(buildWrapUpPayload('read', { ...baseDraft, reflection: 'New note' }, current), { reflection: 'New note' }, 'note-only leaves impression untouched');

  // Status-implied cleanup (leaving DNF or entering DNF with reread) must NOT lock an unchanged impression.
  const dnfCurrent = { rating: 2, reflection: '', impression: { summary: 'Too bleak', moods: ['dark'], pace: 'slow', worked: [], dragged: ['pacing'], dnf_reason: 'pacing', keep: 'unhaul' } };
  const dnfClearedDraft = { rating: 2, reflection: '', moods: ['dark'], pace: 'slow', worked: [], dragged: ['pacing'], dnf_reason: null, keep: 'unhaul' };
  assert.equal(buildWrapUpPayload('read', dnfClearedDraft, dnfCurrent), null, 'leaving DNF without user edits does not lock');
  assert.deepEqual(buildWrapUpPayload('read', { ...dnfClearedDraft, reflection: 'Tried again' }, dnfCurrent), { reflection: 'Tried again' }, 'note-only after leaving DNF omits impression');
  assert.equal(buildWrapUpPayload('dnf', { ...baseDraft, keep: null }, current), null, 'entering DNF with cleared reread does not lock');

  const moodAndFacetPayload = buildWrapUpPayload('read', { ...baseDraft, moods: ['hopeful', 'hopeful'], pace: 'slow', worked: ['writing', 'atmosphere'], keep: 'one_and_done' }, current);
  assert.deepEqual(moodAndFacetPayload, {
    impression: { summary: 'Loved it', moods: ['hopeful'], pace: 'slow', worked: ['writing', 'atmosphere'], dragged: [], dnf_reason: null, keep: 'one_and_done' }
  });
  assert.equal('impression_overflow' in moodAndFacetPayload, false, 'overflow is never sent or overwritten');

  // DNF clears reread keep automatically and records dnf_reason while preserving summary and moods.
  assert.deepEqual(
    buildWrapUpPayload('dnf', { ...baseDraft, dnf_reason: 'pacing', keep: 'reread' }, current),
    {
      impression: { summary: 'Loved it', moods: ['reflective', 'dark'], pace: 'medium', worked: ['writing'], dragged: [], dnf_reason: 'pacing', keep: null }
    }
  );
  assert.deepEqual(
    buildWrapUpPayload('dnf', { rating: null, reflection: '', moods: [], pace: null, worked: [], dragged: [], dnf_reason: 'wrong_time', keep: 'unhaul' }, { rating: null, reflection: '', impression: null }),
    {
      impression: { summary: '', moods: [], pace: null, worked: [], dragged: [], dnf_reason: 'wrong_time', keep: 'unhaul' }
    }
  );
  // Omitting moods preserves existing moods.
  assert.deepEqual(
    buildWrapUpPayload('reading', { rating: 4, reflection: 'Old note', pace: 'fast', worked: ['writing'], dragged: [], dnf_reason: null, keep: 'reread' }, current),
    {
      impression: { summary: 'Loved it', moods: ['reflective', 'dark'], pace: 'fast', worked: ['writing'], dragged: [], dnf_reason: null, keep: 'reread' }
    }
  );
});

test('chooseStatus waits for Read/DNF status and run write and suppresses auto-open on failure', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1', { status: 'tbr' }));

  assert.equal(await chooseStatus(h.session, 'reading'), null);
  assert.deepEqual(h.calls.at(-1).body, { status: 'reading' });
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'reading' }));

  let resolved = false;
  const choosingRead = chooseStatus(h.session, 'read').then((v) => { resolved = true; return v; });
  assert.deepEqual(h.calls.at(-1).body, { status: 'read', log_completion: true });
  await h.flush();
  assert.equal(resolved, false, 'sheet waits for status/run PUT');
  await h.answer('PUT', undefined, {});
  await h.flush();
  assert.equal(resolved, false, 'sheet waits for refreshed work detail');
  await h.answer('GET', undefined, work('w1', { status: 'read' }, { read_runs: [{ id: 'r1', status: 'finished' }] }));
  assert.equal(await choosingRead, 'read');

  const failingDNF = chooseStatus(h.session, 'dnf');
  assert.deepEqual(h.calls.at(-1).body, { status: 'dnf', log_completion: true });
  await h.answer('PUT', undefined, new Error('status failed'));
  await h.answer('GET', undefined, work('w1', { status: 'read' }));
  assert.equal(await failingDNF, null, 'failed DNF write does not open wrap-up sheet');
  assert.equal(h.state.error, 'status failed');
  assert.equal(h.state.status, 'read');
});

test('on-demand and auto wrap-up saves merge chip edits into fresh state inside FIFO order without stale writes', async () => {
  const h = harness();
  const opening = { summary: 'Old summary', moods: ['reflective'], pace: 'medium', worked: [], dragged: [], dnf_reason: null, keep: null };
  const freshAfterExtraction = {
    summary: 'Fresh LLM summary',
    moods: ['reflective', 'tense'],
    pace: 'medium',
    worked: ['writing'],
    dragged: [],
    dnf_reason: null,
    keep: 'one_and_done'
  };
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1', { status: 'tbr', reflection: 'Old', impression: opening, impression_overflow: { moods: ['quirky'], pace: null } }));

  // Pure diff/merge checks against opening baseline and fresh server state.
  assert.equal(diffImpressionChanges('tbr', { moods: ['reflective'], pace: 'medium', worked: [], dragged: [], dnf_reason: null, keep: null }, opening), null);
  assert.deepEqual(
    diffImpressionChanges('tbr', { moods: ['reflective'], pace: 'fast', worked: [], dragged: [], dnf_reason: null, keep: null }, opening),
    { pace: 'fast' }
  );
  assert.deepEqual(
    mergeImpressionChanges(freshAfterExtraction, { pace: 'fast' }, 'tbr'),
    { value: { ...freshAfterExtraction, pace: 'fast' } }
  );
  assert.match(mergeImpressionChanges(freshAfterExtraction, { dragged: ['writing'] }, 'tbr').error, /cannot both/);
  assert.match(mergeImpressionChanges(freshAfterExtraction, { keep: 'reread' }, 'dnf').error, /DNF/);

  // On-demand save on TBR makes zero status/run write, re-fetches current state first,
  // merges only changed fields (preserving fresh summary & untouched fields), and sends ONE PUT.
  const getsBeforeChipEdit = h.calls.filter((c) => c.method === 'GET').length;
  const onDemand = h.session.saveWrapUp('tbr', {
    rating: 4.25,
    reflection: 'Notes so far',
    moods: ['reflective'],
    pace: 'fast',
    worked: [],
    dragged: [],
    dnf_reason: null,
    keep: null
  }, opening);
  h.session.setDraftField('reflection', 'Later edit');
  assert.equal(h.calls.filter((c) => c.method === 'PUT').length, 0, 'waits for fresh GET before PUT');
  assert.equal(h.calls.filter((c) => c.method === 'GET').length, getsBeforeChipEdit + 1, 're-fetches inside FIFO queue');
  await h.answer('GET', '/api/v1/works/w1', work('w1', {
    status: 'tbr', rating: null, reflection: 'Old',
    impression: freshAfterExtraction,
    impression_overflow: { moods: ['quirky'], pace: null }
  }));
  assert.deepEqual(h.calls.filter((c) => c.method === 'PUT').map((c) => c.body), [{
    rating: 4.25,
    reflection: 'Notes so far',
    impression: { summary: 'Fresh LLM summary', moods: ['reflective', 'tense'], pace: 'fast', worked: ['writing'], dragged: [], dnf_reason: null, keep: 'one_and_done' }
  }]);
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', {
    status: 'tbr', rating: 4.25, reflection: 'Notes so far',
    impression: { ...freshAfterExtraction, pace: 'fast' },
    impression_overflow: { moods: ['quirky'], pace: null }
  }));
  assert.equal(await onDemand, null);
  assert.equal(h.state.status, 'tbr', 'on-demand save never changes status');
  assert.equal(h.state.draft.reflection, 'Later edit');
  assert.equal(h.state.baseline.reflection, 'Notes so far');
  assert.equal(h.state.rating, 4.25);

  // Note-only save makes no extra GET and omits impression entirely.
  const getsBeforeNote = h.calls.filter((c) => c.method === 'GET').length;
  const noteOnly = h.session.saveWrapUp('tbr', {
    rating: 4.25,
    reflection: 'Just a note',
    moods: ['tense', 'reflective'],
    pace: 'fast',
    worked: ['writing'],
    dragged: [],
    dnf_reason: null,
    keep: 'one_and_done'
  }, { ...freshAfterExtraction, pace: 'fast' });
  assert.equal(h.calls.filter((c) => c.method === 'GET').length, getsBeforeNote, 'note-only save skips re-fetch');
  assert.deepEqual(h.calls.at(-1).body, { reflection: 'Just a note' });
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', {
    status: 'tbr', rating: 4.25, reflection: 'Just a note',
    impression: { ...freshAfterExtraction, pace: 'fast' }
  }));
  assert.equal(await noteOnly, null);

  // Unchanged save sends no request at all.
  const putCountBeforeNoop = h.calls.filter((c) => c.method === 'PUT').length;
  assert.equal(await h.session.saveWrapUp('tbr', {
    rating: 4.25,
    reflection: 'Just a note',
    moods: ['tense', 'reflective'],
    pace: 'fast',
    worked: ['writing'],
    dragged: [],
    dnf_reason: null,
    keep: 'one_and_done'
  }, { ...freshAfterExtraction, pace: 'fast' }), null);
  assert.equal(h.calls.filter((c) => c.method === 'PUT').length, putCountBeforeNoop);

  // Merged result identical to fresh state skips PUT (no unnecessary lock).
  const putCountBeforeSameFresh = h.calls.filter((c) => c.method === 'PUT').length;
  const sameAsFresh = h.session.saveWrapUp('tbr', {
    rating: 4.25,
    reflection: 'Just a note',
    moods: ['reflective'],
    pace: 'slow',
    worked: [],
    dragged: [],
    dnf_reason: null,
    keep: null
  }, opening);
  await h.answer('GET', '/api/v1/works/w1', work('w1', {
    status: 'tbr', rating: 4.25, reflection: 'Just a note',
    impression: { ...freshAfterExtraction, pace: 'slow' }
  }));
  await h.answer('GET', '/api/v1/works/w1', work('w1', {
    status: 'tbr', rating: 4.25, reflection: 'Just a note',
    impression: { ...freshAfterExtraction, pace: 'slow' }
  }));
  assert.equal(await sameAsFresh, null);
  assert.equal(h.calls.filter((c) => c.method === 'PUT').length, putCountBeforeSameFresh, 'no PUT when merged value already matches fresh state');

  // Refresh failure during chip edit sends NO stale PUT and does not block later queued saves.
  const refreshFail = h.session.saveWrapUp('tbr', {
    rating: 5,
    reflection: 'Should not write',
    moods: ['dark'],
    pace: 'medium',
    worked: [],
    dragged: [],
    dnf_reason: null,
    keep: null
  }, opening);
  const afterRefreshFail = h.session.setRating(3);
  await h.answer('GET', '/api/v1/works/w1', new Error('network offline'));
  assert.deepEqual(h.calls.at(-1).body, { rating: 3 }, 'later queued save runs without stale wrap-up PUT');
  assert.equal(h.state.error, '', 'wrap-up refresh error returns to sheet');
  assert.equal(h.state.baseline.reflection, 'Just a note');
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'tbr', rating: 3, reflection: 'Just a note', impression: freshAfterExtraction }));
  const [refreshErr] = await Promise.all([refreshFail, afterRefreshFail]);
  assert.equal(refreshErr.message, 'network offline');
  assert.equal(h.state.rating, 3);

  // Merged validation failure (fresh worked conflicts with edited dragged) sends NO PUT.
  const conflictSave = h.session.saveWrapUp('tbr', {
    rating: 3,
    reflection: 'Just a note',
    moods: ['reflective'],
    pace: 'medium',
    worked: [],
    dragged: ['writing'],
    dnf_reason: null,
    keep: null
  }, opening);
  const putCountBeforeConflict = h.calls.filter((c) => c.method === 'PUT').length;
  await h.answer('GET', '/api/v1/works/w1', work('w1', { status: 'tbr', rating: 3, reflection: 'Just a note', impression: freshAfterExtraction }));
  await h.answer('GET', '/api/v1/works/w1', work('w1', { status: 'tbr', rating: 3, reflection: 'Just a note', impression: freshAfterExtraction }));
  assert.match((await conflictSave).message, /cannot both/);
  assert.equal(h.calls.filter((c) => c.method === 'PUT').length, putCountBeforeConflict);

  // FIFO ordering when entering DNF and saving impression; save failure does not mutate committed state or block later saves.
  const enteringDNF = h.session.setStatus('dnf', { toast: false });
  const failingSave = h.session.saveWrapUp('dnf', {
    rating: 1,
    reflection: 'Failed note',
    moods: ['dark'],
    pace: 'slow',
    worked: [],
    dragged: ['pacing'],
    dnf_reason: 'pacing',
    keep: 'unhaul'
  }, opening);
  const laterRating = h.session.setRating(2);
  assert.deepEqual(h.calls.at(-1).body, { status: 'dnf', log_completion: true });
  await h.answer('PUT', undefined, {});
  assert.equal(h.calls.at(-1).method, 'GET', 'fresh GET runs after status PUT lands');
  await h.answer('GET', '/api/v1/works/w1', work('w1', { status: 'dnf', rating: 3, reflection: 'Just a note', impression: { ...freshAfterExtraction, keep: 'one_and_done' } }));
  assert.deepEqual(h.calls.at(-1).body, {
    rating: 1,
    reflection: 'Failed note',
    impression: { summary: 'Fresh LLM summary', moods: ['dark'], pace: 'slow', worked: ['writing'], dragged: ['pacing'], dnf_reason: 'pacing', keep: 'unhaul' }
  });
  assert.equal(h.state.baseline.reflection, 'Just a note', 'failed save does not update baseline before commit');
  await h.answer('PUT', undefined, new Error('Impression rejected'));
  assert.equal(h.state.error, '', 'wrap-up error is returned to the sheet, not the drawer');
  assert.equal(h.state.baseline.reflection, 'Just a note');
  assert.equal(h.state.draft.reflection, 'Just a note');
  assert.deepEqual(h.calls.at(-1).body, { rating: 2 }, 'failure does not block later queued saves');
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'dnf', rating: 2, reflection: 'Just a note', impression: freshAfterExtraction }));
  const [, err] = await Promise.all([enteringDNF, failingSave, laterRating]);
  assert.equal(err.message, 'Impression rejected');
  assert.equal(h.state.rating, 2);
});
