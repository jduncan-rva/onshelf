import { test } from 'node:test';
import { deepEqual, equal } from 'node:assert/strict';
import assert from 'node:assert/strict';
import { copyISBN, expandSearchLinks, normalizeISBN, pickPreferredISBN, scanSearchLinkInput, showScanSearchLinks, validateSearchLink } from './searchLinks.mjs';

test('expands and encodes all placeholders', () => {
  const links = [{ label: 'Find', url_template: 'https://example.com/?q={query}&t={title}&a={author}&i={isbn}&again={title}' }];
  equal(expandSearchLinks(links, { title: 'A & B', author: 'C/D', isbn: '1 2', query: 'ignored' })[0].url, 'https://example.com/?q=A%20%26%20B%20C%2FD&t=A%20%26%20B&a=C%2FD&i=1%202&again=A%20%26%20B');
});
test('withholds {title} templates without a title and keeps raw trimmed query for the rest', () => {
  equal(expandSearchLinks([{ label: 'Title', url_template: 'https://example.com/?t={title}' }], { query: 'raw' }).length, 0);
  equal(expandSearchLinks([{ label: 'Title', url_template: 'https://example.com/?t={title}' }], { title: '  ', query: 'raw' }).length, 0);
  deepEqual(expandSearchLinks([{ label: 'Q', url_template: 'https://example.com/?q={query}&a={author}' }], { query: '  raw & scan  ', author: '  ' }), [
    { label: 'Q', copyIsbn: false, isbn: '', url: 'https://example.com/?q=raw%20%26%20scan&a=' }
  ]);
});
test('omits isbn-only templates without an ISBN', () => {
  deepEqual(expandSearchLinks([{ label: 'ISBN', url_template: 'https://example.com/{isbn}' }]), []);
  equal(expandSearchLinks([{ label: 'ISBN', url_template: 'https://example.com/{isbn}' }], { isbn: '123' }).length, 1);
});
test('validates labels and URL schemes', () => {
  equal(Boolean(validateSearchLink({ label: '  ', url_template: 'https://example.com' }).label), true);
  for (const url_template of ['bad', 'javascript:alert(1)', 'data:text/plain,hello', 'https:example.com', 'http:///example.com', 'https://example.com/%zz', 'https://example.com/%2']) equal(Boolean(validateSearchLink({ label: 'x', url_template }).url_template), true);
  deepEqual(validateSearchLink({ label: ' x ', url_template: 'https://example.com/a%20b?q={query}%26x' }), { label: '', url_template: '' });
});
test('scanSearchLinkInput isolates selected candidate or work metadata and handles missing ISBN', () => {
  const fromCandidateNoISBN = scanSearchLinkInput({
    query: 'rough title',
    candidate: { title: 'Dune Messiah', authors: ['Frank Herbert'] }
  });
  deepEqual(fromCandidateNoISBN, { title: 'Dune Messiah', author: 'Frank Herbert', isbn: '', query: 'rough title' });
  const links = [
    { label: 'ISBN', url_template: 'https://example.com/isbn/{isbn}' },
    { label: 'Search', url_template: 'https://example.com/?t={title}&a={author}' }
  ];
  deepEqual(expandSearchLinks(links, fromCandidateNoISBN), [
    { label: 'Search', copyIsbn: false, isbn: '', url: 'https://example.com/?t=Dune%20Messiah&a=Frank%20Herbert' }
  ]);

  // Matched work never leaks stale candidate fields
  deepEqual(
    scanSearchLinkInput({
      query: 'rough title',
      work: { title: 'Dune', authors: [{ name: 'Frank Herbert' }], primary_isbn: '9780441172719' },
      candidate: { title: 'Wrong', authors: ['Other'], isbn13: '9999999999999' }
    }),
    { title: 'Dune', author: 'Frank Herbert', isbn: '9780441172719', query: 'rough title' }
  );

  // Unmatched miss without candidate yields empty title/author/isbn
  deepEqual(scanSearchLinkInput({ query: 'unmatched' }), { title: '', author: '', isbn: '', query: 'unmatched' });
});

test('scan links only for online unowned resolved results', () => {
  const result = { work: { owned: false } };
  equal(showScanSearchLinks({ view: 'result', result }), true);
  equal(showScanSearchLinks({ view: 'result', result: { candidate: {} } }), true);
  equal(showScanSearchLinks({ view: 'result', result: { work: { owned: true } } }), false);
  equal(showScanSearchLinks({ cachedOnly: true, view: 'result', result }), false);
  equal(showScanSearchLinks({ view: 'local_pending', result }), false);
});

test('normalizeISBN strips ASCII/Unicode separators, uppercases X, and rejects empty/non-ISBN', () => {
  assert.equal(normalizeISBN('978-0-441-17271-9'), '9780441172719');
  assert.equal(normalizeISBN(' 978\u00a00441\u201317271\u20119 '), '9780441172719');
  assert.equal(normalizeISBN('0-8044-2957-x'), '080442957X');
  assert.equal(normalizeISBN(' 08044 2957x '), '080442957X');
  assert.equal(normalizeISBN(''), '');
  assert.equal(normalizeISBN('   '), '');
  assert.equal(normalizeISBN(null), '');
  assert.equal(normalizeISBN('B08N5WRWNW'), '');
  assert.equal(normalizeISBN('12345'), '');
  assert.equal(normalizeISBN('978-0-441-17271-X'), '');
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

test('expandSearchLinks gates owned_only and copy_isbn links', () => {
  const links = [
    { label: 'Plain', url_template: 'https://example.com/?q={query}' },
    { label: 'Own', url_template: 'https://example.com/?q={query}', owned_only: true },
    { label: 'Copy', url_template: 'https://example.com/', copy_isbn: true }
  ];
  deepEqual(expandSearchLinks(links, { title: 'T' }).map((l) => l.label), ['Plain']);
  deepEqual(expandSearchLinks(links, { title: 'T', owned: true }).map((l) => l.label), ['Plain', 'Own']);
  const out = expandSearchLinks(links, { title: 'T', owned: true, isbn: '978-0-441-17271-9' });
  deepEqual(out.map((l) => l.label), ['Plain', 'Own', 'Copy']);
  equal(out[2].copyIsbn, true);
  equal(out[2].isbn, '9780441172719');
});
