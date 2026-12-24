import test from 'node:test';
import assert from 'node:assert/strict';
import {
  THRIFTBOOKS_BUYBACK_URL,
  copyISBN,
  normalizeBuyBackISBN,
  pickPreferredISBN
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

test('pickPreferredISBN prefers ISBN-13 over ISBN-10 and checksum-valid over bad', () => {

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
