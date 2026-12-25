import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildLeaveTBRConfirm,
  buildRatingPayload,
  buildStatusPayload,
  buildWrapUpPayload,
  chooseStatus,
  createDetailSession,
  diffImpressionChanges,
  localDateString,
  manualPhysicalCopies,
  mergeImpressionChanges,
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
    index_tags: [],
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
  const disappeared = [];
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
    onDisappeared: (id) => { disappeared.push(id); },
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
  return { session, calls, toasts, errors, disappeared, get state() { return state; }, get changed() { return changed; }, answer, flush };
}

test('payload builders keep rating and status saves separate', () => {
  assert.deepEqual(buildRatingPayload(3.75), { rating: 3.75 });
  assert.deepEqual(buildRatingPayload(null), { clear_rating: true });
  assert.deepEqual(buildStatusPayload('read'), { status: 'read', log_completion: true });
  assert.deepEqual(buildStatusPayload('reading'), { status: 'reading' });
});

test('new read form opens with blank dates and no pages field; edits keep saved dates', () => {
  const lateEvening = new Date(2026, 11, 31, 23, 30);
  assert.equal(localDateString(lateEvening), '2026-12-31');
  assert.deepEqual(readRunFormValues(null), { status: 'finished', format: '', started_at: '', finished_at: '' });
  assert.deepEqual(readRunFormValues({ status: 'dnf', format: 'ebook', started_at: '2025-01-02', finished_at: '', pages_read: 40 }), {
    status: 'dnf', format: 'ebook', started_at: '2025-01-02', finished_at: ''
  });
});

test('editing a read run never changes its stored pages_read, including 0 and null', () => {
  for (const stored of [0, null, 412]) {
    const run = { status: 'finished', format: 'paperback', started_at: '', finished_at: '2026-12-01', pages_read: stored, duration_seconds: null };
    const form = readRunFormValues(run);
    const { payload } = buildReadRunPayload({ ...form, finished_at: '2026-11-30', duration_hours: '', duration_minutes: '' }, run);
    assert.deepEqual(payload, { status: 'finished', format: 'paperback', started_at: '', finished_at: '2026-11-30', pages_read: stored, duration_seconds: null });
  }
});

test('rating saves immediately and clears via clear_rating', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', '/api/v1/works/w1', work('w1', { reflection: 'Saved review' }));

  h.session.setRating(4.25);
  assert.equal(h.state.rating, 4.25);
  const put = h.calls.at(-1);
  assert.deepEqual([put.method, put.path, put.body], ['PUT', '/api/v1/works/w1/user-state', { rating: 4.25 }]);
  await h.answer('PUT', undefined, {});
  await h.answer('GET', '/api/v1/works/w1', work('w1', { rating: 4.25, reflection: 'Saved review' }));
  assert.deepEqual(h.toasts, ['Rated 4.25']);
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

  h.session.mutate('w1', () => Promise.resolve(), null);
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

test('responses for a previous work never leak into the newly opened one', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', '/api/v1/works/w1', work('w1'));
  h.session.setRating(3);

  h.session.open('w2');
  assert.equal(h.state.detail, null);
  await h.answer('PUT', '/api/v1/works/w1/user-state', new Error('w1 failed'));
  assert.deepEqual(h.errors, ['w1 failed'], 'other-work failures toast instead of showing inline');
  assert.equal(h.state.error, '');
  assert.equal(h.calls.filter((c) => c.path === '/api/v1/works/w1').length, 1, 'no refresh for a closed work');

  await h.answer('GET', '/api/v1/works/w2', work('w2', { tags: ['w2 saved'], rating: 1 }));
  assert.equal(h.state.detail.id, 'w2');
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
  assert.equal(h.state.rating, 4.25);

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
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'tbr', rating: 3, reflection: 'Just a note', impression: freshAfterExtraction }));
  const [refreshErr] = await Promise.all([refreshFail, afterRefreshFail]);
  assert.equal(refreshErr.message, 'network offline');
  assert.equal(h.state.rating, 3);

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
  await h.answer('PUT', undefined, new Error('Impression rejected'));
  assert.equal(h.state.error, '', 'wrap-up error is returned to the sheet, not the drawer');
  assert.deepEqual(h.calls.at(-1).body, { rating: 2 }, 'failure does not block later queued saves');
  await h.answer('PUT', undefined, {});
  await h.answer('GET', undefined, work('w1', { status: 'dnf', rating: 2, reflection: 'Just a note', impression: freshAfterExtraction }));
  const [, err] = await Promise.all([enteringDNF, failingSave, laterRating]);
  assert.equal(err.message, 'Impression rejected');
  assert.equal(h.state.rating, 2);
});

