import test from 'node:test';
import assert from 'node:assert/strict';
import {
  DISCOVER_POLL_BASE_MS,
  DISCOVER_POLL_MAX_ATTEMPTS,
  DISCOVER_POLL_MAX_MS,
  applyRefreshState,
  createDiscoverPoller,
  discoverStatusCopy,
  formatDiscoverAuthor,
  nextDiscoverPollDelay,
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

function createFakeTimers() {
  let nextId = 1;
  const active = new Map();
  const delays = [];
  return {
    delays,
    pendingCount: () => active.size,
    setTimer(fn, ms) {
      const id = nextId++;
      active.set(id, fn);
      delays.push(ms);
      return id;
    },
    clearTimer(id) {
      active.delete(id);
    },
    async fireNext() {
      const entry = active.entries().next().value;
      assert.ok(entry, 'expected a scheduled timer');
      const [id, fn] = entry;
      active.delete(id);
      await fn();
    }
  };
}

test('nextDiscoverPollDelay grows to max and returns null at/past cap', () => {
  const delays = [];
  for (let i = 0; i < DISCOVER_POLL_MAX_ATTEMPTS; i++) {
    delays.push(nextDiscoverPollDelay(i));
  }
  assert.equal(delays[0], DISCOVER_POLL_BASE_MS);
  assert.ok(delays[1] > delays[0], 'second delay should grow');
  assert.ok(delays.every((d) => d > 0 && d <= DISCOVER_POLL_MAX_MS));
  assert.equal(Math.max(...delays), DISCOVER_POLL_MAX_MS);
  assert.equal(delays[delays.length - 1], DISCOVER_POLL_MAX_MS);

  for (let i = 1; i < delays.length; i++) {
    assert.ok(delays[i] >= delays[i - 1], 'delays must be monotonically non-decreasing');
  }

  assert.equal(nextDiscoverPollDelay(DISCOVER_POLL_MAX_ATTEMPTS), null);
  assert.equal(nextDiscoverPollDelay(DISCOVER_POLL_MAX_ATTEMPTS + 50), null);
  assert.equal(nextDiscoverPollDelay(-1), null);
  assert.equal(nextDiscoverPollDelay(1.5), null);
  assert.equal(nextDiscoverPollDelay(Number.NaN), null);
});

test('createDiscoverPoller polls while pending and stops when non-pending', async () => {
  const timers = createFakeTimers();
  const responses = [
    { status: 'pending', generated_at: null, candidates: [] },
    { status: 'ready', generated_at: 55, candidates: [cand('c1')] }
  ];
  const results = [];
  let calls = 0;
  const poller = createDiscoverPoller({
    fetchRail: async () => responses[calls++],
    onResult: (r) => results.push(r),
    setTimer: timers.setTimer,
    clearTimer: timers.clearTimer
  });

  poller.start();
  assert.equal(timers.pendingCount(), 1);
  assert.equal(timers.delays[0], 3000);

  await timers.fireNext();
  assert.equal(results.length, 1);
  assert.equal(results[0].status, 'pending');
  assert.equal(timers.pendingCount(), 1);
  assert.equal(timers.delays[1], 6000);

  await timers.fireNext();
  assert.equal(results.length, 2);
  assert.equal(results[1].status, 'ready');
  assert.equal(results[1].candidates[0].id, 'c1');
  assert.equal(timers.pendingCount(), 0);
});

test('createDiscoverPoller retries quietly on failure and stops at cap', async () => {
  const timers = createFakeTimers();
  const results = [];
  let calls = 0;
  const poller = createDiscoverPoller({
    fetchRail: async () => {
      calls += 1;
      if (calls === 1) throw new Error('network down');
      return { status: 'pending', generated_at: null, candidates: [] };
    },
    onResult: (r) => results.push(r),
    setTimer: timers.setTimer,
    clearTimer: timers.clearTimer
  });

  poller.start();
  for (let i = 0; i < DISCOVER_POLL_MAX_ATTEMPTS; i++) {
    await timers.fireNext();
  }

  assert.equal(calls, DISCOVER_POLL_MAX_ATTEMPTS);
  // First failed poll must not emit or clobber state.
  assert.equal(results.length, DISCOVER_POLL_MAX_ATTEMPTS - 1);
  assert.equal(timers.pendingCount(), 0);
});

test('createDiscoverPoller stop cancels pending timer and aborts in-flight fetch', async () => {
  const timers = createFakeTimers();
  const results = [];
  let aborted = false;
  let resolveFetch;
  const poller = createDiscoverPoller({
    fetchRail: (signal) =>
      new Promise((resolve) => {
        signal.addEventListener('abort', () => {
          aborted = true;
        });
        resolveFetch = resolve;
      }),
    onResult: (r) => results.push(r),
    setTimer: timers.setTimer,
    clearTimer: timers.clearTimer
  });

  // Cancel before timer fires.
  poller.start();
  assert.equal(timers.pendingCount(), 1);
  poller.stop();
  assert.equal(timers.pendingCount(), 0);

  // Start again, fire timer so fetch is in flight, then stop.
  poller.start();
  const firing = timers.fireNext();
  assert.equal(aborted, false);
  poller.stop();
  assert.equal(aborted, true);

  resolveFetch({ status: 'pending', generated_at: null, candidates: [] });
  await firing;
  assert.equal(results.length, 0);
  assert.equal(timers.pendingCount(), 0);
});

test('createDiscoverPoller start replaces an existing timer without overlapping', async () => {
  const timers = createFakeTimers();
  let calls = 0;
  const poller = createDiscoverPoller({
    fetchRail: async () => {
      calls += 1;
      return { status: 'ready', generated_at: 1, candidates: [] };
    },
    onResult: () => {},
    setTimer: timers.setTimer,
    clearTimer: timers.clearTimer
  });

  poller.start();
  poller.start();
  assert.equal(timers.pendingCount(), 1);
  await timers.fireNext();
  assert.equal(calls, 1);
  assert.equal(timers.pendingCount(), 0);
});
