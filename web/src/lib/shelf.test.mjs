import test from 'node:test';
import assert from 'node:assert/strict';
import {
  MAX_SHELF_PAGE_SIZE,
  SEARCH_DEBOUNCE_MS,
  SHELF_PAGE_SIZE,
  buildWorksUrl,
  createDebouncer,
  formatShelfCount,
  hasActiveShelfFilters,
  hasMoreWorks,
  mergeWorksPage,
  resolveAuthorName
} from './shelf.mjs';
import { createLatestRequest, runLatest } from './stats.mjs';

test('buildWorksUrl sets explicit limit and offset and omits empty defaults', () => {
  assert.equal(
    buildWorksUrl(),
    `/api/v1/works?sort=updated&limit=${SHELF_PAGE_SIZE}&offset=0`
  );
  assert.equal(
    buildWorksUrl({ q: '   ', filter: 'all', sort: 'title', genre: ' ', authorId: '', tag: '  ' }),
    `/api/v1/works?sort=title&limit=${SHELF_PAGE_SIZE}&offset=0`
  );
});

test('buildWorksUrl encodes all filters including format, tag, author_id, genre and offsets beyond 200', () => {
  const url = buildWorksUrl({
    q: ' Dune ',
    filter: 'owned_unread',
    format: 'audiobook',
    sort: 'rating',
    genre: 'Science Fiction',
    authorId: 'auth_9',
    seriesId: 'series_1',
    tag: 'comfort read',
    limit: 60,
    offset: 240
  });
  const parsed = new URL(url, 'https://onshelf.local');
  assert.equal(parsed.pathname, '/api/v1/works');
  assert.equal(parsed.searchParams.get('q'), 'Dune');
  assert.equal(parsed.searchParams.get('filter'), 'owned_unread');
  assert.equal(parsed.searchParams.get('format'), 'audiobook');
  assert.equal(parsed.searchParams.get('sort'), 'rating');
  assert.equal(parsed.searchParams.get('genre'), 'Science Fiction');
  assert.equal(parsed.searchParams.get('author_id'), 'auth_9');
  assert.equal(parsed.searchParams.get('series_id'), 'series_1');
  assert.equal(parsed.searchParams.get('tag'), 'comfort read');
  assert.equal(parsed.searchParams.get('limit'), '60');
  assert.equal(parsed.searchParams.get('offset'), '240');

  assert.equal(new URL(buildWorksUrl({ format: 'all' }), 'https://onshelf.local').searchParams.has('format'), false);
  assert.equal(new URL(buildWorksUrl({ format: 'invalid' }), 'https://onshelf.local').searchParams.has('format'), false);
  assert.equal(new URL(buildWorksUrl({ format: 'physical' }), 'https://onshelf.local').searchParams.get('format'), 'physical');
});

test('buildWorksUrl forces sort=up_next for filtered Up Next and clamps limit/offset', () => {
  const url = buildWorksUrl({ filter: 'up_next', sort: 'title', tag: 're-read', limit: 999, offset: -5 });
  const parsed = new URL(url, 'https://onshelf.local');
  assert.equal(parsed.searchParams.get('filter'), 'up_next');
  assert.equal(parsed.searchParams.get('sort'), 'up_next');
  assert.equal(parsed.searchParams.get('tag'), 're-read');
  assert.equal(parsed.searchParams.get('limit'), String(MAX_SHELF_PAGE_SIZE));
  assert.equal(parsed.searchParams.get('offset'), '0');

  const fallbackLimit = new URL(buildWorksUrl({ limit: 0, offset: 200 }), 'https://onshelf.local');
  assert.equal(fallbackLimit.searchParams.get('limit'), String(SHELF_PAGE_SIZE));
  assert.equal(fallbackLimit.searchParams.get('offset'), '200');
});

test('mergeWorksPage resets on offset 0 and appends without duplicates beyond 200', () => {
  const page1 = [{ id: 'w1' }, { id: 'w2' }];
  const page2 = [{ id: 'w2' }, { id: 'w3' }];
  assert.deepEqual(mergeWorksPage(page1, page2, 2), [{ id: 'w1' }, { id: 'w2' }, { id: 'w3' }]);
  assert.deepEqual(mergeWorksPage(page1, [{ id: 'w9' }], 0), [{ id: 'w9' }]);

  const many = Array.from({ length: 200 }, (_, i) => ({ id: `w${i}` }));
  const tail = [{ id: 'w200' }, { id: 'w201' }];
  const combined = mergeWorksPage(many, tail, 200);
  assert.equal(combined.length, 202);
  assert.equal(combined[201].id, 'w201');
});

