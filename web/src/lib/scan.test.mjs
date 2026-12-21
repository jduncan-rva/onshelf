import test from 'node:test';
import assert from 'node:assert/strict';
import {
  createScanState,
  setCameraStatus,
  markStreamStarted,
  canDetect,
  shouldContinueDetectLoop,
  tryLockBarcode,
  pauseDetection,
  resumeDetection,
  stopStreamState,
  classifyCameraError,
  isISBNLike,
  defaultCopyFormat,
  planAddToLibrary,
  planAddToTBR,
  applyCommittedMutation,
  executeWriteRequests,
  buildResultMetadata,
  formatCopySummary,
  buildCallerReadSummary,
  resolveSheetView
} from './scan.mjs';

test('scan state transitions pause on lock, dedupe dismissed barcode, and keep stream warm', () => {
  let state = createScanState();
  assert.equal(canDetect(state), false);

  state = markStreamStarted(state);
  assert.equal(state.camera, 'active');
  assert.equal(state.streamActive, true);
  assert.equal(canDetect(state), true);

  // Empty barcode ignored
  const empty = tryLockBarcode(state, '   ', 1000);
  assert.equal(empty.accepted, false);
  assert.equal(canDetect(empty.state), true);

  // First lock accepted and pauses detection while keeping stream active
  const lock1 = tryLockBarcode(state, '9780441172719', 1000);
  assert.equal(lock1.accepted, true);
  assert.equal(lock1.code, '9780441172719');
  assert.equal(lock1.state.streamActive, true);
  assert.equal(lock1.state.paused, true);
  assert.equal(canDetect(lock1.state), false);

  // While paused, another barcode is rejected
  const blocked = tryLockBarcode(lock1.state, '9780143127741', 1200);
  assert.equal(blocked.accepted, false);

  // Resuming clears pause and sets cooldown on the dismissed barcode
  const resumed = resumeDetection(lock1.state, 1500, 2000);
  assert.equal(resumed.streamActive, true);
  assert.equal(resumed.paused, false);
  assert.equal(canDetect(resumed), true);

  // Same barcode inside cooldown is ignored
  const sameTooSoon = tryLockBarcode(resumed, '9780441172719', 3000);
  assert.equal(sameTooSoon.accepted, false);

  // Different barcode inside cooldown locks immediately
  const different = tryLockBarcode(resumed, '9780143127741', 2000);
  assert.equal(different.accepted, true);
  assert.equal(different.code, '9780143127741');

  // Same barcode after cooldown expires locks again
  const sameAfterCooldown = tryLockBarcode(resumed, '9780441172719', 3500);
  assert.equal(sameAfterCooldown.accepted, true);

  // Manual pause keeps stream active until resumed
  const manualPause = pauseDetection(resumed);
  assert.equal(manualPause.streamActive, true);
  assert.equal(manualPause.paused, true);

  // Stop clears stream state
  const stopped = stopStreamState(manualPause);
  assert.equal(stopped.streamActive, false);
  assert.equal(stopped.paused, false);
  assert.equal(stopped.camera, 'idle');

  // Preserves denied / no-camera statuses across stop
  const denied = setCameraStatus(state, 'denied');
  assert.equal(denied.streamActive, false);
  assert.equal(stopStreamState(denied).camera, 'denied');
});

test('classifyCameraError distinguishes denied, no-camera, and generic errors', () => {
  assert.equal(classifyCameraError({ name: 'NotAllowedError' }).status, 'denied');
  assert.equal(classifyCameraError({ name: 'PermissionDeniedError' }).status, 'denied');
  assert.equal(classifyCameraError({ name: 'NotFoundError' }).status, 'no-camera');
  assert.equal(classifyCameraError({ name: 'OverconstrainedError' }).status, 'no-camera');
  const generic = classifyCameraError(new Error('Device busy'));
  assert.equal(generic.status, 'error');
  assert.equal(generic.message, 'Device busy');
});

test('defaultCopyFormat uses candidate or matching edition paperback/hardcover, else paperback', () => {
  assert.equal(defaultCopyFormat({ candidate: { format: 'Hardcover' } }), 'hardcover');
  assert.equal(defaultCopyFormat({ candidate: { format: 'paperback' } }), 'paperback');
  assert.equal(defaultCopyFormat({ candidate: { format: 'audiobook' } }), 'paperback');
  assert.equal(defaultCopyFormat({ candidate: { format: 'ebook' } }), 'paperback');
  assert.equal(
    defaultCopyFormat({
      query: '9780441172719',
      work: {
        primary_isbn: '0441172717',
        editions: [
          { isbn13: '9780441172719', format: 'hardcover' },
          { isbn13: '9780441013593', format: 'paperback' }
        ]
      }
    }),
    'hardcover'
  );
  assert.equal(
    defaultCopyFormat({
      query: 'Dune',
      work: { editions: [{ format: 'ebook' }] }
    }),
    'paperback'
  );
  assert.equal(defaultCopyFormat(null), 'paperback');
});

