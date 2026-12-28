import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createConfirm } from './feedback.mjs';
import {
  applyInstanceAdminChange,
  canListOwnFamilyMembers,
  canManageInstanceAdmins,
  classifyInstanceAdminError,
  createRevokeGrantSpec,
  grantAccountLabel,
  hasRoutedEmail,
  INSTANCE_ADMINS_PATH,
  instanceAdminGrantPath,
  instanceAdminGrantsState,
  isSelfGrant,
  loadInstanceAdminGrants,
  loadOwnFamilyMembers,
  matchOwnFamilyMembers,
  OWN_FAMILY_USERS_PATH,
  parseInstanceAdminGrants,
  parseOwnFamilyMembers
} from './instanceAdmins.mjs';

const readSrc = (rel) => readFileSync(new URL(`../${rel}`, import.meta.url), 'utf8');

const familyAdminCaller = {
  id: 'u-1',
  family_id: 'fam-1',
  family_name: 'Duncan',
  role: 'admin',
  is_instance_admin: true,
  allow_instance_admin_roles: true
};

const instanceOnlyCaller = {
  id: 'u-2',
  family_id: 'fam-1',
  family_name: 'Duncan',
  role: 'member',
  is_instance_admin: true,
  allow_instance_admin_roles: true
};

test('canManageInstanceAdmins strictly requires both boolean flags to be true', () => {
  assert.equal(canManageInstanceAdmins(familyAdminCaller), true);
  assert.equal(canManageInstanceAdmins(instanceOnlyCaller), true);
  assert.equal(canManageInstanceAdmins({ ...familyAdminCaller, allow_instance_admin_roles: false }), false);
  assert.equal(canManageInstanceAdmins({ ...familyAdminCaller, is_instance_admin: false }), false);
  assert.equal(canManageInstanceAdmins({ ...familyAdminCaller, allow_instance_admin_roles: 'true' }), false);
  assert.equal(canManageInstanceAdmins({ ...familyAdminCaller, is_instance_admin: 1 }), false);
  assert.equal(canManageInstanceAdmins({ role: 'admin' }), false);
  assert.equal(canManageInstanceAdmins(null), false);
});

test('canListOwnFamilyMembers requires gate, household admin role, and family_id', () => {
  assert.equal(canListOwnFamilyMembers(familyAdminCaller), true);
  assert.equal(canListOwnFamilyMembers(instanceOnlyCaller), false);
  assert.equal(canListOwnFamilyMembers({ ...familyAdminCaller, allow_instance_admin_roles: false }), false);
  assert.equal(canListOwnFamilyMembers({ ...familyAdminCaller, family_id: '' }), false);
  assert.equal(canListOwnFamilyMembers({ ...familyAdminCaller, family_id: '   ' }), false);
});

test('disabled gate initiates no grant, member, or mutation requests', async () => {
  const calls = [];
  const request = async (path, init) => {
    calls.push({ path, init });
    throw new Error('should not be called');
  };
  const disabledUser = { ...familyAdminCaller, allow_instance_admin_roles: false };
  let selfRevoked = false;

  const grants = await loadInstanceAdminGrants({ user: disabledUser, request });
  const members = await loadOwnFamilyMembers({ user: disabledUser, request });
  const write = await applyInstanceAdminChange({
    user: disabledUser,
    request,
    familyId: 'fam-1',
    userId: 'u-1',
    action: 'revoke',
    onSelfRevoke: () => {
      selfRevoked = true;
    }
  });

  assert.equal(grants.skipped, true);
  assert.equal(members.skipped, true);
  assert.equal(write.ok, false);
  assert.equal(write.error.kind, 'forbidden');
  assert.equal(selfRevoked, false);
  assert.deepEqual(calls, []);
});

test('instance-only admin loads grants but never requests /api/v1/users', async () => {
  const calls = [];
  const request = async (path) => {
    calls.push(path);
    return [{ family_id: 'fam-1', family_name: 'Duncan', user_id: 'u-2', email: null }];
  };

  const grants = await loadInstanceAdminGrants({ user: instanceOnlyCaller, request });
  const members = await loadOwnFamilyMembers({ user: instanceOnlyCaller, request });

  assert.equal(grants.ok, true);
  assert.equal(grants.grants.length, 1);
  assert.equal(members.skipped, true);
  assert.deepEqual(calls, [INSTANCE_ADMINS_PATH]);
});

