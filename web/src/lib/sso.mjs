/**
 * SSO sign-in error codes returned by GET /api/v1/auth/sso/start and /callback as `?sso_error=<code>`.
 * Shared by the Svelte auth screen and node unit tests.
 */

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