test('planAddToLibrary handles new candidate and existing unowned work with Read unchecked vs checked', () => {
  const newCandidateResult = {
    query: '9780441172719',
    candidate: {
      title: 'Dune',
      authors: ['Frank Herbert'],
      isbn13: '9780441172719',
      format: 'hardcover',
      first_published_year: 1965,
      page_count: 412,
      publisher: 'Chilton'
    }
  };

  // New book, Read unchecked -> owned=true, status='none'
  const createUnread = planAddToLibrary(newCandidateResult, { format: 'hardcover', markRead: false });
  assert.equal(createUnread.kind, 'create_work');
  assert.equal(createUnread.requests.length, 1);
  assert.equal(createUnread.requests[0].method, 'POST');
  assert.equal(createUnread.requests[0].path, '/api/v1/works');
  assert.equal(createUnread.requests[0].body.owned, true);
  assert.equal(createUnread.requests[0].body.status, 'none');
  assert.equal(createUnread.requests[0].body.format, 'hardcover');
  assert.equal(createUnread.requests[0].body.isbn, '9780441172719');

  // New book, Read checked -> owned=true, status='read'
  const createRead = planAddToLibrary(newCandidateResult, { format: 'paperback', markRead: true });
  assert.equal(createRead.requests[0].body.owned, true);
  assert.equal(createRead.requests[0].body.status, 'read');
  assert.equal(createRead.requests[0].body.format, 'paperback');

  // Text query with no candidate ISBN does not send title as ISBN
  const textNew = planAddToLibrary({ query: 'Unknown Book' }, { format: 'paperback', markRead: false });
  assert.equal(textNew.requests[0].body.isbn, '');
  assert.equal(isISBNLike('Unknown Book'), false);
  assert.equal(isISBNLike('978-0-441-17271-9'), true);

  // Tracked unowned work with TBR status, Read unchecked -> POST copy only, status untouched
  const unownedTBR = {
    query: '9780441172719',
    work: { id: 'w1', owned: false, user_status: 'tbr' }
  };
  const addCopyPreserve = planAddToLibrary(unownedTBR, { format: 'paperback', markRead: false });
  assert.equal(addCopyPreserve.kind, 'add_copy');
  assert.deepEqual(addCopyPreserve.requests, [
    { method: 'POST', path: '/api/v1/works/w1/copies', body: { format: 'paperback', quantity: 1 } }
  ]);

  // Tracked unowned work with TBR status, Read checked -> POST copy + PUT user-state read
  const addCopyMarkRead = planAddToLibrary(unownedTBR, { format: 'hardcover', markRead: true });
  assert.deepEqual(addCopyMarkRead.requests, [
    { method: 'POST', path: '/api/v1/works/w1/copies', body: { format: 'hardcover', quantity: 1 } },
    { method: 'PUT', path: '/api/v1/works/w1/user-state', body: { status: 'read' } }
  ]);

  // Already read unowned work with Read checked -> POST copy only (no redundant PUT)
  const unownedRead = {
    query: '9780441172719',
    work: { id: 'w2', owned: false, user_status: 'read' }
  };
  const addCopyAlreadyRead = planAddToLibrary(unownedRead, { format: 'paperback', markRead: true });
  assert.equal(addCopyAlreadyRead.requests.length, 1);

  // Already owned work -> null
  assert.equal(planAddToLibrary({ work: { id: 'w3', owned: true, user_status: 'none' } }), null);
});

test('planAddToTBR returns expected writes only when unowned and not already TBR', () => {
  assert.equal(planAddToTBR({ work: { id: 'w1', owned: true, user_status: 'none' } }), null);
  assert.equal(planAddToTBR({ work: { id: 'w1', owned: false, user_status: 'tbr' } }), null);

  const existing = planAddToTBR({ work: { id: 'w1', owned: false, user_status: 'none' } });
  assert.deepEqual(existing.requests, [
    { method: 'PUT', path: '/api/v1/works/w1/user-state', body: { status: 'tbr' } }
  ]);

  const fresh = planAddToTBR({ query: '9780441172719', candidate: { title: 'Dune', authors: ['Frank Herbert'], isbn13: '9780441172719' } });
  assert.equal(fresh.requests[0].method, 'POST');
  assert.equal(fresh.requests[0].body.owned, false);
  assert.equal(fresh.requests[0].body.status, 'tbr');
});

