import test from 'node:test';
import assert from 'node:assert/strict';
import { formatISBN, formatRating, verdictTone, monthShortLabel, clothPaletteForTitle } from './format.mjs';

test('formatRating preserves quarter-star precision', () => {
  assert.equal(formatRating(4.75), '4.75');
  assert.equal(formatRating(4.5), '4.5');
  assert.equal(formatRating(5), '5.0');
  assert.equal(formatRating(null), '');
});

test('formatISBN formats ISBN-13 and ISBN-10', () => {
  assert.equal(formatISBN('9780441172719'), '978-0-44117-271-9');
  assert.equal(formatISBN('0441172717'), '0-4411-7271-7');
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
