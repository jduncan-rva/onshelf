import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import vm from 'node:vm';
import { createHash } from 'node:crypto';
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

function fakeCaches(initial = {}, fetch = async () => assert.fail('unexpected install fetch')) {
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
          const entries = await Promise.all(requests.map(async (r) => {
            const response = await fetch(r);
            assert.ok(response.ok);
            const content = Buffer.from(await response.arrayBuffer());
            const integrity = `sha256-${createHash('sha256').update(content).digest('base64')}`;
            if (r.integrity !== integrity) throw new TypeError('integrity mismatch');
            return [new URL(r.url, ORIGIN).pathname, content];
          }));
          for (const [url, content] of entries) m.set(url, content);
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
        this.integrity = init?.integrity;
      }
    },
    URL,
    Response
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

  const caches = fakeCaches({}, (r) => new Response(files.find((f) => f.url === r.url).content));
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

test('controlled navigation and lazy assets stay on one build while an update waits', async () => {
  const { files, source } = await builtWorker();
  const template = await readFile(path.join(webRoot, 'src/sw.js'), 'utf8');
  // Simulate a new emitted entry and lazy scanner chunk (and changed public
  // files), using the actual old build's asset contents.
  const index = files.find((f) => f.url === '/').content.toString();
  const entry = files.find((f) => f.url.endsWith('.js') && index.includes(f.url));
  const scanner = files.find((f) => f.url.endsWith('.js') && f !== entry &&
    entry.content.toString().includes(path.basename(f.url)));
  assert.ok(scanner, 'scanner chunk');
  const nextEntry = '/assets/entry-next.js';
  const nextScanner = '/assets/scanner-next.js';
  const nextFiles = files.map((f) => {
    if (f.url === '/') return { url: '/', content: Buffer.from(index.replace(entry.url, nextEntry)) };
    if (f === entry) return { url: nextEntry, content: Buffer.from(f.content.toString().replace(path.basename(scanner.url), path.basename(nextScanner))) };
    if (f === scanner) return { url: nextScanner, content: Buffer.concat([f.content, Buffer.from('\n// next build')]) };
    if (f.url === '/favicon.svg') return { url: f.url, content: Buffer.from('<svg>next</svg>') };
    return f;
  });
  let deployed = files;
  const fetch = async (request) => {
    if (!deployed) throw new TypeError('offline');
    const file = deployed.find((f) => f.url === new URL(request.url, ORIGIN).pathname);
    return file ? new Response(file.content) : new Response(deployed.find((f) => f.url === '/').content);
  };
  const caches = fakeCaches({}, fetch);
  const active = loadWorker(source, { caches, fetch });
  await active.dispatch('install');
  await active.dispatch('activate');

  deployed = nextFiles;
  const next = loadWorker(renderWorker(template, nextFiles), { caches, fetch });
  await next.dispatch('install');
  assert.notEqual(active.CACHE_NAME, next.CACHE_NAME);

  async function assertShell(worker, expected) {
    const shell = await worker.fetchEvent('/scan?isbn=1', { mode: 'navigate' });
    assert.equal(await shell.text(), expected.find((f) => f.url === '/').content.toString());
    for (const f of expected.filter((f) => f.url !== '/')) {
      assert.deepEqual(Buffer.from(await (await worker.fetchEvent(f.url)).arrayBuffer()), f.content, f.url);
    }
  }
  await assertShell(active, files); // server now serves the new HTML
  deployed = null;
  await assertShell(active, files); // lazy scanner and unhashed assets still work offline
  assert.equal(active.fetchEvent(nextScanner), null);
  assert.ok(caches.stores.has(next.CACHE_NAME), 'update waits without deleting old cache');

  await next.dispatch('activate'); // all old tabs closed
  await assertShell(next, nextFiles);
  assert.ok(!caches.stores.has(active.CACHE_NAME));
});

test('installation rejects assets from another deployment, and cache misses do not mix builds', async () => {
  const { files, source } = await builtWorker();
  const caches = fakeCaches({}, async (r) => new Response(
    r.url === '/favicon.svg' ? 'changed' : files.find((f) => f.url === r.url).content
  ));
  const worker = loadWorker(source, { caches, fetch: async () => assert.fail('unexpected network fallback') });
  await assert.rejects(worker.dispatch('install'), /integrity mismatch/);
  assert.equal((await worker.fetchEvent('/', { mode: 'navigate' })).type, 'error');
  assert.equal((await worker.fetchEvent('/favicon.svg')).type, 'error');
});

test('consistent-shell controller answers the readiness probe', async () => {
  const { source } = await builtWorker();
  const worker = loadWorker(source, { caches: fakeCaches() });
  let ready = false;
  await worker.dispatch('message', { data: 'onshelf-shell-ready', ports: [{ postMessage: (value) => { ready = value; } }] });
  assert.equal(ready, true);
});