test('buildResultMetadata omits missing fields and builds candidate and work metadata', () => {
  const fromCandidate = buildResultMetadata({
    query: '9780441172719',
    candidate: {
      title: 'Dune',
      authors: ['Frank Herbert'],
      first_published_year: 1965,
      page_count: 412,
      publisher: 'Chilton Books',
      format: 'hardcover',
      series_name: 'Dune',
      series_position: 1,
      isbn13: '9780441172719'
    }
  });
  assert.equal(fromCandidate.title, 'Dune');
  assert.deepEqual(fromCandidate.authors, ['Frank Herbert']);
  assert.equal(fromCandidate.year, 1965);
  assert.equal(fromCandidate.pageCount, 412);
  assert.equal(fromCandidate.publisher, 'Chilton Books');
  assert.deepEqual(fromCandidate.series, ['Dune #1']);
  assert.equal(fromCandidate.isbn, '978-0-44117-271-9');
  assert.deepEqual(
    fromCandidate.details.map((d) => d.label),
    ['Series', 'Published', 'Pages', 'Publisher', 'Format', 'ISBN']
  );

  // Sparse result never fabricates values
  const sparse = buildResultMetadata({ query: 'Some title' });
  assert.equal(sparse.title, 'Some title');
  assert.deepEqual(sparse.authors, []);
  assert.equal(sparse.year, null);
  assert.equal(sparse.pageCount, null);
  assert.equal(sparse.publisher, '');
  assert.equal(sparse.isbn, '');
  assert.deepEqual(sparse.details, []);
});

test('formatCopySummary, buildCallerReadSummary, and resolveSheetView behave accurately', () => {
  assert.deepEqual(formatCopySummary({ format: 'hardcover', quantity: 2, lent_to: 'Sam', notes: 'Signed' }), {
    label: 'Hardcover ×2',
    lentTo: 'Sam',
    notes: 'Signed'
  });
  assert.deepEqual(formatCopySummary({ format: 'paperback', quantity: 1 }), {
    label: 'Paperback',
    lentTo: '',
    notes: ''
  });

  const summary = buildCallerReadSummary({
    user_status: 'read',
    user_rating: 4.5,
    read_count: 2,
    last_finished_at: '2025-05-01'
  });
  assert.deepEqual(summary, [
    { label: 'Your status', value: 'Read', mono: false },
    { label: 'Rating', value: '★ 4.5', mono: true },
    { label: 'Reads', value: '2 reads', mono: true },
    { label: 'Last finished', value: '2025-05-01', mono: true }
  ]);

  assert.equal(resolveSheetView({ cachedOnly: true, loading: true, result: {} }), 'offline');
  assert.equal(resolveSheetView({ loading: true, local: { match: { matches: [{ id: 'w1' }] } } }), 'local_pending');
  assert.equal(resolveSheetView({ loading: true, local: { match: { matches: [] } } }), 'loading');
  assert.equal(resolveSheetView({ loading: true, local: null }), 'loading');
  assert.equal(resolveSheetView({ loading: false, result: { query: 'x' }, local: null }), 'result');
  assert.equal(resolveSheetView({ loading: false, result: null, local: { match: { matches: [] } } }), 'offline');
  assert.equal(resolveSheetView({ loading: false, result: null, local: null }), 'error');
});

test('shouldContinueDetectLoop keeps scheduling on rejected locks and stops on lock, pause, stale token, or destroy', () => {
  // Rejected lock (e.g., same barcode during cooldown) must keep scheduling frames
  assert.equal(shouldContinueDetectLoop({ destroyed: false, tokenMatches: true, detectEnabled: true, lockAccepted: false }), true);
  // Accepted lock pauses and stops scheduling
  assert.equal(shouldContinueDetectLoop({ destroyed: false, tokenMatches: true, detectEnabled: true, lockAccepted: true }), false);
  // Paused / stale token / destroyed stop scheduling
  assert.equal(shouldContinueDetectLoop({ destroyed: false, tokenMatches: true, detectEnabled: false, lockAccepted: false }), false);
  assert.equal(shouldContinueDetectLoop({ destroyed: false, tokenMatches: false, detectEnabled: true, lockAccepted: false }), false);
  assert.equal(shouldContinueDetectLoop({ destroyed: true, tokenMatches: true, detectEnabled: true, lockAccepted: false }), false);
});

