import { test } from 'node:test';
import { deepStrictEqual, strictEqual } from 'node:assert';
import { llmPayload, extractionLabel } from './llm.mjs';
test('key updates preserve, replace or clear the secret', () => {
  const s = { enabled: true, base_url: 'https://example.com', model_id: 'model', suppress_reasoning: false, api_key_set: true };
  const base = { enabled: true, base_url: s.base_url, model_id: s.model_id, suppress_reasoning: false };
  deepStrictEqual(llmPayload(s, ''), base);
  deepStrictEqual(llmPayload(s, 'new'), { ...base, api_key: 'new' });
  deepStrictEqual(llmPayload(s, 'new', true), { ...base, api_key: '' });
});
test('extraction status remains honest', () => {
  strictEqual(extractionLabel(null), 'Not requested');
  strictEqual(extractionLabel({ status: 'pending' }), 'Queued');
  strictEqual(extractionLabel({ status: 'unknown' }), 'unknown');
});
