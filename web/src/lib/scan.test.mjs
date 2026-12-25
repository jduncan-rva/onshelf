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
  normalizeISBN,
  defaultCopyFormat,
  availableCopyFormats,
  isBareAsinMiss,
  resolveKindleAsin,
  planAddBookLookup,
  canAddToLibraryForResult,
  canAddToTBRForResult,
  selectCheckCandidate,
  resultSelectionKey,
  buildCandidateSummary,
  buildFamilyOwnershipItems,
  canOpenRecordForResult,
  reconcileCandidateList,
  resolveSelectedCheckMatch,
  planAddToLibrary,
  planAddToTBR,
  applyCommittedMutation,
  executeWriteRequests,
  refreshAfterWrite,
  buildResultMetadata,
  formatCopySummary,
  buildCallerReadSummary,
  resolveSheetView
} from './scan.mjs';
import { kindleLinkUrl } from './kindle.mjs';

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

  // New book, Read unchecked -> owned=true, status='none' (no status_if_unset; domain defaults print to TBR)
  const createUnread = planAddToLibrary(newCandidateResult, { format: 'hardcover', markRead: false });
  assert.equal(createUnread.kind, 'create_work');
  assert.equal(createUnread.requests.length, 1);
  assert.equal(createUnread.requests[0].method, 'POST');
  assert.equal(createUnread.requests[0].path, '/api/v1/works');
  assert.equal(createUnread.requests[0].body.owned, true);
  assert.equal(createUnread.requests[0].body.status, 'none');
  assert.equal('status_if_unset' in createUnread.requests[0].body, false);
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

