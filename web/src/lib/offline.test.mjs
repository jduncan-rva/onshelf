import test from 'node:test';
import assert from 'node:assert/strict';
import { MessageChannel } from 'node:worker_threads';
import { SHORT_LINK_NOTICE } from './kindle.mjs';
import {
  LEGACY_SNAPSHOT_KEY,
  LOGOUT_PENDING_KEY,
  SNAPSHOT_KEY,
  bootstrap,
  createSnapshotStore,
  isConnectivityFailure,
  isbn10Check,
  isbn13Check,
  isbnForms,
  offlineStorageChanged,
  refreshSnapshot,
  registerShellWorker,
  searchSnapshot,
  signOut,
  stripISBNSeparators,
  validSnapshot
} from './offline.mjs';

function memoryStorage() {
  const m = new Map();
  return {
    getItem: (k) => (m.has(k) ? m.get(k) : null),
    setItem: (k, v) => m.set(k, String(v)),
    removeItem: (k) => m.delete(k),
    keys: () => [...m.keys()]
  };
}

const NOW = 1_700_000_000_000;
const USER = { family_id: 'standalone', id: 'u1' };

function work(over) {
  return {
    id: 'w1',
    title: 'Dune',
    authors: [{ id: 'a1', name: 'Frank Herbert' }],
    series: [],
    owned_copies: 1,
    user_status: 'read',
    isbn10s: [],
    isbn13s: [],
    verdict: 'owned_read',
    headline: 'You own this and have read it',
    ...over
  };
}

function snapshot(over = {}) {
  return { family_id: USER.family_id, user_id: USER.id, session_expires_at: NOW + 60_000, synced_at: NOW - 1000, works: [], ...over };
}

const offlineErr = Object.assign(new Error('offline'), { name: 'NetworkError' });
const httpErr = (status) => Object.assign(new Error(`HTTP ${status}`), { status });

test('isbnForms normalizes hyphens, spaces, lowercase x and both ISBN variants', () => {
  assert.deepEqual(isbnForms('0-441-17271-7'), ['0441172717', '9780441172719']);
  assert.deepEqual(isbnForms(' 978 0441172719 '), ['9780441172719', '0441172717']);
  assert.deepEqual(isbnForms('080442957x'), ['080442957X', '9780804429573']);
  assert.deepEqual(isbnForms('979-10-90636-07-1'), ['9791090636071'], '979 prefix has no ISBN-10');
  assert.deepEqual(isbnForms('9780441172710'), ['9780441172710'], 'bad checksum: exact raw only');
  assert.equal(isbnForms('Dune'), null);
  assert.equal(isbnForms('12345'), null);
});

test('exported ISBN separator and check-digit helpers match canonical values', () => {
  assert.equal(stripISBNSeparators(' 0\u2013804\u2011429\u00a057x '), '080442957X');
  assert.equal(isbn10Check('080442957'), 'X');
  assert.equal(isbn10Check('044117271'), '7');
  assert.equal(isbn13Check('978080442957'), '3');
  assert.equal(isbn13Check('979109063607'), '1');
});

test('searchSnapshot matches any edition across ISBN variants, at work level', () => {
  const snap = snapshot({
    works: [
      work({ id: 'w1', isbn13s: ['9780441172719', '9780340960196'], isbn10s: [] }),
      work({ id: 'w2', title: 'Emma', authors: [{ id: 'a2', name: 'Jane Austen' }], isbn10s: ['0141439580'], isbn13s: [] })
    ]
  });
  // Non-primary edition, ISBN-10 form of a stored ISBN-13.
  assert.deepEqual(searchSnapshot(snap, '0-340-96019-1').matches.map((w) => w.id), ['w1']);
  // ISBN-13 form when only the ISBN-10 is stored.
  assert.deepEqual(searchSnapshot(snap, '978-0141439587').matches.map((w) => w.id), ['w2']);
  const miss = searchSnapshot(snap, '9780000000002');
  assert.equal(miss.kind, 'isbn');
  assert.deepEqual(miss.matches, []);
});

