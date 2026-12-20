import test from 'node:test';
import assert from 'node:assert/strict';
import { createConfirm } from './feedback.mjs';
import {
  MAX_PASSWORD_BYTES,
  MIN_PASSWORD_BYTES,
  buildChangePasswordPayload,
  buildResetPasswordPayload,
  canResetMemberPassword,
  createResetPasswordSpec,
  passwordByteLength,
  submitSelfPassword,
  validateNewPassword,
  validateSelfPassword
} from './passwords.mjs';

test('passwordByteLength counts UTF-8 bytes without trimming', () => {
  assert.equal(passwordByteLength(''), 0);
  assert.equal(passwordByteLength('12345678'), 8);
  assert.equal(passwordByteLength('  abc   '), 8);
  assert.equal(passwordByteLength('é'.repeat(4)), 8);
  assert.equal(passwordByteLength('🔐'.repeat(2)), 8);
});

test('validateNewPassword enforces 8–72 UTF-8 bytes, exact match, and no trimming', () => {
  assert.equal(MIN_PASSWORD_BYTES, 8);
  assert.equal(MAX_PASSWORD_BYTES, 72);

  // ASCII boundaries
  assert.match(validateNewPassword('a'.repeat(7), 'a'.repeat(7)), /at least 8 bytes/i);
  assert.equal(validateNewPassword('a'.repeat(8), 'a'.repeat(8)), '');
  assert.equal(validateNewPassword('a'.repeat(72), 'a'.repeat(72)), '');
  assert.match(validateNewPassword('a'.repeat(73), 'a'.repeat(73)), /at most 72 bytes/i);

  // Multi-byte UTF-8 boundaries (2-byte and 4-byte code points)
  assert.match(validateNewPassword('éééa', 'éééa'), /at least 8 bytes/i); // 7 bytes
  assert.equal(validateNewPassword('é'.repeat(4), 'é'.repeat(4)), ''); // 4 chars, 8 bytes
  assert.equal(validateNewPassword('é'.repeat(36), 'é'.repeat(36)), ''); // 36 chars, 72 bytes
  assert.match(validateNewPassword('é'.repeat(37), 'é'.repeat(37)), /at most 72 bytes/i); // 74 bytes
  assert.equal(validateNewPassword('🔐🔐', '🔐🔐'), ''); // 2 chars, 8 bytes
  assert.match(validateNewPassword('a' + '🔐'.repeat(18), 'a' + '🔐'.repeat(18)), /at most 72 bytes/i); // 73 bytes

  // Spaces are significant (never trimmed)
  assert.equal(validateNewPassword(' '.repeat(8), ' '.repeat(8)), '');
  assert.equal(validateNewPassword(' pass   ', ' pass   '), '');
  assert.match(validateNewPassword('pass    ', 'pass   '), /do not match/i);

  // Confirmation mismatch
  assert.match(validateNewPassword('correct horse', 'correct horze'), /do not match/i);
});

test('validateSelfPassword requires current password only when hasPassword is true', () => {
  assert.equal(
    validateSelfPassword({ hasPassword: false, currentPassword: '', newPassword: 'new password', confirmPassword: 'new password' }),
    ''
  );
  assert.match(
    validateSelfPassword({ hasPassword: true, currentPassword: '', newPassword: 'new password', confirmPassword: 'new password' }),
    /current password/i
  );
  assert.equal(
    validateSelfPassword({ hasPassword: true, currentPassword: ' ', newPassword: 'new password', confirmPassword: 'new password' }),
    ''
  );
});

test('payload builders omit current_password when passwordless and never send confirmation', () => {
  assert.deepEqual(
    buildChangePasswordPayload({ hasPassword: false, currentPassword: 'ignored', newPassword: '  first pw  ' }),
    { new_password: '  first pw  ' }
  );
  assert.deepEqual(
    buildChangePasswordPayload({ hasPassword: true, currentPassword: ' old pw ', newPassword: ' new pw ' }),
    { current_password: ' old pw ', new_password: ' new pw ' }
  );
  assert.deepEqual(buildResetPasswordPayload(' reset pw '), { password: ' reset pw ' });
});

