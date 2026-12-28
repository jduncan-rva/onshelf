import test from 'node:test';
import { readFileSync } from 'node:fs';
import assert from 'node:assert/strict';
import {
  SHORT_LINK_NOTICE,
  copyFormatLabel,
  isKindleCopy,
  isKindleProvider,
  isValidKindleASIN,
  kindleLinkUrl,
  isbnForms,
  normalizeKindleASIN,
  parseLookupInput,
  validateKindleASIN
} from './kindle.mjs';
import { hasOwnedAudiobook } from './format.mjs';

test('Kindle ASIN helpers normalize and enforce shared 10-char leading-B with digit rule', () => {
  assert.equal(normalizeKindleASIN('  b08n5wrwnw  '), 'B08N5WRWNW');
  assert.equal(normalizeKindleASIN(null), '');

  for (const valid of ['B08N5WRWNW', '  b000000000 ', 'B1ABCDEFGH', 'B99999999Z']) {
    assert.equal(isValidKindleASIN(valid), true, `expected valid: ${valid}`);
    assert.equal(validateKindleASIN(valid), '', `expected no error: ${valid}`);
  }

  assert.equal(isValidKindleASIN(''), false);
  assert.equal(validateKindleASIN(''), '');
  assert.equal(validateKindleASIN('   '), '');

  for (const invalid of ['BABCDEFGHI', '0441172717', 'B08N5WRWN', 'B08N5WRWNWX', 'B08N5-WRWN', 'A08N5WRWNW']) {
    assert.equal(isValidKindleASIN(invalid), false, `expected invalid: ${invalid}`);
    assert.ok(validateKindleASIN(invalid), `expected error message for: ${invalid}`);
  }
});

test('Kindle provider and copyFormatLabel render Ebook · Kindle only for Kindle ebooks', () => {
  assert.equal(isKindleProvider('kindle'), true);
  assert.equal(isKindleProvider(' Kindle '), true);
  assert.equal(isKindleProvider(''), false);
  assert.equal(isKindleProvider(undefined), false);

  assert.equal(isKindleCopy({ format: 'ebook', provider: 'kindle' }), true);
  assert.equal(isKindleCopy({ format: 'ebook' }), false);
  assert.equal(isKindleCopy({ format: 'paperback', provider: 'kindle' }), false);
  assert.equal(isKindleCopy(null), false);

  assert.equal(copyFormatLabel({ format: 'ebook', provider: 'kindle' }), 'Ebook · Kindle');
  assert.equal(copyFormatLabel({ format: 'ebook', provider: '' }), 'Ebook');
  assert.equal(copyFormatLabel({ format: 'ebook' }), 'Ebook');
  assert.equal(copyFormatLabel({ format: 'hardcover' }), 'Hardcover');
  assert.equal(copyFormatLabel({ format: 'paperback', provider: 'kindle' }), 'Paperback');
  assert.equal(copyFormatLabel({ format: 'audiobook' }), 'Audiobook');
  assert.equal(copyFormatLabel({ format: '' }), '');
  assert.equal(copyFormatLabel(null), '');
});

test('kindleLinkUrl accepts only safe server kindle_url and never derives links from ASINs', () => {
  assert.equal(
    kindleLinkUrl({ kindle_url: 'https://read.amazon.com/?asin=B08N5WRWNW' }),
    'https://read.amazon.com/?asin=B08N5WRWNW'
  );
  assert.equal(
    kindleLinkUrl({ kindle_url: '  https://read.amazon.com/?asin=B08N5WRWNW  ' }),
    'https://read.amazon.com/?asin=B08N5WRWNW'
  );
  assert.equal(
    kindleLinkUrl({ editions: [{ format: 'ebook', asin: 'B08N5WRWNW' }] }),
    ''
  );
  assert.equal(
    kindleLinkUrl({ copies: [{ format: 'ebook', provider: 'kindle', kindle_asin: 'B08N5WRWNW' }] }),
    ''
  );
  for (const unsafe of ['javascript:alert(1)', 'data:text/html,<script>', 'ftp://example.com', '/?asin=B08N5WRWNW', '   ', '']) {
    assert.equal(kindleLinkUrl({ kindle_url: unsafe }), '', `expected rejected: ${unsafe}`);
  }
  assert.equal(kindleLinkUrl(null), '');
});

