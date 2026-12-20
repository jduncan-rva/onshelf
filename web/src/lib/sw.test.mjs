import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';
import { build } from 'vite';
import { collectShellFiles, renderWorker, shellVersion } from './sw-build.mjs';

const webRoot = fileURLToPath(new URL('../..', import.meta.url));
const ORIGIN = 'https://shelf.test';

let built;
async function builtWorker() {
  if (!built) {
    built = (async () => {
      const outDir = await mkdtemp(path.join(tmpdir(), 'onshelf-sw-'));
      await build({
        root: webRoot,
        configFile: path.join(webRoot, 'vite.config.ts'),
        logLevel: 'silent',
        build: { outDir, emptyOutDir: true }
      });
      const source = await readFile(path.join(outDir, 'sw.js'), 'utf8');
      return { outDir, source, files: await collectShellFiles(outDir) };
    })();
  }
  return built;
}

test.after(async () => {
  if (built) await rm((await built).outDir, { recursive: true, force: true });
});

function fakeCaches(initial = {}) {
  const stores = new Map(Object.entries(initial).map(([k, v]) => [k, new Map(v)]));
  const added = [];
  return {
    stores,
    added,
    async open(name) {
      if (!stores.has(name)) stores.set(name, new Map());
      const m = stores.get(name);
      return {
        async addAll(requests) {
          for (const r of requests) added.push([new URL(r.url, ORIGIN).pathname, r.cache]);
          for (const r of requests) m.set(new URL(r.url, ORIGIN).pathname, `cached ${r.url}`);
        },
        async match(url) {
          return m.has(url) ? new Response(m.get(url)) : undefined;
        }
      };
    },
    async keys() {
      return [...stores.keys()];
    },
    async delete(name) {
      return stores.delete(name);
    }
  };
}

function loadWorker(source, { caches, fetch }) {
  const listeners = {};
  const self = { location: { origin: ORIGIN }, addEventListener: (type, fn) => { listeners[type] = fn; } };
  const context = {
    self,
    caches,
    fetch,
    Request: class {
      constructor(url, init) {
        this.url = url;
        this.cache = init?.cache;
      }
    },
    URL,
    AbortController,
    Set,
    Promise,
    setTimeout: (fn) => { queueMicrotask(fn); return 0; },
    clearTimeout: () => {}
  };
  vm.runInNewContext(source, context);
  const consts = JSON.parse(vm.runInContext('JSON.stringify({ CACHE_NAME, SHELL })', context));
  return {
    ...consts,
    async dispatch(type, extra = {}) {
      let waited;
      await listeners[type]({ ...extra, waitUntil: (p) => { waited = p; } });
      return waited;
    },
    fetchEvent(url, { method = 'GET', mode = 'cors' } = {}) {
      let responded = null;
      listeners.fetch({ request: { url: new URL(url, ORIGIN).href, method, mode }, respondWith: (p) => { responded = p; } });
      return responded;
    }
  };
}

test('built worker precaches every emitted shell file, including the lazy scanner chunk', async () => {
  const { outDir, source, files } = await builtWorker();
  const sw = loadWorker(source, { caches: fakeCaches(), fetch: async () => assert.fail('unexpected fetch') });
  assert.deepEqual(sw.SHELL, files.map((f) => f.url));
  assert.match(sw.CACHE_NAME, /^onshelf-shell-[0-9a-f]{16}$/);
  assert.equal(sw.CACHE_NAME, `onshelf-shell-${shellVersion(files)}`);

  for (const url of ['/', '/favicon.svg', '/manifest.webmanifest']) assert.ok(sw.SHELL.includes(url), url);
  assert.ok(!sw.SHELL.some((u) => u.endsWith('index.html') || u.endsWith('sw.js') || u.startsWith('/api')));
  assert.ok(sw.SHELL.some((u) => u.endsWith('.css')));
  assert.ok(sw.SHELL.filter((u) => u.endsWith('.woff2')).length > 3, 'bundled fonts');

  const indexHTML = await readFile(path.join(outDir, 'index.html'), 'utf8');
  const lazy = sw.SHELL.filter((u) => u.endsWith('.js') && !indexHTML.includes(u));
  assert.ok(lazy.length >= 1, 'dynamic @zxing/browser chunk is not referenced by index.html');
  const entry = sw.SHELL.find((u) => u.endsWith('.js') && indexHTML.includes(u));
  const entrySource = await readFile(path.join(outDir, entry), 'utf8');
  assert.ok(lazy.some((u) => entrySource.includes(path.basename(u))), 'entry imports the lazy chunk');

  await sw.dispatch('install');
  const caches = fakeCaches();
  const fresh = loadWorker(source, { caches, fetch: async () => new Response('') });
  await fresh.dispatch('install');
  assert.deepEqual(caches.added, sw.SHELL.map((u) => [u, 'reload']));
});

