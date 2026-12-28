/**
 * Pure helpers and request coordinators for instance-admin grant management.
 * Pure of the DOM so Node unit tests exercise gating, parsing, matching, and
 * policy-refusal handling directly.
 */

export const INSTANCE_ADMINS_PATH = '/api/v1/families/instance-admins';
export const OWN_FAMILY_USERS_PATH = '/api/v1/users';

const nonEmpty = (value) => (typeof value === 'string' && value.trim().length > 0 ? value.trim() : '');

const messageOf = (err, fallback) => (err instanceof Error && err.message.trim() ? err.message.trim() : fallback);

/** Strict gate: both flags must be boolean true. */
export function canManageInstanceAdmins(user) {
  return user?.is_instance_admin === true && user?.allow_instance_admin_roles === true;
}

/** Own-family member selection requires the strict gate plus household admin role. */
export function canListOwnFamilyMembers(user) {
  return canManageInstanceAdmins(user) && user?.role === 'admin' && nonEmpty(user?.family_id) !== '';
}

/** Composite key matching a grant or member strictly by both family and user IDs. */
export function grantKey(familyId, userId) {
  return `${familyId}\0${userId}`;
}

/** Path for PUT (grant) or DELETE (revoke) on /api/v1/families/{id}/instance-admins/{user_id}. */
export function instanceAdminGrantPath(familyId, userId) {
  const fid = nonEmpty(familyId);
  const uid = nonEmpty(userId);
  if (!fid || !uid) {
    throw new Error('Family ID and user ID are required.');
  }
  return `/api/v1/families/${encodeURIComponent(fid)}/instance-admins/${encodeURIComponent(uid)}`;
}

/** True when a grant carries a routed email address. */
export function hasRoutedEmail(grant) {
  return nonEmpty(grant?.email) !== '';
}

/** Display label for a grant holder: routed email, or user_id for unrouted accounts. */
export function grantAccountLabel(grant) {
  return nonEmpty(grant?.email) || nonEmpty(grant?.user_id);
}

/** True only when both family_id and user_id match the signed-in caller. */
export function isSelfGrant(user, familyId, userId) {
  const callerFamilyId = nonEmpty(user?.family_id);
  const callerUserId = nonEmpty(user?.id);
  return callerFamilyId !== '' && callerUserId !== '' && callerFamilyId === familyId && callerUserId === userId;
}

function normalizeGrant(entry) {
  if (!entry || typeof entry !== 'object' || Array.isArray(entry)) {
    throw new Error('Unexpected instance admins response from server.');
  }
  const family_id = nonEmpty(entry.family_id);
  const user_id = nonEmpty(entry.user_id);
  if (!family_id || !user_id || typeof entry.family_name !== 'string') {
    throw new Error('Unexpected instance admins response from server.');
  }
  if (entry.email !== null && entry.email !== undefined && typeof entry.email !== 'string') {
    throw new Error('Unexpected instance admins response from server.');
  }
  const email = nonEmpty(entry.email) || null;
  return { family_id, family_name: entry.family_name, user_id, email };
}

/** Parse GET /api/v1/families/instance-admins strictly as a bare JSON array. */
export function parseInstanceAdminGrants(payload) {
  if (!Array.isArray(payload)) {
    throw new Error('Unexpected instance admins response from server.');
  }
  return payload.map(normalizeGrant);
}

/** Parse GET /api/v1/users strictly for the caller's own family. */
export function parseOwnFamilyMembers(payload, callerFamilyId) {
  const familyId = nonEmpty(callerFamilyId);
  if (!familyId) {
    throw new Error('Your family ID is unavailable.');
  }
  if (!payload || typeof payload !== 'object' || !Array.isArray(payload.users)) {
    throw new Error('Unexpected household members response from server.');
  }
  return payload.users.filter(
    (member) =>
      member &&
      typeof member === 'object' &&
      !Array.isArray(member) &&
      nonEmpty(member.id) !== '' &&
      member.family_id === familyId
  );
}

/** Annotate own-family members with grant membership matched on both family_id and user_id. */
export function matchOwnFamilyMembers(members, grants, callerFamilyId) {
  const granted = new Set((grants ?? []).map((g) => grantKey(g.family_id, g.user_id)));
  return (members ?? []).map((member) => ({
    ...member,
    hasGrant: granted.has(grantKey(callerFamilyId, member.id))
  }));
}

function classifyConflict(msg) {
  if (/in use/i.test(msg)) {
    return {
      kind: 'busy',
      retryable: true,
      message: msg || 'This family is currently in use. Wait a moment and try again.'
    };
  }
  if (/no active family with an instance admin|last.*instance admin/i.test(msg)) {
    const detail = msg || 'change would leave no active family with an instance admin';
    return {
      kind: 'policy',
      retryable: false,
      message: `Policy refusal: ${detail}. Grant instance admin access in another active family before revoking this one.`
    };
  }
  return {
    kind: 'policy',
    retryable: false,
    message: msg ? `Policy refusal: ${msg}.` : 'Policy refusal: this change is not allowed.'
  };
}