test('submitSelfPassword handles passwordless setup, transition to passworded mode, validation, and API failure', async () => {
  const calls = [];
  let failWith = null;
  const request = async (path, init) => {
    calls.push({ path, method: init.method, body: JSON.parse(init.body) });
    if (failWith) throw failWith;
    return { ok: true };
  };

  // Invalid passwordless submission never calls the API.
  const badShort = await submitSelfPassword({
    request,
    hasPassword: false,
    newPassword: 'short',
    confirmPassword: 'short'
  });
  assert.equal(badShort.ok, false);
  assert.equal(badShort.hasPassword, false);
  assert.equal(calls.length, 0);

  // Failed passwordless API call keeps hasPassword false.
  failWith = new Error('Server unavailable');
  const failedSet = await submitSelfPassword({
    request,
    hasPassword: false,
    newPassword: 'first local pw',
    confirmPassword: 'first local pw'
  });
  assert.deepEqual(failedSet, { ok: false, hasPassword: false, error: 'Server unavailable' });
  assert.equal(calls.length, 1);
  assert.deepEqual(calls[0], {
    path: '/api/v1/auth/password',
    method: 'PUT',
    body: { new_password: 'first local pw' }
  });

  // Successful passwordless set flips hasPassword to true and omits current_password.
  failWith = null;
  const okSet = await submitSelfPassword({
    request,
    hasPassword: false,
    newPassword: ' first local pw ',
    confirmPassword: ' first local pw '
  });
  assert.equal(okSet.ok, true);
  assert.equal(okSet.hasPassword, true);
  assert.deepEqual(calls[1].body, { new_password: ' first local pw ' });

  // After hasPassword becomes true, missing current password is rejected locally.
  const missingCurrent = await submitSelfPassword({
    request,
    hasPassword: okSet.hasPassword,
    currentPassword: '',
    newPassword: 'second local pw',
    confirmPassword: 'second local pw'
  });
  assert.equal(missingCurrent.ok, false);
  assert.equal(missingCurrent.hasPassword, true);
  assert.equal(calls.length, 2);

  // Wrong current password (403 from server) stays inline and keeps mode.
  failWith = new Error('current password is incorrect');
  const wrongCurrent = await submitSelfPassword({
    request,
    hasPassword: okSet.hasPassword,
    currentPassword: 'wrong pw',
    newPassword: 'second local pw',
    confirmPassword: 'second local pw'
  });
  assert.deepEqual(wrongCurrent, { ok: false, hasPassword: true, error: 'current password is incorrect' });

  // Successful change sends untrimmed current_password and new_password without confirmation.
  failWith = null;
  const okChange = await submitSelfPassword({
    request,
    hasPassword: okSet.hasPassword,
    currentPassword: ' first local pw ',
    newPassword: ' second local pw ',
    confirmPassword: ' second local pw '
  });
  assert.equal(okChange.ok, true);
  assert.equal(okChange.hasPassword, true);
  assert.deepEqual(calls[3], {
    path: '/api/v1/auth/password',
    method: 'PUT',
    body: { current_password: ' first local pw ', new_password: ' second local pw ' }
  });
});

test('canResetMemberPassword allows only other household members', () => {
  assert.equal(canResetMemberPassword({ id: 'u1' }, 'u1'), false);
  assert.equal(canResetMemberPassword({ id: 'u2' }, 'u1'), true);
  assert.equal(canResetMemberPassword(null, 'u1'), false);
  assert.equal(canResetMemberPassword({ id: 'u2' }, ''), false);
});

test('reset password confirmation flow handles copy, cancel, invalid input, retry, duplicate confirm, and target payload', async () => {
  const target = { id: 'usr/2', display_name: 'Sam', email: 'sam@example.test' };
  const calls = [];
  const successes = [];
  let failOnce = true;

  const request = async (path, init) => {
    calls.push({ path, method: init.method, body: JSON.parse(init.body) });
    if (failOnce) {
      failOnce = false;
      throw new Error('Could not save');
    }
    return { ok: true };
  };

  const c = createConfirm();
  const spec = createResetPasswordSpec({
    target,
    request,
    onSuccess: (member) => { successes.push(member); }
  });
  assert.equal(spec.password, true);
  assert.match(spec.title, /Sam/);
  assert.match(spec.message, /Sam/);
  assert.match(spec.message, /all active browser sessions/i);

  // Cancel never calls the API.
  assert.equal(c.ask(spec), true);
  c.cancel();
  assert.equal(c.current(), null);
  assert.equal(calls.length, 0);

  // Reopen: invalid password passed to confirm does not call the API and keeps dialog open.
  assert.equal(c.ask(spec), true);
  assert.equal(await c.confirm('short'), false);
  assert.equal(calls.length, 0);
  assert.match(c.current().error, /at least 8 bytes/i);

  // Valid password fails once on server: dialog stays open with error, no success callback.
  assert.equal(await c.confirm('  new reset pw  '), false);
  assert.equal(calls.length, 1);
  assert.equal(c.current().error, 'Could not save');
  assert.equal(successes.length, 0);
  assert.deepEqual(calls[0], {
    path: '/api/v1/users/usr%2F2/password',
    method: 'PUT',
    body: { password: '  new reset pw  ' }
  });

  // Duplicate retry executes the request exactly once and closes on success.
  const first = c.confirm('  new reset pw  ');
  const second = c.confirm('  new reset pw  ');
  assert.equal(await second, false);
  assert.equal(await first, true);
  assert.equal(calls.length, 2);
  assert.equal(successes.length, 1);
  assert.equal(successes[0], target);
  assert.equal(c.current(), null);
});
