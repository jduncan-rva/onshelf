import test from 'node:test';
import assert from 'node:assert/strict';
import {
  MAX_SHELF_PAGE_SIZE,
  SEARCH_DEBOUNCE_MS,
  SHELF_PAGE_SIZE,
  TBR_SORT_LABELS,
  TBR_SORT_OPTIONS,
  addFilterListValue,
  applyShelfFilterPatch,
  buildFacetUrl,
  buildImpressionSelectorState,
  buildImpressionSelectorsState,
  buildMultiGenreSelectorState,
  buildMultiTagSelectorState,
  buildShelfFilterState,
  buildWorksUrl,
  canStartShelfAppend,
  createDebouncer,
  defaultSortLabel,
  describeShelfFilters,
  emptyImpressionFacets,
  fetchAllWorksPages,
  fetchWorksUpTo,
  formatImpressionLabel,
  formatShelfCount,
  hasActiveShelfFilters,
  hasMoreWorks,
  hasStructuredShelfFilters,
  lengthBucketHint,
  loadImpressionFacets,
  loadPersonalTags,
  mergeWorksPage,
  normalizeGenreKey,
  normalizeTagKey,
  parseImpressionFacetsResponse,
  parseTagsResponse,
  removeFilterListValue,
  resolveAuthorName,
  shelfOwnershipLabel,
  shelfReadingStateLabel,
  shelfRefreshTarget,
  snapshotShelfFilters,
  tbrEmptyState,
  validateStructuredFilters
} from './shelf.mjs';
import { createLatestRequest, runLatest } from './stats.mjs';

test('buildWorksUrl sets explicit limit and offset and omits empty defaults including automatic sort', () => {
  assert.equal(
    buildWorksUrl(),
    `/api/v1/works?limit=${SHELF_PAGE_SIZE}&offset=0`
  );
  assert.equal(
    buildWorksUrl({ q: 'Dune' }),
    `/api/v1/works?q=Dune&limit=${SHELF_PAGE_SIZE}&offset=0`
  );
  assert.equal(
    buildWorksUrl({ q: 'Dune', sort: 'updated' }),
    `/api/v1/works?q=Dune&sort=updated&limit=${SHELF_PAGE_SIZE}&offset=0`
  );
  assert.equal(
    buildWorksUrl({ q: '   ', ownership: 'all', reading_state: 'all', sort: 'title', genre: ' ', authorId: '', tag: '  ' }),
    `/api/v1/works?sort=title&limit=${SHELF_PAGE_SIZE}&offset=0`
  );
  assert.equal(
    buildWorksUrl({ q: 'Dune', sort: 'added' }),
    `/api/v1/works?q=Dune&sort=added&limit=${SHELF_PAGE_SIZE}&offset=0`
  );
});

test('defaultSortLabel distinguishes search relevance from browsing recency and TBR default', () => {
  assert.equal(defaultSortLabel(''), 'Recently updated (default)');
  assert.equal(defaultSortLabel('   '), 'Recently updated (default)');
  assert.equal(defaultSortLabel('Dune'), 'Relevance (default)');
  assert.equal(defaultSortLabel('', { variant: 'tbr' }), 'Date added (default)');
  assert.equal(defaultSortLabel('Dune', { variant: 'tbr' }), 'Relevance (default)');
});

