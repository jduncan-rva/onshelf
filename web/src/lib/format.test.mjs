import test from 'node:test';
import assert from 'node:assert/strict';
import {
  audiobookLinkUrl,
  changedGenres,
  classifyOwnedFormats,
  clothPaletteForTitle,
  formatBookCount,
  formatHours,
  formatISBN,
  formatOfflineOwnership,
  formatOwnedFormats,
  formatRating,
  formatSeriesContext,
  hasOwnedAudiobook,
  isDigitalOnlyOwned,
  monthShortLabel,
  ownedFormatsLabel,
  parseCommaList,
  roundHours,
  safeExternalUrl,
  statusLabel,
  verdictActionHint,
  verdictTone
} from './format.mjs';

test('roundHours converts seconds to one-decimal hours', () => {
  assert.equal(roundHours(0), 0);
  assert.equal(roundHours(1800), 0.5);
  assert.equal(roundHours(45000), 12.5);
  assert.equal(roundHours(2699), 0.7);
  assert.equal(roundHours(2700), 0.8);
});

test('formatHours always shows one decimal and the unit, including zero', () => {
  assert.equal(formatHours(0), '0.0 h');
  assert.equal(formatHours(36000), '10.0 h');
  assert.equal(formatHours(45000), '12.5 h');
});

test('formatRating preserves quarter-star precision', () => {
  assert.equal(formatRating(4.75), '4.75');
  assert.equal(formatRating(4.5), '4.5');
  assert.equal(formatRating(5), '5.0');
  assert.equal(formatRating(null), '');
});

test('formatBookCount pluralizes singular and plural counts', () => {
  assert.equal(formatBookCount(1), '1 book');
  assert.equal(formatBookCount(0), '0 books');
  assert.equal(formatBookCount(2), '2 books');
  assert.equal(formatBookCount(12), '12 books');
});

test('formatISBN formats ISBN-13 and ISBN-10', () => {
  assert.equal(formatISBN('9780441172719'), '978-0-44117-271-9');
  assert.equal(formatISBN('0441172717'), '0-4411-7271-7');
});

test('parseCommaList trims, drops empties, and dedupes case-insensitively', () => {
  assert.deepEqual(parseCommaList(' Fantasy , ,cozy mystery,,'), ['Fantasy', 'cozy mystery']);
  assert.deepEqual(parseCommaList('Sci-Fi, sci-fi, SCI-FI, Horror'), ['Sci-Fi', 'Horror']);
  assert.deepEqual(parseCommaList(''), []);
  assert.deepEqual(parseCommaList(' , '), []);
  assert.deepEqual(parseCommaList(undefined), []);
});

test('changedGenres omits untouched drafts, even when a label contains a comma', () => {
  const current = ['Science fiction, American', 'Space opera'];
  const draft = current.join(', ');
  assert.equal(changedGenres(draft, draft, current), undefined);
  assert.equal(changedGenres(draft + ', Hard SF', draft, current).length, 4);
});

test('changedGenres sends the parsed list on real change and [] on clear', () => {
  const current = ['Fantasy'];
  assert.deepEqual(changedGenres('Fantasy, Cozy', 'Fantasy', current), ['Fantasy', 'Cozy']);
  assert.deepEqual(changedGenres('', 'Fantasy', current), []);
  assert.equal(changedGenres(' Fantasy ', 'Fantasy', current), undefined);
});

test('statusLabel formats the four reading states and omits unset or unknown values', () => {
  assert.equal(statusLabel('tbr'), 'TBR');
  assert.equal(statusLabel('reading'), 'Reading');
  assert.equal(statusLabel('read'), 'Read');
  assert.equal(statusLabel('dnf'), 'DNF');
  for (const missing of ['none', '', null, undefined, 'archived']) {
    assert.equal(statusLabel(missing), '');
  }
});

test('verdictTone maps ownership verdicts cleanly', () => {
  assert.equal(verdictTone('owned_unread'), 'pine');
  assert.equal(verdictTone('not_owned_tbr'), 'brass');
  assert.equal(verdictTone('not_in_library'), 'neutral');
});

