/**
 * Shared validation, payload builders, and submission helpers for password management.
 * Pure of the DOM so Node unit tests exercise the exact logic used by Settings UI.
 *
 * Backend rules (internal/auth/auth.go): 8–72 UTF-8 bytes, no trimming.
 */

export const MIN_PASSWORD_BYTES = 8;
export const MAX_PASSWORD_BYTES = 72;

const encoder = new TextEncoder();
const messageOf = (err, fallback) => (err instanceof Error && err.message ? err.message : fallback);

/** UTF-8 byte length of a password string without trimming. */
export function passwordByteLength(value) {
  return encoder.encode(value).length;
}

/**
 * Validate a new password and confirmation (8–72 UTF-8 bytes, exact match, no trimming).
 * Returns an actionable error string, or '' when valid.
 */
export function validateNewPassword(newPassword, confirmPassword) {
  const bytes = passwordByteLength(newPassword);
  if (bytes < MIN_PASSWORD_BYTES) {
    return 'Password must be at least 8 bytes (usually 8 characters).';
  }
  if (bytes > MAX_PASSWORD_BYTES) {
    return 'Password must be at most 72 bytes (multi-byte characters count more than once).';
  }
  if (newPassword !== confirmPassword) {
    return 'New password and confirmation do not match.';
  }
  return '';
}

/**
 * Validate self-service password change or local password setup.
 * Requires currentPassword only when hasPassword is true.
 */
export function validateSelfPassword({ hasPassword, currentPassword = '', newPassword = '', confirmPassword = '' }) {
  if (hasPassword && currentPassword.length === 0) {
    return 'Enter your current password.';
  }
  return validateNewPassword(newPassword, confirmPassword);
}

/**
 * Build the JSON payload for PUT /api/v1/auth/password.
 * Omits current_password when passwordless and never includes confirmation.
 */
export function buildChangePasswordPayload({ hasPassword, currentPassword = '', newPassword }) {
  if (hasPassword) {
    return { current_password: currentPassword, new_password: newPassword };
  }
  return { new_password: newPassword };
}

/** Build the JSON payload for PUT /api/v1/users/{id}/password. */
export function buildResetPasswordPayload(password) {
  return { password };
}

/** Only other household members may be targeted by admin password reset. */
export function canResetMemberPassword(member, currentUserId) {
  return Boolean(member?.id && currentUserId && member.id !== currentUserId);
}

/**
 * Validate and submit the signed-in user's password set/change request.
 * Leaves caller session untouched and reports whether hasPassword should flip to true.
 */
export async function submitSelfPassword({
  request,
  hasPassword,
  currentPassword = '',
  newPassword = '',
  confirmPassword = ''
}) {
  const validationError = validateSelfPassword({
    hasPassword,
    currentPassword,
    newPassword,
    confirmPassword
  });
  if (validationError) {
    return { ok: false, hasPassword, error: validationError };
  }
  try {
    await request('/api/v1/auth/password', {
      method: 'PUT',
      body: JSON.stringify(buildChangePasswordPayload({ hasPassword, currentPassword, newPassword }))
    });
  } catch (err) {
    return { ok: false, hasPassword, error: messageOf(err, 'Could not update password.') };
  }
  return {
    ok: true,
    hasPassword: true,
    message: hasPassword ? 'Password updated. Other browser sessions were signed out.' : 'Local password set.'
  };
}

/** Build the confirmation dialog specification for resetting another member's password. */
export function createResetPasswordSpec({ target, request, onSuccess }) {
  return {
    title: `Reset password for ${target.display_name}?`,
    message: `This replaces the local password for ${target.display_name} (${target.email}) and signs them out of all active browser sessions.`,
    confirmLabel: 'Reset password',
    password: true,
    run: async (password) => {
      const value = typeof password === 'string' ? password : '';
      const validationError = validateNewPassword(value, value);
      if (validationError) {
        throw new Error(validationError);
      }
      await request(`/api/v1/users/${encodeURIComponent(target.id)}/password`, {
        method: 'PUT',
        body: JSON.stringify(buildResetPasswordPayload(value))
      });
      onSuccess?.(target);
    }
  };
}
