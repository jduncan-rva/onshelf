/**
 * Generates the production service worker from the actual Vite build output.
 * Every emitted file (hashed entry and lazy chunks such as the @zxing/browser
 * scanner, CSS, bundled fonts, favicon, manifest) is precached; index.html is
 * precached as the "/" navigation shell. The cache version is a content hash.
 */
import { createHash } from 'node:crypto';
import { readFile, readdir, writeFile } from 'node:fs/promises';
import path from 'node:path';

export const WORKER_FILE = 'sw.js';
const SKIP = new Set([WORKER_FILE, '.keep']);

async function listFiles(dir, prefix = '') {
  const out = [];
  for (const entry of await readdir(path.join(dir, prefix), { withFileTypes: true })) {
    const rel = prefix ? `${prefix}/${entry.name}` : entry.name;
    if (entry.isDirectory()) out.push(...(await listFiles(dir, rel)));
    else if (!SKIP.has(rel)) out.push(rel);
  }
  return out;
}

/** Returns [{ url, content }] for every shell file in a built output directory, sorted by URL. */
export async function collectShellFiles(outDir) {
  const rels = await listFiles(outDir);
  if (!rels.includes('index.html')) {
    throw new Error(`service worker: ${outDir} has no index.html`);
  }
  const files = await Promise.all(
    rels.map(async (rel) => ({
      url: rel === 'index.html' ? '/' : `/${rel}`,
      content: await readFile(path.join(outDir, rel))
    }))
  );
  return files.sort((a, b) => (a.url < b.url ? -1 : a.url > b.url ? 1 : 0));
}

/** Content-addressed cache version: changes whenever any shell file or URL changes. */
export function shellVersion(files) {
  const hash = createHash('sha256');
  for (const f of files) {
    hash.update(f.url).update('\0').update(f.content).update('\0');
  }
  return hash.digest('hex').slice(0, 16);
}

export function renderWorker(template, files) {
  const version = shellVersion(files);
  // Integrity pins even the unhashed URLs to this build. A deployment racing
  // installation must fail rather than populate a cache with mixed versions.
  const assets = Object.fromEntries(files.map((f) => [
    f.url, `sha256-${createHash('sha256').update(f.content).digest('base64')}`
  ]));
  for (const token of ['__ONSHELF_SW_VERSION__', '__ONSHELF_SW_ASSETS__']) {
    if (!template.includes(token)) throw new Error(`service worker template is missing ${token}`);
  }
  return template
    .replace('__ONSHELF_SW_VERSION__', JSON.stringify(version))
    .replace('__ONSHELF_SW_ASSETS__', JSON.stringify(assets));
}

export async function writeWorker(outDir, templatePath) {
  const template = await readFile(templatePath, 'utf8');
  const source = renderWorker(template, await collectShellFiles(outDir));
  await writeFile(path.join(outDir, WORKER_FILE), source);
  return source;
}

/** Vite plugin: writes dist/sw.js after the bundle and public files are on disk. */
export function onshelfServiceWorker(templatePath) {
  let outDir = '';
  return {
    name: 'onshelf-service-worker',
    apply: 'build',
    configResolved(config) {
      outDir = path.resolve(config.root, config.build.outDir);
    },
    async closeBundle() {
      await writeWorker(outDir, templatePath);
    }
  };
}
