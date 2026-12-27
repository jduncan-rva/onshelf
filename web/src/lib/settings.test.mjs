import test from 'node:test';
import assert from 'node:assert/strict';
import { apiKeyCreatedLabel, apiKeyUsageLabel, formatDay, settingsPermissions } from './settings.mjs';

const usedAt = Date.UTC(2026, 11, 20, 12, 0, 0);

test('apiKeyUsageLabel shows the last-used date when last_used_at is present', () => {
  assert.equal(apiKeyUsageLabel(usedAt), `Last used ${formatDay(usedAt)}`);
});

test('apiKeyUsageLabel reports Never used when last_used_at is omitted or zero', () => {
  assert.equal(apiKeyUsageLabel(undefined), 'Never used');
  assert.equal(apiKeyUsageLabel(0), 'Never used');
});

test('apiKeyCreatedLabel prefixes the creation date', () => {
  assert.equal(apiKeyCreatedLabel(usedAt), `Created ${formatDay(usedAt)}`);
});

test('settings permissions separate backfill from provider editing', () => {
  assert.deepEqual(settingsPermissions({ role: 'admin', is_instance_admin: true }), { household: true, instance: true, providers: true });
  assert.deepEqual(settingsPermissions({ role: 'admin' }), { household: true, instance: false, providers: false });
  assert.deepEqual(settingsPermissions({ role: 'member', is_instance_admin: true }), { household: false, instance: true, providers: false });
  assert.deepEqual(settingsPermissions({ role: 'admin', is_instance_admin: 'true' }), { household: true, instance: false, providers: false });
  assert.deepEqual(settingsPermissions({ role: 'member' }), { household: false, instance: false, providers: false });
});
