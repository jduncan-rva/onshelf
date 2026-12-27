import test from 'node:test';
import assert from 'node:assert/strict';
import {
  normalizeFamilies, buildCreatePayload, conflictMessage, isTemporaryConflict, nextStatus,
  statusLabel, affectsCaller, createFormError
} from './families.mjs';

const form = { name: ' Smith ', display_name: ' Sam ', email: ' s@x.test ', password: 'pw12345678', role: 'family_admin' };

test('normalizeFamilies accepts bare arrays and rejects wrapped data', () => {
  assert.deepEqual(normalizeFamilies([]), []);
  const rows = [{ id: 'a', name: 'A', status: 'active', created_at: 1, updated_at: 2 }];
  assert.equal(normalizeFamilies(rows), rows);
  assert.throws(() => normalizeFamilies({ families: rows }));
  assert.throws(() => normalizeFamilies(null));
});

test('create payload sends instance_admin only when chosen and strictly allowed', () => {
  assert.deepEqual(buildCreatePayload(form, true), {
    name: 'Smith', display_name: 'Sam', email: 's@x.test', password: 'pw12345678'
  });
  const grant = { ...form, role: 'instance_admin' };
  assert.equal(buildCreatePayload(grant, true).instance_admin, true);
  for (const off of [false, undefined, null, 'true', 1]) {
    assert.ok(!('instance_admin' in buildCreatePayload(grant, off)));
  }
});

test('create form validation', () => {
  assert.equal(createFormError(form), '');
  assert.ok(createFormError({ ...form, name: ' ' }));
  assert.ok(createFormError({ ...form, password: '' }));
});

test('conflict feedback distinguishes temporary from policy', () => {
  const temp = Object.assign(new Error('family is in use; retry shortly'), { status: 409 });
  const policy = Object.assign(new Error('change would leave no active family with an instance admin'), { status: 409 });
  assert.ok(isTemporaryConflict(temp));
  assert.ok(!isTemporaryConflict(policy));
  assert.match(conflictMessage(temp, 'x'), /try again in a few seconds/);
  assert.match(conflictMessage(policy, 'x'), /no active family/);
  assert.doesNotMatch(conflictMessage(policy, 'x'), /try again/);
  assert.equal(conflictMessage(Object.assign(new Error('boom'), { status: 500 }), 'x'), 'boom');
});

test('deleting families are incomplete, not toggleable', () => {
  assert.equal(nextStatus({ status: 'active' }), 'suspended');
  assert.equal(nextStatus({ status: 'suspended' }), 'active');
  assert.equal(nextStatus({ status: 'deleting' }), null);
  assert.match(statusLabel({ status: 'deleting' }), /Deleting/);
});

test('affectsCaller matches the caller family only', () => {
  assert.ok(affectsCaller({ family_id: 'a' }, { id: 'a' }));
  assert.ok(!affectsCaller({ family_id: 'a' }, { id: 'b' }));
});