test('parseInstanceAdminGrants accepts bare arrays including unrouted accounts and rejects wrapped payloads', () => {
  assert.deepEqual(parseInstanceAdminGrants([]), []);
  assert.deepEqual(
    parseInstanceAdminGrants([
      { family_id: 'fam-1', family_name: 'Duncan', user_id: 'u-1', email: 'a@example.com' },
      { family_id: 'fam-2', family_name: 'Smith', user_id: 'u-9', email: null }
    ]),
    [
      { family_id: 'fam-1', family_name: 'Duncan', user_id: 'u-1', email: 'a@example.com' },
      { family_id: 'fam-2', family_name: 'Smith', user_id: 'u-9', email: null }
    ]
  );
  assert.throws(() => parseInstanceAdminGrants({ grants: [] }), /Unexpected instance admins/);
  assert.throws(() => parseInstanceAdminGrants(null), /Unexpected instance admins/);
  assert.throws(() => parseInstanceAdminGrants([{ family_id: 'fam-1', user_id: 'u-1' }]), /Unexpected instance admins/);
});

test('grantAccountLabel prefers routed email and falls back to user_id', () => {
  assert.equal(hasRoutedEmail({ email: 'a@example.com', user_id: 'u-1' }), true);
  assert.equal(grantAccountLabel({ email: ' a@example.com ', user_id: 'u-1' }), 'a@example.com');
  assert.equal(hasRoutedEmail({ email: null, user_id: 'u-9' }), false);
  assert.equal(grantAccountLabel({ email: null, user_id: 'u-9' }), 'u-9');
  assert.equal(grantAccountLabel({ email: '   ', user_id: 'u-9' }), 'u-9');
});

test('own-family parsing and grant matching enforce both family_id and user_id', () => {
  const members = parseOwnFamilyMembers(
    {
      users: [
        { id: 'u-1', family_id: 'fam-1', display_name: 'Owner', email: 'owner@example.com', role: 'admin' },
        { id: 'u-2', family_id: 'fam-1', display_name: 'Member', email: 'member@example.com', role: 'member' },
        { id: 'u-3', family_id: 'fam-2', display_name: 'Other', email: 'other@example.com', role: 'admin' }
      ]
    },
    'fam-1'
  );
  assert.deepEqual(
    members.map((m) => m.id),
    ['u-1', 'u-2']
  );

  // u-2 holds a grant only in fam-2, so fam-1's u-2 must NOT match.
  const matched = matchOwnFamilyMembers(
    members,
    [
      { family_id: 'fam-1', family_name: 'Duncan', user_id: 'u-1', email: 'owner@example.com' },
      { family_id: 'fam-2', family_name: 'Other', user_id: 'u-2', email: 'other@example.com' }
    ],
    'fam-1'
  );
  assert.equal(matched[0].hasGrant, true);
  assert.equal(matched[1].hasGrant, false);
  assert.throws(() => parseOwnFamilyMembers([], 'fam-1'), /Unexpected household members/);
});

test('instanceAdminGrantPath encodes IDs and rejects empty segments', () => {
  assert.equal(
    instanceAdminGrantPath('fam-1', 'user/1'),
    '/api/v1/families/fam-1/instance-admins/user%2F1'
  );
  assert.throws(() => instanceAdminGrantPath('', 'u-1'), /required/);
  assert.throws(() => instanceAdminGrantPath('fam-1', '  '), /required/);
});

test('applyInstanceAdminChange invokes onSelfRevoke only for confirmed matching family/user DELETE', async () => {
  const calls = [];
  const request = async (path, init) => {
    calls.push({ path, init });
  };
  let selfRevokes = 0;

  // Same user_id in a different family must not trigger onSelfRevoke.
  const otherFamily = await applyInstanceAdminChange({
    user: familyAdminCaller,
    request,
    familyId: 'fam-2',
    userId: 'u-1',
    action: 'revoke',
    onSelfRevoke: () => {
      selfRevokes++;
    }
  });
  assert.equal(otherFamily.ok, true);
  assert.equal(otherFamily.selfRevoked, false);
  assert.equal(selfRevokes, 0);

  // Granting self via PUT must not trigger onSelfRevoke.
  const grantRes = await applyInstanceAdminChange({
    user: familyAdminCaller,
    request,
    familyId: 'fam-1',
    userId: 'u-1',
    action: 'grant',
    onSelfRevoke: () => {
      selfRevokes++;
    }
  });
  assert.equal(grantRes.ok, true);
  assert.equal(grantRes.selfRevoked, false);
  assert.equal(selfRevokes, 0);

  // Matching DELETE invokes onSelfRevoke exactly once.
  const selfDelete = await applyInstanceAdminChange({
    user: familyAdminCaller,
    request,
    familyId: 'fam-1',
    userId: 'u-1',
    action: 'revoke',
    onSelfRevoke: () => {
      selfRevokes++;
    }
  });
  assert.equal(selfDelete.ok, true);
  assert.equal(selfDelete.selfRevoked, true);
  assert.equal(selfRevokes, 1);
  assert.equal(isSelfGrant(familyAdminCaller, 'fam-2', 'u-1'), false);
  assert.equal(isSelfGrant(familyAdminCaller, 'fam-1', 'u-1'), true);
  assert.deepEqual(calls, [
    { path: '/api/v1/families/fam-2/instance-admins/u-1', init: { method: 'DELETE' } },
    { path: '/api/v1/families/fam-1/instance-admins/u-1', init: { method: 'PUT' } },
    { path: '/api/v1/families/fam-1/instance-admins/u-1', init: { method: 'DELETE' } }
  ]);
});

