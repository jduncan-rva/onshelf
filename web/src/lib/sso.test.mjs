import test from 'node:test';
import assert from 'node:assert/strict';
import { ssoErrorFromSearch, ssoErrorMessage } from './sso.mjs';

const CONTRACT_CODES = [
  'cancelled',
  'expired',
  'provider',
  'rejected',
  'not_permitted',
  'setup_required',
  'disabled',
  'busy',
  'failed'
];

test('ssoErrorMessage gives a distinct plain sentence for every contract code', () => {
  const messages = CONTRACT_CODES.map((code) => ssoErrorMessage(code, 'Sadie IdP'));
  for (const message of messages) {
    assert.ok(message.length > 0);
    assert.doesNotMatch(message, /_/, 'messages must not leak raw codes');
  }
  assert.equal(new Set(messages).size, CONTRACT_CODES.length);
});

test('ssoErrorMessage matches the intended wording for key codes', () => {
  assert.equal(ssoErrorMessage('cancelled'), 'Sign-in was cancelled. Try again or use your password.');
  assert.equal(ssoErrorMessage('expired'), 'That sign-in attempt expired. Start again.');
  assert.match(ssoErrorMessage('not_permitted'), /isn't linked to OnShelf yet/);
});

test('ssoErrorMessage mentions the provider label where useful', () => {
  assert.match(ssoErrorMessage('provider', 'PocketID'), /Couldn't reach PocketID\./);
  assert.match(ssoErrorMessage('rejected', 'Authentik'), /^Authentik didn't share/);
  assert.match(ssoErrorMessage('disabled', 'Sadie IdP'), /^Sadie IdP sign-in/);
});

test('ssoErrorMessage falls back to a generic sentence for unknown codes', () => {
  const fallback = ssoErrorMessage('failed');
  assert.equal(ssoErrorMessage('something_new'), fallback);
  assert.equal(ssoErrorMessage(''), fallback);
  assert.equal(ssoErrorMessage(undefined), fallback);
  assert.doesNotMatch(fallback, /something_new/);
});

test('ssoErrorMessage defaults the label to SSO', () => {
  assert.match(ssoErrorMessage('provider'), /Couldn't reach SSO\./);
  assert.match(ssoErrorMessage('provider', ''), /Couldn't reach SSO\./);
});

test('ssoErrorFromSearch reads sso_error from a location search string', () => {
  assert.equal(ssoErrorFromSearch('?sso_error=provider'), 'provider');
  assert.equal(ssoErrorFromSearch('?foo=1&sso_error=not_permitted'), 'not_permitted');
  assert.equal(ssoErrorFromSearch('sso_error=busy'), 'busy');
});

test('ssoErrorFromSearch returns an empty string when no error is present', () => {
  assert.equal(ssoErrorFromSearch(''), '');
  assert.equal(ssoErrorFromSearch('?other=1'), '');
});