test('searchSnapshot title/author search is case-insensitive, deterministic and keeps ambiguity', () => {
  const snap = snapshot({
    works: [
      work({ id: 'w3', title: 'Dune Messiah', owned_copies: 0, user_status: 'tbr', verdict: 'not_owned_tbr' }),
      work({ id: 'w1', title: 'Dune' }),
      work({ id: 'w2', title: 'Children of Dune' }),
      work({ id: 'w9', title: 'Les Misérables', authors: [{ id: 'a9', name: 'Victor Hugo' }] })
    ]
  });
  const r = searchSnapshot(snap, '  DUNE ');
  assert.equal(r.kind, 'text');
  assert.deepEqual(r.matches.map((w) => w.id), ['w1', 'w3', 'w2']);
  const tbr = searchSnapshot(snap, 'messiah herbert').matches;
  assert.deepEqual(tbr.map((w) => [w.id, w.owned_copies, w.user_status]), [['w3', 0, 'tbr']]);
  assert.deepEqual(searchSnapshot(snap, 'miserables hugo').matches.map((w) => w.id), ['w9']);
  assert.deepEqual(searchSnapshot(snap, 'une').matches, [], 'word-prefix match only');
  assert.deepEqual(searchSnapshot(snap, 'Neuromancer').matches, []);
});

test('snapshot store purges expired, corrupt and other-account snapshots', () => {
  let now = NOW;
  const storage = memoryStorage();
  const store = createSnapshotStore({ storage, now: () => now });
  assert.equal(store.current(), null);

  assert.equal(store.commit(store.begin(), snapshot(), USER), true);
  assert.equal(createSnapshotStore({ storage, now: () => now }).current().user_id, USER.id);

  store.adoptUser({ ...USER, id: 'u2' });
  assert.equal(store.current(), null, 'account switch clears');
  assert.equal(storage.getItem(SNAPSHOT_KEY), null);

  store.adoptUser(USER);
  store.commit(store.begin(), snapshot(), USER);
  now = NOW + 60_000;
  assert.equal(store.current(), null, 'expiry clears memory');
  assert.equal(storage.getItem(SNAPSHOT_KEY), null, 'expiry clears storage');

  storage.setItem(SNAPSHOT_KEY, '{nope');
  assert.equal(createSnapshotStore({ storage, now: () => NOW }).current(), null);
  assert.equal(storage.getItem(SNAPSHOT_KEY), null);
});

test('refreshSnapshot replaces only on a complete matching-user response', async () => {
  const storage = memoryStorage();
  const store = createSnapshotStore({ storage, now: () => NOW });
  const first = snapshot({ works: [work()] });
  assert.equal(await refreshSnapshot(store, async () => first, USER), 'saved');

  await assert.rejects(refreshSnapshot(store, async () => snapshot({ user_id: 'u2' }), USER));
  await assert.rejects(refreshSnapshot(store, async () => snapshot({ family_id: 'another-family' }), USER));
  await assert.rejects(refreshSnapshot(store, async () => ({ ...first, works: [{ id: 'x' }] }), USER), /incomplete/);
  await assert.rejects(refreshSnapshot(store, async () => snapshot({ session_expires_at: NOW }), USER), /incomplete/);
  await assert.rejects(refreshSnapshot(store, async () => { throw offlineErr; }, USER), /offline/);
  assert.equal(store.current(), first, 'failed refreshes keep the previous snapshot');
  assert.equal(JSON.parse(storage.getItem(SNAPSHOT_KEY)).works.length, 1);

  assert.equal(await refreshSnapshot(store, async () => { throw httpErr(401); }, USER), 'unauthorized');
  assert.equal(store.current(), null);
});

