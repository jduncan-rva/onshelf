import test from 'node:test';
import assert from 'node:assert/strict';
import {
  LOGOUT_PENDING_KEY,
  SNAPSHOT_KEY,
  bootstrap,
  createSnapshotStore,
  signOut
} from './offline.mjs';
import {
  SSO_ATTEMPT_KEY,
  SSO_LOGOUT_SUPPRESS_KEY,
  SSO_START_PATH,
  clearSSOGuards,
  markSSOAttempt,
  markSSOLogout,
  shouldAutoRedirectSSO,
  ssoErrorFromSearch,
  ssoErrorMessage,
  tryStartAutoSSO
} from './sso.mjs';

function memoryStorage(hooks = {}) {
  const m = new Map();
  return {
    getItem(k) {
      if (hooks.getItem) return hooks.getItem(k, m);
      return m.has(k) ? m.get(k) : null;
    },
    setItem(k, v) {
      if (hooks.setItem) return hooks.setItem(k, v, m);
      m.set(k, String(v));
    },
    removeItem(k) {
      if (hooks.removeItem) return hooks.removeItem(k, m);
      m.delete(k);
    }
  };
}

const eligibleStatus = (over = {}) => ({
  needs_setup: false,
  authenticated: false,
  user: null,
  sso_enabled: true,
  sso_auto_redirect: true,
  sso_label: 'Authentik',
  ...over
});

const networkErr = () => Object.assign(new Error('offline'), { name: 'NetworkError' });

function validSnapshot() {
  const now = Date.now();
  return {
    family_id: 'standalone',
    user_id: 'u1',
    session_expires_at: now + 60_000,
    synced_at: now,
    works: []
  };
}

const CONTRACT_CODES = [
  'cancelled',
  'expired',
  'provider',
  'rejected',
  'not_permitted',
  'setup_required',
  'disabled',
  'failed'
];

test('ssoErrorMessage gives a distinct plain sentence for every contract code', () => {
  const messages = CONTRACT_CODES.map((code) => ssoErrorMessage(code, 'Authentik'));
  for (const message of messages) {
    assert.ok(message.length > 0);
    assert.doesNotMatch(message, /_/, 'messages must not leak raw codes');
  }
  assert.equal(new Set(messages).size, CONTRACT_CODES.length);
});

test('ssoErrorMessage matches the intended wording for key codes', () => {
  assert.equal(ssoErrorMessage('cancelled'), 'Sign-in was cancelled. Try again or use your password.');
  assert.equal(ssoErrorMessage('expired'), 'That sign-in attempt expired. Start again.');
  assert.match(ssoErrorMessage('not_permitted'), /isn't linked to OnShelf yet/);
});

test('ssoErrorMessage mentions the provider label where useful', () => {
  assert.match(ssoErrorMessage('provider', 'PocketID'), /Couldn't reach PocketID\./);
  assert.match(ssoErrorMessage('rejected', 'Authentik'), /^Authentik didn't share/);
  assert.match(ssoErrorMessage('disabled', 'Authentik'), /^Authentik sign-in/);
});

test('ssoErrorMessage falls back to a generic sentence for unknown codes', () => {
  const fallback = ssoErrorMessage('failed');
  assert.equal(ssoErrorMessage('something_new'), fallback);
  assert.equal(ssoErrorMessage(''), fallback);
  assert.equal(ssoErrorMessage(undefined), fallback);
  assert.doesNotMatch(fallback, /something_new/);
});

test('ssoErrorMessage defaults the label to SSO', () => {
  assert.match(ssoErrorMessage('provider'), /Couldn't reach SSO\./);
  assert.match(ssoErrorMessage('provider', ''), /Couldn't reach SSO\./);
});

test('ssoErrorFromSearch reads sso_error from a location search string', () => {
  assert.equal(ssoErrorFromSearch('?sso_error=provider'), 'provider');
  assert.equal(ssoErrorFromSearch('?foo=1&sso_error=not_permitted'), 'not_permitted');
  assert.equal(ssoErrorFromSearch('sso_error=expired'), 'expired');
});

test('ssoErrorFromSearch returns an empty string when no error is present', () => {
  assert.equal(ssoErrorFromSearch(''), '');
  assert.equal(ssoErrorFromSearch('?other=1'), '');
});

test('shouldAutoRedirectSSO allows only eligible unauthenticated online visits', () => {
  const sessionStorage = memoryStorage();
  const localStorage = memoryStorage();
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus(), online: true, sessionStorage, localStorage }),
    true
  );

  // Disabled / default / missing flag / null status
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus({ sso_auto_redirect: false }), sessionStorage, localStorage }),
    false
  );
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus({ sso_auto_redirect: undefined }), sessionStorage, localStorage }),
    false
  );
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus({ sso_enabled: false }), sessionStorage, localStorage }),
    false
  );
  assert.equal(shouldAutoRedirectSSO({ status: null, sessionStorage, localStorage }), false);

  // Setup incomplete, already authenticated, offline, or SSO error present
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus({ needs_setup: true }), sessionStorage, localStorage }),
    false
  );
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus({ authenticated: true }), sessionStorage, localStorage }),
    false
  );
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus(), online: false, sessionStorage, localStorage }),
    false
  );
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus(), ssoError: 'cancelled', sessionStorage, localStorage }),
    false
  );
});

