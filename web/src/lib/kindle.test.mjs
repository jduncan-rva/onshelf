import test from 'node:test';
import assert from 'node:assert/strict';
import {
  copyFormatLabel,
  isKindleCopy,
  isKindleProvider,
  isValidKindleASIN,
  kindleLinkUrl,
  normalizeKindleASIN,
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