test('a refresh that resolves after invalidation cannot repopulate', async () => {
  const storage = memoryStorage();
  const store = createSnapshotStore({ storage, now: () => NOW });
  let resolve;
  const pending = refreshSnapshot(store, () => new Promise((r) => { resolve = r; }), USER);
  store.clear();
  resolve(snapshot());
  assert.equal(await pending, 'superseded');
  assert.equal(storage.getItem(SNAPSHOT_KEY), null);

  const again = refreshSnapshot(store, () => new Promise((r) => { resolve = r; }), USER);
  storage.setItem(LOGOUT_PENDING_KEY, '1');
  resolve(snapshot());
  assert.equal(await again, 'superseded', 'pending logout blocks writes');
  assert.equal(storage.getItem(SNAPSHOT_KEY), null);
});

test('offline sign-out clears immediately and keeps a pending marker until the server is reached', async () => {
  const storage = memoryStorage();
  const store = createSnapshotStore({ storage, now: () => NOW });
  store.commit(store.begin(), snapshot(), USER);

  const out = await signOut({ store, storage, postLogout: async () => { throw offlineErr; } });
  assert.deepEqual(out, { pending: true });
  assert.equal(store.current(), null);
  assert.equal(storage.getItem(SNAPSHOT_KEY), null);
  assert.notEqual(storage.getItem(LOGOUT_PENDING_KEY), null);

  // Bootstrap retries the logout first and refuses to restore auth while it still fails.
  let statusCalls = 0;
  const fetchStatus = async () => {
    statusCalls += 1;
    return { authenticated: true, user: USER };
  };
  const blocked = await bootstrap({ store, storage, fetchStatus, postLogout: async () => { throw offlineErr; } });
  assert.deepEqual(blocked, { mode: 'signed_out', status: null, pending: true });
  assert.equal(statusCalls, 0);

  const posted = [];
  const done = await bootstrap({ store, storage, fetchStatus: async () => ({ authenticated: false, user: null }), postLogout: async () => posted.push(1) });
  assert.equal(done.mode, 'signed_out');
  assert.equal(posted.length, 1);
  assert.equal(storage.getItem(LOGOUT_PENDING_KEY), null);
});

test('online sign-out removes the marker after a server answer', async () => {
  const storage = memoryStorage();
  const store = createSnapshotStore({ storage, now: () => NOW });
  assert.deepEqual(await signOut({ store, storage, postLogout: async () => {} }), { pending: false });
  assert.equal(storage.getItem(LOGOUT_PENDING_KEY), null);
});

test('bootstrap restores the snapshot only when the server is unreachable', async () => {
  const storage = memoryStorage();
  const store = createSnapshotStore({ storage, now: () => NOW });
  const postLogout = async () => assert.fail('no logout pending');
  store.commit(store.begin(), snapshot(), USER);

  for (const err of [offlineErr, Object.assign(new Error('t'), { name: 'TimeoutError' }), new TypeError('Failed to fetch'), httpErr(503)]) {
    const r = await bootstrap({ store, storage, postLogout, fetchStatus: async () => { throw err; } });
    assert.equal(r.mode, 'offline', err.message);
    assert.equal(r.snapshot.user_id, USER.id);
  }
  await assert.rejects(bootstrap({ store, storage, postLogout, fetchStatus: async () => { throw httpErr(400); } }), /400/);

  const online = await bootstrap({ store, storage, postLogout, fetchStatus: async () => ({ authenticated: true, user: USER }) });
  assert.equal(online.mode, 'online');
  assert.notEqual(store.current(), null, 'same user keeps snapshot');

  const switched = await bootstrap({ store, storage, postLogout, fetchStatus: async () => ({ authenticated: true, user: { ...USER, id: 'u2' } }) });
  assert.equal(switched.mode, 'online');
  assert.equal(store.current(), null, 'account switch clears');

  store.adoptUser(USER);
  store.commit(store.begin(), snapshot(), USER);
  const rejected = await bootstrap({ store, storage, postLogout, fetchStatus: async () => ({ authenticated: false, user: null }) });
  assert.equal(rejected.mode, 'signed_out');
  assert.equal(store.current(), null, 'authoritative unauthenticated status clears');

  const none = await bootstrap({ store, storage, postLogout, fetchStatus: async () => { throw offlineErr; } });
  assert.equal(none.mode, 'unavailable');
});

