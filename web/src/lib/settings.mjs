/**
 * Formatting helpers for the Settings view. Pure functions so node unit tests can cover them.
 */

/** Medium-style local date for a unix-millisecond timestamp. */
export function formatDay(ms) {
  return new Date(ms).toLocaleDateString(undefined, { dateStyle: 'medium' });
}

/** API key usage line. The server omits last_used_at (omitempty) until the key is first used. */
export function apiKeyUsageLabel(lastUsedAt) {
  return lastUsedAt ? `Last used ${formatDay(lastUsedAt)}` : 'Never used';
}

/** API key creation line, e.g. 'Created Dec 20, 2026'. */
export function apiKeyCreatedLabel(createdAt) {
  return `Created ${formatDay(createdAt)}`;
}

/** Separate household maintenance from instance provider administration. */
export function settingsPermissions(user) {
  const household = user?.role === 'admin';
  const instance = user?.is_instance_admin === true;
  return { household, instance, providers: household && instance };
}

/** Trimmed family name for quiet Settings account context, or '' when absent or blank. */
export function familyNameLabel(familyName) {
  return typeof familyName === 'string' ? familyName.trim() : '';
}

/** Default family role for creating a household member. */
export const DEFAULT_HOUSEHOLD_ROLE = 'member';

/** Family roles offered in Settings → Household → Add a household member. */
export const HOUSEHOLD_ROLE_OPTIONS = Object.freeze([
  Object.freeze({ value: 'member', label: 'Member' }),
  Object.freeze({ value: 'admin', label: 'Family admin' })
]);

const ALLOWED_HOUSEHOLD_ROLES = new Set(HOUSEHOLD_ROLE_OPTIONS.map((option) => option.value));

/** Build the JSON payload for POST /api/v1/users, accepting only member or admin. */
export function buildCreateUserPayload({ email, displayName, password, role = DEFAULT_HOUSEHOLD_ROLE }) {
  if (typeof role !== 'string' || !ALLOWED_HOUSEHOLD_ROLES.has(role)) {
    throw new Error('Role must be member or admin.');
  }
  return { email, display_name: displayName, password, role };
}
