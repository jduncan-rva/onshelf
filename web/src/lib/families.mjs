/** Pure helpers for the Instance Settings family lifecycle panel. */
import { formatOpenWarningsTimestamp } from './openwarnings.mjs';

export const FAMILY_ROLES = [
  { value: 'family_admin', label: 'Family admin' },
  { value: 'instance_admin', label: 'Instance admin' }
];

/** GET /families answers a bare array; anything else is a contract failure, never an empty list. */
export function normalizeFamilies(data) {
  if (!Array.isArray(data)) throw new Error('Unexpected response while loading families');
  return data;
}

export function isDeleting(family) {
  return family?.status === 'deleting';
}

export function statusLabel(family) {
  if (isDeleting(family)) return 'Deleting — cleanup incomplete';
  return family?.status === 'suspended' ? 'Suspended' : 'Active';
}

/** Status a toggle would request; deleting families cannot be toggled. */
export function nextStatus(family) {
  if (isDeleting(family)) return null;
  return family.status === 'suspended' ? 'active' : 'suspended';
}

export function formatFamilyDate(ms, opts) {
  return formatOpenWarningsTimestamp(ms, opts);
}

/** The grant is sent only when explicitly chosen and the server flag is strictly true. */
export function buildCreatePayload(form, allowInstanceAdminRoles) {
  const payload = {
    name: form.name.trim(),
    display_name: form.display_name.trim(),
    email: form.email.trim(),
    password: form.password
  };
  if (allowInstanceAdminRoles === true && form.role === 'instance_admin') payload.instance_admin = true;
  return payload;
}

export function createFormError(form) {
  if (!form.name.trim()) return 'Enter a family name.';
  if (!form.display_name.trim()) return 'Enter the admin’s display name.';
  if (!form.email.trim()) return 'Enter the admin’s email.';
  if (!form.password) return 'Enter a password for the admin.';
  return '';
}

/** Only the server's transient lease conflict is worth a quick retry; other 409s are policy. */
export function isTemporaryConflict(err) {
  return err?.status === 409 && /\bin use\b/i.test(err.message ?? '');
}

/** Message for a failed mutation; keeps the server's context and adds retry advice only when it applies. */
export function conflictMessage(err, fallback) {
  const base = err instanceof Error && err.message ? err.message : fallback;
  if (isTemporaryConflict(err)) return `${base}. Nothing was changed; try again in a few seconds.`;
  if (err?.status === 409) return `${base}. Retrying will not help until that changes.`;
  return base;
}

/** Session must be refreshed when the caller's own family was renamed, suspended or deleted. */
export function affectsCaller(user, family) {
  return !!user && !!family && user.family_id === family.id;
}