test('last-admin 409 is surfaced as a non-retryable policy refusal and blocks confirmation completion', async () => {
  const err409 = Object.assign(new Error('change would leave no active family with an instance admin'), {
    status: 409
  });
  const classified = classifyInstanceAdminError(err409, 'revoke');
  assert.equal(classified.kind, 'policy');
  assert.equal(classified.retryable, false);
  assert.match(classified.message, /policy refusal/i);
  assert.match(classified.message, /no active family with an instance admin/i);
  assert.doesNotMatch(classified.message, /retry shortly|wait a moment/i);

  const busy409 = classifyInstanceAdminError(
    Object.assign(new Error('family is in use; retry shortly'), { status: 409 }),
    'revoke'
  );
  assert.equal(busy409.kind, 'busy');
  assert.equal(busy409.retryable, true);

  const busy503 = classifyInstanceAdminError(
    Object.assign(new Error('tenant busy'), { status: 503 }),
    'grant'
  );
  assert.equal(busy503.kind, 'busy');
  assert.equal(busy503.retryable, true);

  const confirmer = createConfirm();
  let selfRevoked = false;
  let succeeded = false;

  confirmer.ask(
    createRevokeGrantSpec({
      user: familyAdminCaller,
      request: async () => {
        throw err409;
      },
      familyId: 'fam-1',
      familyName: 'Duncan',
      userId: 'u-1',
      accountLabel: 'owner@example.com',
      onSelfRevoke: () => {
        selfRevoked = true;
      },
      onSuccess: () => {
        succeeded = true;
      }
    })
  );

  const ok = await confirmer.confirm();
  assert.equal(ok, false);
  assert.equal(selfRevoked, false);
  assert.equal(succeeded, false);
  assert.ok(confirmer.current(), 'dialog stays open on policy refusal');
  assert.match(confirmer.current().error, /policy refusal/i);
});

test('InstanceAdminsSettings keeps strict gate, revision reload, no cross-family roster, and confirm dialog', () => {
  const src = readSrc('components/InstanceAdminsSettings.svelte');
  assert.match(src, /user:\s*User;/);
  assert.match(src, /revision:\s*number;/);
  assert.match(src, /onSelfRevoke:\s*\(\)\s*=>\s*void;/);
  assert.match(src, /\{#if allowed\}/);
  assert.match(src, /canManageInstanceAdmins\(user\)/);
  assert.match(src, /canListOwnFamilyMembers\(user\)/);
  assert.match(src, /const _rev = revision;/);
  assert.match(src, /confirmer\.ask\(/);
  assert.doesNotMatch(src, /onError:\s*\(err\)/);
  assert.match(src, /actionError = result\.error/);
  assert.doesNotMatch(src, /window\.confirm/);
  assert.doesNotMatch(src, /\/families\/[^/]+\/users/);
  assert.match(src, /Member selection is unavailable without household admin access/);
  assert.equal(OWN_FAMILY_USERS_PATH, '/api/v1/users');
});


test('confirmation remains busy until post-revoke refresh completes', async () => {
  const confirmer = createConfirm();
  let finishRefresh;
  const refresh = new Promise((resolve) => { finishRefresh = resolve; });
  confirmer.ask(createRevokeGrantSpec({
    user: familyAdminCaller, request: async () => {}, familyId: 'fam-1', userId: 'u-2',
    onSuccess: () => refresh
  }));
  const completion = confirmer.confirm();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(confirmer.current().busy, true);
  confirmer.cancel();
  assert.ok(confirmer.current());
  finishRefresh();
  assert.equal(await completion, true);
  assert.equal(confirmer.current(), null);
});

test('failed grants GET after successful revoke reports list error and closes confirmation', async () => {
  const confirmer = createConfirm();
  const calls = [];
  const request = async (path, init) => {
    calls.push({ path, method: init?.method ?? 'GET' });
    if (!init) throw new Error('grants unavailable');
  };
  let listState;
  confirmer.ask(createRevokeGrantSpec({
    user: familyAdminCaller, request, familyId: 'fam-1', userId: 'u-2',
    onSuccess: async () => {
      const result = await loadInstanceAdminGrants({ user: familyAdminCaller, request });
      listState = instanceAdminGrantsState(result);
    }
  }));
  assert.equal(await confirmer.confirm(), true);
  assert.equal(confirmer.current(), null);
  assert.deepEqual(listState, { grants: null, error: 'grants unavailable' });
  assert.deepEqual(calls.map((call) => call.method), ['DELETE', 'GET']);
});