test('manualPhysicalCopies and buildLeaveTBRConfirm list only caller manual print rows and accurate consequences', () => {
  const mixed = {
    id: 'w1',
    title: 'Dune',
    user_book: { user_id: 'u1', status: 'tbr', reflection: '', tags: [] },
    read_runs: [],
    copies: [
      { id: 'c_hc', format: 'hardcover', quantity: 1, owner_user_id: 'u1', audiobookshelf_url: '' },
      { id: 'c_pb', format: 'paperback', quantity: 2, owner_user_id: 'u1', source: 'audiobookshelf', audiobookshelf_url: '' },
      { id: 'c_abs', format: 'audiobook', quantity: 1, owner_user_id: 'u1', audiobookshelf_url: 'https://abs.example/item/1' },
      { id: 'c_abs_print', format: 'hardcover', quantity: 1, owner_user_id: 'u1', audiobookshelf_url: 'https://abs.example/item/2' },
      { id: 'c_ebook', format: 'ebook', quantity: 1, owner_user_id: 'u1', audiobookshelf_url: '' },
      { id: 'c_other', format: 'paperback', quantity: 1, owner_user_id: 'u2', audiobookshelf_url: '' },
      { id: 'c_ownerless', format: 'hardcover', quantity: 1, owner_user_id: '', audiobookshelf_url: '' }
    ]
  };
  assert.deepEqual(manualPhysicalCopies(mixed), [
    { id: 'c_hc', format: 'hardcover', quantity: 1 },
    { id: 'c_pb', format: 'paperback', quantity: 2 }
  ]);
  const mixedConfirm = buildLeaveTBRConfirm(mixed);
  assert.match(mixedConfirm.message, /“Dune”/);
  assert.match(mixedConfirm.message, /hardcover and paperback ×2 copies/);
  assert.deepEqual(mixedConfirm.copies, [
    { id: 'c_hc', format: 'hardcover', quantity: 1 },
    { id: 'c_pb', format: 'paperback', quantity: 2 }
  ]);

  const singlePrint = buildLeaveTBRConfirm({
    title: 'Kindred',
    user_book: { user_id: 'u1', status: 'tbr', reflection: '', tags: [] },
    read_runs: [],
    copies: [{ id: 'c1', format: 'hardcover', quantity: 1, owner_user_id: 'u1' }]
  });
  assert.match(singlePrint.message, /“Kindred”/);
  assert.match(singlePrint.message, /hardcover copy\./);

  const digitalOnly = buildLeaveTBRConfirm({
    title: 'Circe',
    user_book: { user_id: 'u1', status: 'tbr', reflection: '', tags: [] },
    read_runs: [],
    copies: [
      { id: 'c_eb', format: 'ebook', quantity: 1, owner_user_id: 'u1' },
      { id: 'c_kindle', format: 'ebook', provider: 'kindle', kindle_asin: 'B0747D8T4W', quantity: 1, owner_user_id: 'u1' }
    ]
  });
  assert.deepEqual(digitalOnly.copies, []);
  assert.match(digitalOnly.message, /digital and managed audiobook copies are kept/i);

  const withHistory = buildLeaveTBRConfirm({
    title: 'Solaris',
    user_book: { user_id: 'u1', status: 'tbr', reflection: 'Saved note', tags: [] },
    read_runs: [],
    copies: []
  });
  assert.deepEqual(withHistory.copies, []);
  assert.match(withHistory.message, /keeping your reading history, rating, notes, impression, and tags/i);

  const emptyWishlist = buildLeaveTBRConfirm({
    title: 'Piranesi',
    user_book: { user_id: 'u1', status: 'tbr', reflection: '', tags: [] },
    read_runs: [],
    copies: []
  });
  assert.deepEqual(emptyWishlist.copies, []);
  assert.match(emptyWishlist.message, /remove it from your Wishlist and Shelf/i);
});