test('cross-tab storage changes are detected and forget() rereads storage', () => {
  const storage = memoryStorage();
  const store = createSnapshotStore({ storage, now: () => NOW });
  store.commit(store.begin(), snapshot(), USER);
  assert.equal(offlineStorageChanged({ key: SNAPSHOT_KEY }), true);
  assert.equal(offlineStorageChanged({ key: LOGOUT_PENDING_KEY }), true);
  assert.equal(offlineStorageChanged({ key: null }), true);
  assert.equal(offlineStorageChanged({ key: 'onshelf_theme' }), false);
  storage.removeItem(SNAPSHOT_KEY); // another tab signed out
  const token = store.begin();
  store.forget();
  assert.equal(store.current(), null);
  assert.equal(store.commit(token, snapshot(), USER), false, 'in-flight refresh is superseded');
});

test('cross-tab replacements are hidden until auth confirms their pair', async () => {
  for (const foreign of [snapshot({ family_id: 'another-family' }), snapshot({ user_id: 'u2' })]) {
    const storage = memoryStorage();
    const store = createSnapshotStore({ storage, now: () => NOW });
    const postLogout = async () => assert.fail('no logout pending');
    const fetchStatus = async () => ({ authenticated: true, user: USER });
    storage.setItem(SNAPSHOT_KEY, JSON.stringify(snapshot()));

    assert.equal((await bootstrap({ store, storage, postLogout, fetchStatus })).mode, 'online');
    assert.deepEqual(store.current(), snapshot());

    const samePair = snapshot({ works: [work()] });
    storage.setItem(SNAPSHOT_KEY, JSON.stringify(samePair));
    store.forget();
    assert.deepEqual(store.current(), samePair);

    storage.setItem(SNAPSHOT_KEY, JSON.stringify(foreign));
    store.forget();
    assert.equal(store.current(), null);
    assert.deepEqual(JSON.parse(storage.getItem(SNAPSHOT_KEY)), foreign);
    assert.equal((await bootstrap({
      store, storage, postLogout, fetchStatus: async () => { throw offlineErr; }
    })).mode, 'unavailable');

    assert.equal((await bootstrap({ store, storage, postLogout, fetchStatus })).mode, 'online');
    assert.equal(store.current(), null);
    assert.equal(storage.getItem(SNAPSHOT_KEY), null);
  }
});

test('missing, empty and non-string family IDs are rejected and purged', () => {
  const storage = memoryStorage();
  for (const family_id of [undefined, '', 123]) {
    const data = snapshot({ family_id });
    assert.equal(validSnapshot(data, NOW), false);
    storage.setItem(SNAPSHOT_KEY, JSON.stringify(data));
    const store = createSnapshotStore({ storage, now: () => NOW });
    assert.equal(store.current(), null);
    assert.equal(storage.getItem(SNAPSHOT_KEY), null);
  }
});

test('switching families invalidates a late refresh even without a prior snapshot', async () => {
  const storage = memoryStorage();
  const store = createSnapshotStore({ storage, now: () => NOW });
  store.adoptUser(USER);
  let resolve;
  const pending = refreshSnapshot(store, () => new Promise((r) => { resolve = r; }), USER);
  const next = { ...USER, family_id: 'another-family' };
  assert.equal(store.adoptUser(next), null);
  resolve(snapshot());
  assert.equal(await pending, 'superseded');
  assert.equal(store.current(), null);
  assert.equal(storage.getItem(SNAPSHOT_KEY), null);
  const replacement = snapshot({ family_id: next.family_id });
  assert.equal(await refreshSnapshot(store, async () => replacement, next), 'saved');
  assert.equal(store.current(), replacement);
});

