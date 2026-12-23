import test from 'node:test';
import assert from 'node:assert/strict';
import {
  EAN13_DATA_MODULES,
  EAN13_QUIET_LEFT,
  EAN13_QUIET_RIGHT,
  EAN13_TOTAL_WIDTH,
  THRIFTBOOKS_BUYBACK_URL,
  buildBuyBackQueue,
  copyISBN,
  createStepperGuard,
  encodeEAN13,
  executeCopyStep,
  isValidISBN10,
  isValidISBN13,
  normalizeBuyBackISBN,
  pickEditionISBN,
  pickPreferredISBN,
  stepBounds,
  toBarcodeISBN13
} from './buyback.mjs';

test('THRIFTBOOKS_BUYBACK_URL targets the official BuyBack page', () => {
  assert.equal(THRIFTBOOKS_BUYBACK_URL, 'https://www.thriftbooks.com/buyback/');
});

test('normalizeBuyBackISBN strips ASCII/Unicode separators, uppercases X, and rejects empty/non-ISBN', () => {
  assert.equal(normalizeBuyBackISBN('978-0-441-17271-9'), '9780441172719');
  assert.equal(normalizeBuyBackISBN(' 978\u00a00441\u201317271\u20119 '), '9780441172719');
  assert.equal(normalizeBuyBackISBN('0-8044-2957-x'), '080442957X');
  assert.equal(normalizeBuyBackISBN(' 08044 2957x '), '080442957X');
  assert.equal(normalizeBuyBackISBN(''), '');
  assert.equal(normalizeBuyBackISBN('   '), '');
  assert.equal(normalizeBuyBackISBN(null), '');
  assert.equal(normalizeBuyBackISBN('B08N5WRWNW'), '');
  assert.equal(normalizeBuyBackISBN('12345'), '');
  assert.equal(normalizeBuyBackISBN('978-0-441-17271-X'), '');
});

test('checksum validation and ISBN-10 to ISBN-13 conversion use 978 prefix', () => {
  assert.equal(isValidISBN13('978-0-441-17271-9'), true);
  assert.equal(isValidISBN13('978-0-441-17271-0'), false);
  assert.equal(isValidISBN10('0-8044-2957-x'), true);
  assert.equal(isValidISBN10('0-8044-2957-0'), false);

  // Dune ISBN-10 -> ISBN-13
  assert.equal(toBarcodeISBN13('0-441-17271-7'), '9780441172719');
  // ISBN-10 ending in lowercase x -> ISBN-13
  assert.equal(toBarcodeISBN13('0-8044-2957-x'), '9780804429573');
  // 979 prefix ISBN-13 preserved
  assert.equal(toBarcodeISBN13('979-10-90636-07-1'), '9791090636071');
  // Invalid checksum rejected for barcode encoding
  assert.equal(toBarcodeISBN13('9780441172710'), null);
  assert.equal(toBarcodeISBN13('0804429570'), null);
  assert.equal(toBarcodeISBN13(''), null);
});

test('pickPreferredISBN and pickEditionISBN prefer ISBN-13 over ISBN-10 and checksum-valid over bad', () => {
  assert.equal(pickEditionISBN({ isbn10: '0-8044-2957-x', isbn13: '978-0-8044-2957-3' }), '9780804429573');
  assert.equal(pickEditionISBN({ isbn10: '0-8044-2957-x' }), '080442957X');
  assert.equal(pickEditionISBN({ asin: 'B000000001' }), '');

  assert.equal(
    pickPreferredISBN({
      primary_isbn: '0-441-17271-7',
      editions: [
        { asin: 'B001' },
        { isbn10: '0-8044-2957-x' },
        { isbn13: '978-0-441-17271-9' }
      ]
    }),
    '9780441172719'
  );

  // Checksum-valid ISBN-13 beats invalid ISBN-13 earlier in editions list
  assert.equal(
    pickPreferredISBN({
      editions: [
        { isbn13: '9780441172710' },
        { isbn13: '9780441172719' }
      ]
    }),
    '9780441172719'
  );

  // Falls back to ISBN-10 when no ISBN-13 exists
  assert.equal(
    pickPreferredISBN({
      editions: [{ asin: 'B001' }, { isbn10: '0-8044-2957-x' }]
    }),
    '080442957X'
  );

  // Falls back to primary_isbn for shelf summary rows without editions
  assert.equal(pickPreferredISBN({ primary_isbn: '0-8044-2957-x' }), '080442957X');
  assert.equal(pickPreferredISBN({ primary_isbn: '' }), '');
  assert.equal(pickPreferredISBN({}), '');
});