test('planAddToTBR writes caller status only for owned and unowned works not already TBR', async () => {
  assert.equal(planAddToTBR({ work: { id: 'w1', owned: false, user_status: 'tbr' } }), null);
  assert.equal(planAddToTBR({ work: { id: 'w1', owned: true, user_status: 'tbr' } }), null);
  assert.equal(canAddToTBRForResult({ work: { id: 'w1', owned: true, user_status: 'tbr' } }), false);

  const unownedPlan = planAddToTBR({ work: { id: 'w1', owned: false, user_status: 'none' } });
  assert.deepEqual(unownedPlan.requests, [
    { method: 'PUT', path: '/api/v1/works/w1/user-state', body: { status: 'tbr' } }
  ]);

  // Owned copies (print, audiobook, or mixed) get the same user-state-only write and keep their copies
  const ownedWork = {
    query: 'Dune',
    verdict: 'owned_read',
    headline: 'Owned (audiobook) · Already read',
    work: {
      id: 'w_abs',
      title: 'Dune',
      owned: true,
      owned_copies: 1,
      owned_formats: ['audiobook'],
      copies: [{ id: 'c_abs', format: 'audiobook', quantity: 1, source: 'audiobookshelf' }],
      user_status: 'read'
    }
  };
  assert.equal(canAddToTBRForResult(ownedWork), true);
  const ownedPlan = planAddToTBR(ownedWork);
  assert.equal(ownedPlan.kind, 'update_status');
  assert.deepEqual(ownedPlan.requests, [
    { method: 'PUT', path: '/api/v1/works/w_abs/user-state', body: { status: 'tbr' } }
  ]);
  const ownedOutcome = await executeWriteRequests(ownedPlan, {
    result: ownedWork,
    callApi: async () => ({ status: 'tbr' })
  });
  assert.equal(ownedOutcome.ok, true);
  assert.equal(ownedOutcome.result.work.user_status, 'tbr');
  assert.equal(ownedOutcome.result.work.copies.length, 1);
  assert.equal(ownedOutcome.result.work.copies[0].id, 'c_abs');
  assert.equal(ownedOutcome.result.work.owned_copies, 1);

  // Fresh unowned creation posts an unowned TBR work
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

  // Missing / none status omits the "Your status" row completely instead of showing "Unlisted"
  assert.deepEqual(buildCallerReadSummary({ user_status: 'none' }), []);
  assert.deepEqual(buildCallerReadSummary({ user_status: 'none', read_count: 1 }), [
    { label: 'Reads', value: '1 read', mono: true }
  ]);
  assert.deepEqual(buildCallerReadSummary({}), []);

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

test('selecting a non-first candidate drives payloads, clears stale fields, and handles missing ISBN', async () => {
  const cand0 = {
    candidate: {
      title: 'Dune',
      authors: ['Frank Herbert'],
      isbn13: '9780441172719',
      first_published_year: 1965,
      openlibrary_work_key: '/works/OL1W'
    },
    matched_by: 'openlibrary_work_key',
    verdict: 'owned_read',
    headline: 'Owned (print) · Already read',
    work: { id: 'w_dune', title: 'Dune', owned: true, owned_formats: ['hardcover'], user_status: 'read' },
    household_activity: [{ user_id: 'u2', display_name: 'Sam', status: 'read' }],
    series_context: { series_id: 's1', name: 'Dune', position: 1, owned_volumes: 1, fills_gap: false }
  };
  const cand1 = {
    candidate: {
      title: 'Dune Messiah',
      authors: ['Frank Herbert'],
      first_published_year: 1969,
      openlibrary_work_key: '/works/OL2W',
      cover_url: 'https://covers.openlibrary.org/b/id/2-M.jpg',
      series_name: 'Dune',
      series_position: 2
    },
    matched_by: 'none',
    verdict: 'not_in_library',
    headline: 'Not in your library',
    series_context: { series_id: 's1', name: 'Dune', position: 2, position_label: '2', owned_volumes: 2, fills_gap: true }
  };
  const cand2 = {
    candidate: {
      title: 'Children of Dune',
      authors: ['Frank Herbert']
    },
    matched_by: 'none',
    verdict: 'not_in_library',
    headline: 'Not in your library'
  };

  const initial = {
    query: 'dune sequel',
    matched_by: cand0.matched_by,
    verdict: cand0.verdict,
    headline: cand0.headline,
    work: cand0.work,
    household_activity: cand0.household_activity,
    series_context: cand0.series_context,
    candidate: cand0.candidate,
    candidates: [cand0, cand1, cand2]
  };

  // Switch to candidate 1 (no ISBN): stale work and household_activity are cleared
  const selected1 = selectCheckCandidate(initial, 1);
  assert.equal(selected1.work, undefined);
  assert.equal(selected1.household_activity, undefined);
  assert.equal(selected1.verdict, 'not_in_library');
  assert.equal(selected1.candidate.title, 'Dune Messiah');
  assert.equal(selected1.series_context.fills_gap, true);

  // Selection key changes between two candidates that both lack ISBN
  assert.notEqual(resultSelectionKey(selected1, 1), resultSelectionKey(selectCheckCandidate(initial, 2), 2));

  // Build summaries for rows
  const row1 = buildCandidateSummary(cand1);
  assert.equal(row1.title, 'Dune Messiah');
  assert.equal(row1.authorText, 'Frank Herbert');
  assert.equal(row1.year, 1969);
  assert.equal(row1.isbn, '');
  assert.equal(row1.coverUrl, 'https://covers.openlibrary.org/b/id/2-M.jpg');
  assert.equal(row1.ownershipLabel, 'Not in library');

  // Add to TBR uses candidate 1 metadata, not raw query or candidate 0
  const tbrPlan = planAddToTBR(selected1, { format: 'paperback' });
  assert.equal(tbrPlan.requests[0].body.title, 'Dune Messiah');
  assert.deepEqual(tbrPlan.requests[0].body.authors, ['Frank Herbert']);
  assert.equal(tbrPlan.requests[0].body.isbn, '');
  assert.equal(tbrPlan.requests[0].body.openlibrary_work_key, '/works/OL2W');
  assert.equal(tbrPlan.requests[0].body.series_name, 'Dune');
  assert.equal(tbrPlan.requests[0].body.series_position, 2);
  assert.equal(tbrPlan.requests[0].body.owned, false);
  assert.equal(tbrPlan.requests[0].body.status, 'tbr');

  // Add to library creates work, clears stale gap cue, and reconciles candidate list entry
  const libPlan = planAddToLibrary(selected1, { format: 'hardcover', markRead: false });
  assert.equal(libPlan.requests[0].body.title, 'Dune Messiah');
  assert.equal(libPlan.requests[0].body.isbn, '');
  assert.equal(libPlan.requests[0].body.owned, true);
  assert.equal(libPlan.requests[0].body.status, 'none');
  assert.equal('status_if_unset' in libPlan.requests[0].body, false);

  const outcome = await executeWriteRequests(libPlan, {
    result: selected1,
    candidateIndex: 1,
    callApi: async () => ({
      id: 'w_messiah',
      title: 'Dune Messiah',
      owned: true,
      owned_copies: 1,
      owned_formats: ['hardcover'],
      copies: [{ id: 'c_m1', format: 'hardcover', quantity: 1 }],
      user_status: 'tbr',
      user_book: { status: 'tbr' }
    })
  });
  assert.equal(outcome.ok, true);
  assert.match(outcome.toast, /TBR/);
  assert.equal(outcome.result.series_context, undefined);
  assert.equal(outcome.result.candidates[1].work.id, 'w_messiah');
  assert.equal(outcome.result.candidates[1].series_context, undefined);
  // Candidate 2 remains unowned when switching away; candidate 1 stays owned when switching back
  assert.equal(selectCheckCandidate(outcome.result, 2).work, undefined);
  assert.equal(selectCheckCandidate(outcome.result, 1).work.owned, true);
  assert.deepEqual(availableCopyFormats(selectCheckCandidate(outcome.result, 1)), ['kindle']);
  assert.equal(canAddToLibraryForResult(selectCheckCandidate(outcome.result, 1)), true);
  assert.equal(planAddToLibrary(selectCheckCandidate(outcome.result, 1), { format: 'hardcover' }), null);
  assert.equal(selectCheckCandidate(outcome.result, 1).work.user_status, 'tbr');
  assert.equal(canAddToTBRForResult(selectCheckCandidate(outcome.result, 1)), false);

  // Follow-up refresh updates candidate entry cleanly without losing sibling candidates
  const refreshed = {
    query: 'dune sequel',
    matched_by: 'openlibrary_work_key',
    verdict: 'owned_unread',
    headline: 'Owned (print) · Unread',
    work: { id: 'w_messiah', title: 'Dune Messiah', owned: true, owned_formats: ['hardcover'], user_status: 'none' },
    series_context: { series_id: 's1', name: 'Dune', position: 2, owned_volumes: 2, fills_gap: false }
  };
  const merged = reconcileCandidateList(refreshed, outcome.result.candidates, 1, outcome.result.candidate);
  assert.equal(merged.candidates.length, 3);
  assert.equal(merged.candidates[1].series_context.fills_gap, false);
  assert.equal(merged.candidates[2].verdict, 'not_in_library');
});

test('family-only matches show own verdict plus family alert, prevent 404 Open record, clear on switch, and acquire on shared work', async () => {
  const familyActivity = [
    { user_id: 'u2', display_name: 'Sam', status: 'read', owned_formats: ['hardcover'] },
    { user_id: 'u3', display_name: 'Alex', status: 'unread', owned_formats: ['audiobook', 'paperback'] }
  ];
  assert.deepEqual(buildFamilyOwnershipItems(familyActivity), [
    { userId: 'u2', name: 'Sam', formats: 'print', status: 'Read' },
    { userId: 'u3', name: 'Alex', formats: 'print + audiobook', status: 'Unread' }
  ]);
  assert.deepEqual(buildFamilyOwnershipItems([{ user_id: 'u4', display_name: 'Pat', status: 'unread' }]), [
    { userId: 'u4', name: 'Pat', formats: '', status: 'Unread' }
  ]);

  const familyOnlyWork = {
    id: 'w_shared',
    title: 'Dune',
    owned: false,
    owned_copies: 0,
    owned_formats: [],
    copies: [],
    user_status: 'none',
    user_book: { status: 'none', reflection: '', tags: [], impression: null },
    read_runs: []
  };
  const familyOnlyCand = {
    candidate: { title: 'Dune', authors: ['Frank Herbert'], isbn13: '9780441172719' },
    matched_by: 'isbn',
    verdict: 'not_in_library',
    headline: 'Not owned · Not on your shelf',
    work: familyOnlyWork,
    household_activity: familyActivity
  };
  const unownedCand = {
    candidate: { title: 'Dune Messiah', authors: ['Frank Herbert'] },
    matched_by: 'none',
    verdict: 'not_in_library',
    headline: 'Not in your library'
  };
  const check = {
    query: 'dune',
    matched_by: 'isbn',
    verdict: 'not_in_library',
    headline: 'Not owned · Not on your shelf',
    work: familyOnlyWork,
    household_activity: familyActivity,
    candidate: familyOnlyCand.candidate,
    candidates: [familyOnlyCand, unownedCand]
  };

  // Candidate summary keeps caller ownership separate from family ownership indicator.
  const famRow = buildCandidateSummary(familyOnlyCand);
  assert.equal(famRow.ownershipLabel, 'Not in library');
  assert.equal(famRow.familyLabel, 'Family: 2 own');
  assert.equal(buildCandidateSummary({ ...familyOnlyCand, household_activity: [familyActivity[0]] }).familyLabel, 'Family: Sam');
  assert.equal(buildCandidateSummary(unownedCand).familyLabel, '');

  // Family-only match cannot open GET /works/{id}, but can add a copy or TBR on the shared work.
  assert.equal(canOpenRecordForResult(check), false);
  assert.equal(canAddToLibraryForResult(check), true);
  assert.equal(canAddToTBRForResult(check), true);

  // Switching to another candidate clears the family alert completely.
  const switched = selectCheckCandidate(check, 1);
  assert.equal(switched.household_activity, undefined);
  assert.deepEqual(buildFamilyOwnershipItems(switched.household_activity), []);

  // resolveSelectedCheckMatch finds a family-only match inside candidates without GET /works.
  const resolved = resolveSelectedCheckMatch(
    { ...check, work: undefined, household_activity: undefined, verdict: 'not_in_library', headline: 'Not in your library' },
    'w_shared',
    [{ id: 'w_shared', title: 'Dune' }]
  );
  assert.equal(resolved.work.id, 'w_shared');
  assert.equal(resolved.household_activity.length, 2);

  // Adding a copy targets the shared work with no separate TBR write, preserves family alert, and unlocks Open record.
  const addPlan = planAddToLibrary(check, { format: 'paperback', markRead: false });
  assert.equal(addPlan.kind, 'add_copy');
  assert.deepEqual(addPlan.requests, [
    { method: 'POST', path: '/api/v1/works/w_shared/copies', body: { format: 'paperback', quantity: 1 } }
  ]);
  const copyOutcome = await executeWriteRequests(addPlan, {
    result: check,
    candidateIndex: 0,
    callApi: async () => ({ id: 'c_me', work_id: 'w_shared', format: 'paperback', quantity: 1 })
  });
  assert.equal(copyOutcome.ok, true);
  assert.equal(copyOutcome.result.verdict, 'owned_unread');
  assert.equal(copyOutcome.result.work.user_status, 'none');
  assert.equal(copyOutcome.result.household_activity.length, 2);
  assert.equal(canOpenRecordForResult(copyOutcome.result), true);

  // Adding to TBR targets the shared work user-state only and preserves family alert.
  const tbrPlan = planAddToTBR(check);
  assert.deepEqual(tbrPlan.requests, [
    { method: 'PUT', path: '/api/v1/works/w_shared/user-state', body: { status: 'tbr' } }
  ]);
  const tbrOutcome = await executeWriteRequests(tbrPlan, {
    result: check,
    candidateIndex: 0,
    callApi: async () => ({ status: 'tbr' })
  });
  assert.equal(tbrOutcome.ok, true);
  assert.equal(tbrOutcome.result.verdict, 'not_owned_tbr');
  assert.equal(tbrOutcome.result.work.owned, false);
  assert.equal(tbrOutcome.result.household_activity.length, 2);
  assert.equal(canOpenRecordForResult(tbrOutcome.result), true);
  assert.equal(canOpenRecordForResult(tbrOutcome.result, { cachedOnly: true }), false);
});

test('audio/ebook-only action gating, manual copy writes, partial failure, and cachedOnly guards', async () => {
  const audioWork = {
    query: 'Dune',
    verdict: 'owned_unread',
    headline: 'Owned (audiobook only) · Unread',
    series_context: { series_id: 's1', name: 'Dune', position: 1, owned_volumes: 2, fills_gap: false },
    work: {
      id: 'w_abs',
      title: 'Dune',
      owned: true,
      owned_copies: 1,
      owned_formats: ['audiobook'],
      audiobookshelf_url: 'https://abs.example/item/1',
      copies: [{ id: 'c_abs', format: 'audiobook', quantity: 1, source: 'audiobookshelf', audiobookshelf_url: 'https://abs.example/item/1' }],
      user_status: 'none',
      user_book: { status: 'none' }
    }
  };
  const ebookWork = { ...audioWork, work: { ...audioWork.work, owned_formats: ['ebook'] } };
  const bothDigital = { ...audioWork, work: { ...audioWork.work, owned_formats: ['audiobook', 'ebook'] } };
  const mixedWork = { ...audioWork, work: { ...audioWork.work, owned_formats: ['audiobook', 'paperback'] } };
  const printWork = { ...audioWork, work: { ...audioWork.work, owned_formats: ['hardcover'] } };
  const unknownWork = { ...audioWork, work: { ...audioWork.work, owned_formats: [] } };

  assert.equal(canAddToLibraryForResult(audioWork), true);
  assert.equal(canAddToLibraryForResult(ebookWork), true);
  assert.equal(canAddToLibraryForResult(bothDigital), true);
  assert.deepEqual(availableCopyFormats(mixedWork), ['kindle']);
  assert.deepEqual(availableCopyFormats(printWork), ['kindle']);
  assert.equal(canAddToLibraryForResult(mixedWork), true);
  assert.equal(canAddToLibraryForResult(printWork), true);
  assert.equal(planAddToLibrary(printWork, { format: 'hardcover' }), null);
  assert.equal(planAddToLibrary(mixedWork, { format: 'paperback' }), null);
  assert.equal(canAddToLibraryForResult(unknownWork), false);

  // TBR is offered for owned digital-only works (user state only), and cachedOnly disables all writes
  assert.equal(canAddToTBRForResult(audioWork), true);
  assert.deepEqual(planAddToTBR(audioWork).requests, [
    { method: 'PUT', path: '/api/v1/works/w_abs/user-state', body: { status: 'tbr' } }
  ]);
  assert.equal(canAddToTBRForResult(audioWork, { cachedOnly: true }), false);
  assert.equal(canAddToLibraryForResult(audioWork, { cachedOnly: true }), false);
  assert.equal(canAddToTBRForResult({ query: 'New', candidate: { title: 'New' } }, { cachedOnly: true }), false);

  // Unchecked Read -> POST manual copy only; backend handles print TBR and leaves managed copy untouched
  const copyOnly = planAddToLibrary(audioWork, { format: 'hardcover', markRead: false });
  assert.equal(copyOnly.kind, 'add_copy');
  assert.equal(copyOnly.toast, 'Physical copy added');
  assert.deepEqual(copyOnly.requests, [
    { method: 'POST', path: '/api/v1/works/w_abs/copies', body: { format: 'hardcover', quantity: 1 } }
  ]);

  // Checked Read -> POST manual copy + PUT user-state read; partial failure reconciles copy and blocks duplicate adds
  const copyAndRead = planAddToLibrary(audioWork, { format: 'paperback', markRead: true });
  assert.equal(copyAndRead.requests.length, 2);
  const partial = await executeWriteRequests(copyAndRead, {
    result: audioWork,
    callApi: async (req) => {
      if (req.method === 'POST') return { id: 'c_pb', work_id: 'w_abs', format: 'paperback', quantity: 1, source: 'manual' };
      throw new Error('timeout');
    }
  });
  assert.equal(partial.ok, false);
  assert.equal(partial.copySaved, true);
  assert.equal(partial.toast, '');
  assert.match(partial.error, /Copy was saved/i);
  assert.deepEqual(partial.result.work.owned_formats, ['audiobook', 'paperback']);
  assert.equal(partial.result.work.copies.length, 2);
  assert.equal(partial.result.work.copies[0].source, 'audiobookshelf');
  assert.equal(partial.result.work.audiobookshelf_url, 'https://abs.example/item/1');
  assert.equal(partial.result.work.user_status, 'none');
  assert.deepEqual(availableCopyFormats(partial.result), ['kindle']);
  assert.equal(canAddToLibraryForResult(partial.result), true);
  assert.equal(planAddToLibrary(partial.result, { format: 'paperback', markRead: false }), null);
});


test('acquisition delegates print TBR to domain, does not guess status from copy response, and refreshes honestly', async () => {
  for (const status of [undefined, 'none', 'tbr', 'reading', 'read', 'dnf']) {
    const result = { query: 'Dune', work: { id: 'w', owned: false, user_status: status } };
    const plan = planAddToLibrary(result);
    assert.deepEqual(plan.requests, [
      { method: 'POST', path: '/api/v1/works/w/copies', body: { format: 'paperback', quantity: 1 } }
    ]);
    const outcome = await executeWriteRequests(plan, {
      result,
      callApi: async () => ({ id: 'c', format: 'paperback', quantity: 1 })
    });
    assert.equal(outcome.ok, true);
    assert.equal(outcome.copySaved, true);
    assert.equal(outcome.result.work.owned, true);
    assert.equal(outcome.result.work.user_status, status);
    assert.deepEqual(availableCopyFormats(outcome.result), ['kindle']);
    assert.equal(planAddToLibrary(outcome.result, { format: 'paperback' }), null);
    assert.doesNotMatch(outcome.toast, /TBR/);

    // Successful check refresh surfaces the committed caller status.
    const checked = await refreshAfterWrite(outcome, {
      query: 'Dune',
      fetchCheck: async () => ({
        query: 'Dune',
        matched_by: 'isbn',
        verdict: 'owned_unread',
        headline: 'Owned (print) · Unread (on your TBR)',
        work: { id: 'w', owned: true, owned_formats: ['paperback'], user_status: status === 'reading' ? 'reading' : 'tbr' }
      }),
      fetchWork: async () => {
        throw new Error('should not fall back');
      }
    });
    assert.equal(checked.ok, true);
    assert.equal(checked.result.work.user_status, status === 'reading' ? 'reading' : 'tbr');
  }

  // Fallback work read runs when check returns a different work or throws.
  const base = { query: 'Dune', work: { id: 'w1', title: 'Dune', owned: false, owned_copies: 0, copies: [], user_status: 'none' } };
  const outcome = await executeWriteRequests(planAddToLibrary(base), {
    result: base,
    callApi: async () => ({ id: 'c1', work_id: 'w1', format: 'paperback', quantity: 1 })
  });
  const fallback = await refreshAfterWrite(outcome, {
    query: 'Dune',
    fetchCheck: async () => ({ query: 'Dune', work: { id: 'w_other' } }),
    fetchWork: async (id) => ({
      id,
      title: 'Dune',
      owned: true,
      owned_copies: 1,
      owned_formats: ['paperback'],
      user_status: 'tbr',
      user_book: { status: 'tbr' }
    })
  });
  assert.equal(fallback.ok, true);
  assert.equal(fallback.result.work.id, 'w1');
  assert.equal(fallback.result.work.user_status, 'tbr');
  assert.equal(fallback.result.headline, 'Owned (print) · Unread (on your TBR)');
  assert.equal(canAddToTBRForResult(fallback.result), false);

  // When both refresh calls fail, keep committed copy (no duplicate retry), do not guess status, and return an error.
  const failed = await refreshAfterWrite(outcome, {
    query: 'Dune',
    fetchCheck: async () => {
      throw new Error('check timeout');
    },
    fetchWork: async () => {
      throw new Error('network down');
    }
  });
  assert.equal(failed.ok, false);
  assert.match(failed.error, /Copy was saved/i);
  assert.match(failed.error, /network down/);
  assert.equal(failed.result.work.owned, true);
  assert.equal(failed.result.work.user_status, 'none');
  assert.deepEqual(availableCopyFormats(failed.result), ['kindle']);
  assert.equal(planAddToLibrary(failed.result, { format: 'paperback' }), null);
  assert.equal(planAddToLibrary(failed.result, { format: 'hardcover' }), null);

  // Matched create_work preserving an active status does not claim TBR in the toast.
  const createCandidate = { query: 'Dune', candidate: { title: 'Dune', authors: ['Frank Herbert'] } };
  const preservedCreate = await executeWriteRequests(planAddToLibrary(createCandidate, { format: 'hardcover', markRead: false }), {
    result: createCandidate,
    callApi: async () => ({
      id: 'w_existing',
      title: 'Dune',
      owned: true,
      owned_copies: 1,
      owned_formats: ['hardcover'],
      copies: [{ id: 'c_new', format: 'hardcover', quantity: 1 }],
      user_status: 'reading',
      user_book: { status: 'reading' }
    })
  });
  assert.equal(preservedCreate.ok, true);
  assert.equal(preservedCreate.result.work.user_status, 'reading');
  assert.equal(preservedCreate.toast, 'Added to library');
});

test('selectCheckCandidate propagates content_warnings and content_warning_status without leaking stale warnings', () => {
  const cand0 = {
    candidate: { title: 'Book One', authors: ['A. Author'] },
    matched_by: 'none',
    verdict: 'not_in_library',
    headline: 'Not in your library',
    content_warnings: [{ label: 'Violence', severity: 'graphic', origin: 'openwarnings' }],
    content_warning_status: 'has_warnings'
  };
  const cand1 = {
    candidate: { title: 'Book Two', authors: ['B. Author'] },
    matched_by: 'none',
    verdict: 'not_in_library',
    headline: 'Not in your library',
    content_warnings: [],
    content_warning_status: 'verified_none'
  };
  const cand2 = {
    candidate: { title: 'Book Three', authors: ['C. Author'] },
    matched_by: 'none',
    verdict: 'not_in_library',
    headline: 'Not in your library'
  };
  const initial = {
    query: 'book',
    matched_by: cand0.matched_by,
    verdict: cand0.verdict,
    headline: cand0.headline,
    content_warnings: cand0.content_warnings,
    content_warning_status: cand0.content_warning_status,
    candidate: cand0.candidate,
    candidates: [cand0, cand1, cand2]
  };

  const selected1 = selectCheckCandidate(initial, 1);
  assert.deepEqual(selected1.content_warnings, []);
  assert.equal(selected1.content_warning_status, 'verified_none');

  const selected2 = selectCheckCandidate(initial, 2);
  assert.equal(selected2.content_warnings, undefined);
  assert.equal(selected2.content_warning_status, undefined);

  const backTo0 = selectCheckCandidate(selected1, 0);
  assert.equal(backTo0.content_warnings.length, 1);
  assert.equal(backTo0.content_warnings[0].label, 'Violence');
  assert.equal(backTo0.content_warning_status, 'has_warnings');
});

test('formatCopySummary renders Ebook · Kindle and selectCheckCandidate/refreshAfterWrite preserve work.kindle_url', async () => {
  assert.deepEqual(
    formatCopySummary({ format: 'ebook', provider: 'kindle', quantity: 1, lent_to: '', notes: 'Kindle edition' }),
    { label: 'Ebook · Kindle', lentTo: '', notes: 'Kindle edition' }
  );
  assert.deepEqual(
    formatCopySummary({ format: 'ebook', provider: 'kindle', quantity: 2 }),
    { label: 'Ebook · Kindle ×2', lentTo: '', notes: '' }
  );
  assert.deepEqual(
    formatCopySummary({ format: 'ebook' }),
    { label: 'Ebook', lentTo: '', notes: '' }
  );

  const cand0 = {
    candidate: { title: 'Kindle Book', authors: ['A. Author'] },
    matched_by: 'isbn',
    verdict: 'owned_unread',
    headline: 'Owned (ebook) · Unread',
    work: { id: 'w_k', owned: true, owned_formats: ['ebook'], kindle_url: 'https://read.amazon.com/?asin=B08N5WRWNW' }
  };
  const cand1 = {
    candidate: { title: 'Print Book', authors: ['B. Author'] },
    matched_by: 'none',
    verdict: 'not_in_library',
    headline: 'Not in your library',
    work: { id: 'w_p', owned: true, owned_formats: ['paperback'] }
  };
  const result = {
    query: 'book',
    matched_by: cand0.matched_by,
    verdict: cand0.verdict,
    headline: cand0.headline,
    work: cand0.work,
    candidate: cand0.candidate,
    candidates: [cand0, cand1]
  };
  assert.equal(kindleLinkUrl(selectCheckCandidate(result, 1).work), '');
  assert.equal('kindle_url' in selectCheckCandidate(result, 1), false);
  assert.equal(kindleLinkUrl(selectCheckCandidate(result, 0).work), 'https://read.amazon.com/?asin=B08N5WRWNW');
  assert.equal('kindle_url' in selectCheckCandidate(result, 0), false);

  const outcome = {
    ok: true,
    targetWorkId: 'w_kindle',
    copySaved: true,
    result: { query: 'Dune', work: { id: 'w_kindle', owned: true, owned_formats: ['ebook'] } }
  };
  const fallback = await refreshAfterWrite(outcome, {
    query: 'Dune',
    fetchCheck: async () => { throw new Error('offline'); },
    fetchWork: async (id) => ({
      id,
      title: 'Dune',
      owned: true,
      owned_formats: ['ebook'],
      kindle_url: 'https://read.amazon.com/?asin=B08N5WRWNW',
      user_status: 'tbr'
    })
  });
  assert.equal(fallback.result.work.kindle_url, 'https://read.amazon.com/?asin=B08N5WRWNW');
  assert.equal(kindleLinkUrl(fallback.result.work), 'https://read.amazon.com/?asin=B08N5WRWNW');
  assert.equal('kindle_url' in fallback.result, false);
});

test('Kindle vs print defaults, duplicate-copy exclusion matrix, and ASIN-only-on-Kindle-save invariance', async () => {
  // Defaults: ASIN/link/share/pendingAsin -> kindle; ISBN/print -> physical; owned rules constrain defaults.
  assert.equal(defaultCopyFormat({ query: 'B08N5WRWNW' }), 'kindle');
  assert.equal(defaultCopyFormat({ query: 'https://www.amazon.com/Dune/dp/B08N5WRWNW' }), 'kindle');
  assert.equal(defaultCopyFormat({ query: 'Read "Dune" on Kindle\nhttps://a.co/d/abc123' }), 'kindle');
  assert.equal(defaultCopyFormat({ query: 'Dune', input_kind: 'kindle_share' }), 'kindle');
  assert.equal(defaultCopyFormat({ query: 'Dune', candidate: { format: 'hardcover' } }, 'B08N5WRWNW'), 'kindle');
  assert.equal(defaultCopyFormat({ query: '9780441172719', input_kind: 'isbn', candidate: { format: 'hardcover' } }), 'hardcover');
  assert.equal(defaultCopyFormat({ query: '9780441172719', work: { owned: true, owned_formats: ['paperback'], copies: [{ format: 'paperback' }] } }), 'kindle');

  const kindleOnly = {
    query: 'B08N5WRWNW',
    input_kind: 'asin',
    asin: 'B08N5WRWNW',
    work: { id: 'wk', owned: true, owned_formats: ['ebook'], copies: [{ id: 'ck', format: 'ebook', provider: 'kindle' }] }
  };
  const kindleByUrl = {
    query: 'B08N5WRWNW',
    work: { id: 'wk2', owned: true, owned_formats: ['ebook'], kindle_url: 'https://read.amazon.com/?asin=B08N5WRWNW' }
  };
  const nonKindleEbook = {
    query: 'B08N5WRWNW',
    work: { id: 'we', owned: true, owned_formats: ['ebook'], copies: [{ id: 'ce', format: 'ebook', provider: '' }] }
  };
  const kindleAndAudio = {
    query: 'B08N5WRWNW',
    work: {
      id: 'wka',
      owned: true,
      owned_formats: ['audiobook', 'ebook'],
      copies: [{ id: 'ca', format: 'audiobook' }, { id: 'ck', format: 'ebook', provider: 'kindle' }]
    }
  };
  const printAndKindle = {
    query: 'B08N5WRWNW',
    work: {
      id: 'wpk',
      owned: true,
      owned_formats: ['hardcover', 'ebook'],
      copies: [{ id: 'cp', format: 'hardcover' }, { id: 'ck', format: 'ebook', provider: 'kindle' }]
    }
  };
  const printAndNonKindle = {
    query: 'B08N5WRWNW',
    work: {
      id: 'wpn',
      owned: true,
      owned_formats: ['paperback', 'ebook'],
      copies: [{ id: 'cp', format: 'paperback' }, { id: 'ce', format: 'ebook' }]
    }
  };

  assert.deepEqual(availableCopyFormats(kindleOnly), ['paperback', 'hardcover']);
  assert.equal(defaultCopyFormat(kindleOnly, 'B08N5WRWNW'), 'paperback');
  assert.equal(planAddToLibrary(kindleOnly, { format: 'kindle' }), null);
  assert.deepEqual(availableCopyFormats(kindleByUrl), ['paperback', 'hardcover']);
  assert.deepEqual(availableCopyFormats(nonKindleEbook), ['paperback', 'hardcover', 'kindle']);
  assert.deepEqual(availableCopyFormats(kindleAndAudio), ['paperback', 'hardcover']);
  assert.deepEqual(availableCopyFormats(printAndKindle), []);
  assert.equal(canAddToLibraryForResult(printAndKindle), false);
  assert.equal(planAddToLibrary(printAndKindle, { format: 'kindle' }), null);
  assert.deepEqual(availableCopyFormats(printAndNonKindle), ['kindle']);

  // 1-step Kindle capture on existing print-owned work without and with Read.
  const addKindle = planAddToLibrary(printAndNonKindle, { format: 'kindle', markRead: false, pendingAsin: 'B08N5WRWNW' });
  assert.deepEqual(addKindle.requests, [
    { method: 'POST', path: '/api/v1/works/wpn/copies', body: { format: 'ebook', quantity: 1, provider: 'kindle', kindle_asin: 'B08N5WRWNW' } }
  ]);
  const addKindleRead = planAddToLibrary(printAndNonKindle, { format: 'kindle', markRead: true, pendingAsin: 'B08N5WRWNW' });
  assert.deepEqual(addKindleRead.requests, [
    { method: 'POST', path: '/api/v1/works/wpn/copies', body: { format: 'ebook', quantity: 1, provider: 'kindle', kindle_asin: 'B08N5WRWNW' } },
    { method: 'PUT', path: '/api/v1/works/wpn/user-state', body: { status: 'read' } }
  ]);
  const afterKindleCommit = await executeWriteRequests(addKindle, {
    result: printAndNonKindle,
    callApi: async () => ({ id: 'c_new_k', format: 'ebook', quantity: 1, provider: 'kindle', kindle_asin: 'B08N5WRWNW' })
  });
  assert.deepEqual(availableCopyFormats(afterKindleCommit.result), []);
  assert.equal(canAddToLibraryForResult(afterKindleCommit.result), false);

  // 1-step new Kindle create sends status 'none' (no status_if_unset) and toast reflects TBR commit.
  const newKindle = {
    query: 'https://www.amazon.com/Dune/dp/B08N5WRWNW',
    input_kind: 'kindle_link',
    asin: 'B08N5WRWNW',
    candidate: { title: 'Dune', authors: ['Frank Herbert'], asin: 'B08N5WRWNW' }
  };
  const createKindlePlan = planAddToLibrary(newKindle, { format: 'kindle', markRead: false });
  assert.equal(createKindlePlan.requests[0].body.format, 'ebook');
  assert.equal(createKindlePlan.requests[0].body.provider, 'kindle');
  assert.equal(createKindlePlan.requests[0].body.asin, 'B08N5WRWNW');
  assert.equal(createKindlePlan.requests[0].body.owned, true);
  assert.equal(createKindlePlan.requests[0].body.status, 'none');
  assert.equal('status_if_unset' in createKindlePlan.requests[0].body, false);
  const createdKindleOutcome = await executeWriteRequests(createKindlePlan, {
    result: newKindle,
    callApi: async () => ({ id: 'w_knew', title: 'Dune', owned: true, owned_copies: 1, owned_formats: ['ebook'], copies: [{ id: 'ck1', format: 'ebook', provider: 'kindle' }], user_status: 'tbr', user_book: { status: 'tbr' } })
  });
  assert.equal(createdKindleOutcome.toast, 'Kindle copy added and added to TBR');

  // Kindle create without ASIN omits asin key.
  const createNoAsin = planAddToLibrary({ query: 'Read Dune on Kindle https://a.co/d/abc', input_kind: 'kindle_share', candidate: { title: 'Dune' } }, { format: 'kindle', markRead: true });
  assert.equal(createNoAsin.requests[0].body.status, 'read');
  assert.equal(createNoAsin.requests[0].body.provider, 'kindle');
  assert.equal('asin' in createNoAsin.requests[0].body, false);

  // ASIN-only-on-Kindle-save invariance: print saves and TBR creates never carry provider or ASIN.
  const printSave = planAddToLibrary(newKindle, { format: 'paperback', markRead: false, pendingAsin: 'B08RETAIN1' });
  assert.equal(printSave.requests[0].body.format, 'paperback');
  assert.equal('provider' in printSave.requests[0].body, false);
  assert.equal('asin' in printSave.requests[0].body, false);
  const printCopySave = planAddToLibrary(nonKindleEbook, { format: 'hardcover', markRead: false, pendingAsin: 'B08RETAIN1' });
  assert.equal('provider' in printCopySave.requests[0].body, false);
  assert.equal('kindle_asin' in printCopySave.requests[0].body, false);
  const tbrKindleFormat = planAddToTBR(newKindle, { format: 'kindle' });
  assert.equal(tbrKindleFormat.requests[0].body.format, 'ebook');
  assert.equal(tbrKindleFormat.requests[0].body.owned, false);
  assert.equal('provider' in tbrKindleFormat.requests[0].body, false);
  assert.equal('asin' in tbrKindleFormat.requests[0].body, false);
});

test('bare-ASIN miss detection, title-slug candidate ASIN preservation, and AddBookModal lookup planning', () => {
  const miss = { query: 'B08MISS001', input_kind: 'asin', asin: 'B08MISS001', matched_by: 'none', verdict: 'not_in_library', headline: 'Not in library' };
  assert.equal(isBareAsinMiss(miss), true);
  assert.equal(isBareAsinMiss({ ...miss, candidate: { title: 'Found' } }), false);
  assert.equal(isBareAsinMiss({ ...miss, matches: [{ id: 'w1' }] }), false);
  assert.equal(isBareAsinMiss({ query: 'Dune', input_kind: 'text', matched_by: 'none' }), false);

  // Title-slug fallback preserves candidate.asin, result.asin, input_kind, and input_notice across selection.
  const cand0 = { candidate: { title: 'Book A', authors: ['A'], asin: 'B00CAND001' }, matched_by: 'none', verdict: 'not_in_library', headline: 'Not in library' };
  const cand1 = { candidate: { title: 'Book B', authors: ['B'] }, matched_by: 'none', verdict: 'not_in_library', headline: 'Not in library' };
  const fallback = {
    query: 'https://www.amazon.com/Book-A/dp/B08USER999',
    input_kind: 'kindle_link',
    asin: 'B08USER999',
    input_notice: 'Fell back to title slug.',
    matched_by: 'none',
    verdict: 'not_in_library',
    headline: 'Not in library',
    candidate: cand0.candidate,
    candidates: [cand0, cand1]
  };
  const sel1 = selectCheckCandidate(fallback, 1);
  assert.equal(sel1.asin, 'B08USER999');
  assert.equal(sel1.input_kind, 'kindle_link');
  assert.equal(sel1.input_notice, 'Fell back to title slug.');
  const sel0 = selectCheckCandidate(sel1, 0);
  assert.equal(sel0.candidate.asin, 'B00CAND001');
  assert.equal(buildCandidateSummary(cand0).asin, 'B00CAND001');
  assert.equal(buildCandidateSummary(cand1).asin, '');
  assert.equal(resolveKindleAsin(sel0, 'B08PEND111'), 'B08PEND111');
  assert.equal(resolveKindleAsin(sel0), 'B08USER999');
  assert.equal(resolveKindleAsin({ query: 'Book A', candidate: { title: 'Book A', asin: 'B00CAND001' } }), 'B00CAND001');

  // buildResultMetadata extracts ASIN and Amazon ISBN without leaking URL into isbn.
  assert.equal(buildResultMetadata({ query: 'https://www.amazon.com/dp/0441172717' }).isbn, '0-4411-7271-7');
  assert.equal(buildResultMetadata(fallback).isbn, '');
  assert.equal(buildResultMetadata(fallback).asin, 'B08USER999');

  // AddBookModal lookup planning: zero-network short link, Kindle prefill without leaking URL/ASIN into ISBN.
  const shortPlan = planAddBookLookup('https://a.co/d/xyz123');
  assert.equal(shortPlan.action, 'short_link');
  assert.equal(shortPlan.isbn, '');
  assert.ok(shortPlan.notice.includes('a.co'));
  const urlPlan = planAddBookLookup('https://www.amazon.com/Dune/dp/b08n5wrwnw');
  assert.deepEqual(urlPlan, { action: 'lookup', query: 'https://www.amazon.com/Dune/dp/b08n5wrwnw', isbn: '', asin: 'B08N5WRWNW', kindle: true, notice: '' });
  const isbnUrlPlan = planAddBookLookup('https://www.amazon.com/dp/0441172717');
  assert.deepEqual(isbnUrlPlan, { action: 'lookup', query: '0441172717', isbn: '0441172717', asin: '', kindle: false, notice: '' });
  assert.equal(planAddBookLookup('B08N5WRWNW').isbn, '');
  assert.equal(planAddBookLookup('B08N5WRWNW').kindle, true);
  assert.equal(planAddBookLookup('978-0-441-17271-9').isbn, '9780441172719');
  assert.equal(normalizeISBN('978-0-441-17271-9'), '9780441172719');
});