test('executeWriteRequests reconciles partial failure, refresh-safe state, and copy dedupe', async () => {
  // Partial failure: POST copy succeeds, PUT read fails -> result becomes owned with saved copy, actionable error, no full success toast
  const initial = {
    query: '9780441172719',
    verdict: 'not_owned_tbr',
    headline: 'Not owned · On your TBR',
    matches: [{ id: 'w1', title: 'Dune' }],
    work: { id: 'w1', title: 'Dune', owned: false, owned_copies: 0, copies: [], user_status: 'tbr', user_book: { status: 'tbr' } }
  };
  const plan = planAddToLibrary(initial, { format: 'hardcover', markRead: true });
  const calls = [];
  const partial = await executeWriteRequests(plan, {
    result: initial,
    callApi: async (req) => {
      calls.push(req);
      if (req.method === 'POST') return { id: 'c1', work_id: 'w1', format: 'hardcover', quantity: 1, lent_to: '', notes: '' };
      throw new Error('server timeout');
    }
  });
  assert.equal(calls.length, 2);
  assert.equal(partial.ok, false);
  assert.equal(partial.committedCount, 1);
  assert.equal(partial.copySaved, true);
  assert.equal(partial.toast, '');
  assert.match(partial.error, /Copy was saved/i);
  assert.match(partial.error, /server timeout/);
  assert.equal(partial.result.work.owned, true);
  assert.equal(partial.result.work.owned_copies, 1);
  assert.equal(partial.result.work.copies.length, 1);
  assert.equal(partial.result.work.user_status, 'tbr');
  assert.equal(partial.result.verdict, 'owned_unread');
  // Original object is not mutated
  assert.equal(initial.work.owned, false);
  // Subsequent planAddToLibrary on reconciled result returns null (prevents duplicate POST)
  assert.equal(planAddToLibrary(partial.result, { format: 'hardcover', markRead: true }), null);

  // Full failure on first request leaves state unowned and retryable
  const failFirst = await executeWriteRequests(plan, {
    result: initial,
    callApi: async () => {
      throw new Error('offline');
    }
  });
  assert.equal(failFirst.ok, false);
  assert.equal(failFirst.committedCount, 0);
  assert.equal(failFirst.copySaved, false);
  assert.equal(failFirst.result.work.owned, false);
  assert.equal(failFirst.error, 'offline');

  // Create work returns committed WorkDetail even if a follow-up refresh fails
  const candidateResult = {
    query: '9780441172719',
    verdict: 'not_in_library',
    headline: 'Not in your library',
    candidate: { title: 'Dune', authors: ['Frank Herbert'], isbn13: '9780441172719' }
  };
  const createPlan = planAddToLibrary(candidateResult, { format: 'paperback', markRead: true });
  const created = await executeWriteRequests(createPlan, {
    result: candidateResult,
    callApi: async () => ({
      id: 'w9',
      title: 'Dune',
      owned: true,
      owned_copies: 1,
      copies: [{ id: 'c9', format: 'paperback', quantity: 1 }],
      user_status: 'read',
      user_book: { status: 'read' }
    })
  });
  assert.equal(created.ok, true);
  assert.equal(created.targetWorkId, 'w9');
  assert.equal(created.result.work.owned, true);
  assert.equal(created.result.verdict, 'owned_read');
  assert.equal(created.toast, 'Added to library and marked read');

  // applyCommittedMutation dedupes copy by id if reapplied
  const deduped = applyCommittedMutation(partial.result, {
    method: 'POST',
    path: '/api/v1/works/w1/copies',
    response: { id: 'c1', work_id: 'w1', format: 'hardcover', quantity: 1 }
  });
  assert.equal(deduped.work.copies.length, 1);
  assert.equal(deduped.work.owned_copies, 1);
  assert.deepEqual(deduped.work.owned_formats, ['hardcover']);
  assert.equal(deduped.headline, 'Owned (print) · Unread (on your TBR)');

  // Adding a physical copy to an audiobook-only work updates owned_formats and preserves audiobookshelf_url
  const audioOnly = {
    query: '9780441172719',
    verdict: 'owned_unread',
    headline: 'Owned (audiobook only) · Unread',
    work: {
      id: 'w2',
      title: 'Dune',
      owned: true,
      owned_copies: 1,
      owned_formats: ['audiobook'],
      audiobookshelf_url: 'https://abs.example/item/li_1',
      copies: [{ id: 'c_abs', format: 'audiobook', quantity: 1, audiobookshelf_url: 'https://abs.example/item/li_1' }],
      user_status: 'none',
      user_book: { status: 'none' }
    }
  };
  const withPrint = applyCommittedMutation(audioOnly, {
    method: 'POST',
    path: '/api/v1/works/w2/copies',
    response: { id: 'c_print', work_id: 'w2', format: 'paperback', quantity: 1 }
  });
  assert.deepEqual(withPrint.work.owned_formats, ['audiobook', 'paperback']);
  assert.equal(withPrint.work.owned_copies, 2);
  assert.equal(withPrint.work.audiobookshelf_url, 'https://abs.example/item/li_1');
  assert.equal(withPrint.headline, 'Owned (print + audiobook) · Unread');
});
