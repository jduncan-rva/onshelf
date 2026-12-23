import test from 'node:test';
import assert from 'node:assert/strict';
import {
  moveItem, moveWorkByDelta, removeWorkFromQueue, reorderWorkIds,
  formatUpNextBadge, formatReorderAnnouncement, canReorderUpNext,
  applyQueuePositions, compactAfterRemoval, toggleUpNextMembership
} from './upNext.mjs';

const q = [{ id: 'a' }, { id: 'b' }, { id: 'c' }];

test('moveItem moves forward and backward without mutating', () => {
  assert.deepEqual(moveItem([1, 2, 3], 0, 2), [2, 3, 1]);
  assert.deepEqual(moveItem([1, 2, 3], 2, 0), [3, 1, 2]);
  const src = [1, 2, 3];
  moveItem(src, 0, 1);
  assert.deepEqual(src, [1, 2, 3]);
});

test('moveItem ignores out-of-range indexes', () => {
  assert.deepEqual(moveItem([1, 2], 0, 5), [1, 2]);
  assert.deepEqual(moveItem([1, 2], -1, 0), [1, 2]);
});

test('moveWorkByDelta moves and clamps at bounds', () => {
  assert.deepEqual(reorderWorkIds(moveWorkByDelta(q, 'b', 1)), ['a', 'c', 'b']);
  assert.deepEqual(reorderWorkIds(moveWorkByDelta(q, 'b', -1)), ['b', 'a', 'c']);
  assert.deepEqual(reorderWorkIds(moveWorkByDelta(q, 'a', -1)), ['a', 'b', 'c']);
  assert.deepEqual(reorderWorkIds(moveWorkByDelta(q, 'c', 1)), ['a', 'b', 'c']);
  assert.deepEqual(reorderWorkIds(moveWorkByDelta(q, 'zzz', 1)), ['a', 'b', 'c']);
});

test('removeWorkFromQueue drops only the target', () => {
  assert.deepEqual(reorderWorkIds(removeWorkFromQueue(q, 'b')), ['a', 'c']);
  assert.deepEqual(reorderWorkIds(removeWorkFromQueue(q, 'x')), ['a', 'b', 'c']);
});

test('formatUpNextBadge', () => {
  assert.equal(formatUpNextBadge(3), 'Up Next #3');
  assert.equal(formatUpNextBadge(undefined), '');
  assert.equal(formatUpNextBadge(0), '');
});

test('formatReorderAnnouncement', () => {
  assert.equal(formatReorderAnnouncement('Dune', 2, 5), 'Dune moved to position 2 of 5');
});

test('canReorderUpNext requires full, unfiltered up_next queue including ownership=all', () => {
  assert.equal(canReorderUpNext({ reading_state: 'up_next' }), true);
  assert.equal(canReorderUpNext({ ownership: 'all', reading_state: 'up_next', format: 'all', query: '  ', tag: '  ' }), true);
  assert.equal(canReorderUpNext({ ownership: 'owned', reading_state: 'up_next' }), false);
  assert.equal(canReorderUpNext({ ownership: 'not_owned', reading_state: 'up_next' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', format: 'physical' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', format: 'audiobook' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', query: 'x' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', authorId: 'a1' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', seriesId: 's1' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', genre: 'Sci-Fi' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', genre: ['Sci-Fi'] }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', genre: ['  '] }), true);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', tag: 'favorites' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', tag: '  comfort  ' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', tag: ['cozy'] }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', tag: [] }), true);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', title: 'Dune' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', author_name: 'Herbert' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', authorName: 'Herbert' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', length: 'short' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', min_pages: '200' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', max_pages: '400' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', min_duration_minutes: '120' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', max_duration_minutes: '600' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', min_rating: '4' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', max_rating: '5' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', rated: 'true' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', mood: 'dark' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', pace: 'slow' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', worked: 'plot' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', dragged: 'pacing' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', dnf_reason: 'wrong_time' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'up_next', keep: 'reread' }), false);
  assert.equal(canReorderUpNext({ reading_state: 'all' }), false);
  assert.equal(canReorderUpNext({}), false);
});

const spyNotify = () => {
  const calls = [];
  return { calls, success: (m) => calls.push(['success', m]), error: (e, f) => calls.push(['error', e.message, f]) };
};

test('toggleUpNextMembership adds and returns the queue', async () => {
  const notify = spyNotify();
  const reqs = [];
  const request = async (path, init) => (reqs.push([path, init.method]), { works: [{ id: 'x' }] });
  const out = await toggleUpNextMembership({ workId: 'x', title: 'X', position: null, request, notify });
  assert.deepEqual(out, { kind: 'added', queue: [{ id: 'x' }] });
  assert.deepEqual(reqs, [['/api/v1/up-next', 'POST']]);
  assert.deepEqual(notify.calls, [['success', 'Added to Up Next']]);
});

test('toggleUpNextMembership removes', async () => {
  const notify = spyNotify();
  const reqs = [];
  const request = async (path, init) => void reqs.push([path, init.method]);
  const out = await toggleUpNextMembership({ workId: 'x', title: 'X', position: 2, request, notify });
  assert.deepEqual(out, { kind: 'removed', workId: 'x', position: 2 });
  assert.deepEqual(reqs, [['/api/v1/up-next/x', 'DELETE']]);
  assert.deepEqual(notify.calls, [['success', 'Removed from Up Next']]);
});

test('toggleUpNextMembership failure notifies error, returns null, no success', async () => {
  for (const position of [null, 1]) {
    const notify = spyNotify();
    const request = async () => { throw new Error('boom'); };
    const out = await toggleUpNextMembership({ workId: 'x', title: 'X', position, request, notify });
    assert.equal(out, null);
    assert.equal(notify.calls.length, 1);
    assert.equal(notify.calls[0][0], 'error');
    assert.equal(notify.calls[0][1], 'boom');
  }
});

test('applyQueuePositions sets and clears positions without mutating', () => {
  const works = [{ id: 'a', up_next_position: 1 }, { id: 'b' }, { id: 'c', up_next_position: 2 }];
  const out = applyQueuePositions(works, [{ id: 'b' }, { id: 'a' }]);
  assert.deepEqual(out.map((w) => w.up_next_position), [2, 1, null]);
  assert.equal(works[0].up_next_position, 1);
});

test('compactAfterRemoval clears target and decrements later positions without mutating', () => {
  const works = [{ id: 'a', up_next_position: 1 }, { id: 'b', up_next_position: 2 }, { id: 'c', up_next_position: 3 }, { id: 'd' }];
  const out = compactAfterRemoval(works, 'b', 2);
  assert.deepEqual(out.map((w) => w.up_next_position), [1, null, 2, undefined]);
  assert.equal(works[1].up_next_position, 2);
});
