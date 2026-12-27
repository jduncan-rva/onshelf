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
