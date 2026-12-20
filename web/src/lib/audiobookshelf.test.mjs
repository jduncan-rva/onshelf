import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildSavePayload,
  canRunAction,
  canSaveCredentials,
  connectorEnabled,
  defaultServerURL,
  lastSyncLabel,
  statusLine,
  tokenPlaceholder
} from './audiobookshelf.mjs';

const allowed = ['https://abs.example.com', 'https://abs2.example.com'];

test('connectorEnabled is false when the operator allows no server URLs', () => {
  assert.equal(connectorEnabled({ allowed_server_urls: [] }), false);
  assert.equal(connectorEnabled({}), false);
  assert.equal(connectorEnabled(null), false);
  assert.equal(connectorEnabled({ allowed_server_urls: allowed }), true);
});

test('defaultServerURL preselects the saved URL only when linked', () => {
  const linked = { linked: true, server_url: allowed[1], allowed_server_urls: allowed };
  assert.equal(defaultServerURL(linked), allowed[1]);
  const unlinked = { linked: false, server_url: '', allowed_server_urls: allowed };
  assert.equal(defaultServerURL(unlinked), allowed[0]);
  assert.equal(defaultServerURL({ linked: false, allowed_server_urls: [] }), '');
});

test('statusLine describes the connection state', () => {
  assert.equal(statusLine({ linked: true, server_url: allowed[0] }), `Connected to ${allowed[0]}`);
  assert.equal(statusLine({ linked: false }), 'Not connected');
});

test('lastSyncLabel renders Never synced for null and parses timestamps', () => {
  assert.equal(lastSyncLabel(null), 'Never synced');
  assert.equal(lastSyncLabel(undefined), 'Never synced');
  assert.equal(lastSyncLabel('2026-12-19T10:00:00Z'), new Date('2026-12-19T10:00:00Z').toLocaleString());
  assert.equal(lastSyncLabel('not-a-date'), 'not-a-date');
});

test('tokenPlaceholder asks for a replacement when a token is already saved', () => {
  assert.equal(tokenPlaceholder(true), 'Enter a new token to replace');
  assert.equal(tokenPlaceholder(false), 'Paste your Audiobookshelf API token');
});

test('buildSavePayload trims the URL and token', () => {
  assert.deepEqual(buildSavePayload('  https://abs.example.com  ', '\n abc123 \t'), {
    server_url: 'https://abs.example.com',
    token: 'abc123'
  });
  assert.deepEqual(buildSavePayload(undefined, null), { server_url: '', token: '' });
});

test('canSaveCredentials requires both fields and no in-flight request', () => {
  assert.equal(canSaveCredentials(allowed[0], 'tok', false), true);
  assert.equal(canSaveCredentials(allowed[0], '   ', false), false);
  assert.equal(canSaveCredentials('  ', 'tok', false), false);
  assert.equal(canSaveCredentials(allowed[0], 'tok', true), false);
});

test('canRunAction enables test, sync, and disconnect only when linked and idle', () => {
  assert.equal(canRunAction({ linked: true }, false), true);
  assert.equal(canRunAction({ linked: false }, false), false);
  assert.equal(canRunAction({ linked: true }, true), false);
  assert.equal(canRunAction(null, false), false);
});
