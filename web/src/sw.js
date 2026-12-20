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
const SHELL = __ONSHELF_SW_ASSETS__;
const SHELL_SET = new Set(SHELL);
const NAVIGATION_TIMEOUT_MS = 4000;

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches
      .open(CACHE_NAME)
      .then((cache) => cache.addAll(SHELL.map((url) => new Request(url, { cache: 'reload' }))))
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

async function navigate(request) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), NAVIGATION_TIMEOUT_MS);
  try {
    const response = await fetch(request, { signal: controller.signal });
    if (response.status < 500) return response;
    return (await cachedShell('/')) ?? response;
  } catch (err) {
    const shell = await cachedShell('/');
    if (shell) return shell;
    throw err;
  } finally {
    clearTimeout(timer);
  }
}

async function shellAsset(request, pathname) {
  return (await cachedShell(pathname)) ?? fetch(request);
}

self.addEventListener('fetch', (event) => {
  const request = event.request;
  if (request.method !== 'GET') return;
  const url = new URL(request.url);
  if (url.origin !== self.location.origin || isAPIPath(url.pathname)) return;
  if (request.mode === 'navigate') {
    event.respondWith(navigate(request));
    return;
  }
  if (url.search === '' && SHELL_SET.has(url.pathname)) {
    event.respondWith(shellAsset(request, url.pathname));
  }
});
