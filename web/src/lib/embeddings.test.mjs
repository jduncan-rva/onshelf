import test from 'node:test';
import assert from 'node:assert/strict';
import { providerPayload, canBackfill, degradedSearchNotice, backfillMessage } from './embeddings.mjs';

const s = { enabled: true, base_url: 'http://x', model_id: 'm', api_key_set: true };

test('providerPayload keeps, replaces, or clears the key', () => {
  assert.deepEqual(providerPayload(s, ''), { enabled: true, base_url: 'http://x', model_id: 'm' });
  assert.equal(providerPayload(s, 'k').api_key, 'k');
  assert.equal(providerPayload(s, 'k', true).api_key, '');
});

test('canBackfill requires enabled saved settings', () => {
  assert.equal(canBackfill(s), true);
  assert.equal(canBackfill({ ...s, enabled: false }), false);
  assert.equal(canBackfill({ ...s, model_id: '' }), false);
  assert.equal(canBackfill(null), false);
});

test('degradedSearchNotice only reports degraded mode', () => {
  assert.equal(degradedSearchNotice({ search_mode: 'hybrid', search_warning: 'x' }), '');
  assert.equal(degradedSearchNotice({ search_mode: 'lexical' }), '');
  assert.equal(degradedSearchNotice({}), '');
  assert.equal(degradedSearchNotice({ search_mode: 'degraded', search_warning: 'down' }), 'down');
});

test('degradedSearchNotice fallback copy is stage-neutral', () => {
  const notice = degradedSearchNotice({ search_mode: 'degraded' });
  assert.match(notice, /keyword results/);
  assert.doesNotMatch(notice, /embedding|semantic|rerank/i);
});

test('backfillMessage pluralizes', () => {
  assert.match(backfillMessage(1), /1 book queued/);
  assert.match(backfillMessage(3), /3 books/);
  assert.match(backfillMessage(0), /already/);
});