test('leaveTBR queues in FIFO order, handles visible true/false, respects switched work, and surfaces conflicts', async () => {
  const h = harness();
  h.session.open('w1');
  await h.answer('GET', '/api/v1/works/w1', work('w1', { user_id: 'u1', status: 'reading' }));

  // FIFO ordering: an in-flight setStatus('tbr') completes before POST /leave-tbr fires.
  const enteringTBR = h.session.setStatus('tbr', { toast: false });
  const leaving = h.session.leaveTBR([{ id: 'c1', format: 'hardcover', quantity: 1 }], { workId: 'w1' });
  assert.equal(h.calls.filter((c) => c.path.endsWith('/leave-tbr')).length, 0, 'leave-tbr waits behind queued user-state PUT');
  await h.answer('PUT', '/api/v1/works/w1/user-state', {});
  const leaveCall = h.calls.find((c) => c.path === '/api/v1/works/w1/leave-tbr');
  assert.ok(leaveCall);
  assert.equal(leaveCall.method, 'POST');
  assert.deepEqual(leaveCall.body, { copies: [{ id: 'c1', format: 'hardcover', quantity: 1 }] });

  // Server returns visible: true -> refresh detail and notify Shelf, do not close drawer.
  await h.answer('POST', '/api/v1/works/w1/leave-tbr', { visible: true });
  await h.answer('GET', '/api/v1/works/w1', work('w1', { user_id: 'u1', status: 'none' }, { copies: [] }));
  const [, visibleErr] = await Promise.all([enteringTBR, leaving]);
  assert.equal(visibleErr, null);
  assert.equal(h.state.status, 'none');
  assert.deepEqual(h.disappeared, []);
  assert.deepEqual(h.toasts, ['Removed from TBR']);
  assert.ok(h.changed >= 2);

  // Conflict/failure -> returns error without optimistic status clear or inline drawer error, refreshes to reconcile.
  h.session.open('w2');
  await h.answer('GET', '/api/v1/works/w2', work('w2', { user_id: 'u1', status: 'tbr' }));
  const conflict = h.session.leaveTBR([{ id: 'c2', format: 'paperback', quantity: 1 }], { workId: 'w2' });
  assert.equal(h.state.status, 'tbr', 'status is not cleared optimistically');
  await h.answer('POST', '/api/v1/works/w2/leave-tbr', new Error('Print copies changed'));
  assert.equal(h.state.error, '', 'leaveTBR error returns to confirm dialog');
  await h.answer('GET', '/api/v1/works/w2', work('w2', { user_id: 'u1', status: 'tbr' }));
  assert.equal((await conflict).message, 'Print copies changed');

  // Empty Wishlist leaving TBR with visible: false -> skips detail GET (no 404), refreshes Shelf, closes drawer.
  const getsBeforeHide = h.calls.filter((c) => c.method === 'GET' && c.path === '/api/v1/works/w2').length;
  const changedBeforeHide = h.changed;
  const hide = h.session.leaveTBR([], { workId: 'w2' });
  const hideCall = h.calls.filter((c) => c.path === '/api/v1/works/w2/leave-tbr').at(-1);
  assert.deepEqual(hideCall.body, { copies: [] });
  await h.answer('POST', '/api/v1/works/w2/leave-tbr', { visible: false });
  assert.equal(await hide, null);
  assert.deepEqual(h.disappeared, ['w2']);
  assert.equal(h.calls.filter((c) => c.method === 'GET' && c.path === '/api/v1/works/w2').length, getsBeforeHide);
  assert.equal(h.changed, changedBeforeHide + 1);

  // If the user switched to another work before visible: false returns, onChanged fires without closing the new work.
  h.session.open('w3');
  await h.answer('GET', '/api/v1/works/w3', work('w3', { user_id: 'u1', status: 'tbr' }));
  const switchedLeave = h.session.leaveTBR([], { workId: 'w3' });
  h.session.open('w4');
  await h.answer('GET', '/api/v1/works/w4', work('w4', { user_id: 'u1', status: 'read' }));
  await h.answer('POST', '/api/v1/works/w3/leave-tbr', { visible: false });
  assert.equal(await switchedLeave, null);
  assert.deepEqual(h.disappeared, ['w2']);
  assert.equal(h.state.detail.id, 'w4');
});

test('crafted work ids are percent-encoded in every request path', async () => {
  const h = harness();
  h.session.open('../users?x=1');
  const enc = '..%2Fusers%3Fx%3D1';
  assert.equal(h.calls[0].path, `/api/v1/works/${enc}`);
  await h.answer('GET', `/api/v1/works/${enc}`, work('../users?x=1'));
  h.session.setRating(4);
  assert.equal(h.calls.at(-1).path, `/api/v1/works/${enc}/user-state`);
});