test('isConnectivityFailure separates transport/5xx from rejected requests', () => {
  assert.equal(isConnectivityFailure(offlineErr), true);
  assert.equal(isConnectivityFailure(httpErr(502)), true);
  assert.equal(isConnectivityFailure(httpErr(401)), false);
  assert.equal(isConnectivityFailure(httpErr(404)), false);
  assert.equal(isConnectivityFailure(new Error('boom')), false);
});

test('registerShellWorker reports unsupported, failed and installed states honestly', async () => {
  assert.equal((await registerShellWorker({ production: false, win: {} })).state, 'disabled');
  assert.equal((await registerShellWorker({ production: true, win: { isSecureContext: false, navigator: {} } })).state, 'unsupported');
  assert.equal((await registerShellWorker({ production: true, win: { isSecureContext: true, navigator: {} } })).state, 'unsupported');

  const calls = [];
  const fakeWorker = (final) => {
    const w = { state: 'installing', listeners: [], addEventListener: (_e, fn) => w.listeners.push(fn) };
    setTimeout(() => { w.state = final; w.listeners.forEach((fn) => fn()); }, 0);
    return w;
  };
  const win = (reg, controller = null) => ({
    isSecureContext: true,
    MessageChannel,
    setTimeout: (fn) => setTimeout(fn, 20),
    clearTimeout,
    navigator: { serviceWorker: { controller, register: async (url, opts) => { calls.push([url, opts.scope]); return reg(); } } }
  });
  const consistent = { postMessage: (message, [port]) => {
    assert.equal(message, 'onshelf-shell-ready');
    port.postMessage(true);
    port.close();
  } };
  const legacy = { postMessage: (_message, [port]) => { port.close(); } };

  const first = await registerShellWorker({ production: true, win: win(() => ({ installing: fakeWorker('activated') })) });
  assert.equal(first.state, 'disabled', 'first visit is not controlled');
  assert.match(first.detail, /Reopen/);
  const current = await registerShellWorker({ production: true, win: win(() => ({ active: {} }), consistent) });
  assert.equal(current.state, 'ready');
  const waiting = () => ({ active: {}, waiting: {} });
  const ready = await registerShellWorker({ production: true, win: win(waiting, consistent) });
  assert.equal(ready.state, 'ready');
  assert.match(ready.detail, /update is installed/);
  const mixed = await registerShellWorker({ production: true, win: win(waiting, legacy) });
  assert.equal(mixed.state, 'disabled', 'a legacy controller may have served new HTML without its matching assets');
  const failed = await registerShellWorker({ production: true, win: win(() => ({ installing: fakeWorker('redundant') })) });
  assert.equal(failed.state, 'failed');
  assert.match(failed.detail, /could not all be downloaded/);
  const threw = await registerShellWorker({ production: true, win: win(() => { throw new Error('SecurityError'); }) });
  assert.match(threw.detail, /SecurityError/);
  assert.deepEqual(calls[0], ['/sw.js', '/']);
});

test('validSnapshot accepts legacy snapshots without owned_formats/audiobookshelf_url and validates types when present', () => {
  // Pre-upgrade snapshot omitting both fields stays valid.
  assert.equal(validSnapshot(snapshot({ works: [work()] }), NOW), true);

  // Current snapshot with valid optional fields is valid.
  assert.equal(
    validSnapshot(
      snapshot({
        works: [work({ owned_formats: ['audiobook'], audiobookshelf_url: 'https://abs.example/item/1' })]
      }),
      NOW
    ),
    true
  );

  // Invalid types are rejected.
  assert.equal(validSnapshot(snapshot({ works: [work({ owned_formats: 'audiobook' })] }), NOW), false);
  assert.equal(validSnapshot(snapshot({ works: [work({ owned_formats: ['audiobook', 123] })] }), NOW), false);
  assert.equal(validSnapshot(snapshot({ works: [work({ audiobookshelf_url: 42 })] }), NOW), false);
  assert.equal(validSnapshot(snapshot({ works: [work({ audiobookshelf_url: null })] }), NOW), false);
});