test('monthShortLabel and clothPaletteForTitle are deterministic', () => {
  assert.equal(monthShortLabel('2026-05'), 'May');
  assert.deepEqual(clothPaletteForTitle('Dune'), clothPaletteForTitle('Dune'));
});

test('safeExternalUrl allows only http and https URLs', () => {
  assert.equal(safeExternalUrl('https://abs.example/item/li_1'), 'https://abs.example/item/li_1');
  assert.equal(safeExternalUrl('  http://abs.local:13378/item/abc  '), 'http://abs.local:13378/item/abc');
  assert.equal(safeExternalUrl('javascript:alert(1)'), '');
  assert.equal(safeExternalUrl('data:text/html,<script>'), '');
  assert.equal(safeExternalUrl('ftp://example.com/book'), '');
  assert.equal(safeExternalUrl('/item/li_1'), '');
  assert.equal(safeExternalUrl('   '), '');
  assert.equal(safeExternalUrl(null), '');
});

test('ownership format helpers classify, label, and gate Audiobookshelf links', () => {
  assert.deepEqual(classifyOwnedFormats(['hardcover', 'audiobook']), {
    physical: true,
    audio: true,
    ebook: false,
    other: false
  });
  assert.equal(hasOwnedAudiobook(['audiobook']), true);
  assert.equal(hasOwnedAudiobook(['hardcover', 'ebook']), false);
  assert.equal(hasOwnedAudiobook(['ebook']), false);
  assert.equal(hasOwnedAudiobook(undefined), false);

  assert.equal(
    audiobookLinkUrl({ owned_formats: ['audiobook'], audiobookshelf_url: 'https://abs.example/item/1' }),
    'https://abs.example/item/1'
  );
  assert.equal(
    audiobookLinkUrl({ owned_formats: ['hardcover'], audiobookshelf_url: 'https://abs.example/item/1' }),
    ''
  );
  assert.equal(
    audiobookLinkUrl({ owned_formats: ['audiobook'], audiobookshelf_url: 'javascript:alert(1)' }),
    ''
  );

  assert.equal(formatOwnedFormats([]), '');
  assert.equal(formatOwnedFormats(['audiobook']), 'audiobook');
  assert.equal(formatOwnedFormats(['hardcover']), 'print');
  assert.equal(formatOwnedFormats(['paperback', 'audiobook']), 'print + audiobook');
  assert.equal(formatOwnedFormats(['audiobook', 'ebook', 'hardcover']), 'print, audiobook + ebook');
  assert.equal(formatOwnedFormats(['audiobook', 'cassette']), 'audiobook + other');

  assert.equal(ownedFormatsLabel([]), 'Owned');
  assert.equal(ownedFormatsLabel(['audiobook']), 'Owned (audiobook only)');
  assert.equal(ownedFormatsLabel(['hardcover']), 'Owned (print)');
  assert.equal(ownedFormatsLabel(['paperback', 'audiobook']), 'Owned (print + audiobook)');
  assert.equal(ownedFormatsLabel(['audiobook', 'ebook', 'hardcover']), 'Owned (print, audiobook + ebook)');
  assert.equal(ownedFormatsLabel(['audiobook', 'cassette']), 'Owned (audiobook + other)');

  assert.equal(formatOfflineOwnership({ owned_copies: 0, owned_formats: [] }), 'No copy in your library');
  assert.equal(formatOfflineOwnership({ owned_copies: 1 }), 'You own 1 copy');
  assert.equal(formatOfflineOwnership({ owned_copies: 1, owned_formats: ['audiobook'] }), 'You own 1 copy (audiobook only)');
  assert.equal(formatOfflineOwnership({ owned_copies: 2, owned_formats: ['hardcover', 'audiobook'] }), 'You own 2 copies (print + audiobook)');
});