test('buildWorksUrl encodes two-axis filters, format scoping, tag, author_id, genre and offsets beyond 200', () => {
  const url = buildWorksUrl({
    q: ' Dune ',
    ownership: 'owned',
    reading_state: 'unread',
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
  assert.equal(parsed.searchParams.has('filter'), false);
  assert.equal(parsed.searchParams.get('ownership'), 'owned');
  assert.equal(parsed.searchParams.get('reading_state'), 'unread');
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
  const physUrl = new URL(buildWorksUrl({ format: 'physical' }), 'https://onshelf.local');
  assert.equal(physUrl.searchParams.get('ownership'), 'owned');
  assert.equal(physUrl.searchParams.get('format'), 'physical');

  // Stranded format is dropped when ownership is not_owned.
  const notOwnedFmt = new URL(buildWorksUrl({ ownership: 'not_owned', format: 'physical' }), 'https://onshelf.local');
  assert.equal(notOwnedFmt.searchParams.get('ownership'), 'not_owned');
  assert.equal(notOwnedFmt.searchParams.has('format'), false);

  // Wishlist maps strictly to ownership=not_owned & reading_state=tbr.
  const wishlist = new URL(buildWorksUrl({ ownership: 'not_owned', reading_state: 'tbr' }), 'https://onshelf.local');
  assert.equal(wishlist.searchParams.get('ownership'), 'not_owned');
  assert.equal(wishlist.searchParams.get('reading_state'), 'tbr');
  assert.equal(wishlist.searchParams.has('filter'), false);
});

test('applyShelfFilterPatch scopes format to Owned without stranded filters', () => {
  const ownedPhysical = {
    q: '',
    title: '',
    author_name: '',
    ownership: 'owned',
    reading_state: 'read',
    format: 'physical',
    sort: '',
    genre: [],
    author: '',
    tag: [],
    series: '',
    length: '',
    min_pages: '',
    max_pages: '',
    min_duration_minutes: '',
    max_duration_minutes: '',
    min_rating: '',
    max_rating: '',
    rated: '',
    mood: 'dark',
    pace: 'slow',
    worked: '',
    dragged: '',
    dnf_reason: '',
    keep: ''
  };

  // Switching Ownership to 'not_owned' or 'all' clears format.
  assert.deepEqual(applyShelfFilterPatch(ownedPhysical, { ownership: 'not_owned' }), {
    ...ownedPhysical,
    ownership: 'not_owned',
    format: 'all'
  });
  assert.deepEqual(applyShelfFilterPatch(ownedPhysical, { ownership: 'all' }), {
    ...ownedPhysical,
    ownership: 'all',
    format: 'all'
  });

  // Switching Reading State preserves Ownership and Format.
  assert.deepEqual(applyShelfFilterPatch(ownedPhysical, { reading_state: 'dnf' }), {
    ...ownedPhysical,
    reading_state: 'dnf'
  });

  // Selecting Physical/Audio from 'not_owned' or 'all' promotes Ownership to 'owned'.
  const wishlist = applyShelfFilterPatch(ownedPhysical, { ownership: 'not_owned', reading_state: 'tbr' });
  assert.equal(wishlist.ownership, 'not_owned');
  assert.equal(wishlist.reading_state, 'tbr');
  assert.equal(wishlist.format, 'all');

  const promoted = applyShelfFilterPatch(wishlist, { format: 'audiobook' });
  assert.equal(promoted.ownership, 'owned');
  assert.equal(promoted.reading_state, 'tbr');
  assert.equal(promoted.format, 'audiobook');

  // Clearing format chip keeps Ownership=owned.
  const clearedFmt = applyShelfFilterPatch(ownedPhysical, { format: 'all' });
  assert.equal(clearedFmt.ownership, 'owned');
  assert.equal(clearedFmt.format, 'all');
});

test('buildWorksUrl forces sort=up_next for filtered Up Next and clamps limit/offset', () => {
  const url = buildWorksUrl({ ownership: 'owned', reading_state: 'up_next', sort: 'title', tag: 're-read', limit: 999, offset: -5 });
  const parsed = new URL(url, 'https://onshelf.local');
  assert.equal(parsed.searchParams.get('ownership'), 'owned');
  assert.equal(parsed.searchParams.get('reading_state'), 'up_next');
  assert.equal(parsed.searchParams.get('sort'), 'up_next');
  assert.equal(parsed.searchParams.get('tag'), 're-read');
  assert.equal(parsed.searchParams.get('limit'), String(MAX_SHELF_PAGE_SIZE));
  assert.equal(parsed.searchParams.get('offset'), '0');

  const fallbackLimit = new URL(buildWorksUrl({ limit: 0, offset: 200 }), 'https://onshelf.local');
  assert.equal(fallbackLimit.searchParams.get('limit'), String(SHELF_PAGE_SIZE));
  assert.equal(fallbackLimit.searchParams.get('offset'), '200');

  const upNextAdded = new URL(buildWorksUrl({ reading_state: 'up_next', sort: 'added' }), 'https://onshelf.local');
  assert.equal(upNextAdded.searchParams.get('reading_state'), 'up_next');
  assert.equal(upNextAdded.searchParams.get('sort'), 'up_next');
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
  assert.equal(formatShelfCount(205, 205), '205 books');
  assert.equal(formatShelfCount(1, 1), '1 book');
  assert.equal(formatShelfCount(3, 3, { queueMode: true }), '3 books in Up Next');
  assert.equal(formatShelfCount(60, 205, { variant: 'tbr', loading: true }), 'Loading books…');
  assert.equal(formatShelfCount(60, 205, { variant: 'tbr', error: 'boom' }), 'Could not load TBR count');
  assert.equal(formatShelfCount(60, 205, { variant: 'tbr' }), 'Showing 60 of 205');
  assert.equal(formatShelfCount(205, 205, { variant: 'tbr' }), '205 books on your TBR');
  assert.equal(formatShelfCount(1, 1, { variant: 'tbr' }), '1 book on your TBR');
  assert.equal(formatShelfCount(0, 0, { variant: 'tbr' }), '0 books on your TBR');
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
  assert.equal(hasActiveShelfFilters({ q: '  ', ownership: 'all', reading_state: 'all', format: 'all', genre: '', author: '', tag: '' }), false);
  assert.equal(hasActiveShelfFilters({ ownership: 'owned' }), true);
  assert.equal(hasActiveShelfFilters({ ownership: 'not_owned' }), true);
  assert.equal(hasActiveShelfFilters({ reading_state: 'tbr' }), true);
  assert.equal(hasActiveShelfFilters({ ownership: 'not_owned', reading_state: 'tbr' }), true);
  assert.equal(hasActiveShelfFilters({ format: 'physical' }), true);
  assert.equal(hasActiveShelfFilters({ format: 'audiobook' }), true);
  assert.equal(hasActiveShelfFilters({ q: 'dune' }), true);
  assert.equal(hasActiveShelfFilters({ genre: 'Fantasy' }), true);
  assert.equal(hasActiveShelfFilters({ author: 'auth_1' }), true);
  assert.equal(hasActiveShelfFilters({ tag: 'favorites' }), true);
  assert.equal(hasActiveShelfFilters({ series: 'ser_1' }), true);
  assert.equal(hasActiveShelfFilters({ sort: 'title' }), false);
});

test('buildShelfFilterState tracks unified panel counts, chips, axes, Wishlist, Series, Format, Sort, Up Next, and full reset', () => {
  // Unfiltered default: zero counts, no chips, no Clear all.
  const empty = buildShelfFilterState();
  assert.equal(empty.panelActiveCount, 0);
  assert.equal(empty.activeCount, 0);
  assert.equal(empty.hasChips, false);
  assert.equal(empty.showClearAll, false);
  assert.deepEqual(empty.chips, []);
  assert.deepEqual(empty.resetPatch, {
    q: '',
    title: '',
    author_name: '',
    ownership: 'all',
    reading_state: 'all',
    format: 'all',
    sort: '',
    genre: [],
    author: '',
    tag: [],
    series: '',
    length: '',
    min_pages: '',
    max_pages: '',
    min_duration_minutes: '',
    max_duration_minutes: '',
    min_rating: '',
    max_rating: '',
    rated: '',
    mood: '',
    pace: '',
    worked: '',
    dragged: '',
    dnf_reason: '',
    keep: ''
  });

  // Reading state and Ownership now live inside the unified Filters sheet and emit chips.
  const readingOnly = buildShelfFilterState({ reading_state: 'tbr' });
  assert.equal(readingOnly.panelActiveCount, 1);
  assert.equal(readingOnly.activeCount, 1);
  assert.equal(readingOnly.hasChips, true);
  assert.equal(readingOnly.showClearAll, false);
  assert.deepEqual(readingOnly.chips.map((c) => [c.key, c.label, c.value, c.clearPatch]), [
    ['reading_state', 'Reading', 'TBR', { reading_state: 'all' }]
  ]);

  // Wishlist collapses Not owned + TBR into a single badge count and chip.
  const wishlistOnly = buildShelfFilterState({ ownership: 'not_owned', reading_state: 'tbr' });
  assert.equal(wishlistOnly.panelActiveCount, 1);
  assert.equal(wishlistOnly.activeCount, 1);
  assert.equal(wishlistOnly.hasChips, true);
  assert.equal(wishlistOnly.showClearAll, false);
  assert.deepEqual(wishlistOnly.chips.map((c) => [c.key, c.label, c.value, c.clearPatch]), [
    ['wishlist', 'View', 'Wishlist', { ownership: 'all', reading_state: 'all' }]
  ]);

  // Format alone promotes ownership to owned, counting both inside the sheet and chipping both.
  const formatOnly = buildShelfFilterState({ format: 'PHYSICAL' });
  assert.equal(formatOnly.panelActiveCount, 2);
  assert.equal(formatOnly.activeCount, 2);
  assert.equal(formatOnly.hasChips, true);
  assert.equal(formatOnly.showClearAll, true);
  assert.deepEqual(formatOnly.chips.map((c) => [c.key, c.value]), [
    ['ownership', 'Owned'],
    ['format', 'Physical']
  ]);

  // Invalid format is ignored.
  const badFormat = buildShelfFilterState({ format: 'ebook' });
  assert.equal(badFormat.panelActiveCount, 0);
  assert.equal(badFormat.activeCount, 0);
  assert.equal(badFormat.hasChips, false);

  // Explicit sort=added and sort=updated during search count and chip cleanly.
  const addedSort = buildShelfFilterState({ sort: 'added' });
  assert.equal(addedSort.panelActiveCount, 1);
  assert.equal(addedSort.activeCount, 1);
  assert.equal(addedSort.chips[0].key, 'sort');
  assert.equal(addedSort.chips[0].value, 'Date added');
  assert.deepEqual(addedSort.chips[0].clearPatch, { sort: '' });

  const searchRelevance = buildShelfFilterState({ q: 'dune', sort: '' });
  assert.equal(searchRelevance.panelActiveCount, 0);
  assert.equal(searchRelevance.activeCount, 1);
  assert.equal(searchRelevance.chips[0].key, 'q');

  const searchUpdated = buildShelfFilterState({ q: 'dune', sort: 'updated' });
  assert.equal(searchUpdated.panelActiveCount, 1);
  assert.equal(searchUpdated.activeCount, 2);
  assert.equal(searchUpdated.showClearAll, true);
  assert.deepEqual(
    searchUpdated.chips.map((c) => [c.key, c.label, c.value]),
    [
      ['q', 'Search', '“dune”'],
      ['sort', 'Sort', 'Recently updated']
    ]
  );
  assert.equal(searchUpdated.chips[0].mode, 'replace');
  assert.equal(searchUpdated.chips[1].mode, 'push');

  // Combined filters including both axes, Series, Author, Format, Genre, unavailable Tag, and Sort.
  const full = buildShelfFilterState({
    q: 'dune',
    ownership: 'owned',
    reading_state: 'unread',
    format: 'audiobook',
    sort: 'rating',
    genre: 'Science Fiction',
    authorId: 'auth_1',
    authorLabel: 'Frank Herbert',
    seriesId: 'ser_9',
    seriesLabel: 'Dune Chronicles',
    tag: 'gone',
    tagLabel: 'gone',
    tagUnavailable: true
  });
  assert.equal(full.panelActiveCount, 6);
  assert.equal(full.activeCount, 9);
  assert.equal(full.hasChips, true);
  assert.equal(full.showClearAll, true);
  assert.deepEqual(
    full.chips.map((c) => [c.key, c.value, c.serif, c.unavailable, c.clearPatch]),
    [
      ['q', '“dune”', false, false, { q: '' }],
      ['reading_state', 'Unread', false, false, { reading_state: 'all' }],
      ['ownership', 'Owned', false, false, { ownership: 'all' }],
      ['author', 'Frank Herbert', true, false, { author: '' }],
      ['series', 'Dune Chronicles', true, false, { series: '' }],
      ['format', 'Audio', false, false, { format: 'all' }],
      ['genre:science fiction', 'Science Fiction', false, false, { genre: [] }],
      ['tag:gone', 'gone', false, true, { tag: [] }],
      ['sort', 'Highest rated', false, false, { sort: '' }]
    ]
  );
  assert.equal(full.chips.find((c) => c.key === 'tag:gone').ariaLabel, 'Clear unavailable tag filter gone');
  assert.equal(full.chips.find((c) => c.key === 'series').ariaLabel, 'Clear series filter Dune Chronicles');

  // In Up Next, queue order overrides sort so explicit sort is neither counted nor chipped.
  const upNextWithSort = buildShelfFilterState({
    reading_state: 'up_next',
    format: 'physical',
    sort: 'title',
    seriesId: 'ser_9'
  });
  assert.equal(upNextWithSort.panelActiveCount, 3);
  assert.equal(upNextWithSort.activeCount, 4);
  assert.equal(upNextWithSort.showClearAll, true);
  assert.deepEqual(
    upNextWithSort.chips.map((c) => c.key),
    ['reading_state', 'ownership', 'series', 'format']
  );
  assert.equal(upNextWithSort.chips.find((c) => c.key === 'series').value, 'ser_9');

  // Up Next with only explicit sort (no other filters) counts only Up Next.
  const upNextOnlySort = buildShelfFilterState({ reading_state: 'up_next', sort: 'added' });
  assert.equal(upNextOnlySort.panelActiveCount, 1);
  assert.equal(upNextOnlySort.activeCount, 1);
  assert.equal(upNextOnlySort.hasChips, true);
  assert.equal(upNextOnlySort.showClearAll, false);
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

test('snapshotShelfFilters freezes committed filters and forces up_next sort', () => {
  const raw = {
    q: ' dune ',
    ownership: 'all',
    reading_state: 'up_next',
    format: 'AUDIOBOOK',
    sort: 'title',
    genre: ' Sci-Fi ',
    authorId: ' a1 ',
    seriesId: ' s1 ',
    tag: ' to-sell '
  };
  const snap = snapshotShelfFilters(raw);
  raw.q = 'mutated';
  assert.deepEqual(snap, {
    q: 'dune',
    title: '',
    author_name: '',
    ownership: 'owned',
    reading_state: 'up_next',
    format: 'audiobook',
    sort: 'up_next',
    genre: ['Sci-Fi'],
    authorId: 'a1',
    seriesId: 's1',
    tag: ['to-sell'],
    length: '',
    min_pages: '',
    max_pages: '',
    min_duration_minutes: '',
    max_duration_minutes: '',
    min_rating: '',
    max_rating: '',
    rated: '',
    mood: '',
    pace: '',
    worked: '',
    dragged: '',
    dnf_reason: '',
    keep: ''
  });
  assert.equal(Object.isFrozen(snap), true);
  assert.equal(snapshotShelfFilters({ format: 'ebook' }).format, 'all');
  assert.equal(
    describeShelfFilters(snap, { authorName: 'Frank Herbert', seriesName: 'Dune' }),
    'Owned · Up Next · Audio · Search: “dune” · Author: Frank Herbert · Series: Dune · Genre: Sci-Fi · Tag: to-sell'
  );
  assert.equal(
    describeShelfFilters({ ownership: 'owned', sort: 'author' }),
    'Owned · Sort: Author (A–Z)'
  );
  assert.equal(
    describeShelfFilters({ ownership: 'owned', sort: 'added' }),
    'Owned · Sort: Date added'
  );
  assert.equal(
    describeShelfFilters({ q: 'dune', sort: 'added' }),
    'All books · Search: “dune” · Sort: Date added'
  );
  assert.equal(
    describeShelfFilters({ reading_state: 'up_next', sort: 'added' }),
    'Up Next'
  );
  assert.equal(
    describeShelfFilters({ q: 'dune', sort: '' }),
    'All books · Search: “dune”'
  );
  assert.equal(
    describeShelfFilters({ q: 'dune', sort: 'updated' }),
    'All books · Search: “dune” · Sort: Recently updated'
  );
  assert.equal(snapshotShelfFilters({ q: 'dune' }).sort, '');
  assert.equal(snapshotShelfFilters({ q: 'dune', sort: 'updated' }).sort, 'updated');
  assert.equal(shelfOwnershipLabel('not_owned'), 'Not owned');
  assert.equal(shelfReadingStateLabel('unread'), 'Unread');
  assert.equal(
    describeShelfFilters({ ownership: 'not_owned', reading_state: 'tbr', sort: 'title' }),
    'Wishlist · Sort: Title (A–Z)'
  );
  assert.doesNotMatch(describeShelfFilters({ ownership: 'not_owned', reading_state: 'tbr' }), /Unowned TBR/i);
  const wishlistUrl = new URL(buildWorksUrl({ ownership: 'not_owned', reading_state: 'tbr' }), 'https://onshelf.local');
  assert.equal(wishlistUrl.searchParams.get('ownership'), 'not_owned');
  assert.equal(wishlistUrl.searchParams.get('reading_state'), 'tbr');
});

test('fetchAllWorksPages carries every filter across pages beyond 60 and API cap of 500', async () => {
  const totalWorks = 1120;
  const dataset = Array.from({ length: totalWorks }, (_, i) => ({ id: `w${i}`, title: `Book ${i}` }));
  const calls = [];
  const progress = [];

  const result = await fetchAllWorksPages(
    {
      q: 'herbert',
      ownership: 'owned',
      reading_state: 'unread',
      format: 'physical',
      sort: 'author',
      genre: 'Science Fiction',
      authorId: 'auth_7',
      seriesId: 'ser_3',
      tag: 'to-sell'
    },
    async (url) => {
      calls.push(url);
      const parsed = new URL(url, 'https://onshelf.local');
      assert.equal(parsed.searchParams.get('q'), 'herbert');
      assert.equal(parsed.searchParams.get('ownership'), 'owned');
      assert.equal(parsed.searchParams.get('reading_state'), 'unread');
      assert.equal(parsed.searchParams.get('format'), 'physical');
      assert.equal(parsed.searchParams.get('sort'), 'author');
      assert.equal(parsed.searchParams.get('genre'), 'Science Fiction');
      assert.equal(parsed.searchParams.get('author_id'), 'auth_7');
      assert.equal(parsed.searchParams.get('series_id'), 'ser_3');
      assert.equal(parsed.searchParams.get('tag'), 'to-sell');
      const limit = Number(parsed.searchParams.get('limit'));
      const offset = Number(parsed.searchParams.get('offset'));
      assert.equal(limit, MAX_SHELF_PAGE_SIZE);
      return { works: dataset.slice(offset, offset + limit), total: totalWorks };
    },
    { pageSize: 999, onProgress: (p) => progress.push(p) }
  );

  assert.equal(calls.length, 3);
  assert.equal(result.pagesFetched, 3);
  assert.equal(result.total, totalWorks);
  assert.equal(result.works.length, totalWorks);
  assert.equal(result.works[0].id, 'w0');
  assert.equal(result.works[60].id, 'w60');
  assert.equal(result.works[1119].id, 'w1119');
  assert.deepEqual(progress, [
    { loaded: 500, expectedTotal: 1120, page: 1 },
    { loaded: 1000, expectedTotal: 1120, page: 2 },
    { loaded: 1120, expectedTotal: 1120, page: 3 }
  ]);
});

test('fetchAllWorksPages also handles page sizes smaller than 60, Up Next sort, and empty totals', async () => {
  const calls = [];
  const dataset = Array.from({ length: 125 }, (_, i) => ({ id: `u${i}` }));
  const res = await fetchAllWorksPages(
    { reading_state: 'up_next', sort: 'title', tag: 'summer' },
    async (url) => {
      calls.push(url);
      const parsed = new URL(url, 'https://onshelf.local');
      assert.equal(parsed.searchParams.get('reading_state'), 'up_next');
      assert.equal(parsed.searchParams.get('sort'), 'up_next');
      assert.equal(parsed.searchParams.get('tag'), 'summer');
      const limit = Number(parsed.searchParams.get('limit'));
      const offset = Number(parsed.searchParams.get('offset'));
      return { works: dataset.slice(offset, offset + limit), total: dataset.length };
    },
    { pageSize: 60 }
  );
  assert.equal(calls.length, 3);
  assert.equal(res.works.length, 125);

  const empty = await fetchAllWorksPages(
    { tag: 'none' },
    async (url) => {
      assert.equal(new URL(url, 'https://onshelf.local').searchParams.has('sort'), false);
      return { works: [], total: 0 };
    }
  );
  assert.deepEqual(empty.works, []);
  assert.equal(empty.total, 0);
  assert.equal(empty.pagesFetched, 1);

  const relevanceUrls = [];
  await fetchAllWorksPages(
    { q: 'dune', sort: '' },
    async (url) => {
      relevanceUrls.push(url);
      return { works: [{ id: 'w1' }], total: 1 };
    }
  );
  assert.equal(new URL(relevanceUrls[0], 'https://onshelf.local').searchParams.has('sort'), false);

  const explicitUrls = [];
  await fetchAllWorksPages(
    { q: 'dune', sort: 'updated' },
    async (url) => {
      explicitUrls.push(url);
      return { works: [{ id: 'w1' }], total: 1 };
    }
  );
  assert.equal(new URL(explicitUrls[0], 'https://onshelf.local').searchParams.get('sort'), 'updated');

  const addedUrls = [];
  const addedDataset = Array.from({ length: 125 }, (_, i) => ({ id: `a${i}` }));
  const addedRes = await fetchAllWorksPages(
    { q: 'dune', ownership: 'owned', format: 'physical', sort: 'added', genre: 'Sci-Fi', tag: 'fav' },
    async (url) => {
      addedUrls.push(url);
      const parsed = new URL(url, 'https://onshelf.local');
      assert.equal(parsed.searchParams.get('sort'), 'added');
      assert.equal(parsed.searchParams.get('q'), 'dune');
      assert.equal(parsed.searchParams.get('ownership'), 'owned');
      assert.equal(parsed.searchParams.get('format'), 'physical');
      assert.equal(parsed.searchParams.get('genre'), 'Sci-Fi');
      assert.equal(parsed.searchParams.get('tag'), 'fav');
      const limit = Number(parsed.searchParams.get('limit'));
      const offset = Number(parsed.searchParams.get('offset'));
      return { works: addedDataset.slice(offset, offset + limit), total: addedDataset.length };
    },
    { pageSize: 60 }
  );
  assert.equal(addedUrls.length, 3);
  assert.equal(addedRes.works.length, 125);
});

test('fetchAllWorksPages rejects loudly on partial failure, empty mid-stream page, total drift, bad payload, and abort', async () => {
  // Page 2 fails -> never returns page 1 as complete
  await assert.rejects(
    fetchAllWorksPages(
      { ownership: 'owned' },
      async (url) => {
        const offset = Number(new URL(url, 'https://onshelf.local').searchParams.get('offset'));
        if (offset > 0) throw new Error('network down');
        return { works: Array.from({ length: 60 }, (_, i) => ({ id: `w${i}` })), total: 120 };
      },
      { pageSize: 60 }
    ),
    /network down/
  );

  // Empty page before reaching expectedTotal
  await assert.rejects(
    fetchAllWorksPages(
      {},
      async (url) => {
        const offset = Number(new URL(url, 'https://onshelf.local').searchParams.get('offset'));
        return offset === 0
          ? { works: Array.from({ length: 60 }, (_, i) => ({ id: `w${i}` })), total: 120 }
          : { works: [], total: 120 };
      },
      { pageSize: 60 }
    ),
    /Loaded 60 of 120/
  );

  // Total changed mid-stream
  await assert.rejects(
    fetchAllWorksPages(
      {},
      async (url) => {
        const offset = Number(new URL(url, 'https://onshelf.local').searchParams.get('offset'));
        return offset === 0
          ? { works: Array.from({ length: 60 }, (_, i) => ({ id: `w${i}` })), total: 120 }
          : { works: Array.from({ length: 59 }, (_, i) => ({ id: `w${60 + i}` })), total: 119 };
      },
      { pageSize: 60 }
    ),
    /changed while loading/
  );

  // Unchanged total with overlapping pages (e.g. background enrichment reordering sort=updated)
  await assert.rejects(
    fetchAllWorksPages(
      { sort: 'updated' },
      async (url) => {
        const offset = Number(new URL(url, 'https://onshelf.local').searchParams.get('offset'));
        return offset === 0
          ? { works: [{ id: 'A' }, { id: 'B' }], total: 4 }
          : { works: [{ id: 'B' }, { id: 'C' }], total: 4 };
      },
      { pageSize: 2 }
    ),
    /overlapping books/
  );

  // Duplicate ID within the first page (total unchanged)
  await assert.rejects(
    fetchAllWorksPages(
      {},
      async () => ({ works: [{ id: 'A' }, { id: 'A' }], total: 2 }),
      { pageSize: 2 }
    ),
    /overlapping books/
  );

  // Invalid payload
  await assert.rejects(
    fetchAllWorksPages({}, async () => ({ works: null, total: 5 })),
    /incomplete response/
  );

  // Aborted signal stops immediately
  const ac = new AbortController();
  ac.abort();
  await assert.rejects(
    fetchAllWorksPages({}, async () => ({ works: [], total: 0 }), { signal: ac.signal }),
    (err) => err.name === 'AbortError'
  );
});

function deferred() {
  let resolve, reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

test('normalizeTagKey trims and applies SQLite ASCII-only case folding', () => {
  assert.equal(normalizeTagKey('  Comfort Read  '), 'comfort read');
  assert.equal(normalizeTagKey('SCI-FI'), 'sci-fi');
  assert.equal(normalizeTagKey('CAFÉ'), 'cafÉ');
  assert.equal(normalizeTagKey('café'), 'café');
  assert.notEqual(normalizeTagKey('CAFÉ'), normalizeTagKey('café'));
  assert.equal(normalizeTagKey(''), '');
  assert.equal(normalizeTagKey(null), '');
});

test('parseTagsResponse validates payloads, preserves order, and rejects malformed data loudly', () => {
  assert.deepEqual(parseTagsResponse({ tags: [] }), []);
  assert.deepEqual(
    parseTagsResponse({
      tags: [
        { label: ' Comfort Read ', count: 4 },
        { label: 're-read', count: 2.9 }
      ]
    }),
    [
      { label: 'Comfort Read', count: 4 },
      { label: 're-read', count: 2 }
    ]
  );

  for (const bad of [
    null,
    undefined,
    {},
    { tags: null },
    { tags: 'cozy' },
    { tags: [null] },
    { tags: [{ label: '   ', count: 1 }] },
    { tags: [{ label: 42, count: 1 }] },
    { tags: [{ label: 'cozy', count: -1 }] },
    { tags: [{ label: 'cozy', count: NaN }] },
    { tags: [{ label: 'cozy', count: '3' }] }
  ]) {
    assert.throws(() => parseTagsResponse(bad), /invalid tags response/i);
  }
});

test('buildMultiTagSelectorState distinguishes loading, empty, ready, error, equivalent, and unavailable tags', () => {
  // Initial loading state never marks deep-linked tag unavailable.
  const loadingState = buildMultiTagSelectorState({ activeTags: ['comfort'], loading: true, loaded: false });
  assert.equal(loadingState.status, 'loading');
  assert.deepEqual(loadingState.availableOptions, []);
  assert.equal(loadingState.hasUnavailable, false);
  assert.deepEqual(loadingState.selectedItems, [
    { value: 'comfort', label: 'comfort', unavailable: false, reason: 'loading', text: 'comfort (loading…)' }
  ]);
  assert.equal(loadingState.statusMessage, 'Loading tags…');

  // Genuine empty response with and without active URL tag.
  const emptyClean = buildMultiTagSelectorState({ tags: [], loading: false, loaded: true });
  assert.equal(emptyClean.status, 'empty');
  assert.deepEqual(emptyClean.availableOptions, []);
  assert.deepEqual(emptyClean.selectedItems, []);
  assert.equal(emptyClean.hasUnavailable, false);
  assert.equal(emptyClean.statusMessage, 'No tags indexed yet');

  const emptyWithTag = buildMultiTagSelectorState({ tags: [], activeTags: ['gone'], loading: false, loaded: true });
  assert.equal(emptyWithTag.status, 'empty');
  assert.deepEqual(emptyWithTag.availableOptions, []);
  assert.equal(emptyWithTag.hasUnavailable, true);
  assert.deepEqual(emptyWithTag.selectedItems, [
    { value: 'gone', label: 'gone', unavailable: true, reason: 'unavailable', text: 'gone (unavailable)' }
  ]);
  assert.equal(emptyWithTag.labelByKey.gone, 'gone');
  assert.equal(emptyWithTag.unavailableMap.gone, true);

  // Populated response: selected tag matched case/whitespace-insensitively and omitted from availableOptions.
  const fetched = [
    { label: 'Comfort Read', count: 5 },
    { label: 'Re-Read', count: 2 },
    { label: 'café', count: 1 }
  ];
  const matched = buildMultiTagSelectorState({
    tags: fetched,
    activeTags: ['  COMFORT READ  '],
    loading: false,
    loaded: true
  });
  assert.equal(matched.status, 'ready');
  assert.deepEqual(matched.availableOptions, [
    { value: 'Re-Read', label: 'Re-Read', count: 2, text: 'Re-Read (2)' },
    { value: 'café', label: 'café', count: 1, text: 'café (1)' }
  ]);
  assert.deepEqual(matched.selectedItems, [
    { value: 'COMFORT READ', label: 'Comfort Read', unavailable: false, reason: '', text: 'Comfort Read' }
  ]);
  assert.equal(matched.hasUnavailable, false);
  assert.equal(matched.labelByKey['comfort read'], 'Comfort Read');
  assert.equal(matched.statusMessage, '');

  // Unavailable deep-linked tag (including non-ASCII case mismatch under SQLite rules).
  const unavailable = buildMultiTagSelectorState({
    tags: fetched,
    activeTags: ['CAFÉ'],
    loading: false,
    loaded: true
  });
  assert.equal(unavailable.status, 'ready');
  assert.equal(unavailable.availableOptions.length, 3);
  assert.equal(unavailable.hasUnavailable, true);
  assert.deepEqual(unavailable.selectedItems, [
    { value: 'CAFÉ', label: 'CAFÉ', unavailable: true, reason: 'unavailable', text: 'CAFÉ (unavailable)' }
  ]);
  assert.equal(unavailable.statusMessage, 'Selected tag unavailable');

  // Error state drops stale options and labels active filter unverified (not unavailable).
  const errored = buildMultiTagSelectorState({
    tags: fetched,
    activeTags: ['Comfort Read'],
    loading: false,
    loaded: true,
    error: 'Service unavailable'
  });
  assert.equal(errored.status, 'error');
  assert.deepEqual(errored.availableOptions, []);
  assert.equal(errored.hasUnavailable, false);
  assert.deepEqual(errored.selectedItems, [
    { value: 'Comfort Read', label: 'Comfort Read', unavailable: false, reason: 'error', text: 'Comfort Read (unverified)' }
  ]);
  assert.equal(errored.statusMessage, 'Could not load tags');
  assert.equal(errored.error, 'Service unavailable');
});

test('loadPersonalTags handles refresh, malformed payloads, errors, retry, stale responses, and cancel', async () => {
  const latest = createLatestRequest();
  let state = { tags: [], loading: true, loaded: false, error: '' };
  const activeTags = ['favorites'];

  // Initial success.
  const first = deferred();
  const p1 = loadPersonalTags(latest, () => first.promise, (next) => { state = next; });
  assert.equal(state.loading, true);
  first.resolve({ tags: [{ label: 'Favorites', count: 3 }] });
  await p1;
  assert.equal(buildMultiTagSelectorState({ ...state, activeTags }).selectedItems[0].label, 'Favorites');

  // Failed refresh clears prior options instead of showing stale labels, while keeping activeTags intact.
  const failing = deferred();
  const p2 = loadPersonalTags(latest, () => failing.promise, (next) => { state = next; });
  assert.deepEqual(state.tags, []);
  assert.equal(state.loading, true);
  failing.reject(new Error('HTTP 503'));
  await p2;
  const errView = buildMultiTagSelectorState({ ...state, activeTags });
  assert.equal(errView.status, 'error');
  assert.equal(errView.error, 'HTTP 503');
  assert.deepEqual(errView.availableOptions, []);
  assert.equal(errView.selectedItems[0].text, 'favorites (unverified)');

  // Malformed payload surfaces error rather than claiming empty library.
  await loadPersonalTags(latest, async () => ({ tags: null }), (next) => { state = next; });
  assert.equal(buildMultiTagSelectorState({ ...state, activeTags }).status, 'error');

  // Retry succeeds with empty list -> genuinely empty and active tag is now unavailable.
  await loadPersonalTags(latest, async () => ({ tags: [] }), (next) => { state = next; });
  const emptyView = buildMultiTagSelectorState({ ...state, activeTags });
  assert.equal(emptyView.status, 'empty');
  assert.equal(emptyView.hasUnavailable, true);

  // Stale success and stale error cannot overwrite a newer refresh.
  const oldReq = deferred();
  const newReq = deferred();
  const pOld = loadPersonalTags(latest, () => oldReq.promise, (next) => { state = next; });
  const pNew = loadPersonalTags(latest, () => newReq.promise, (next) => { state = next; });
  newReq.resolve({ tags: [{ label: 'Current', count: 1 }] });
  await pNew;
  oldReq.resolve({ tags: [{ label: 'Other Account Secret', count: 9 }] });
  await pOld;
  assert.deepEqual(state.tags, [{ label: 'Current', count: 1 }]);
  assert.equal(state.error, '');

  const oldErr = deferred();
  const goodReq = deferred();
  const pOldErr = loadPersonalTags(latest, () => oldErr.promise, (next) => { state = next; });
  const pGood = loadPersonalTags(latest, () => goodReq.promise, (next) => { state = next; });
  goodReq.resolve({ tags: [{ label: 'Fresh', count: 2 }] });
  await pGood;
  oldErr.reject(new Error('stale failure'));
  await pOldErr;
  assert.deepEqual(state.tags, [{ label: 'Fresh', count: 2 }]);
  assert.equal(state.error, '');

  // Cancel (unmount / account switch) aborts signal and blocks late response from leaking options.
  let aborted = false;
  const late = deferred();
  const pLate = loadPersonalTags(
    latest,
    (signal) => {
      signal.addEventListener('abort', () => { aborted = true; });
      return late.promise;
    },
    (next) => { state = next; }
  );
  latest.cancel();
  assert.equal(aborted, true);
  late.resolve({ tags: [{ label: 'Leaked Tag', count: 7 }] });
  await pLate;
  assert.deepEqual(state.tags, []);
});

test('buildWorksUrl encodes special-character tags alongside other filters and Up Next', () => {
  const url = buildWorksUrl({
    q: 'dune',
    reading_state: 'up_next',
    format: 'audiobook',
    sort: 'title',
    genre: 'Sci-Fi',
    authorId: 'auth_1',
    seriesId: 'ser_2',
    tag: ' sci-fi / space&time+1 #fav '
  });
  const parsed = new URL(url, 'https://onshelf.local');
  assert.equal(parsed.searchParams.get('tag'), 'sci-fi / space&time+1 #fav');
  assert.equal(parsed.searchParams.get('ownership'), 'owned');
  assert.equal(parsed.searchParams.get('reading_state'), 'up_next');
  assert.equal(parsed.searchParams.get('sort'), 'up_next');
  assert.equal(parsed.searchParams.get('format'), 'audiobook');
  assert.equal(parsed.searchParams.get('genre'), 'Sci-Fi');
  assert.equal(parsed.searchParams.get('author_id'), 'auth_1');
  assert.equal(parsed.searchParams.get('series_id'), 'ser_2');
  assert.equal(parsed.searchParams.get('q'), 'dune');
});

test('impression filters compose in buildWorksUrl, active counts, chips, removal, hasActiveShelfFilters, and describeShelfFilters', () => {
  const impressionParams = {
    mood: 'tense',
    pace: 'slow',
    worked: 'atmosphere',
    dragged: 'pacing',
    dnf_reason: 'wrong_time',
    keep: 'one_and_done'
  };

  for (const [key, value] of Object.entries(impressionParams)) {
    assert.equal(hasActiveShelfFilters({ [key]: value }), true);
    const singleUrl = new URL(buildWorksUrl({ [key]: value }), 'https://onshelf.local');
    assert.equal(singleUrl.searchParams.get(key), value);

    const singleState = buildShelfFilterState({ [key]: value });
    assert.equal(singleState.panelActiveCount, 1);
    assert.equal(singleState.activeCount, 1);
    assert.equal(singleState.chips.length, 1);
    assert.equal(singleState.chips[0].key, key);
    assert.deepEqual(singleState.chips[0].clearPatch, { [key]: '' });
  }

  // Invalid impression values are omitted from URLs, counts, and chips.
  const badUrl = new URL(buildWorksUrl({ mood: 'bogus', pace: 'warp', keep: 'nope' }), 'https://onshelf.local');
  assert.equal(badUrl.searchParams.has('mood'), false);
  assert.equal(badUrl.searchParams.has('pace'), false);
  assert.equal(badUrl.searchParams.has('keep'), false);
  assert.equal(hasActiveShelfFilters({ mood: 'bogus' }), false);

  // Full composition with every existing Shelf filter and sort.
  const fullUrl = new URL(
    buildWorksUrl({
      q: 'dune',
      ownership: 'owned',
      reading_state: 'dnf',
      format: 'physical',
      sort: 'rating',
      genre: 'Science Fiction',
      authorId: 'auth_1',
      seriesId: 'ser_2',
      tag: 'favorites',
      ...impressionParams
    }),
    'https://onshelf.local'
  );
  assert.equal(fullUrl.searchParams.get('q'), 'dune');
  assert.equal(fullUrl.searchParams.get('ownership'), 'owned');
  assert.equal(fullUrl.searchParams.get('reading_state'), 'dnf');
  assert.equal(fullUrl.searchParams.get('format'), 'physical');
  assert.equal(fullUrl.searchParams.get('sort'), 'rating');
  assert.equal(fullUrl.searchParams.get('genre'), 'Science Fiction');
  assert.equal(fullUrl.searchParams.get('author_id'), 'auth_1');
  assert.equal(fullUrl.searchParams.get('series_id'), 'ser_2');
  assert.equal(fullUrl.searchParams.get('tag'), 'favorites');
  for (const [key, value] of Object.entries(impressionParams)) {
    assert.equal(fullUrl.searchParams.get(key), value);
  }

  // Chip metadata, active counts, unavailable marking, and description.
  const fullState = buildShelfFilterState({
    ownership: 'owned',
    reading_state: 'dnf',
    format: 'audiobook',
    sort: 'title',
    ...impressionParams,
    impressionUnavailable: { dnf_reason: true }
  });
  assert.equal(fullState.panelActiveCount, 10); // 2 axes + format + sort + 6 impressions
  assert.equal(fullState.activeCount, 10);
  assert.equal(fullState.showClearAll, true);
  assert.deepEqual(
    fullState.chips.filter((c) => c.key in impressionParams).map((c) => [c.key, c.label, c.value, c.unavailable, c.clearPatch]),
    [
      ['mood', 'Mood', 'Tense', false, { mood: '' }],
      ['pace', 'Pace', 'Slow', false, { pace: '' }],
      ['worked', 'Worked', 'Atmosphere', false, { worked: '' }],
      ['dragged', 'Dragged', 'Pacing', false, { dragged: '' }],
      ['dnf_reason', 'DNF reason', 'Wrong time', true, { dnf_reason: '' }],
      ['keep', 'Keep', 'One and done', false, { keep: '' }]
    ]
  );
  assert.equal(
    fullState.chips.find((c) => c.key === 'dnf_reason').ariaLabel,
    'Clear unavailable dnf reason filter Wrong time'
  );
  assert.equal(formatImpressionLabel('one_and_done'), 'One and done');
  assert.equal(
    describeShelfFilters({ ownership: 'owned', reading_state: 'dnf', dnf_reason: 'wrong_time', keep: 'unhaul' }),
    'Owned · DNF · DNF reason: Wrong time · Keep: Unhaul'
  );

  // Removing one impression filter via applyShelfFilterPatch preserves all other filters.
  const removed = applyShelfFilterPatch(
    { ownership: 'owned', reading_state: 'dnf', format: 'physical', tag: 'fav', ...impressionParams },
    { worked: '' }
  );
  assert.equal(removed.worked, '');
  assert.equal(removed.mood, 'tense');
  assert.equal(removed.keep, 'one_and_done');
  assert.equal(removed.format, 'physical');
  assert.deepEqual(removed.tag, ['fav']);
});

test('parseImpressionFacetsResponse validates every dimension and rejects malformed payloads loudly', () => {
  const valid = {
    mood: [{ label: 'dark', count: 4 }],
    pace: [{ label: 'slow', count: 2.8 }],
    worked: [{ label: 'writing', count: 3 }],
    dragged: [],
    dnf_reason: [{ label: 'wrong_time', count: 1 }],
    keep: [{ label: 'reread', count: 5 }]
  };
  const parsed = parseImpressionFacetsResponse(valid);
  assert.deepEqual(parsed.pace, [{ label: 'slow', count: 2 }]);
  assert.deepEqual(parsed.dragged, []);

  for (const bad of [
    null,
    {},
    { ...valid, mood: null },
    { ...valid, keep: 'reread' },
    { ...valid, dnf_reason: [{ label: '', count: 1 }] },
    { ...valid, worked: [{ label: 'writing', count: -1 }] },
    { ...valid, pace: [{ label: 'slow', count: '2' }] }
  ]) {
    assert.throws(() => parseImpressionFacetsResponse(bad), /invalid impression facets response/i);
  }
});

test('buildImpressionSelectorState and loadImpressionFacets cover loading, empty, ready, error, unavailable, retry, and cancel', async () => {
  const moodField = { key: 'mood', label: 'Mood', allText: 'All moods', emptyText: 'No moods recorded yet' };
  const sampleFacets = {
    mood: [{ label: 'dark', count: 4 }],
    pace: [],
    worked: [],
    dragged: [],
    dnf_reason: [],
    keep: []
  };

  const loadingView = buildImpressionSelectorState(moodField, { loading: true, activeValue: 'dark' });
  assert.equal(loadingView.status, 'loading');
  assert.deepEqual(loadingView.options, []);
  assert.equal(loadingView.unavailableOption.reason, 'loading');

  const readyView = buildImpressionSelectorsState({
    facets: sampleFacets,
    filters: { mood: 'dark', dnf_reason: 'wrong_time' },
    loaded: true
  });
  assert.equal(readyView.status, 'ready');
  assert.equal(readyView.hasAny, true);
  assert.equal(readyView.unavailable.mood, false);
  assert.equal(readyView.unavailable.dnf_reason, true);
  assert.deepEqual(readyView.selectors.find((s) => s.key === 'mood').options, [
    { value: 'dark', label: 'Dark', count: 4, text: 'Dark (4)' }
  ]);
  assert.equal(readyView.selectors.find((s) => s.key === 'dnf_reason').status, 'empty');

  const emptyAll = buildImpressionSelectorsState({ facets: emptyImpressionFacets(), loaded: true });
  assert.equal(emptyAll.status, 'empty');
  assert.equal(emptyAll.hasAny, false);

  // Error clears prior options in loader and marks active filter unverified.
  const latest = createLatestRequest();
  let state = { facets: emptyImpressionFacets(), loading: true, loaded: false, error: '' };

  await loadImpressionFacets(latest, async () => sampleFacets, (next) => { state = next; });
  assert.equal(state.facets.mood.length, 1);

  const failing = deferred();
  const pFail = loadImpressionFacets(latest, () => failing.promise, (next) => { state = next; });
  assert.deepEqual(state.facets, emptyImpressionFacets());
  failing.reject(new Error('HTTP 500'));
  await pFail;
  const erroredView = buildImpressionSelectorsState({ ...state, filters: { mood: 'dark' } });
  assert.equal(erroredView.status, 'error');
  assert.equal(erroredView.error, 'HTTP 500');
  assert.deepEqual(erroredView.selectors.find((s) => s.key === 'mood').options, []);
  assert.equal(erroredView.selectors.find((s) => s.key === 'mood').unavailableOption.reason, 'error');

  // Cancel prevents late response from leaking stale options.
  let aborted = false;
  const late = deferred();
  const pLate = loadImpressionFacets(
    latest,
    (signal) => {
      signal.addEventListener('abort', () => { aborted = true; });
      return late.promise;
    },
    (next) => { state = next; }
  );
  latest.cancel();
  assert.equal(aborted, true);
  late.resolve(sampleFacets);
  await pLate;
  assert.deepEqual(state.facets, emptyImpressionFacets());
});

test('shelfRefreshTarget preserves loaded depth with at least one full page', () => {
  assert.equal(shelfRefreshTarget(0), SHELF_PAGE_SIZE);
  assert.equal(shelfRefreshTarget(12), SHELF_PAGE_SIZE);
  assert.equal(shelfRefreshTarget(60), 60);
  assert.equal(shelfRefreshTarget(180), 180);
  assert.equal(shelfRefreshTarget(620), 620);
  assert.equal(shelfRefreshTarget(-5), SHELF_PAGE_SIZE);
});

test('fetchWorksUpTo preserves pagination depth in place across single and multi-chunk refreshes', async () => {
  // Depth <= 500 uses a single request carrying all filters and sort.
  const singleDataset = Array.from({ length: 240 }, (_, i) => ({ id: `w${i}` }));
  const singleCalls = [];
  const single = await fetchWorksUpTo(
    { q: 'dune', ownership: 'owned', reading_state: 'tbr', sort: 'rating', tag: 'fav' },
    180,
    async (url) => {
      singleCalls.push(url);
      const parsed = new URL(url, 'https://onshelf.local');
      assert.equal(parsed.searchParams.get('q'), 'dune');
      assert.equal(parsed.searchParams.get('ownership'), 'owned');
      assert.equal(parsed.searchParams.get('reading_state'), 'tbr');
      assert.equal(parsed.searchParams.get('sort'), 'rating');
      assert.equal(parsed.searchParams.get('tag'), 'fav');
      const limit = Number(parsed.searchParams.get('limit'));
      const offset = Number(parsed.searchParams.get('offset'));
      return { works: singleDataset.slice(offset, offset + limit), total: singleDataset.length };
    }
  );
  assert.equal(singleCalls.length, 1);
  assert.equal(new URL(singleCalls[0], 'https://onshelf.local').searchParams.get('limit'), '180');
  assert.equal(single.works.length, 180);
  assert.equal(single.total, 240);

  // Depth > 500 chunks at MAX_SHELF_PAGE_SIZE (500).
  const deepDataset = Array.from({ length: 700 }, (_, i) => ({ id: `d${i}` }));
  const deepCalls = [];
  const deep = await fetchWorksUpTo(
    { sort: 'title' },
    620,
    async (url) => {
      deepCalls.push(url);
      const parsed = new URL(url, 'https://onshelf.local');
      const limit = Number(parsed.searchParams.get('limit'));
      const offset = Number(parsed.searchParams.get('offset'));
      return { works: deepDataset.slice(offset, offset + limit), total: deepDataset.length };
    }
  );
  assert.equal(deepCalls.length, 2);
  assert.equal(new URL(deepCalls[0], 'https://onshelf.local').searchParams.get('limit'), String(MAX_SHELF_PAGE_SIZE));
  assert.equal(new URL(deepCalls[0], 'https://onshelf.local').searchParams.get('offset'), '0');
  assert.equal(new URL(deepCalls[1], 'https://onshelf.local').searchParams.get('limit'), '120');
  assert.equal(new URL(deepCalls[1], 'https://onshelf.local').searchParams.get('offset'), String(MAX_SHELF_PAGE_SIZE));
  assert.equal(deep.works.length, 620);
  assert.equal(deep.works[619].id, 'd619');
  assert.equal(deep.total, 700);

  // Stops early when a mutation shrinks filtered total below the previous depth.
  const shrunk = await fetchWorksUpTo(
    { reading_state: 'tbr' },
    180,
    async () => ({ works: Array.from({ length: 40 }, (_, i) => ({ id: `s${i}` })), total: 40 })
  );
  assert.equal(shrunk.works.length, 40);
  assert.equal(shrunk.total, 40);

  // Fails loudly on malformed payloads and honors AbortSignal.
  await assert.rejects(
    fetchWorksUpTo({}, 60, async () => ({ works: null, total: 10 })),
    /incomplete response/
  );
  const ac = new AbortController();
  ac.abort();
  await assert.rejects(
    fetchWorksUpTo({}, 60, async () => ({ works: [], total: 0 }), { signal: ac.signal }),
    (err) => err.name === 'AbortError'
  );
});

test('canStartShelfAppend blocks pagination appends while an in-place refresh is pending', () => {
  const base = { queueMode: false, loading: false, loadingMore: false, refreshing: false, loadError: '', loadedCount: 60, total: 180 };
  assert.equal(canStartShelfAppend(base), true);
  assert.equal(canStartShelfAppend({ ...base, refreshing: true }), false);
  assert.equal(canStartShelfAppend({ ...base, loadingMore: true }), false);
  assert.equal(canStartShelfAppend({ ...base, loading: true }), false);
  assert.equal(canStartShelfAppend({ ...base, queueMode: true }), false);
  assert.equal(canStartShelfAppend({ ...base, loadError: 'boom' }), false);
  assert.equal(canStartShelfAppend({ ...base, loadedCount: 180, total: 180 }), false);
});

test('structured filters build API queries, chips, counts, clear patches, and handle validation honestly', () => {
  const url = new URL(
    buildWorksUrl({
      title: ' Wizard ',
      author_name: ' Le Guin ',
      authorId: 'auth_4',
      genre: ['Fantasy', 'Sci-Fi', 'fantasy'],
      tag: ['Cozy', 'standalone', 'cozy'],
      length: 'short',
      min_pages: '100',
      max_pages: '299',
      min_duration_minutes: '60',
      max_duration_minutes: '479',
      min_rating: '4.25',
      max_rating: '5.0',
      rated: 'true'
    }),
    'https://onshelf.local'
  );
  assert.equal(url.searchParams.get('title'), 'Wizard');
  assert.equal(url.searchParams.get('author'), 'Le Guin');
  assert.equal(url.searchParams.get('author_id'), 'auth_4');
  assert.deepEqual(url.searchParams.getAll('genre'), ['Fantasy', 'Sci-Fi']);
  assert.deepEqual(url.searchParams.getAll('tag'), ['Cozy', 'standalone']);
  assert.equal(url.searchParams.get('length'), 'short');
  assert.equal(url.searchParams.get('min_pages'), '100');
  assert.equal(url.searchParams.get('max_pages'), '299');
  assert.equal(url.searchParams.get('min_duration_minutes'), '60');
  assert.equal(url.searchParams.get('max_duration_minutes'), '479');
  assert.equal(url.searchParams.get('min_rating'), '4.25');
  assert.equal(url.searchParams.get('max_rating'), '5');
  assert.equal(url.searchParams.get('rated'), 'true');

  // Active-filter count and individual chip clear patches for every new filter.
  const state = buildShelfFilterState({
    title: 'Wizard',
    author_name: 'Le Guin',
    genre: ['Fantasy', 'Sci-Fi'],
    genreLabels: { fantasy: 'Fantasy', 'sci-fi': 'Sci-Fi' },
    tag: ['Cozy', 'gone'],
    tagLabels: { cozy: 'Cozy', gone: 'gone' },
    tagUnavailable: { cozy: false, gone: true },
    length: 'medium',
    min_pages: '300',
    max_pages: '499',
    min_duration_minutes: '480',
    max_duration_minutes: '899',
    rated: 'true',
    min_rating: '4.5',
    max_rating: '5'
  });
  assert.equal(state.panelActiveCount, 14);
  assert.equal(state.activeCount, 14);
  assert.equal(state.showClearAll, true);
  assert.deepEqual(
    state.chips.map((c) => [c.key, c.label, c.value, c.clearPatch]),
    [
      ['title', 'Title', '“Wizard”', { title: '' }],
      ['author_name', 'Author', 'Le Guin', { author_name: '' }],
      ['genre:fantasy', 'Genre', 'Fantasy', { genre: ['Sci-Fi'] }],
      ['genre:sci-fi', 'Genre', 'Sci-Fi', { genre: ['Fantasy'] }],
      ['tag:cozy', 'Tag', 'Cozy', { tag: ['gone'] }],
      ['tag:gone', 'Tag', 'gone', { tag: ['Cozy'] }],
      ['length', 'Length', 'Medium', { length: '' }],
      ['min_pages', 'Min pages', '300', { min_pages: '' }],
      ['max_pages', 'Max pages', '499', { max_pages: '' }],
      ['min_duration_minutes', 'Min audio', '480 min', { min_duration_minutes: '' }],
      ['max_duration_minutes', 'Max audio', '899 min', { max_duration_minutes: '' }],
      ['rated', 'Rating', 'Rated', { rated: '' }],
      ['min_rating', 'Min rating', '4.5', { min_rating: '' }],
      ['max_rating', 'Max rating', '5.0', { max_rating: '' }]
    ]
  );
  assert.equal(state.chips.find((c) => c.key === 'tag:gone').unavailable, true);

  // hasActiveShelfFilters and hasStructuredShelfFilters detect each new constraint.
  for (const patch of [
    { title: 'Dune' },
    { author_name: 'Herbert' },
    { length: 'long' },
    { min_pages: '200' },
    { max_pages: '400' },
    { min_duration_minutes: '120' },
    { max_duration_minutes: '600' },
    { min_rating: '4' },
    { max_rating: '4.75' },
    { rated: 'false' }
  ]) {
    assert.equal(hasActiveShelfFilters(patch), true);
    assert.equal(hasStructuredShelfFilters(patch), true);
  }
  assert.equal(hasStructuredShelfFilters({ q: 'dune', genre: ['Fantasy'] }), false);

  // applyShelfFilterPatch avoids creating contradictory rated=false + bounds from UI clicks.
  const withRating = applyShelfFilterPatch({ min_rating: '4', max_rating: '5' }, { rated: 'false' });
  assert.equal(withRating.rated, 'false');
  assert.equal(withRating.min_rating, '');
  assert.equal(withRating.max_rating, '');
  const clearedUnrated = applyShelfFilterPatch({ rated: 'false' }, { min_rating: '3.5' });
  assert.equal(clearedUnrated.rated, '');
  assert.equal(clearedUnrated.min_rating, '3.5');

  // validateStructuredFilters flags contradictory valid URL inputs honestly.
  assert.deepEqual(validateStructuredFilters({ min_pages: '500', max_pages: '200' }), [
    'Minimum pages cannot exceed maximum pages.'
  ]);
  assert.deepEqual(validateStructuredFilters({ min_duration_minutes: '900', max_duration_minutes: '300' }), [
    'Minimum audio duration cannot exceed maximum audio duration.'
  ]);
  assert.deepEqual(validateStructuredFilters({ min_rating: '4.5', max_rating: '3' }), [
    'Minimum rating cannot exceed maximum rating.'
  ]);
  assert.deepEqual(validateStructuredFilters({ rated: 'false', min_rating: '4' }), [
    'Unrated cannot be combined with a minimum or maximum rating.'
  ]);
  assert.deepEqual(validateStructuredFilters({ min_pages: '300', max_pages: '300', min_rating: '4', max_rating: '4', rated: 'true' }), []);

  // Multi-select list helpers and selector view models.
  assert.deepEqual(addFilterListValue(['Fantasy'], 'fantasy', normalizeGenreKey), ['Fantasy']);
  assert.deepEqual(addFilterListValue(['Fantasy'], 'Sci-Fi', normalizeGenreKey), ['Fantasy', 'Sci-Fi']);
  assert.deepEqual(removeFilterListValue(['Fantasy', 'Sci-Fi'], 'FANTASY', normalizeGenreKey), ['Sci-Fi']);

  const genreView = buildMultiGenreSelectorState({
    genres: [
      { label: 'Fantasy', count: 12 },
      { label: 'Sci-Fi', count: 8 }
    ],
    activeGenres: ['fantasy', 'Missing'],
    loaded: true
  });
  assert.equal(genreView.status, 'ready');
  assert.deepEqual(genreView.availableOptions.map((o) => o.value), ['Sci-Fi']);
  assert.equal(genreView.selectedItems[0].label, 'Fantasy');
  assert.equal(genreView.selectedItems[0].unavailable, false);
  assert.equal(genreView.selectedItems[1].unavailable, true);
  assert.equal(genreView.selectedItems[1].text, 'Missing (unavailable)');

  const tagView = buildMultiTagSelectorState({
    tags: [{ label: 'Comfort Read', count: 3 }],
    activeTags: ['COMFORT READ'],
    error: 'HTTP 503'
  });
  assert.equal(tagView.status, 'error');
  assert.deepEqual(tagView.availableOptions, []);
  assert.equal(tagView.selectedItems[0].text, 'COMFORT READ (unverified)');

  assert.match(lengthBucketHint('physical'), /300–499 pp/);
  assert.match(lengthBucketHint('audiobook'), /8–<15h/);
  assert.match(lengthBucketHint('all'), /pp or/);
  assert.equal(
    describeShelfFilters({
      title: 'Earthsea',
      author_name: 'Le Guin',
      genre: ['Fantasy', 'YA'],
      tag: ['cozy', 'classic'],
      length: 'short',
      min_pages: '150',
      min_rating: '4.5',
      rated: 'true'
    }),
    'All books · Title: “Earthsea” · Author: Le Guin · Genre: Fantasy, YA · Tag: cozy, classic · Length: Short · Min pages: 150 · Rating: Rated · Min rating: 4.5'
  );
});

test('buildFacetUrl scopes /genres and /tags with /works params and omits all', () => {
  assert.equal(buildFacetUrl('genres'), '/api/v1/genres');
  assert.equal(buildFacetUrl('tags'), '/api/v1/tags');
  assert.equal(buildFacetUrl('genres', { reading_state: 'all', ownership: 'all' }), '/api/v1/genres');
  assert.equal(buildFacetUrl('tags', { reading_state: 'all', ownership: 'all' }), '/api/v1/tags');
  assert.equal(buildFacetUrl('genres', { reading_state: 'tbr' }), '/api/v1/genres?reading_state=tbr');
  assert.equal(buildFacetUrl('tags', { reading_state: 'tbr', ownership: 'not_owned' }), '/api/v1/tags?reading_state=tbr&ownership=not_owned');
  assert.equal(buildFacetUrl('genres', { ownership: 'OWNED' }), '/api/v1/genres?ownership=owned');
  assert.equal(buildFacetUrl('tags', { reading_state: 'bogus', ownership: 'bogus' }), '/api/v1/tags');
  assert.throws(() => buildFacetUrl('authors'), /Unknown facet endpoint/);
});

test('TBR sort options/labels and year sort label match backend contract', () => {
  assert.deepEqual(
    TBR_SORT_OPTIONS.map((o) => [o.value, o.label]),
    [
      ['added', 'Date added'],
      ['title', 'Title (A–Z)'],
      ['author', 'Author (A–Z)'],
      ['updated', 'Recently updated'],
      ['year', 'Published year']
    ]
  );
  assert.equal(TBR_SORT_LABELS.year, 'Published year');
  assert.equal(buildWorksUrl({ reading_state: 'tbr', sort: 'year' }), `/api/v1/works?reading_state=tbr&sort=year&limit=${SHELF_PAGE_SIZE}&offset=0`);
  assert.equal(describeShelfFilters({ reading_state: 'tbr', sort: 'year' }), 'TBR · Sort: Published year');
  const yearChip = buildShelfFilterState({ sort: 'year' });
  assert.equal(yearChip.chips[0].value, 'Published year');
});

test('tbrEmptyState distinguishes empty TBR, empty Wishlist, and filtered no-matches', () => {
  const emptyTbr = tbrEmptyState();
  assert.equal(emptyTbr.kind, 'empty_tbr');
  assert.equal(emptyTbr.title, 'Your TBR is empty');
  assert.equal(emptyTbr.ctaLabel, '+ Add a book');
  assert.equal(tbrEmptyState({ ownership: 'all', sort: 'title' }).kind, 'empty_tbr');

  const emptyWishlist = tbrEmptyState({ ownership: 'not_owned' });
  assert.equal(emptyWishlist.kind, 'empty_wishlist');
  assert.equal(emptyWishlist.title, 'No wishlist books');
  assert.equal(emptyWishlist.ctaLabel, '');
  assert.equal(tbrEmptyState({ ownership: 'not_owned', format: 'physical' }).kind, 'empty_wishlist');

  const noMatches = tbrEmptyState({ q: 'Dune' });
  assert.equal(noMatches.kind, 'no_matches');
  assert.equal(noMatches.title, 'No TBR books match these filters');
  assert.equal(noMatches.ctaLabel, 'Clear filters');
  assert.equal(tbrEmptyState({ ownership: 'owned' }).kind, 'no_matches');
  assert.equal(tbrEmptyState({ ownership: 'not_owned', q: 'Dune' }).kind, 'no_matches');
  assert.equal(tbrEmptyState({ ownership: 'not_owned', genre: ['Fantasy'] }).kind, 'no_matches');
  assert.equal(tbrEmptyState({ ownership: 'not_owned', tag: ['summer'] }).kind, 'no_matches');
  assert.equal(tbrEmptyState({ format: 'audiobook' }).kind, 'no_matches');
});
