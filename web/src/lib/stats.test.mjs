import test from 'node:test';
import assert from 'node:assert/strict';
import { yearOptions, yearComparisonRows, createLatestRequest, runLatest } from './stats.mjs';

test('yearOptions merges discovered, selected and current years newest first', () => {
  assert.deepEqual(yearOptions(['2019', '2026'], '2031', '2026'), ['2031', '2026', '2019']);
  assert.deepEqual(yearOptions(undefined, '2026', ''), ['2026']);
});

test('yearComparisonRows joins zero/missing buckets and keeps real values', () => {
  const rows = yearComparisonRows(['2026', '2025', '2010'], [
    { year: '2025', books: 3, pages: 900, listening_seconds: 7200 }
  ]);
  assert.deepEqual(rows, [
    { year: '2026', books: 0, pages: 0, listening_seconds: 0 },
    { year: '2025', books: 3, pages: 900, listening_seconds: 7200 },
    { year: '2010', books: 0, pages: 0, listening_seconds: 0 }
  ]);
  assert.deepEqual(yearComparisonRows([], []), []);
});

function deferred() {
  let resolve, reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

function harness() {
  const state = { data: null, error: null, loading: false };
  const latest = createLatestRequest();
  const run = (d) =>
    runLatest(latest, () => d.promise, {
      onStart: () => { state.loading = true; state.error = null; },
      onSuccess: (x) => { state.data = x; },
      onError: (e) => { state.error = e.message; },
      onSettled: () => { state.loading = false; }
    });
  return { state, latest, run };
}

test('stale success cannot overwrite latest or dismiss loading', async () => {
  const { state, run } = harness();
  const a = deferred(), b = deferred();
  const pa = run(a), pb = run(b);
  a.resolve('old');
  await pa;
  assert.equal(state.data, null);
  assert.equal(state.loading, true);
  b.resolve('new');
  await pb;
  assert.equal(state.data, 'new');
  assert.equal(state.loading, false);
});

test('stale error is ignored; latest failure surfaces and retry recovers', async () => {
  const { state, run } = harness();
  const a = deferred(), b = deferred(), c = deferred();
  const pa = run(a), pb = run(b);
  b.reject(new Error('latest failed'));
  await pb;
  a.reject(new Error('stale failed'));
  await pa;
  assert.equal(state.error, 'latest failed');
  assert.equal(state.loading, false);
  const pc = run(c);
  assert.equal(state.error, null);
  c.resolve('ok');
  await pc;
  assert.equal(state.data, 'ok');
  assert.equal(state.error, null);
});

test('cancel invalidates in-flight requests', async () => {
  const { state, latest, run } = harness();
  const a = deferred();
  const p = run(a);
  latest.cancel();
  a.resolve('late');
  await p;
  assert.equal(state.data, null);
});