test('encodeEAN13 matches known GS1 EAN-13 bit encodings and handles ISBN-10 conversion', () => {
  // Known EAN-13: 9780441172719 (Dune)
  // First digit 9 => parity LGGLGL for digits 7,8,0,4,4,1
  // Right digits 1,7,2,7,1,9 => all R
  const expectedDuneBits = [
    '101',
    '0111011', // 7 (L)
    '0001001', // 8 (G)
    '0100111', // 0 (G)
    '0100011', // 4 (L)
    '0011101', // 4 (G)
    '0011001', // 1 (L)
    '01010',
    '1100110', // 1 (R)
    '1000100', // 7 (R)
    '1101100', // 2 (R)
    '1000100', // 7 (R)
    '1100110', // 1 (R)
    '1110100', // 9 (R)
    '101'
  ].join('');

  const enc13 = encodeEAN13('978-0-441-17271-9');
  assert.ok(enc13);
  assert.equal(enc13.isbn13, '9780441172719');
  assert.equal(enc13.convertedFromISBN10, false);
  assert.equal(enc13.bits.length, EAN13_DATA_MODULES);
  assert.equal(enc13.bits, expectedDuneBits);
  assert.equal(enc13.width, EAN13_TOTAL_WIDTH);
  assert.equal(enc13.quietLeft, EAN13_QUIET_LEFT);
  assert.equal(enc13.quietRight, EAN13_QUIET_RIGHT);
  assert.deepEqual(enc13.digits, { lead: '9', left: '780441', right: '172719' });

  // Converting ISBN-10 produces the exact same barcode bits
  const enc10 = encodeEAN13('0-441-17271-7');
  assert.ok(enc10);
  assert.equal(enc10.isbn13, '9780441172719');
  assert.equal(enc10.convertedFromISBN10, true);
  assert.equal(enc10.bits, expectedDuneBits);

  // ISBN-10 with lowercase x -> 9780804429573
  const encX = encodeEAN13('0-8044-2957-x');
  assert.ok(encX);
  assert.equal(encX.isbn13, '9780804429573');
  assert.equal(encX.convertedFromISBN10, true);

  // Verify bar geometry reconstructs the exact bitstring inside quiet zones
  const reconstructed = Array(EAN13_DATA_MODULES).fill('0');
  for (const bar of enc13.bars) {
    assert.ok(bar.x >= EAN13_QUIET_LEFT);
    assert.ok(bar.x + bar.width <= EAN13_QUIET_LEFT + EAN13_DATA_MODULES);
    for (let i = 0; i < bar.width; i++) {
      reconstructed[bar.x - EAN13_QUIET_LEFT + i] = '1';
    }
  }
  assert.equal(reconstructed.join(''), expectedDuneBits);

  // Known 979 ISBN-13 (parity LGGLGL, no ISBN-10 equivalent)
  const enc979 = encodeEAN13('979-10-90636-07-1');
  assert.ok(enc979);
  assert.equal(enc979.isbn13, '9791090636071');
  assert.equal(enc979.convertedFromISBN10, false);
  assert.equal(enc979.bits.length, 95);

  // Invalid checksum returns null (never renders unscannable code)
  assert.equal(encodeEAN13('9780441172710'), null);
});