test('validSnapshot accepts optional content_warnings and content_warning_status and rejects invalid shapes', () => {
  // Backward compatibility: omitting both fields remains valid.
  assert.equal(validSnapshot(snapshot({ works: [work()] }), NOW), true);

  assert.equal(
    validSnapshot(
      snapshot({
        works: [
          work({
            content_warnings: [
              { label: 'Gore', severity: 'graphic', spoiler: false },
              { label: 'Grief' }
            ],
            content_warning_status: 'has_warnings'
          }),
          work({ id: 'w2', content_warnings: [], content_warning_status: 'verified_none' }),
          work({ id: 'w3', content_warning_status: 'unreviewed' })
        ]
      }),
      NOW
    ),
    true
  );

  assert.equal(validSnapshot(snapshot({ works: [work({ content_warnings: 'gore' })] }), NOW), false);
  assert.equal(validSnapshot(snapshot({ works: [work({ content_warnings: [{ label: 123 }] })] }), NOW), false);
  assert.equal(validSnapshot(snapshot({ works: [work({ content_warnings: [{ label: 'Gore', severity: 1 }] })] }), NOW), false);
  assert.equal(validSnapshot(snapshot({ works: [work({ content_warnings: [{ label: 'Gore', spoiler: 'yes' }] })] }), NOW), false);
  assert.equal(validSnapshot(snapshot({ works: [work({ content_warning_status: 'safe' })] }), NOW), false);
  assert.equal(validSnapshot(snapshot({ works: [work({ content_warning_status: null })] }), NOW), false);
});

test('legacy household offline snapshot key is purged and never displayed after upgrade', async () => {
  assert.notEqual(SNAPSHOT_KEY, LEGACY_SNAPSHOT_KEY);
  const storage = memoryStorage();
  storage.setItem(LEGACY_SNAPSHOT_KEY, JSON.stringify(snapshot({ works: [work()] })));

  // Offline bootstrap after upgrade cannot surface the old household-wide snapshot.
  const store = createSnapshotStore({ storage, now: () => NOW });
  const boot = await bootstrap({
    store,
    storage,
    postLogout: async () => {},
    fetchStatus: async () => { throw offlineErr; }
  });
  assert.equal(boot.mode, 'unavailable');
  assert.equal(store.current(), null);
  assert.equal(storage.getItem(LEGACY_SNAPSHOT_KEY), null);

  // clear() also removes a legacy entry written while another tab was stale.
  storage.setItem(LEGACY_SNAPSHOT_KEY, JSON.stringify(snapshot({ works: [work()] })));
  store.clear();
  assert.equal(storage.getItem(LEGACY_SNAPSHOT_KEY), null);
});

test('expiryDelay clamps to the setTimeout maximum and never goes negative', async () => {
  const { expiryDelay, MAX_TIMER_MS } = await import('./offline.mjs');
  assert.equal(expiryDelay(1000, 400), 600);
  assert.equal(expiryDelay(100, 400), 0);
  assert.equal(expiryDelay(MAX_TIMER_MS * 3, 0), MAX_TIMER_MS);
});

test('validSnapshot accepts optional asins arrays and preserves pre-upgrade snapshots without asins', () => {
  assert.equal(validSnapshot(snapshot({ works: [work()] }), NOW), true);
  assert.equal(validSnapshot(snapshot({ works: [work({ asins: [] })] }), NOW), true);
  assert.equal(validSnapshot(snapshot({ works: [work({ asins: ['B00B7NPRY8', 'b08fhbv4zx'] })] }), NOW), true);

  assert.equal(validSnapshot(snapshot({ works: [work({ asins: 'B00B7NPRY8' })] }), NOW), false);
  assert.equal(validSnapshot(snapshot({ works: [work({ asins: ['B00B7NPRY8', 42] })] }), NOW), false);
  assert.equal(validSnapshot(snapshot({ works: [work({ asins: null })] }), NOW), false);
});

