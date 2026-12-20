import test from 'node:test';
import assert from 'node:assert/strict';
import { goalProgressRows, buildGoalPayload } from './goals.mjs';

const stats = (goal) => ({
  goal,
  summary: { read_this_year: 18, pages_this_year: 5400, listening_seconds_this_year: 45000 }
});

test('goalProgressRows returns one row per set target only', () => {
  assert.deepEqual(goalProgressRows(stats({ year: '2026', books: 30 })), [
    { label: 'books', current: 18, target: 30, text: '18 / 30 books', pct: 60 }
  ]);
  const rows = goalProgressRows(stats({ year: '2026', pages: 6000, listening_hours: 40 }));
  assert.deepEqual(rows.map((r) => r.text), ['5400 / 6000 pages', '12.5 / 40 hours']);
});

test('goalProgressRows returns [] without a goal', () => {
  assert.deepEqual(goalProgressRows(stats(undefined)), []);
  assert.deepEqual(goalProgressRows(null), []);
});

test('goalProgressRows caps bar width but shows real numbers over target', () => {
  const [row] = goalProgressRows(stats({ year: '2026', books: 10 }));
  assert.equal(row.pct, 100);
  assert.equal(row.text, '18 / 10 books');
});

test('buildGoalPayload omits blank fields and keeps positive integers', () => {
  assert.deepEqual(buildGoalPayload({ books: '30', pages: '', listening_hours: null }), {
    payload: { books: 30 }
  });
});

test('buildGoalPayload rejects empty goals and non-positive or fractional values', () => {
  assert.equal(buildGoalPayload({ books: '', pages: '  ' }).error, 'Set at least one target');
  assert.equal(buildGoalPayload({ books: '0' }).error, 'books must be a positive whole number');
  assert.equal(buildGoalPayload({ listening_hours: '2.5' }).error, 'listening hours must be a positive whole number');
});
