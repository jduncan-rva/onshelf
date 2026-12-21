/*
 * OnShelf service worker template. `src/lib/sw-build.mjs` fills in the
 * placeholders from the actual Vite build output and writes `dist/sw.js`.
 *
 * Scope: the same-origin static shell only. API requests (including covers,
 * auth and SSO), non-GET and cross-origin requests are never intercepted or
 * cached. Each build gets its own cache; a new version installs completely
 * before it activates and evicts older shells, so one page never mixes builds.
 */
const CACHE_PREFIX = 'onshelf-shell-';
const CACHE_NAME = CACHE_PREFIX + __ONSHELF_SW_VERSION__;
const ASSETS = __ONSHELF_SW_ASSETS__;
const SHELL = Object.keys(ASSETS);
const SHELL_SET = new Set(SHELL);

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches
      .open(CACHE_NAME)
      .then((cache) => cache.addAll(SHELL.map((url) => new Request(url, { cache: 'reload', integrity: ASSETS[url] }))))
  );
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(
          keys.filter((key) => key.startsWith(CACHE_PREFIX) && key !== CACHE_NAME).map((key) => caches.delete(key))
        )
      )
  );
});

function isAPIPath(pathname) {
  return pathname === '/api' || pathname.startsWith('/api/');
}

async function cachedShell(pathname) {
  const cache = await caches.open(CACHE_NAME);
  return cache.match(pathname);
}

// Never claim existing clients or skip waiting: only navigations handled by
// this worker can safely use its shell. A cache miss must not mix in network
// files from a different deployment.
async function shellResponse(pathname) {
  return (await cachedShell(pathname)) ?? Response.error();
}

// A controller running the legacy network-first worker cannot certify that
// the current page was served from its own shell.
self.addEventListener('message', (event) => {
  if (event.data === 'onshelf-shell-ready') {
    event.ports[0]?.postMessage(true);
  }
});

self.addEventListener('fetch', (event) => {
  const request = event.request;
  if (request.method !== 'GET') return;
  const url = new URL(request.url);
  if (url.origin !== self.location.origin || isAPIPath(url.pathname)) return;
  if (request.mode === 'navigate') {
    event.respondWith(shellResponse('/'));
    return;
  }
  if (url.search === '' && SHELL_SET.has(url.pathname)) {
    event.respondWith(shellResponse(url.pathname));
  }
});