test('ebook/Kindle-only works never trigger the audiobook cover-corner badge', () => {
  assert.equal(hasOwnedAudiobook(['ebook']), false);
  assert.equal(hasOwnedAudiobook(['ebook', 'kindle']), false);
  assert.equal(hasOwnedAudiobook(['audiobook']), true);
  assert.equal(hasOwnedAudiobook(['ebook', 'audiobook']), true);
});

test('parseLookupInput classifies ISBNs, ASINs, Amazon/Kindle links, share snippets, and short links locally', () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = () => {
    throw new Error('parseLookupInput must never issue network requests');
  };
  try {
    // Bare ISBN-10 / ISBN-13 (valid checksum only).
    assert.deepEqual(parseLookupInput('0-441-17271-7'), {
      raw: '0-441-17271-7', kind: 'isbn', isbn: '0441172717', asin: '', text: '', notice: ''
    });
    assert.deepEqual(parseLookupInput('080442957x'), {
      raw: '080442957x', kind: 'isbn', isbn: '080442957X', asin: '', text: '', notice: ''
    });
    assert.deepEqual(parseLookupInput('978-0-441-17271-9'), {
      raw: '978-0-441-17271-9', kind: 'isbn', isbn: '9780441172719', asin: '', text: '', notice: ''
    });
    assert.equal(parseLookupInput('9780441172710').kind, 'text');

    // Bare Kindle ASIN vs ordinary 10-letter B-words.
    assert.deepEqual(parseLookupInput('  b00b7npry8  '), {
      raw: 'b00b7npry8', kind: 'asin', isbn: '', asin: 'B00B7NPRY8', text: '', notice: ''
    });
    assert.equal(parseLookupInput('Bookkeeper').kind, 'text');
    assert.equal(parseLookupInput('BABCDEFGHI').kind, 'text');

    // Amazon product URLs across domains and path patterns.
    const slugURL = 'https://www.amazon.com/Project-Hail-Mary-Andy-Weir-ebook/dp/B08FHBV4ZX/ref=sr_1_1?qid=123';
    assert.deepEqual(parseLookupInput(slugURL), {
      raw: slugURL, kind: 'kindle_link', isbn: '', asin: 'B08FHBV4ZX', text: 'Project Hail Mary Andy Weir', notice: ''
    });
    assert.deepEqual(parseLookupInput('https://www.amazon.co.uk/gp/product/b00b7npry8'), {
      raw: 'https://www.amazon.co.uk/gp/product/b00b7npry8', kind: 'kindle_link', isbn: '', asin: 'B00B7NPRY8', text: '', notice: ''
    });
    assert.deepEqual(parseLookupInput('https://www.amazon.de/gp/aw/d/B00B7NPRY8/'), {
      raw: 'https://www.amazon.de/gp/aw/d/B00B7NPRY8/', kind: 'kindle_link', isbn: '', asin: 'B00B7NPRY8', text: '', notice: ''
    });
    assert.deepEqual(parseLookupInput('amazon.com/exec/obidos/ASIN/B00B7NPRY8'), {
      raw: 'amazon.com/exec/obidos/ASIN/B00B7NPRY8', kind: 'kindle_link', isbn: '', asin: 'B00B7NPRY8', text: '', notice: ''
    });
    assert.equal(parseLookupInput('https://www.amazon.com/b/ref=amb_link/dp/B00B7NPRY8').text, '');

    // Amazon product URL with ISBN-10 routes to kind 'isbn'.
    assert.deepEqual(parseLookupInput('https://www.amazon.com/Dune-Frank-Herbert/dp/0441172717/ref=tmm_pap_swatch_0'), {
      raw: 'https://www.amazon.com/Dune-Frank-Herbert/dp/0441172717/ref=tmm_pap_swatch_0',
      kind: 'isbn', isbn: '0441172717', asin: '', text: 'Dune Frank Herbert', notice: ''
    });

    // Kindle Cloud Reader and kindle:// URLs.
    for (const url of [
      'https://read.amazon.com/?asin=B00B7NPRY8',
      'https://read.amazon.com/kp/kshare?asin=B00B7NPRY8&ref=kshare',
      'kindle://book?action=open&asin=B00B7NPRY8'
    ]) {
      const parsed = parseLookupInput(url);
      assert.equal(parsed.kind, 'kindle_link', url);
      assert.equal(parsed.asin, 'B00B7NPRY8', url);
      assert.equal(parsed.text, '', url);
    }

    // Multi-line Kindle share snippets with ASIN link or a.co short link.
    const asinShare = 'I think you\'ll enjoy this book: "Dune" by Frank Herbert\nRead a free sample: https://read.amazon.com/kp/kshare?asin=B00B7NPRY8';
    assert.deepEqual(parseLookupInput(asinShare), {
      raw: asinShare, kind: 'kindle_link', isbn: '', asin: 'B00B7NPRY8', text: 'Dune by Frank Herbert', notice: ''
    });
    const shortShare = 'The Hobbit\nby J. R. R. Tolkien\nhttps://a.co/d/0123abcd';
    assert.deepEqual(parseLookupInput(shortShare), {
      raw: shortShare, kind: 'kindle_share', isbn: '', asin: '', text: 'The Hobbit by J. R. R. Tolkien', notice: ''
    });

    // Single-line browser input with stripped newlines before https:// or kindle://.
    const gluedShort = 'The Hobbit by J. R. R. Tolkienhttps://a.co/d/0123abcd';
    assert.deepEqual(parseLookupInput(gluedShort), {
      raw: gluedShort, kind: 'kindle_share', isbn: '', asin: '', text: 'The Hobbit by J. R. R. Tolkien', notice: ''
    });
    const gluedKindle = 'Dune by Frank Herbertkindle://book?action=open&asin=B00B7NPRY8';
    assert.deepEqual(parseLookupInput(gluedKindle), {
      raw: gluedKindle, kind: 'kindle_link', isbn: '', asin: 'B00B7NPRY8', text: 'Dune by Frank Herbert', notice: ''
    });

    // Bare short links and boilerplate-only short-link shares.
    for (const shortInput of [
      'https://a.co/d/0123abcd',
      'a.co/d/0123abcd',
      'https://amzn.to/3abcXYZ',
      'Start reading this book for free: https://a.co/d/0123abcd'
    ]) {
      const parsed = parseLookupInput(shortInput);
      assert.equal(parsed.kind, 'short_link', shortInput);
      assert.equal(parsed.notice, SHORT_LINK_NOTICE, shortInput);
      assert.equal(parsed.text, '', shortInput);
      assert.equal(parsed.asin, '', shortInput);
    }

    // Non-Amazon URL and blank input stay plain text.
    assert.deepEqual(parseLookupInput('https://example.com/books/dune'), {
      raw: 'https://example.com/books/dune', kind: 'text', isbn: '', asin: '', text: 'https://example.com/books/dune', notice: ''
    });
    assert.deepEqual(parseLookupInput('   '), {
      raw: '', kind: 'text', isbn: '', asin: '', text: '', notice: ''
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

const corpus = JSON.parse(
  readFileSync(new URL('../../../internal/library/testdata/lookup_input_cases.json', import.meta.url), 'utf8')
);

test('SHORT_LINK_NOTICE matches the shared lookup corpus', () => {
  assert.equal(SHORT_LINK_NOTICE, corpus.short_link_notice);
});

test('parseLookupInput conforms to the shared lookup corpus without network access', () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = () => {
    throw new Error('parseLookupInput must never issue network requests');
  };
  try {
    for (const c of corpus.cases) {
      const got = parseLookupInput(c.input);
      assert.equal(got.kind, c.kind, `${c.name}: kind`);
      assert.equal(got.isbn ? isbnForms(got.isbn).find((f) => f.length === 13) : '', c.isbn13, `${c.name}: isbn13`);
      assert.equal(got.asin, c.asin, `${c.name}: asin`);
      assert.equal(got.text, c.text, `${c.name}: text`);
      assert.equal(got.notice, c.kind === 'short_link' ? corpus.short_link_notice : '', `${c.name}: notice`);
    }
  } finally {
    globalThis.fetch = originalFetch;
  }
});