test('copyISBN normalizes output, refuses empty writes, and reports unavailable/rejected clipboard', async () => {
  const writes = [];
  const okNav = {
    clipboard: {
      writeText: async (text) => { writes.push(text); }
    }
  };

  assert.deepEqual(await copyISBN('0-8044-2957-x', okNav), { ok: true, value: '080442957X' });
  assert.deepEqual(writes, ['080442957X']);

  // Empty / non-ISBN never writes to clipboard
  const empty = await copyISBN('   ', okNav);
  assert.equal(empty.ok, false);
  assert.equal(writes.length, 1);

  const nonIsbn = await copyISBN('B001234', okNav);
  assert.equal(nonIsbn.ok, false);
  assert.equal(writes.length, 1);

  // Unavailable clipboard API
  const unavail = await copyISBN('978-0-441-17271-9', {});
  assert.equal(unavail.ok, false);
  assert.match(unavail.error, /unavailable/i);

  // Rejected clipboard write
  const rejected = await copyISBN('978-0-441-17271-9', {
    clipboard: { writeText: async () => { throw new Error('NotAllowedError'); } }
  });
  assert.equal(rejected.ok, false);
  assert.match(rejected.error, /Could not copy/i);
});

test('buildBuyBackQueue skips missing ISBNs explicitly and preserves invalid-checksum ISBNs for manual copy', () => {
  const q = buildBuyBackQueue([
    { id: 'w1', title: 'Dune', primary_isbn: '978-0-441-17271-9' },
    { id: 'w2', title: 'No ISBN', primary_isbn: '' },
    { id: 'w3', title: 'X Book', primary_isbn: '0-8044-2957-x' },
    { id: 'w4', title: 'ASIN Only', primary_isbn: 'B000000001' },
    { id: 'w5', title: 'Bad Checksum', primary_isbn: '9780441172710' }
  ]);

  assert.equal(q.matchedCount, 5);
  assert.equal(q.skippedCount, 2);
  assert.equal(q.items.length, 3);
  assert.equal(q.items[0].isbn, '9780441172719');
  assert.ok(q.items[0].barcode);
  assert.equal(q.items[1].isbn, '080442957X');
  assert.equal(q.items[1].barcode.isbn13, '9780804429573');
  assert.equal(q.items[2].isbn, '9780441172710');
  assert.equal(q.items[2].barcode, null);
});

test('stepBounds handles empty, single-item, start, middle, and end boundaries honestly', () => {
  assert.deepEqual(stepBounds(0, 0), {
    index: 0, canPrev: false, canNext: false, isFirst: true, isLast: true, progressLabel: '0 / 0'
  });
  assert.deepEqual(stepBounds(0, 1), {
    index: 0, canPrev: false, canNext: false, isFirst: true, isLast: true, progressLabel: '1 / 1'
  });
  assert.deepEqual(stepBounds(-2, 3), {
    index: 0, canPrev: false, canNext: true, isFirst: true, isLast: false, progressLabel: '1 / 3'
  });
  assert.deepEqual(stepBounds(1, 3), {
    index: 1, canPrev: true, canNext: true, isFirst: false, isLast: false, progressLabel: '2 / 3'
  });
  assert.deepEqual(stepBounds(9, 3), {
    index: 2, canPrev: true, canNext: false, isFirst: false, isLast: true, progressLabel: '3 / 3'
  });
});

test('createStepperGuard invalidates stale loads and clipboard completions across reopen or navigation', () => {
  const guard = createStepperGuard();
  const s1 = guard.beginSession();
  const c1 = guard.beginCopy();

  // Navigating invalidates the in-flight copy, not the session
  guard.invalidateCopy();
  assert.equal(s1.isCurrent(), true);
  assert.equal(c1.isCurrent(), false);

  // Closing and reopening invalidates both previous session and copy
  const c2 = guard.beginCopy();
  guard.closeSession();
  assert.equal(s1.isCurrent(), false);
  assert.equal(c2.isCurrent(), false);

  const s2 = guard.beginSession();
  assert.equal(s1.isCurrent(), false);
  assert.equal(s2.isCurrent(), true);
});

