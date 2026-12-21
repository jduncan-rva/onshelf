import { test } from 'node:test';
import { deepEqual, equal } from 'node:assert/strict';
import { expandSearchLinks, scanSearchLinkInput, showScanSearchLinks, validateSearchLink } from './searchLinks.mjs';

test('expands and encodes all placeholders, with raw query fallback', () => {
  const links = [{ label: 'Find', url_template: 'https://example.com/?q={query}&t={title}&a={author}&i={isbn}&again={title}' }];
  equal(expandSearchLinks(links, { title: 'A & B', author: 'C/D', isbn: '1 2', query: 'ignored' })[0].url, 'https://example.com/?q=A%20%26%20B%20C%2FD&t=A%20%26%20B&a=C%2FD&i=1%202&again=A%20%26%20B');
  equal(expandSearchLinks(links, { query: 'raw & scan' })[0].url, 'https://example.com/?q=raw%20%26%20scan&t=&a=&i=&again=');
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
    { label: 'Search', url: 'https://example.com/?t=Dune%20Messiah&a=Frank%20Herbert' }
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
