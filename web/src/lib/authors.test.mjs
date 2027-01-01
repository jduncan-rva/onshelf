import test from 'node:test';
import assert from 'node:assert/strict';
import {
  authorInitials,
  filterAuthors,
  formatAuthorBookSummary,
  formatAuthorLifespan,
  nextAuthorSort,
  sortAuthors
} from './authors.mjs';

const sample = [
  { id: '1', name: 'Ursula K. Le Guin', total_works: 6, owned_works: 4, read_works: 5 },
  { id: '2', name: 'Octavia E. Butler', total_works: 4, owned_works: 4, read_works: 2 },
  { id: '3', name: 'becky chambers', total_works: 4, owned_works: 2, read_works: 4 },
  { id: '4', name: 'N. K. Jemisin', total_works: 3, owned_works: 1, read_works: 0 }
];

test('filterAuthors trims, matches case-insensitively, and returns a copy when empty', () => {
  assert.deepEqual(
    filterAuthors(sample, '  butler  ').map((a) => a.id),
    ['2']
  );
  assert.deepEqual(
    filterAuthors(sample, 'CHAMBERS').map((a) => a.id),
    ['3']
  );
  const all = filterAuthors(sample, '   ');
  assert.deepEqual(all, sample);
  assert.notEqual(all, sample);
  assert.deepEqual(filterAuthors(sample, 'zzz'), []);
});

test('sortAuthors sorts name locale-aware and case-insensitively', () => {
  const asc = sortAuthors(sample, 'name', 'asc');
  assert.deepEqual(
    asc.map((a) => a.id),
    ['3', '4', '2', '1']
  );
  const desc = sortAuthors(sample, 'name', 'desc');
  assert.deepEqual(
    desc.map((a) => a.id),
    ['1', '2', '4', '3']
  );
});

test('sortAuthors handles accented names with locale collation', () => {
  const accented = [
    { id: 'a', name: 'Zora Neale Hurston', total_works: 1, owned_works: 1, read_works: 1 },
    { id: 'b', name: 'Émile Zola', total_works: 1, owned_works: 1, read_works: 1 },
    { id: 'c', name: 'Amos Oz', total_works: 1, owned_works: 1, read_works: 1 }
  ];
  assert.deepEqual(
    sortAuthors(accented, 'name', 'asc').map((a) => a.id),
    ['c', 'b', 'a']
  );
});

test('sortAuthors sorts numeric keys asc and desc with name ascending tie-break', () => {
  // total_works: 4 tied between becky chambers (3) and Octavia E. Butler (2)
  assert.deepEqual(
    sortAuthors(sample, 'total_works', 'asc').map((a) => a.id),
    ['4', '3', '2', '1']
  );
  assert.deepEqual(
    sortAuthors(sample, 'total_works', 'desc').map((a) => a.id),
    ['1', '3', '2', '4']
  );

  // owned_works: 4 tied between Octavia E. Butler (2) and Ursula K. Le Guin (1)
  assert.deepEqual(
    sortAuthors(sample, 'owned_works', 'asc').map((a) => a.id),
    ['4', '3', '2', '1']
  );
  assert.deepEqual(
    sortAuthors(sample, 'owned_works', 'desc').map((a) => a.id),
    ['2', '1', '3', '4']
  );

  // read_works: all distinct
  assert.deepEqual(
    sortAuthors(sample, 'read_works', 'asc').map((a) => a.id),
    ['4', '2', '3', '1']
  );
  assert.deepEqual(
    sortAuthors(sample, 'read_works', 'desc').map((a) => a.id),
    ['1', '3', '2', '4']
  );
});

test('sortAuthors does not mutate input array', () => {
  const original = sample.map((a) => ({ ...a }));
  const snapshot = sample.map((a) => a.id);
  const sorted = sortAuthors(original, 'total_works', 'desc');
  assert.notEqual(sorted, original);
  assert.deepEqual(
    original.map((a) => a.id),
    snapshot
  );
});

test('nextAuthorSort toggles active column and defaults numeric columns to desc', () => {
  assert.deepEqual(nextAuthorSort('name', 'asc', 'name'), { key: 'name', dir: 'desc' });
  assert.deepEqual(nextAuthorSort('name', 'desc', 'name'), { key: 'name', dir: 'asc' });
  assert.deepEqual(nextAuthorSort('name', 'asc', 'total_works'), { key: 'total_works', dir: 'desc' });
  assert.deepEqual(nextAuthorSort('total_works', 'desc', 'total_works'), { key: 'total_works', dir: 'asc' });
  assert.deepEqual(nextAuthorSort('total_works', 'asc', 'owned_works'), { key: 'owned_works', dir: 'desc' });
  assert.deepEqual(nextAuthorSort('owned_works', 'desc', 'read_works'), { key: 'read_works', dir: 'desc' });
  assert.deepEqual(nextAuthorSort('read_works', 'desc', 'name'), { key: 'name', dir: 'asc' });
});

test('authorInitials extracts first and last initials cleanly', () => {
  assert.equal(authorInitials('Frank Herbert'), 'FH');
  assert.equal(authorInitials('Ursula K. Le Guin'), 'UG');
  assert.equal(authorInitials('Plato'), 'P');
  assert.equal(authorInitials('   '), '?');
});

test('formatAuthorLifespan handles ranges, living, and empty dates', () => {
  assert.equal(formatAuthorLifespan('8 October 1920', '11 February 1986'), '1920–1986');
  assert.equal(formatAuthorLifespan('1966', ''), 'b. 1966');
  assert.equal(formatAuthorLifespan('', '1850'), 'd. 1850');
  assert.equal(formatAuthorLifespan('', ''), '');
});

test('formatAuthorBookSummary pluralizes book count', () => {
  assert.equal(formatAuthorBookSummary({ total_works: 1, owned_works: 1, read_works: 0 }), '1 book · 1 owned · 0 read');
  assert.equal(formatAuthorBookSummary({ total_works: 4, owned_works: 2, read_works: 3 }), '4 books · 2 owned · 3 read');
});

test('author matching folds accents, punctuation and spacing in either direction', () => {
  const authors = [{ name: 'Émile O’Connor-Smith' }, { name: 'Emile O Connor Smith' }];
  for (const q of ['emile o connor', 'ÉMILE  O’CONNOR', 'o-connor   smi']) {
    assert.deepEqual(filterAuthors(authors, q), authors);
  }
});