test('searchSnapshot matches stored ASINs, falls back to title slug/share text, cleans share snippets, and notices short links', () => {
  const snap = snapshot({
    works: [
      work({ id: 'w1', title: 'Dune', authors: [{ id: 'a1', name: 'Frank Herbert' }], isbn10s: ['0441172717'], asins: ['b00b7npry8'] }),
      work({ id: 'w2', title: 'Project Hail Mary', authors: [{ id: 'a2', name: 'Andy Weir' }], asins: [] }),
      work({ id: 'w3', title: 'Legacy Book', authors: [{ id: 'a3', name: 'Anon' }] }) // no asins field (pre-upgrade)
    ]
  });

  // Bare ASIN and Kindle/Amazon URLs hit stored ASINs case-insensitively.
  for (const q of [
    'B00B7NPRY8',
    '  b00b7npry8  ',
    'https://www.amazon.com/dp/B00B7NPRY8',
    'https://read.amazon.com/?asin=b00b7npry8',
    'kindle://book?action=open&asin=B00B7NPRY8'
  ]) {
    const r = searchSnapshot(snap, q);
    assert.equal(r.kind, 'asin', q);
    assert.equal(r.asin, 'B00B7NPRY8', q);
    assert.deepEqual(r.matches.map((w) => w.id), ['w1'], q);
  }

  // ASIN miss with a title slug falls back to text match while preserving the ASIN.
  const slugFallback = searchSnapshot(snap, 'https://www.amazon.com/Project-Hail-Mary-Andy-Weir-ebook/dp/B08FHBV4ZX/ref=sr_1_1');
  assert.equal(slugFallback.kind, 'text');
  assert.equal(slugFallback.asin, 'B08FHBV4ZX');
  assert.deepEqual(slugFallback.matches.map((w) => w.id), ['w2']);

  // Bare ASIN miss returns kind 'asin' with canonical ASIN and empty matches.
  const bareMiss = searchSnapshot(snap, 'b099999999');
  assert.equal(bareMiss.kind, 'asin');
  assert.equal(bareMiss.asin, 'B099999999');
  assert.deepEqual(bareMiss.matches, []);

  // Multi-line and newline-stripped Kindle share snippets with a.co clean boilerplate & "by".
  const shareHit = searchSnapshot(snap, 'Dune\nby Frank Herbert\nhttps://a.co/d/0123abcd');
  assert.equal(shareHit.kind, 'text');
  assert.equal(shareHit.query, 'Dune by Frank Herbert');
  assert.deepEqual(shareHit.matches.map((w) => w.id), ['w1']);

  const gluedShareHit = searchSnapshot(snap, 'Project Hail Mary by Andy Weirhttps://a.co/d/0123abcd');
  assert.equal(gluedShareHit.kind, 'text');
  assert.deepEqual(gluedShareHit.matches.map((w) => w.id), ['w2']);

  // Bare a.co short link returns short_link kind and notice with zero matches.
  const shortRes = searchSnapshot(snap, 'https://a.co/d/0123abcd');
  assert.equal(shortRes.kind, 'short_link');
  assert.equal(shortRes.notice, SHORT_LINK_NOTICE);
  assert.deepEqual(shortRes.matches, []);

  // Amazon /dp/<ISBN10> URL matches stored ISBN editions and formats cleanly via parsed isbn.
  const isbnUrlHit = searchSnapshot(snap, 'https://www.amazon.com/Dune-Frank-Herbert/dp/0441172717/ref=tmm_pap_swatch_0');
  assert.equal(isbnUrlHit.kind, 'isbn');
  assert.equal(isbnUrlHit.query, '0441172717');
  assert.deepEqual(isbnUrlHit.matches.map((w) => w.id), ['w1']);

  // Pre-upgrade snapshot work without `asins` stays searchable by title.
  assert.deepEqual(searchSnapshot(snap, 'Legacy Book').matches.map((w) => w.id), ['w3']);
});
