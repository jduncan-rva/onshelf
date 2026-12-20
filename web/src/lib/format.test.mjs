import test from 'node:test';
import assert from 'node:assert/strict';
import { changedGenres, formatBookCount, formatHours, formatISBN, formatRating, parseCommaList, roundHours, verdictTone, monthShortLabel, clothPaletteForTitle } from './format.mjs';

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

test('verdictTone maps ownership verdicts cleanly', () => {
  assert.equal(verdictTone('owned_unread'), 'pine');
  assert.equal(verdictTone('not_owned_tbr'), 'brass');
  assert.equal(verdictTone('not_in_library'), 'neutral');
});

test('monthShortLabel and clothPaletteForTitle are deterministic', () => {
  assert.equal(monthShortLabel('2026-05'), 'May');
  assert.deepEqual(clothPaletteForTitle('Dune'), clothPaletteForTitle('Dune'));
});
