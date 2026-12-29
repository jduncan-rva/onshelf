export class APIError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

/** The request never got an answer from OnShelf (offline, blocked or timed out). */
export class NetworkError extends Error {
  constructor(message: string, cause: unknown) {
    super(message, { cause });
    this.name = 'NetworkError';
  }
}

// Credential submissions answer 401 for a bad password, not for an ended session.
const CREDENTIAL_PATHS = new Set(['/api/v1/auth/login', '/api/v1/auth/setup']);
let unauthorizedHandler: (() => void) | null = null;

/** Called whenever a protected API request is rejected with 401. */
export function onUnauthorized(handler: (() => void) | null) {
  unauthorizedHandler = handler;
}

function networkError(init: RequestInit, err: unknown): NetworkError {
  const write = (init.method ?? 'GET').toUpperCase() !== 'GET';
  const timedOut = err instanceof Error && err.name === 'TimeoutError';
  const reason = timedOut ? 'OnShelf did not respond in time' : "Couldn't reach OnShelf";
  // A write without a complete response may have reached the server, so never claim it failed.
  return new NetworkError(
    write
      ? `${reason}, so the change may or may not have been saved. Refresh to check before you try again.`
      : `${reason}. Check your connection and try again.`,
    err
  );
}

async function responseText(res: Response, init: RequestInit): Promise<string> {
  try {
    return await res.text();
  } catch (err) {
    if (res.status !== 401) throw networkError(init, err);
    return '';
  }
}

export async function api<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body && !(init.body instanceof FormData) && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  let res: Response;
  try {
    res = await fetch(path, {
      ...init,
      headers,
      credentials: 'same-origin'
    });
  } catch (err) {
    throw networkError(init, err);
  }
  if (res.status === 204) {
    return undefined as T;
  }
  const text = await responseText(res, init);
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = { error: text };
    }
  }
  if (!res.ok) {
    if (res.status === 401 && !CREDENTIAL_PATHS.has(path)) {
      unauthorizedHandler?.();
    }
    const msg =
      data && typeof data === 'object' && 'error' in data && typeof (data as { error: unknown }).error === 'string'
        ? (data as { error: string }).error
        : `Request failed (${res.status})`;
    throw new APIError(res.status, msg);
  }
  return data as T;
}