test('shouldAutoRedirectSSO fails safe when storage is missing, throws, or holds a guard', () => {
  const sessionWithAttempt = memoryStorage();
  markSSOAttempt(sessionWithAttempt);
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus(), sessionStorage: sessionWithAttempt, localStorage: memoryStorage() }),
    false
  );

  const localWithLogout = memoryStorage();
  markSSOLogout(localWithLogout);
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus(), sessionStorage: memoryStorage(), localStorage: localWithLogout }),
    false
  );

  const throwing = memoryStorage({
    getItem() {
      throw new Error('SecurityError');
    }
  });
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus(), sessionStorage: throwing, localStorage: memoryStorage() }),
    false
  );
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus(), sessionStorage: memoryStorage(), localStorage: throwing }),
    false
  );
  assert.equal(
    shouldAutoRedirectSSO({ status: eligibleStatus(), sessionStorage: null, localStorage: memoryStorage() }),
    false
  );
});

test('tryStartAutoSSO writes attempt guard before navigating and blocks repeat visits in same tab', () => {
  const events = [];
  const sessionStorage = memoryStorage({
    setItem(k, v, m) {
      events.push(['set', k]);
      m.set(k, String(v));
    }
  });
  const localStorage = memoryStorage();
  const navigate = (url) => events.push(['navigate', url]);

  const first = tryStartAutoSSO({ status: eligibleStatus(), sessionStorage, localStorage, navigate });
  assert.equal(first, true);
  assert.deepEqual(events, [
    ['set', SSO_ATTEMPT_KEY],
    ['navigate', SSO_START_PATH]
  ]);

  // Repeat load (cookie loss or Back navigation) must not loop.
  const second = tryStartAutoSSO({ status: eligibleStatus(), sessionStorage, localStorage, navigate });
  assert.equal(second, false);
  assert.equal(events.length, 2);
});

test('tryStartAutoSSO fails safe without navigating if sessionStorage write throws', () => {
  const sessionStorage = memoryStorage({
    setItem() {
      throw new Error('QuotaExceededError');
    }
  });
  let navigated = false;
  const started = tryStartAutoSSO({
    status: eligibleStatus(),
    sessionStorage,
    localStorage: memoryStorage(),
    navigate: () => {
      navigated = true;
    }
  });
  assert.equal(started, false);
  assert.equal(navigated, false);
});

test('sso_error prevents redirect and suppresses subsequent refresh after URL cleanup', () => {
  const sessionStorage = memoryStorage();
  const localStorage = memoryStorage();
  const code = ssoErrorFromSearch('?sso_error=provider');
  assert.equal(code, 'provider');
  assert.equal(markSSOAttempt(sessionStorage), true);

  let navigated = false;
  const navigate = () => {
    navigated = true;
  };
  assert.equal(
    tryStartAutoSSO({ status: eligibleStatus(), ssoError: code, sessionStorage, localStorage, navigate }),
    false
  );
  // After history.replaceState removes ?sso_error=, ssoError is empty again.
  assert.equal(
    tryStartAutoSSO({ status: eligibleStatus(), ssoError: '', sessionStorage, localStorage, navigate }),
    false
  );
  assert.equal(navigated, false);
});

test('guard helpers handle unavailable storage and clearSSOGuards removes both keys', () => {
  const sessionStorage = memoryStorage();
  const localStorage = memoryStorage();
  assert.equal(markSSOAttempt(sessionStorage), true);
  assert.equal(markSSOLogout(localStorage), true);
  assert.equal(sessionStorage.getItem(SSO_ATTEMPT_KEY), '1');
  assert.equal(localStorage.getItem(SSO_LOGOUT_SUPPRESS_KEY), '1');

  clearSSOGuards(sessionStorage, localStorage);
  assert.equal(sessionStorage.getItem(SSO_ATTEMPT_KEY), null);
  assert.equal(localStorage.getItem(SSO_LOGOUT_SUPPRESS_KEY), null);

  const throwing = memoryStorage({
    setItem() {
      throw new Error('blocked');
    },
    removeItem() {
      throw new Error('blocked');
    }
  });
  assert.equal(markSSOAttempt(throwing), false);
  assert.equal(markSSOLogout(throwing), false);
  assert.equal(markSSOAttempt(null), false);
  assert.equal(markSSOLogout(null), false);
  assert.doesNotThrow(() => clearSSOGuards(throwing, null));
});

