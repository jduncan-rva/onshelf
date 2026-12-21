import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildNotesPayload,
  buildRatingPayload,
  buildStatusPayload,
  createDetailSession,
  hasPersonalDetails,
  isDraftDirty,
  localDateString,
  mergeRefreshedDraft,
  personalDraftFromUserBook,
  readRunFormValues
} from './book_detail.mjs';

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
    user_book: { status: 'none', review: '', private_notes: '', tags: [], moods: [], pace: '', ...userBook },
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
  const notes = buildNotesPayload({ tags: 'cozy, Cozy, re-read ', moods: 'dark,', pace: ' slow ', review: 'Loved it', notes: 'Gift' });
  assert.deepEqual(notes, { review: 'Loved it', private_notes: 'Gift', pace: 'slow', tags: ['cozy', 're-read'], moods: ['dark'] });
  assert.equal('rating' in notes || 'clear_rating' in notes, false);
});

test('draft dirtiness normalizes lists and merge keeps only dirty user text', () => {
  const saved = { tags: ['cozy'], moods: [], pace: 'slow', review: 'Old', private_notes: '' };
  const baseline = personalDraftFromUserBook(saved);
  assert.equal(isDraftDirty({ ...baseline, tags: 'cozy ,' }, baseline), false);
  assert.equal(hasPersonalDetails(saved), true);
  assert.equal(hasPersonalDetails({ tags: [], moods: [], pace: '', review: '', private_notes: '' }), false);

  const draft = { ...baseline, review: 'New thoughts' };
  const refreshed = { ...saved, pace: 'fast', review: 'Old' };
  const merged = mergeRefreshedDraft(draft, baseline, refreshed);
  assert.equal(merged.draft.review, 'New thoughts', 'dirty field survives refresh');
  assert.equal(merged.draft.pace, 'fast', 'clean field takes refreshed value');
  assert.equal(isDraftDirty(merged.draft, merged.baseline), true);

  const landed = mergeRefreshedDraft(draft, baseline, { ...saved, review: 'New thoughts' });
  assert.equal(isDraftDirty(landed.draft, landed.baseline), false, 'saved value clears dirtiness');
});

test('new read form defaults to local today and page count; edits keep saved values', () => {
  const lateEvening = new Date(2026, 11, 31, 23, 30);
  assert.equal(localDateString(lateEvening), '2026-12-31');
  assert.deepEqual(readRunFormValues(null, 412, lateEvening), {
    status: 'finished', format: 'hardcover', started_at: '', finished_at: '2026-12-31', pages_read: '412'
  });
  assert.equal(readRunFormValues(null, undefined, lateEvening).pages_read, '');
  assert.deepEqual(readRunFormValues({ status: 'dnf', format: 'ebook', started_at: '2025-01-02', finished_at: '', pages_read: 40 }, 412, lateEvening), {
    status: 'dnf', format: 'ebook', started_at: '2025-01-02', finished_at: '', pages_read: '40'
  });
});

test('rating saves immediately, clears via clear_rating, and never touches dirty notes', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', '/api/v1/works/w1', work('w1', { review: 'Saved review' }));
  h.session.setDraftField('notes', 'typing…');

  h.session.setRating(4.25);
  assert.equal(h.state.rating, 4.25);
  const put = h.calls.at(-1);
  assert.deepEqual([put.method, put.path, put.body], ['PUT', '/api/v1/works/w1/user-state', { rating: 4.25 }]);
  await h.answer('PUT', undefined, {});
  h.session.setDraftField('review', 'Edited during refresh');
  await h.answer('GET', '/api/v1/works/w1', work('w1', { rating: 4.25, review: 'Saved review' }));
  assert.deepEqual(h.toasts, ['Rated 4.25']);
  assert.equal(h.state.draft.notes, 'typing…');
  assert.equal(h.state.draft.review, 'Edited during refresh');
  assert.equal(h.changed, 1);

  h.session.setRating(null);
  assert.deepEqual(h.calls.at(-1).body, { clear_rating: true });
});

test('rapid ratings are serialized so the newest value lands last', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', undefined, work('w1'));
  h.session.setRating(1);
  h.session.setRating(2);
  h.session.setRating(3.5);
  assert.equal(h.calls.filter((c) => c.method === 'PUT').length, 1, 'later values wait for the in-flight save');
  await h.answer('PUT', undefined, {});
  const puts = h.calls.filter((c) => c.method === 'PUT');
  assert.deepEqual(puts.map((c) => c.body.rating), [1, 3.5], 'intermediate value is skipped');
  assert.equal(h.calls.filter((c) => c.method === 'GET').length, 1, 'no refresh while a newer save is queued');
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { rating: 3.5 }));
  assert.equal(h.state.rating, 3.5);
  assert.deepEqual(h.toasts, ['Rated 3.5']);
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

  h.session.setDraftField('review', 'First');
  const saving = h.session.saveNotes();
  assert.equal(h.state.savingNotes, true);
  const put = h.calls.at(-1);
  assert.equal('rating' in put.body || 'clear_rating' in put.body, false);
  h.session.setDraftField('notes', 'typed while saving');
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { rating: 4, review: 'First' }));
  assert.equal(await saving, true);
  assert.equal(h.state.draft.review, 'First');
  assert.equal(h.state.draft.notes, 'typed while saving');
  assert.equal(isDraftDirty(h.state.draft, h.state.baseline), true);

  const failing = h.session.saveNotes();
  await h.answer('PUT', undefined, new Error('nope'));
  await h.answer('GET', undefined, work('w1', { rating: 4, review: 'First' }));
  assert.equal(await failing, false);
  assert.equal(h.state.error, 'nope');
  assert.equal(h.state.draft.notes, 'typed while saving');
});

test('responses for a previous work never leak into the newly opened one', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', '/api/v1/works/w1', work('w1'));
  h.session.setDraftField('notes', 'w1 draft');
  h.session.setRating(3);

  h.session.open('w2');
  assert.equal(h.state.detail, null);
  assert.equal(h.state.draft.notes, '', 'draft is not carried to another record');
  await h.answer('PUT', '/api/v1/works/w1/user-state', new Error('w1 failed'));
  assert.deepEqual(h.errors, ['w1 failed'], 'other-work failures toast instead of showing inline');
  assert.equal(h.state.error, '');
  assert.equal(h.calls.filter((c) => c.path === '/api/v1/works/w1').length, 1, 'no refresh for a closed work');

  await h.answer('GET', '/api/v1/works/w2', work('w2', { private_notes: 'w2 saved', rating: 1 }));
  assert.equal(h.state.detail.id, 'w2');
  assert.equal(h.state.draft.notes, 'w2 saved');
  assert.equal(h.state.rating, 1);
});