test('verdictActionHint distinguishes physical, audiobook, ebook, mixed, and unknown formats', () => {
  assert.match(verdictActionHint('owned_unread', ['audiobook']), /audiobook/i);
  assert.doesNotMatch(verdictActionHint('owned_unread', ['audiobook']), /on your shelf/i);
  assert.match(verdictActionHint('owned_unread', ['ebook']), /ebook/i);
  assert.match(verdictActionHint('owned_unread', ['audiobook', 'ebook']), /digitally/i);
  assert.match(verdictActionHint('owned_unread', ['hardcover']), /on your shelf/i);
  assert.match(verdictActionHint('owned_unread', ['hardcover', 'audiobook']), /on your shelf/i);
  assert.match(verdictActionHint('owned_unread', []), /in your library/i);
  assert.doesNotMatch(verdictActionHint('owned_unread', []), /household|on your shelf/i);

  assert.match(verdictActionHint('owned_reading', ['audiobook']), /audiobook/i);
  assert.match(verdictActionHint('owned_read', ['audiobook']), /audiobook/i);
  assert.match(verdictActionHint('owned_read', ['ebook']), /ebook/i);
  assert.match(verdictActionHint('owned_read', ['hardcover']), /owned and read/i);
  assert.doesNotMatch(verdictActionHint('not_owned_read'), /physical copy/i);
  assert.match(verdictActionHint('not_owned_tbr'), /TBR/i);
  assert.match(verdictActionHint('not_in_library'), /Not in your library/i);
});

test('isDigitalOnlyOwned allows only audio/ebook-only owned works', () => {
  assert.equal(isDigitalOnlyOwned(null), false);
  assert.equal(isDigitalOnlyOwned({ owned: false, owned_formats: ['audiobook'] }), false);
  assert.equal(isDigitalOnlyOwned({ owned: true, owned_formats: ['audiobook'] }), true);
  assert.equal(isDigitalOnlyOwned({ owned: true, owned_formats: ['ebook'] }), true);
  assert.equal(isDigitalOnlyOwned({ owned: true, owned_formats: ['audiobook', 'ebook'] }), true);
  assert.equal(isDigitalOnlyOwned({ owned: true, owned_formats: ['paperback'] }), false);
  assert.equal(isDigitalOnlyOwned({ owned: true, owned_formats: ['hardcover', 'audiobook'] }), false);
  assert.equal(isDigitalOnlyOwned({ owned: true, owned_formats: ['audiobook', 'cassette'] }), false);
  assert.equal(isDigitalOnlyOwned({ owned: true, owned_formats: [] }), false);
  assert.equal(isDigitalOnlyOwned({ owned: true, copies: [{ format: 'audiobook' }] }), true);
  assert.equal(isDigitalOnlyOwned({ owned: true, copies: [{ format: 'audiobook' }, { format: 'paperback' }] }), false);
});

test('formatSeriesContext formats owned counts and truthful integer gaps only', () => {
  assert.equal(formatSeriesContext(null), '');
  assert.equal(formatSeriesContext({ series_id: 's1', name: 'Dune', owned_volumes: 0, fills_gap: true }), '');
  assert.equal(formatSeriesContext({ series_id: 's1', name: '', owned_volumes: 2, fills_gap: true }), '');

  assert.equal(
    formatSeriesContext({ series_id: 's1', name: 'Dune', position: 2, position_label: '2', owned_volumes: 2, fills_gap: true }),
    'Dune #2 · 2 other volumes owned · Fills gap'
  );
  assert.equal(
    formatSeriesContext({ series_id: 's1', name: 'Dune', position: 1, owned_volumes: 1, fills_gap: false }),
    'Dune #1 · 1 other volume owned'
  );
  assert.equal(
    formatSeriesContext({ series_id: 's1', name: 'Dune', owned_volumes: 3, fills_gap: false }),
    'Dune · 3 other volumes owned'
  );
  // Fractional, unknown, and out-of-range positions must never be labeled as gaps
  assert.equal(
    formatSeriesContext({ series_id: 's1', name: 'Dune', position: 2.5, owned_volumes: 2, fills_gap: true }),
    'Dune #2.5 · 2 other volumes owned'
  );
  assert.equal(
    formatSeriesContext({ series_id: 's1', name: 'Dune', owned_volumes: 2, fills_gap: true }),
    'Dune · 2 other volumes owned'
  );
  assert.equal(
    formatSeriesContext({ series_id: 's1', name: 'Dune', position: 1001, owned_volumes: 2, fills_gap: true }),
    'Dune #1001 · 2 other volumes owned'
  );
});
