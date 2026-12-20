/**
 * Pure helpers for the Audiobookshelf settings section. Kept free of Svelte and DOM so node unit tests can cover them.
 */

export function connectorEnabled(status) {
  return (status?.allowed_server_urls?.length ?? 0) > 0;
}

export function defaultServerURL(status) {
  if (status?.linked && status.server_url) return status.server_url;
  return status?.allowed_server_urls?.[0] ?? '';
}

export function statusLine(status) {
  return status?.linked ? `Connected to ${status.server_url}` : 'Not connected';
}

export function lastSyncLabel(lastSyncAt) {
  if (!lastSyncAt) return 'Never synced';
  const when = new Date(lastSyncAt);
  return Number.isNaN(when.getTime()) ? lastSyncAt : when.toLocaleString();
}

export function tokenPlaceholder(linked) {
  return linked ? 'Enter a new token to replace' : 'Paste your Audiobookshelf API token';
}

export function buildSavePayload(serverURL, token) {
  return {
    server_url: String(serverURL ?? '').trim(),
    token: String(token ?? '').trim()
  };
}

export function canSaveCredentials(serverURL, token, busy) {
  const payload = buildSavePayload(serverURL, token);
  return !busy && payload.server_url !== '' && payload.token !== '';
}

export function canRunAction(status, busy) {
  return !busy && Boolean(status?.linked);
}
