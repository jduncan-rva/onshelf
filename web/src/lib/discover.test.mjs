import test from 'node:test';
import assert from 'node:assert/strict';
import {
  applyRefreshState,
  discoverStatusCopy,
  formatDiscoverAuthor,
  normalizeDiscoverRail,
  removeCandidate,
  restoreCandidate
} from './discover.mjs';

const cand = (id, title = id, extra = {}) => ({
  id,
  title,
  authors: [`Author ${id}`],
  reason: `Because you liked ${id}`,
  ...extra
});

test('discoverStatusCopy maps statuses honestly for empty and cached states', () => {
  assert.equal(discoverStatusCopy('ready', 3), '');
  assert.match(discoverStatusCopy('ready', 0), /No new suggestions/i);

  assert.match(discoverStatusCopy('pending', 0), /Gathering/i);
  assert.match(discoverStatusCopy('pending', 2), /Refreshing/i);

  assert.match(discoverStatusCopy('insufficient_history', 0), /Finish or rate/i);
  assert.equal(discoverStatusCopy('insufficient_history', 2), '');

  assert.match(discoverStatusCopy('unavailable', 0), /unavailable/i);
  assert.match(discoverStatusCopy('unavailable', 2), /last saved/i);

  assert.equal(discoverStatusCopy('unknown', 0), '');
  assert.equal(discoverStatusCopy(undefined, 0), '');
});

test('applyRefreshState switches to pending while preserving cached candidates', () => {
  const cached = [cand('c1'), cand('c2')];
  const next = applyRefreshState({ status: 'ready', generated_at: 1234, candidates: cached });
  assert.deepEqual(next, { status: 'pending', generated_at: 1234, candidates: cached });

  const fromNull = applyRefreshState(null);
  assert.deepEqual(fromNull, { status: 'pending', generated_at: null, candidates: [] });

  const fromUnavailable = applyRefreshState({ status: 'unavailable', generated_at: 99, candidates: cached });
  assert.equal(fromUnavailable.status, 'pending');
  assert.equal(fromUnavailable.candidates.length, 2);
});

test('normalizeDiscoverRail handles null or missing fields', () => {
  assert.deepEqual(normalizeDiscoverRail(null), {
    status: 'unavailable',
    generated_at: null,
    candidates: []
  });
  assert.deepEqual(normalizeDiscoverRail({ status: 'ready', candidates: null }), {
    status: 'ready',
    generated_at: null,
    candidates: []
  });
  const item = cand('c1');
  assert.deepEqual(normalizeDiscoverRail({ status: 'ready', generated_at: 42, candidates: [item] }), {
    status: 'ready',
    generated_at: 42,
    candidates: [item]
  });
});

test('removeCandidate and restoreCandidate support optimistic removal and exact-position rollback', () => {
  const initial = [cand('a'), cand('b'), cand('c')];

  const mid = removeCandidate(initial, 'b');
  assert.deepEqual(mid.next.map((x) => x.id), ['a', 'c']);
  assert.equal(mid.index, 1);
  assert.equal(mid.removed.id, 'b');

  // Rollback restores at original position.
  const rolledBack = restoreCandidate(mid.next, mid.removed, mid.index);
  assert.deepEqual(rolledBack.map((x) => x.id), ['a', 'b', 'c']);

  // Duplicate restore is a no-op.
  assert.deepEqual(restoreCandidate(rolledBack, mid.removed, mid.index).map((x) => x.id), ['a', 'b', 'c']);

  // Concurrent removal of another item still rolls back cleanly without resurrecting the other item.
  const afterBoth = removeCandidate(mid.next, 'a');
  const rollbackBOnly = restoreCandidate(afterBoth.next, mid.removed, mid.index);
  assert.deepEqual(rollbackBOnly.map((x) => x.id), ['c', 'b']);

  // Missing id leaves list intact.
  const missing = removeCandidate(initial, 'zzz');
  assert.equal(missing.removed, null);
  assert.equal(missing.index, -1);
  assert.equal(missing.next, initial);

  // Start and end positions restore cleanly.
  const first = removeCandidate(initial, 'a');
  assert.deepEqual(restoreCandidate(first.next, first.removed, first.index).map((x) => x.id), ['a', 'b', 'c']);
  const last = removeCandidate(initial, 'c');
  assert.deepEqual(restoreCandidate(last.next, last.removed, last.index).map((x) => x.id), ['a', 'b', 'c']);
});

test('formatDiscoverAuthor joins non-empty authors cleanly', () => {
  assert.equal(formatDiscoverAuthor({ authors: ['Ursula K. Le Guin', ''] }), 'Ursula K. Le Guin');
  assert.equal(formatDiscoverAuthor({ authors: ['Terry Pratchett', 'Neil Gaiman'] }), 'Terry Pratchett, Neil Gaiman');
  assert.equal(formatDiscoverAuthor({ authors: [] }), '');
  assert.equal(formatDiscoverAuthor(null), '');
});
