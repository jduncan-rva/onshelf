import test from 'node:test';
import assert from 'node:assert/strict';
import { createConfirm, createFeedback, ERROR_TOAST_MS, TOAST_MS } from './feedback.mjs';

function fakeTimers() {
  let next = 1;
  const pending = new Map();
  return {
    setTimer: (fn, ms) => { pending.set(next, { fn, ms }); return next++; },
    clearTimer: (id) => { pending.delete(id); },
    pending,
    fireAll() { for (const [id, t] of [...pending]) { pending.delete(id); t.fn(); } }
  };
}

test('toast auto-dismisses when its timer fires', () => {
  const t = fakeTimers();
  const f = createFeedback(t);
  f.success('Saved');
  assert.equal(f.current().message, 'Saved');
  assert.equal([...t.pending.values()][0].ms, TOAST_MS);
  t.fireAll();
  assert.equal(f.current(), null);
});

test('a new toast replaces the old one and cancels its timer', () => {
  const t = fakeTimers();
  const f = createFeedback(t);
  f.success('One');
  f.error(new Error('Two failed'));
  assert.equal(t.pending.size, 1);
  assert.deepEqual([f.current().kind, f.current().message], ['error', 'Two failed']);
  assert.equal([...t.pending.values()][0].ms, ERROR_TOAST_MS);
});

test('stale dismiss ids and clear() leave no message or timer behind', () => {
  const t = fakeTimers();
  const f = createFeedback(t);
  const first = f.success('One');
  f.success('Two');
  f.dismiss(first);
  assert.equal(f.current().message, 'Two');
  f.clear();
  assert.equal(f.current(), null);
  assert.equal(t.pending.size, 0);
});

test('subscribers are notified and can unsubscribe', () => {
  const f = createFeedback(fakeTimers());
  let n = 0;
  const off = f.subscribe(() => { n += 1; });
  f.success('A');
  off();
  f.success('B');
  assert.equal(n, 1);
});

test('confirm runs the action exactly once even when triggered twice', async () => {
  const c = createConfirm();
  let calls = 0;
  let release;
  c.ask({ title: 'T', run: () => new Promise((r) => { calls += 1; release = r; }) });
  const a = c.confirm();
  const b = c.confirm();
  assert.equal(await b, false);
  release();
  assert.equal(await a, true);
  assert.equal(calls, 1);
  assert.equal(c.current(), null);
});

test('cancel closes without running; ask is ignored while one is open', () => {
  const c = createConfirm();
  let ran = false;
  assert.equal(c.ask({ title: 'A', run: () => { ran = true; } }), true);
  assert.equal(c.ask({ title: 'B', run: () => {} }), false);
  c.cancel();
  assert.equal(c.current(), null);
  assert.equal(ran, false);
});

test('failed action keeps the dialog open with the error and allows retry', async () => {
  const c = createConfirm();
  let fail = true;
  c.ask({ title: 'T', run: async () => { if (fail) throw new Error('boom'); } });
  assert.equal(await c.confirm(), false);
  assert.equal(c.current().error, 'boom');
  assert.equal(c.current().busy, false);
  fail = false;
  assert.equal(await c.confirm(), true);
  assert.equal(c.current(), null);
});

test('cancel is ignored while the action is running; reset drops it', async () => {
  const c = createConfirm();
  let release;
  c.ask({ title: 'T', run: () => new Promise((r) => { release = r; }) });
  const p = c.confirm();
  c.cancel();
  assert.equal(c.current().busy, true);
  c.reset();
  release();
  await p;
  assert.equal(c.current(), null);
});

test('confirm forwards arguments to run without storing them in global state', async () => {
  const c = createConfirm();
  const seen = [];
  let release;
  c.ask({
    title: 'T',
    password: true,
    run: (secret) => new Promise((resolve) => {
      seen.push(secret);
      release = resolve;
    })
  });
  const first = c.confirm('secret-value');
  const second = c.confirm('other-value');
  assert.equal(await second, false);
  assert.equal(JSON.stringify(c.current()).includes('secret-value'), false);
  assert.equal(JSON.stringify(c.current()).includes('other-value'), false);
  release();
  assert.equal(await first, true);
  assert.deepEqual(seen, ['secret-value']);
  assert.equal(c.current(), null);
});

test('confirm with no arguments still invokes existing no-input actions with zero args', async () => {
  const c = createConfirm();
  let argCount = -1;
  c.ask({
    title: 'Delete',
    run: (...args) => { argCount = args.length; }
  });
  assert.equal(await c.confirm(), true);
  assert.equal(argCount, 0);
});
