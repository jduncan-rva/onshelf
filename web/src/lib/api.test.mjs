import { afterEach, test } from 'node:test';
import assert from 'node:assert/strict';
import { api, APIError, NetworkError, onUnauthorized } from './api.ts';

const originalFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = originalFetch;
  onUnauthorized(null);
});

test('protected 401 dispatches the unauthorized hook exactly once', async () => {
  let calls = 0;
  onUnauthorized(() => calls++);
  globalThis.fetch = async () => new Response('{"error":"Session expired"}', { status: 401 });
  await assert.rejects(api('/api/v1/books'), (err) => {
    assert.ok(err instanceof APIError);
    assert.equal(err.status, 401);
    assert.equal(err.message, 'Session expired');
    return true;
  });
  assert.equal(calls, 1);
});

test('credential 401 responses do not dispatch the unauthorized hook', async () => {
  let calls = 0;
  onUnauthorized(() => calls++);
  globalThis.fetch = async () => new Response('{"error":"Bad credentials"}', { status: 401 });
  for (const path of ['/api/v1/auth/login', '/api/v1/auth/setup']) {
    await assert.rejects(api(path, { method: 'POST' }), (err) => {
      assert.ok(err instanceof APIError);
      assert.equal(err.status, 401);
      assert.equal(err.message, 'Bad credentials');
      return true;
    });
  }
  assert.equal(calls, 0);
});

test('401 body-read failures preserve the status and dispatch only for protected requests', async () => {
  let calls = 0;
  onUnauthorized(() => calls++);
  globalThis.fetch = async () => ({
    status: 401,
    ok: false,
    text: async () => { throw new Error('connection dropped'); }
  });
  for (const path of ['/api/v1/books', '/api/v1/auth/login', '/api/v1/auth/setup']) {
    await assert.rejects(api(path), (err) => {
      assert.ok(err instanceof APIError);
      assert.ok(!(err instanceof NetworkError));
      assert.equal(err.status, 401);
      return true;
    });
    assert.equal(calls, 1);
  }
});

test('non-401 HTTP errors retain the status and server message', async () => {
  let calls = 0;
  onUnauthorized(() => calls++);
  globalThis.fetch = async () => new Response('{"error":"Unavailable"}', { status: 503 });
  await assert.rejects(api('/api/v1/books'), (err) => {
    assert.ok(err instanceof APIError);
    assert.ok(!(err instanceof NetworkError));
    assert.equal(err.status, 503);
    assert.equal(err.message, 'Unavailable');
    return true;
  });
  assert.equal(calls, 0);
});

test('fetch and body-read failures are NetworkErrors with method-specific guidance', async () => {
  for (const failure of ['fetch', 'body']) {
    for (const method of ['GET', 'POST']) {
      const cause = new Error(`${failure} failed`);
      globalThis.fetch = failure === 'fetch'
        ? async () => { throw cause; }
        : async () => ({ status: 200, text: async () => { throw cause; } });
      await assert.rejects(api('/api/v1/books', { method }), (err) => {
        assert.ok(err instanceof NetworkError);
        assert.ok(!(err instanceof APIError));
        assert.equal(err.cause, cause);
        if (method === 'POST') {
          assert.match(err.message, /change may or may not have been saved/);
        } else {
          assert.doesNotMatch(err.message, /may or may not have been saved/);
          assert.match(err.message, /Check your connection/);
        }
        return true;
      });
    }
  }
});