test('hasMoreWorks accurately tracks totals including 201+ libraries', () => {
  assert.equal(hasMoreWorks(0, 0), false);
  assert.equal(hasMoreWorks(60, 201), true);
  assert.equal(hasMoreWorks(200, 201), true);
  assert.equal(hasMoreWorks(201, 201), false);
  assert.equal(hasMoreWorks(220, 201), false);
});

test('formatShelfCount avoids stale totals while loading or errored', () => {
  assert.equal(formatShelfCount(60, 205, { loading: true }), 'Loading books…');
  assert.equal(formatShelfCount(60, 205, { error: 'boom' }), 'Could not load shelf count');
  assert.equal(formatShelfCount(60, 205), 'Showing 60 of 205 books');
  assert.equal(formatShelfCount(205, 205), '205 books matching this view');
  assert.equal(formatShelfCount(1, 1), '1 book matching this view');
  assert.equal(formatShelfCount(3, 3, { queueMode: true }), '3 books in Up Next');
});

test('resolveAuthorName finds author names from caller-scoped list', () => {
  const authors = [
    { id: 'auth_1', name: 'Ursula K. Le Guin' },
    { id: 'auth_2', name: 'Octavia E. Butler' }
  ];
  assert.equal(resolveAuthorName(authors, 'auth_2'), 'Octavia E. Butler');
  assert.equal(resolveAuthorName(authors, 'missing'), '');
  assert.equal(resolveAuthorName(authors, ''), '');
  assert.equal(resolveAuthorName(null, 'auth_1'), '');
});

test('hasActiveShelfFilters detects any active constraint', () => {
  assert.equal(hasActiveShelfFilters({}), false);
  assert.equal(hasActiveShelfFilters({ q: '  ', filter: 'all', format: 'all', genre: '', author: '', tag: '' }), false);
  assert.equal(hasActiveShelfFilters({ filter: 'tbr' }), true);
  assert.equal(hasActiveShelfFilters({ format: 'physical' }), true);
  assert.equal(hasActiveShelfFilters({ format: 'audiobook' }), true);
  assert.equal(hasActiveShelfFilters({ q: 'dune' }), true);
  assert.equal(hasActiveShelfFilters({ genre: 'Fantasy' }), true);
  assert.equal(hasActiveShelfFilters({ author: 'auth_1' }), true);
  assert.equal(hasActiveShelfFilters({ tag: 'favorites' }), true);
});

test('createDebouncer delays, supersedes, and cancels cleanly', () => {
  let nextId = 1;
  const scheduled = new Map();
  const fakeTimers = {
    setTimeout(fn, ms) {
      const id = nextId++;
      scheduled.set(id, { fn, ms });
      return id;
    },
    clearTimeout(id) {
      scheduled.delete(id);
    }
  };

  const calls = [];
  const debouncer = createDebouncer((val) => calls.push(val), SEARCH_DEBOUNCE_MS, fakeTimers);
  assert.equal(debouncer.pending(), false);

  debouncer.schedule('d');
  debouncer.schedule('du');
  debouncer.schedule('dune');
  assert.equal(debouncer.pending(), true);
  assert.equal(scheduled.size, 1);

  const [only] = [...scheduled.values()];
  assert.equal(only.ms, SEARCH_DEBOUNCE_MS);
  only.fn();
  scheduled.clear();
  assert.deepEqual(calls, ['dune']);
  assert.equal(debouncer.pending(), false);

  debouncer.schedule('cancelled');
  assert.equal(debouncer.pending(), true);
  debouncer.cancel();
  assert.equal(debouncer.pending(), false);
  assert.equal(scheduled.size, 0);
});

test('delayed load-more response cannot overwrite a newer filter reset', async () => {
  const latest = createLatestRequest();
  let works = [{ id: 'a1' }];
  let total = 205;

  let resolvePage2;
  const page2Promise = new Promise((res) => { resolvePage2 = res; });
  let resolveReset;
  const resetPromise = new Promise((res) => { resolveReset = res; });

  const pLoadMore = runLatest(latest, () => page2Promise, {
    onSuccess: (res) => {
      works = mergeWorksPage(works, res.works, 1);
      total = res.total;
    }
  });

  const pReset = runLatest(latest, () => resetPromise, {
    onSuccess: (res) => {
      works = mergeWorksPage([], res.works, 0);
      total = res.total;
    }
  });

  resolveReset({ works: [{ id: 'filtered1' }], total: 1 });
  await pReset;
  resolvePage2({ works: [{ id: 'stale2' }], total: 205 });
  await pLoadMore;

  assert.deepEqual(works, [{ id: 'filtered1' }]);
  assert.equal(total, 1);
});