/** Classify API and network failures without turning policy refusals into transient retries. */
export function classifyInstanceAdminError(err, action = 'update') {
  const fallback =
    action === 'revoke'
      ? 'Could not revoke instance admin access.'
      : action === 'grant'
        ? 'Could not grant instance admin access.'
        : 'Could not load instance admin grants.';
  const msg = messageOf(err, '');
  const status = typeof err?.status === 'number' ? err.status : 0;

  if (status === 409) return classifyConflict(msg);
  if (status === 503) {
    return {
      kind: 'busy',
      retryable: true,
      message: msg || 'This family is temporarily busy. Wait a moment and try again.'
    };
  }
  if (status === 403) {
    return {
      kind: 'forbidden',
      retryable: false,
      message: msg || 'Instance admin role management is not permitted.'
    };
  }
  if (status === 404) {
    return {
      kind: 'not_found',
      retryable: false,
      message: msg || 'The requested family, member, or grant was not found.'
    };
  }
  if (err?.name === 'NetworkError') {
    return { kind: 'network', retryable: false, message: msg || fallback };
  }
  return { kind: 'error', retryable: false, message: msg || fallback };
}

/** Load control-plane grants only when both gate flags are strictly true. */
export async function loadInstanceAdminGrants({ user, request }) {
  if (!canManageInstanceAdmins(user)) {
    return { ok: false, skipped: true, grants: [], error: null };
  }
  try {
    const raw = await request(INSTANCE_ADMINS_PATH);
    return { ok: true, skipped: false, grants: parseInstanceAdminGrants(raw), error: null };
  } catch (err) {
    return { ok: false, skipped: false, grants: [], error: classifyInstanceAdminError(err, 'load') };
  }
}

/** Convert a completed grants load into the list state displayed by settings. */
export function instanceAdminGrantsState(result) {
  return result.ok
    ? { grants: result.grants, error: '' }
    : { grants: null, error: result.error?.message ?? 'Could not load instance admin grants.' };
}

/** Load caller's own family members only for gated family-admin callers. */
export async function loadOwnFamilyMembers({ user, request }) {
  if (!canListOwnFamilyMembers(user)) {
    return { ok: false, skipped: true, members: [], error: null };
  }
  try {
    const raw = await request(OWN_FAMILY_USERS_PATH);
    return {
      ok: true,
      skipped: false,
      members: parseOwnFamilyMembers(raw, user.family_id),
      error: null
    };
  } catch (err) {
    return { ok: false, skipped: false, members: [], error: classifyInstanceAdminError(err, 'load') };
  }
}

/**
 * Grant (PUT) or revoke (DELETE) an instance-admin grant without a request body.
 * Calls onSelfRevoke only after a confirmed successful DELETE of the caller's own pair.
 */
export async function applyInstanceAdminChange({ user, request, familyId, userId, action, onSelfRevoke }) {
  if (action !== 'grant' && action !== 'revoke') {
    throw new Error('Action must be grant or revoke.');
  }
  if (!canManageInstanceAdmins(user)) {
    return {
      ok: false,
      selfRevoked: false,
      error: {
        kind: 'forbidden',
        retryable: false,
        message: 'Instance admin role management is disabled.'
      }
    };
  }
  const path = instanceAdminGrantPath(familyId, userId);
  const method = action === 'grant' ? 'PUT' : 'DELETE';
  try {
    await request(path, { method });
  } catch (err) {
    return { ok: false, selfRevoked: false, error: classifyInstanceAdminError(err, action) };
  }
  const selfRevoked = action === 'revoke' && isSelfGrant(user, familyId, userId);
  if (selfRevoked) {
    onSelfRevoke?.();
  }
  return { ok: true, selfRevoked, error: null };
}

/** Build the confirmer.ask spec for revoking an instance-admin grant. */
export function createRevokeGrantSpec({
  user,
  request,
  familyId,
  familyName,
  userId,
  accountLabel,
  onSelfRevoke,
  onSuccess
}) {
  const self = isSelfGrant(user, familyId, userId);
  const label = nonEmpty(accountLabel) || nonEmpty(userId);
  const family = nonEmpty(familyName) || nonEmpty(familyId);
  return {
    title: self ? 'Revoke your instance admin access?' : 'Revoke instance admin access?',
    message: self
      ? `You will lose access to Instance settings and family management for ${family} immediately. Another instance admin must re-grant it if you need it again.`
      : `Remove instance admin access from ${label} in ${family}? They will keep their household role in that family.`,
    confirmLabel: 'Revoke access',
    run: async () => {
      const result = await applyInstanceAdminChange({
        user,
        request,
        familyId,
        userId,
        action: 'revoke',
        onSelfRevoke
      });
      if (!result.ok) {
        throw new Error(result.error.message);
      }
      await onSuccess?.(result);
    }
  };
}
