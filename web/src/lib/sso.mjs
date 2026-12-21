/**
 * SSO sign-in error codes returned by GET /api/v1/auth/sso/start and /callback as `?sso_error=<code>`.
 * Plus pure/storage-backed guards for opt-in automatic SSO sign-in initiation.
 * Shared by the Svelte app and node unit tests.
 */

export const SSO_START_PATH = '/api/v1/auth/sso/start';
export const SSO_ATTEMPT_KEY = 'onshelf_sso_auto_attempted';
export const SSO_LOGOUT_SUPPRESS_KEY = 'onshelf_sso_logout_suppress';

export function ssoErrorMessage(code, label = 'SSO') {
  const provider = label || 'SSO';
  switch (code) {
    case 'cancelled':
      return 'Sign-in was cancelled. Try again or use your password.';
    case 'expired':
      return 'That sign-in attempt expired. Start again.';
    case 'provider':
      return `Couldn't reach ${provider}. Try again, or ask your admin to check the SSO settings.`;
    case 'rejected':
      return `${provider} didn't share a verified email and name. Ask your admin to check the SSO settings, or use your password.`;
    case 'not_permitted':
      return "This account isn't linked to OnShelf yet. Ask an admin to link it or enable sign-up, or use your password.";
    case 'setup_required':
      return 'Create the household admin account first, then you can sign in with SSO.';
    case 'disabled':
      return `${provider} sign-in isn't turned on here. Use your password.`;
    case 'busy':
      return 'Too many sign-in attempts are in progress. Wait a moment and try again.';
    case 'failed':
    default:
      return 'Something went wrong with sign-in. Try again or use your password.';
  }
}

export function ssoErrorFromSearch(search) {
  return new URLSearchParams(search).get('sso_error') ?? '';
}

function readFlag(storage, key) {
  if (!storage) return true;
  try {
    return storage.getItem(key) !== null;
  } catch {
    return true;
  }
}

function writeFlag(storage, key) {
  if (!storage) return false;
  try {
    storage.setItem(key, '1');
    return true;
  } catch {
    return false;
  }
}

function removeFlag(storage, key) {
  if (!storage) return;
  try {
    storage.removeItem(key);
  } catch {
    // ignore unavailable storage when clearing guards
  }
}

/** Records that this tab attempted SSO (or arrived with ?sso_error=). False if storage write fails. */
export function markSSOAttempt(sessionStorage) {
  return writeFlag(sessionStorage, SSO_ATTEMPT_KEY);
}

/** Persists cross-tab/reload suppression after an explicit sign-out. False if storage write fails. */
export function markSSOLogout(localStorage) {
  return writeFlag(localStorage, SSO_LOGOUT_SUPPRESS_KEY);
}

/** Clears both auto-redirect guards after confirmed online authentication. */
export function clearSSOGuards(sessionStorage, localStorage) {
  removeFlag(sessionStorage, SSO_ATTEMPT_KEY);
  removeFlag(localStorage, SSO_LOGOUT_SUPPRESS_KEY);
}

/** True only when an unauthenticated online visit may auto-navigate to SSO. */
export function shouldAutoRedirectSSO({ status, ssoError = '', online = true, sessionStorage, localStorage }) {
  if (!status || online === false || ssoError) return false;
  if (!status.sso_enabled || !status.sso_auto_redirect) return false;
  if (status.needs_setup || status.authenticated) return false;
  if (readFlag(sessionStorage, SSO_ATTEMPT_KEY)) return false;
  if (readFlag(localStorage, SSO_LOGOUT_SUPPRESS_KEY)) return false;
  return true;
}

/**
 * Checks eligibility, records the per-tab attempt guard BEFORE navigating
 * (failing safe if storage write throws), and invokes `navigate(SSO_START_PATH)`.
 * Returns true if navigation was initiated.
 */
export function tryStartAutoSSO({ status, ssoError = '', online = true, sessionStorage, localStorage, navigate }) {
  if (!shouldAutoRedirectSSO({ status, ssoError, online, sessionStorage, localStorage })) return false;
  if (!markSSOAttempt(sessionStorage)) return false;
  navigate(SSO_START_PATH);
  return true;
}