test('shell version changes with any file content and rendering needs both placeholders', () => {
  const a = [{ url: '/', content: Buffer.from('<html>1') }];
  const b = [{ url: '/', content: Buffer.from('<html>2') }];
  assert.notEqual(shellVersion(a), shellVersion(b));
  assert.throws(() => renderWorker('const x = __ONSHELF_SW_VERSION__;', a), /__ONSHELF_SW_ASSETS__/);
});

test('activation evicts only older OnShelf shells', async () => {
  const { source } = await builtWorker();
  const caches = fakeCaches({ 'onshelf-shell-old': [], 'other-app': [] });
  const sw = loadWorker(source, { caches, fetch: async () => new Response('') });
  await caches.open(sw.CACHE_NAME);
  await (await sw.dispatch('activate'));
  assert.deepEqual([...caches.stores.keys()].sort(), ['other-app', sw.CACHE_NAME].sort());
});

test('worker never intercepts API, non-GET, cross-origin or unlisted requests', async () => {
  const { source } = await builtWorker();
  const sw = loadWorker(source, { caches: fakeCaches(), fetch: async () => assert.fail('unexpected fetch') });
  const asset = sw.SHELL.find((u) => u.endsWith('.js'));
  for (const [url, opts] of [
    ['/api/v1/check?q=1', {}],
    ['/api/v1/offline-snapshot', {}],
    ['/api/v1/works/w1/cover', {}],
    ['/api/v1/auth/status', {}],
    ['/api/v1/auth/sso/start', { mode: 'navigate' }],
    ['/api', { mode: 'navigate' }],
    ['/', { method: 'POST', mode: 'navigate' }],
    ['https://cdn.example/x.js', {}],
    ['https://other.test/', { mode: 'navigate' }],
    ['/assets/unknown.js', {}],
    [`${asset}?v=2`, {}]
  ]) {
    assert.equal(sw.fetchEvent(url, opts), null, url);
  }
});

test('worker serves shell assets from cache and falls back to the cached shell for navigations', async () => {
  const { source } = await builtWorker();
  const caches = fakeCaches();
  let network = async () => new Response('net', { status: 200 });
  const sw = loadWorker(source, { caches, fetch: (req, init) => network(req, init) });
  await sw.dispatch('install');
  const asset = sw.SHELL.find((u) => u.endsWith('.css'));

  assert.equal(await (await sw.fetchEvent(asset)).text(), `cached ${asset}`);
  assert.equal(await (await sw.fetchEvent('/scan', { mode: 'navigate' })).text(), 'net', 'network first online');

  network = async () => new Response('bad gateway', { status: 502 });
  assert.equal(await (await sw.fetchEvent('/', { mode: 'navigate' })).text(), 'cached /');

  network = async () => { throw new TypeError('Failed to fetch'); };
  assert.equal(await (await sw.fetchEvent('/shelf', { mode: 'navigate' })).text(), 'cached /');

  // A server that never answers is abandoned after the bounded timeout.
  network = (_req, init) => new Promise((_resolve, reject) => {
    init.signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')));
  });
  assert.equal(await (await sw.fetchEvent('/', { mode: 'navigate' })).text(), 'cached /');
});