test('executeCopyStep guards advancement, boundaries, and stale completions', async () => {
  const guard = createStepperGuard();
  guard.beginSession();

  // Rejected copy leaves index unchanged
  const rejected = await executeCopyStep({
    isbn: '9780441172719',
    index: 0,
    total: 3,
    advance: true,
    guard,
    copy: (raw) => copyISBN(raw, { clipboard: { writeText: async () => { throw new Error('denied'); } } })
  });
  assert.equal(rejected.ok, false);
  assert.equal(rejected.nextIndex, 0);
  assert.equal(rejected.advanced, false);
  assert.match(rejected.error, /Could not copy/i);

  // Unavailable clipboard leaves index unchanged
  const unavailable = await executeCopyStep({
    isbn: '9780441172719',
    index: 1,
    total: 3,
    advance: true,
    guard,
    copy: (raw) => copyISBN(raw, {})
  });
  assert.equal(unavailable.ok, false);
  assert.equal(unavailable.nextIndex, 1);
  assert.equal(unavailable.advanced, false);

  // Successful Copy ISBN (no advance) keeps index unchanged
  const copyOnly = await executeCopyStep({
    isbn: '0-8044-2957-x',
    index: 1,
    total: 3,
    advance: false,
    guard,
    copy: (raw) => copyISBN(raw, { clipboard: { writeText: async () => {} } })
  });
  assert.deepEqual(copyOnly, { ok: true, value: '080442957X', nextIndex: 1, advanced: false });

  // Successful Copy ISBN & Next advances within bounds
  const copyAdvance = await executeCopyStep({
    isbn: '0-8044-2957-x',
    index: 1,
    total: 3,
    advance: true,
    guard,
    copy: (raw) => copyISBN(raw, { clipboard: { writeText: async () => {} } })
  });
  assert.deepEqual(copyAdvance, { ok: true, value: '080442957X', nextIndex: 2, advanced: true });

  // Boundary: advance on last item is rejected cleanly without wrapping
  assert.equal(
    await executeCopyStep({
      isbn: '9780441172719',
      index: 2,
      total: 3,
      advance: true,
      guard,
      copy: () => assert.fail('must not copy when cannot advance past last item')
    }),
    null
  );

  // Stale completion after navigation returns null
  let resolveNavCopy;
  const pendingNav = executeCopyStep({
    isbn: '9780441172719',
    index: 0,
    total: 3,
    advance: true,
    guard,
    copy: () => new Promise((resolve) => { resolveNavCopy = resolve; })
  });
  guard.invalidateCopy();
  resolveNavCopy({ ok: true, value: '9780441172719' });
  assert.equal(await pendingNav, null);

  // Stale completion after close/reopen returns null
  let resolveReopenCopy;
  const pendingReopen = executeCopyStep({
    isbn: '9780441172719',
    index: 0,
    total: 3,
    advance: true,
    guard,
    copy: () => new Promise((resolve) => { resolveReopenCopy = resolve; })
  });
  guard.closeSession();
  guard.beginSession();
  resolveReopenCopy({ ok: false, error: 'stale error' });
  assert.equal(await pendingReopen, null);
});

test('BuyBack scope snapshots only owned physical copies and optional personal filters', async () => {
  const { buyBackScopeSnapshot } = await import('./buyback.mjs');
  assert.deepEqual(buyBackScopeSnapshot(), { q: '', title: '', author_name: '', ownership: 'owned', reading_state: 'all', format: 'physical', sort: '', genre: [], authorId: '', seriesId: '', tag: [], length: '', min_pages: '', max_pages: '', min_duration_minutes: '', max_duration_minutes: '', min_rating: '', max_rating: '', rated: '', mood: '', pace: '', worked: '', dragged: '', dnf_reason: '', keep: '' });
  assert.deepEqual(buyBackScopeSnapshot({ unread: true, tag: ' gifts ' }), { q: '', title: '', author_name: '', ownership: 'owned', reading_state: 'unread', format: 'physical', sort: '', genre: [], authorId: '', seriesId: '', tag: ['gifts'], length: '', min_pages: '', max_pages: '', min_duration_minutes: '', max_duration_minutes: '', min_rating: '', max_rating: '', rated: '', mood: '', pace: '', worked: '', dragged: '', dnf_reason: '', keep: '' });
});
