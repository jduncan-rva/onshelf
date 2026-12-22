import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildNotesPayload,
  buildRatingPayload,
  buildStatusPayload,
  buildWrapUpPayload,
  chooseStatus,
  createDetailSession,
  hasPersonalDetails,
  isDraftDirty,
  localDateString,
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


test('buildWrapUpPayload sends only changed fields and preserves existing summary and moods', () => {
  const existing = { summary: 'Loved it', moods: ['reflective'], pace: 'medium', worked: ['writing'], dragged: [], dnf_reason: null, keep: 'reread' };
  const baseDraft = { rating: 4, reflection: 'Old note', pace: 'medium', worked: ['writing'], dragged: [], dnf_reason: null, keep: 'reread' };
  const current = { rating: 4, reflection: 'Old note', impression: existing };

  assert.equal(buildWrapUpPayload('read', baseDraft, current), null, 'unchanged draft is a no-op');
  assert.deepEqual(buildWrapUpPayload('read', { ...baseDraft, rating: 4.5 }, current), { rating: 4.5 }, 'rating-only omits impression and reflection');
  assert.deepEqual(buildWrapUpPayload('read', { ...baseDraft, reflection: 'New note' }, current), { reflection: 'New note' }, 'note-only leaves impression untouched');

  assert.deepEqual(
    buildWrapUpPayload('read', { ...baseDraft, pace: 'slow', worked: ['writing', 'atmosphere'], keep: 'one_and_done' }, current),
    {
      impression: { summary: 'Loved it', moods: ['reflective'], pace: 'slow', worked: ['writing', 'atmosphere'], dragged: [], dnf_reason: null, keep: 'one_and_done' }
    }
  );

  // DNF clears reread keep automatically and records dnf_reason.
  assert.deepEqual(
    buildWrapUpPayload('dnf', { ...baseDraft, dnf_reason: 'pacing', keep: 'reread' }, current),
    {
      impression: { summary: 'Loved it', moods: ['reflective'], pace: 'medium', worked: ['writing'], dragged: [], dnf_reason: 'pacing', keep: null }
    }
  );
  assert.deepEqual(
    buildWrapUpPayload('dnf', { rating: null, reflection: '', pace: null, worked: [], dragged: [], dnf_reason: 'wrong_time', keep: 'unhaul' }, { rating: null, reflection: '', impression: null }),
    {
      impression: { summary: '', moods: [], pace: null, worked: [], dragged: [], dnf_reason: 'wrong_time', keep: 'unhaul' }
    }
  );
});

test('choosing Read or DNF commits status immediately; wrap-up saves minimal changed payload', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1', { reflection: 'Old' }));
  assert.equal(chooseStatus(h.session, 'read'), 'read');
  assert.deepEqual(h.calls.at(-1).body, { status: 'read', log_completion: true });

  const saving = h.session.saveWrapUp('read', {
    rating: 4.25,
    reflection: 'Finished',
    pace: 'fast',
    worked: ['characters'],
    dragged: [],
    dnf_reason: null,
    keep: 'reread'
  });
  h.session.setDraftField('reflection', 'Later edit');
  await h.answer('PUT', undefined, {});
  assert.deepEqual(h.calls.at(-1).body, {
    rating: 4.25,
    reflection: 'Finished',
    impression: { summary: '', moods: [], pace: 'fast', worked: ['characters'], dragged: [], dnf_reason: null, keep: 'reread' }
  });
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'read', rating: 4.25, reflection: 'Finished' }));
  await saving;
  assert.equal(h.state.draft.reflection, 'Later edit');
  assert.equal(h.state.baseline.reflection, 'Finished');

  assert.equal(chooseStatus(h.session, 'dnf'), 'dnf');
  assert.deepEqual(h.calls.at(-1).body, { status: 'dnf', log_completion: true });
  h.session.saveWrapUp('dnf', {
    rating: 4.25,
    reflection: 'Stopped',
    pace: null,
    worked: [],
    dragged: [],
    dnf_reason: null,
    keep: null
  });
  await h.answer('PUT', undefined, {});
  assert.deepEqual(h.calls.at(-1).body, { reflection: 'Stopped' });
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'dnf', rating: 4.25, reflection: 'Stopped' }));

  // Selecting a DNF reason saves impression.dnf_reason without touching rating or reflection.
  h.session.saveWrapUp('dnf', {
    rating: 4.25,
    reflection: 'Stopped',
    pace: null,
    worked: [],
    dragged: [],
    dnf_reason: 'pacing',
    keep: 'unhaul'
  });
  assert.deepEqual(h.calls.at(-1).body, {
    impression: { summary: '', moods: [], pace: null, worked: [], dragged: [], dnf_reason: 'pacing', keep: 'unhaul' }
  });
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'dnf', rating: 4.25, reflection: 'Stopped' }));
});

test('impressions wait for entering and leaving DNF, and failures do not block later saves', async () => {
  const h = harness();
  const opened = h.session.open('w1');
  await h.answer('GET', undefined, work('w1'));
  await opened;

  const entering = h.session.setStatus('dnf');
  const reason = h.session.saveImpression({ dnf_reason: 'pacing' });
  assert.deepEqual(h.calls.filter((c) => c.method === 'PUT').map((c) => c.body), [{ status: 'dnf', log_completion: true }]);
  await h.answer('PUT', undefined, {});
  assert.deepEqual(h.calls.at(-1).body, { impression: { dnf_reason: 'pacing' } });
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'dnf' }));
  await Promise.all([entering, reason]);
  assert.ok(h.toasts.includes('Saved impression'));

  const leaving = h.session.setStatus('read');
  const reread = h.session.saveImpression({ keep: 'reread' });
  const later = h.session.setRating(4);
  assert.deepEqual(h.calls.at(-1).body, { status: 'read', log_completion: true });
  await h.answer('PUT', undefined, {});
  assert.deepEqual(h.calls.at(-1).body, { impression: { keep: 'reread' } });
  await h.answer('PUT', undefined, new Error('Impression rejected'));
  assert.deepEqual(h.calls.at(-1).body, { rating: 4 });
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'read', rating: 4 }));
  const [, err] = await Promise.all([leaving, reread, later]);
  assert.equal(err.message, 'Impression rejected');
  assert.equal(h.state.error, '', 'impression error is returned to the editor, not the drawer');
});