test('bootstrap offline and unavailable modes never auto-redirect and preserve cached snapshot', async () => {
  const sessionStorage = memoryStorage();
  const localStorage = memoryStorage();
  const snap = validSnapshot();
  localStorage.setItem(SNAPSHOT_KEY, JSON.stringify(snap));
  const store = createSnapshotStore({ storage: localStorage });
  let navigated = false;

  const offlineResult = await bootstrap({
    store,
    storage: localStorage,
    postLogout: async () => {},
    fetchStatus: async () => {
      throw networkErr();
    }
  });
  assert.equal(offlineResult.mode, 'offline');
  assert.equal(offlineResult.snapshot.user_id, 'u1');
  assert.equal(
    tryStartAutoSSO({
      status: offlineResult.status ?? null,
      sessionStorage,
      localStorage,
      navigate: () => {
        navigated = true;
      }
    }),
    false
  );

  // Without cached snapshot -> unavailable, also never redirects.
  const emptyLocal = memoryStorage();
  const emptyStore = createSnapshotStore({ storage: emptyLocal });
  const unavailableResult = await bootstrap({
    store: emptyStore,
    storage: emptyLocal,
    postLogout: async () => {},
    fetchStatus: async () => {
      throw networkErr();
    }
  });
  assert.equal(unavailableResult.mode, 'unavailable');
  assert.equal(
    tryStartAutoSSO({
      status: unavailableResult.status ?? null,
      sessionStorage,
      localStorage: emptyLocal,
      navigate: () => {
        navigated = true;
      }
    }),
    false
  );
  assert.equal(navigated, false);
});

test('explicit offline sign-out sets suppression before offline storage mutation and persists across tabs until online login', async () => {
  const ops = [];
  const localStorage = memoryStorage({
    setItem(k, v, m) {
      ops.push(['set', k]);
      m.set(k, String(v));
    },
    removeItem(k, m) {
      ops.push(['remove', k]);
      m.delete(k);
    }
  });
  localStorage.setItem(SNAPSHOT_KEY, JSON.stringify(validSnapshot()));
  ops.length = 0;

  const store = createSnapshotStore({ storage: localStorage });
  assert.equal(markSSOLogout(localStorage), true);
  const logoutResult = await signOut({
    store,
    storage: localStorage,
    postLogout: async () => {
      throw networkErr();
    }
  });
  assert.equal(logoutResult.pending, true);
  assert.deepEqual(ops, [
    ['set', SSO_LOGOUT_SUPPRESS_KEY],
    ['set', LOGOUT_PENDING_KEY],
    ['remove', SNAPSHOT_KEY]
  ]);

  // Reload while still offline: bootstrap returns pending signed_out with null status.
  const pendingBoot = await bootstrap({
    store,
    storage: localStorage,
    postLogout: async () => {
      throw networkErr();
    },
    fetchStatus: async () => eligibleStatus()
  });
  assert.equal(pendingBoot.mode, 'signed_out');
  assert.equal(pendingBoot.pending, true);
  let navigated = 0;
  assert.equal(
    tryStartAutoSSO({
      status: pendingBoot.status,
      sessionStorage: memoryStorage(),
      localStorage,
      navigate: () => {
        navigated += 1;
      }
    }),
    false
  );

  // Later back online in a fresh tab (new sessionStorage): logout settles, server returns eligible status, still suppressed.
  const settledBoot = await bootstrap({
    store,
    storage: localStorage,
    postLogout: async () => {},
    fetchStatus: async () => eligibleStatus()
  });
  assert.equal(settledBoot.mode, 'signed_out');
  assert.equal(
    tryStartAutoSSO({
      status: settledBoot.status,
      sessionStorage: memoryStorage(),
      localStorage,
      navigate: () => {
        navigated += 1;
      }
    }),
    false
  );
  assert.equal(navigated, 0);

  // Once the user signs in online, clearing guards allows future fresh tabs to auto-redirect again.
  const onlineSession = memoryStorage();
  markSSOAttempt(onlineSession);
  const onlineBoot = await bootstrap({
    store,
    storage: localStorage,
    postLogout: async () => {},
    fetchStatus: async () => ({ ...eligibleStatus(), authenticated: true, user: { id: 'u1', family_id: 'standalone' } })
  });
  assert.equal(onlineBoot.mode, 'online');
  clearSSOGuards(onlineSession, localStorage);
  assert.equal(onlineSession.getItem(SSO_ATTEMPT_KEY), null);
  assert.equal(localStorage.getItem(SSO_LOGOUT_SUPPRESS_KEY), null);

  assert.equal(
    tryStartAutoSSO({
      status: eligibleStatus(),
      sessionStorage: memoryStorage(),
      localStorage,
      navigate: () => {
        navigated += 1;
      }
    }),
    true
  );
  assert.equal(navigated, 1);
});
