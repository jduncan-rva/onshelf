import test from 'node:test';
import assert from 'node:assert/strict';
import {
  DEFAULT_SHELF_FILTERS,
  PRIMARY_NAV_ITEMS,
  SHELF_FILTERS,
  SHELF_FORMAT_FILTERS,
  SHELF_SORTS,
  defaultRoute,
  formatRoute,
  isEditableTarget,
  parseRoute,
  sameRoute,
  viewLabel,
  viewTitle
} from './route.mjs';

function fromHref(href, options) {
  const url = new URL(href, 'https://onshelf.local');
  return parseRoute({ pathname: url.pathname, search: url.search }, options);
}

test('PRIMARY_NAV_ITEMS defines exactly the five primary views without import or settings', () => {
  assert.deepEqual(
    PRIMARY_NAV_ITEMS.map((item) => item.id),
    ['shelf', 'scan', 'series', 'authors', 'stats']
  );
});

test('parseRoute and formatRoute round-trip every primary view', () => {
  const cases = [
    { pathname: '/', expectedView: 'shelf', canonical: '/shelf' },
    { pathname: '/shelf', expectedView: 'shelf', canonical: '/shelf' },
    { pathname: '/scan', expectedView: 'scan', canonical: '/scan' },
    { pathname: '/series', expectedView: 'series', canonical: '/series' },
    { pathname: '/authors', expectedView: 'authors', canonical: '/authors' },
    { pathname: '/stats', expectedView: 'stats', canonical: '/stats' }
  ];

  for (const c of cases) {
    const parsed = parseRoute({ pathname: c.pathname, search: '' });
    assert.equal(parsed.view, c.expectedView);
    assert.equal(parsed.book, null);
    assert.deepEqual(parsed.filters, DEFAULT_SHELF_FILTERS);
    assert.equal('settingsSection' in parsed, false);

    const formatted = formatRoute(parsed);
    assert.equal(formatted, c.canonical);
    assert.deepEqual(fromHref(formatted), parsed);
  }
});

test('parseRoute and formatRoute round-trip all settings sections and enforce admin fallback', () => {
  const sections = [
    { path: '/settings', section: 'personal' },
    { path: '/settings/data', section: 'data' },
    { path: '/settings/household', section: 'household' }
  ];

  for (const s of sections) {
    const parsed = parseRoute({ pathname: s.path, search: '' });
    assert.equal(parsed.view, 'settings');
    assert.equal(parsed.settingsSection, s.section);
    assert.equal(formatRoute(parsed), s.path);
    assert.deepEqual(fromHref(formatRoute(parsed)), parsed);
  }

  const household = parseRoute({ pathname: '/settings/household', search: '?book=wrk_42' });
  assert.equal(household.settingsSection, 'household');
  assert.equal(formatRoute(household), '/settings/household?book=wrk_42');
});

test('shelf filters parse, normalize, omit defaults, and round-trip', () => {
  const parsed = parseRoute({
    pathname: '/shelf',
    search: '?q=Dune&filter=tbr&format=audiobook&sort=title&genre=Sci-Fi&author=auth_7&tag=comfort+read&series=ser_1'
  });
  assert.deepEqual(parsed, {
    view: 'shelf',
    filters: {
      q: 'Dune',
      filter: 'tbr',
      format: 'audiobook',
      sort: 'title',
      genre: 'Sci-Fi',
      author: 'auth_7',
      tag: 'comfort read',
      series: 'ser_1'
    },
    book: null
  });
  const href = formatRoute(parsed);
  assert.equal(href, '/shelf?q=Dune&filter=tbr&format=audiobook&sort=title&genre=Sci-Fi&author=auth_7&tag=comfort+read&series=ser_1');
  assert.deepEqual(fromHref(href), parsed);

  // Every valid filter, format filter, and sort enum survives round-trip.
  for (const f of SHELF_FILTERS) {
    const r = fromHref(formatRoute({ view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS, filter: f }, book: null }));
    assert.equal(r.filters.filter, f);
  }
  for (const fmt of SHELF_FORMAT_FILTERS) {
    const formatted = formatRoute({ view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS, format: fmt }, book: null });
    assert.equal(formatted, fmt === 'all' ? '/shelf' : `/shelf?format=${fmt}`);
    assert.equal(fromHref(formatted).filters.format, fmt);
  }
  for (const s of SHELF_SORTS) {
    const r = fromHref(formatRoute({ view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS, sort: s }, book: null }));
    assert.equal(r.filters.sort, s);
  }

  // Case-insensitive format normalization and omission of default 'all'.
  assert.equal(parseRoute({ pathname: '/shelf', search: '?format=PHYSICAL' }).filters.format, 'physical');
  assert.equal(parseRoute({ pathname: '/shelf', search: '?format=all' }).filters.format, 'all');
  assert.equal(formatRoute(parseRoute({ pathname: '/shelf', search: '?format=all' })), '/shelf');
  assert.equal(parseRoute({ pathname: '/shelf', search: '?format=bogus' }).filters.format, 'all');
  assert.equal(parseRoute({ pathname: '/stats', search: '?format=audiobook' }).filters.format, 'all');

  // Default values are omitted from formatted URLs.
  assert.equal(
    formatRoute({ view: 'shelf', filters: { q: '  ', filter: 'all', sort: '', genre: '', author: '', tag: '   ' }, book: null }),
    '/shelf'
  );
  // Explicit sort=added round-trips alone and alongside other filters/search.
  const explicitAdded = parseRoute({
    pathname: '/shelf',
    search: '?q=Dune&filter=owned&format=physical&sort=added&genre=Sci-Fi&author=auth_7&tag=re-read&series=ser_1&book=wrk_3'
  });
  assert.equal(explicitAdded.filters.sort, 'added');
  assert.equal(
    formatRoute(explicitAdded),
    '/shelf?q=Dune&filter=owned&format=physical&sort=added&genre=Sci-Fi&author=auth_7&tag=re-read&series=ser_1&book=wrk_3'
  );
  assert.deepEqual(fromHref(formatRoute(explicitAdded)), explicitAdded);
  assert.equal(
    formatRoute({ view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS, sort: 'added' }, book: null }),
    '/shelf?sort=added'
  );
  assert.equal(parseRoute({ pathname: '/stats', search: '?sort=added' }).filters.sort, '');

  // Explicit sort=updated round-trips so it overrides relevance during text search.
  const explicitUpdated = parseRoute({ pathname: '/shelf', search: '?q=Dune&sort=updated' });
  assert.equal(explicitUpdated.filters.sort, 'updated');
  assert.equal(formatRoute(explicitUpdated), '/shelf?q=Dune&sort=updated');
  assert.equal(
    formatRoute({ view: 'shelf', filters: { ...explicitUpdated.filters, q: '' }, book: null }),
    '/shelf?sort=updated'
  );
  assert.equal(
    formatRoute({ view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS, filter: 'tbr', sort: 'title' }, book: null }),
    '/shelf?filter=tbr&sort=title'
  );
  assert.equal(
    formatRoute(parseRoute({ pathname: '/shelf', search: '?filter=up_next' })),
    '/shelf?filter=up_next'
  );
  assert.equal(
    formatRoute(parseRoute({ pathname: '/shelf', search: '?filter=unowned_tbr' })),
    '/shelf?filter=unowned_tbr'
  );
  assert.deepEqual(
    parseRoute({ pathname: '/shelf', search: '?filter=unowned_tbr&sort=title' }).filters,
    { ...DEFAULT_SHELF_FILTERS, filter: 'unowned_tbr', sort: 'title' }
  );
  assert.equal(parseRoute({ pathname: '/stats', search: '?filter=unowned_tbr' }).filters.filter, 'all');
  assert.equal(
    formatRoute(parseRoute({ pathname: '/shelf', search: '?tag=+re-read+' })),
    '/shelf?tag=re-read'
  );
});

test('encoded, case-variant, and unavailable tags round-trip while preserving other Shelf filters', () => {
  const specialTag = 'sci-fi / space&time+1 #café';
  const encodedHref = `/shelf?q=Dune&filter=up_next&format=physical&sort=rating&genre=Sci-Fi&author=auth_7&tag=${encodeURIComponent(specialTag)}&series=ser_1&book=wrk_9`;
  const parsed = fromHref(encodedHref);
  assert.equal(parsed.filters.tag, specialTag);
  assert.equal(parsed.filters.filter, 'up_next');
  assert.equal(parsed.filters.format, 'physical');
  assert.equal(parsed.filters.sort, 'rating');
  assert.equal(parsed.filters.genre, 'Sci-Fi');
  assert.equal(parsed.filters.author, 'auth_7');
  assert.equal(parsed.filters.series, 'ser_1');
  assert.equal(parsed.filters.q, 'Dune');
  assert.equal(parsed.book, 'wrk_9');

  const roundTripped = fromHref(formatRoute(parsed));
  assert.deepEqual(roundTripped, parsed);

  // Leading/trailing whitespace trims without altering case or special characters.
  const caseVariant = parseRoute({ pathname: '/shelf', search: '?tag=%20%20COMFORT%20READ%20%20&filter=tbr&genre=Fantasy' });
  assert.deepEqual(caseVariant.filters, {
    ...DEFAULT_SHELF_FILTERS,
    tag: 'COMFORT READ',
    filter: 'tbr',
    genre: 'Fantasy'
  });

  // Clearing only the tag preserves every other filter; setting another filter preserves the tag.
  const clearedTag = { ...parsed, filters: { ...parsed.filters, tag: '' } };
  assert.deepEqual(fromHref(formatRoute(clearedTag)).filters, {
    ...parsed.filters,
    tag: ''
  });
  const updatedFilter = { ...caseVariant, filters: { ...caseVariant.filters, format: 'audiobook', sort: 'title' } };
  assert.equal(fromHref(formatRoute(updatedFilter)).filters.tag, 'COMFORT READ');
  assert.equal(fromHref(formatRoute(updatedFilter)).filters.format, 'audiobook');
  assert.equal(fromHref(formatRoute(updatedFilter)).filters.sort, 'title');

  // Clearing series, format, or sort individually preserves all other Shelf filters including Up Next.
  const clearedSeries = { ...parsed, filters: { ...parsed.filters, series: '' } };
  assert.deepEqual(fromHref(formatRoute(clearedSeries)).filters, { ...parsed.filters, series: '' });

  const clearedFormat = { ...parsed, filters: { ...parsed.filters, format: 'all' } };
  assert.deepEqual(fromHref(formatRoute(clearedFormat)).filters, { ...parsed.filters, format: 'all' });

  const clearedSort = { ...parsed, filters: { ...parsed.filters, sort: '' } };
  assert.deepEqual(fromHref(formatRoute(clearedSort)).filters, { ...parsed.filters, sort: '' });

  // Resetting all filters clears sort too and returns canonical /shelf.
  assert.equal(formatRoute({ view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS }, book: null }), '/shelf');
});

test('?book works on top of any view and round-trips cleanly', () => {
  const urls = [
    '/shelf?book=wrk_1',
    '/shelf?filter=owned_unread&sort=rating&book=wrk_2',
    '/scan?book=wrk_3',
    '/series?book=wrk_4',
    '/authors?book=wrk_5',
    '/stats?book=wrk_6',
    '/settings?book=wrk_7',
    '/settings/data?book=wrk_8',
    '/settings/household?book=wrk_9'
  ];

  for (const href of urls) {
    const parsed = fromHref(href);
    assert.ok(parsed.book && parsed.book.startsWith('wrk_'));
    assert.equal(formatRoute(parsed), href);
    assert.deepEqual(fromHref(formatRoute(parsed)), parsed);
  }
});

test('invalid and unknown paths, enum values, trailing slashes, and stray params are sanitized', () => {
  // Unknown paths fall back to shelf.
  for (const badPath of ['/unknown', '/import', '/settings/bogus', '/a/b/c', '']) {
    const parsed = parseRoute({ pathname: badPath, search: '' });
    assert.deepEqual(parsed, defaultRoute());
    assert.equal(formatRoute(parsed), '/shelf');
  }

  // Trailing slashes normalize cleanly.
  assert.equal(parseRoute({ pathname: '/series/', search: '' }).view, 'series');
  assert.equal(parseRoute({ pathname: '/settings/data/', search: '' }).settingsSection, 'data');

  // Invalid filter/sort values and unknown query params drop cleanly.
  const messy = parseRoute({
    pathname: '/shelf',
    search: '?filter=not_a_status&sort=random&q=%20%20&book=%20&sso_error=cancelled&utm=1'
  });
  assert.deepEqual(messy, defaultRoute());
  assert.equal(formatRoute(messy), '/shelf');

  // Shelf filters on non-shelf views are ignored and not formatted.
  const onStats = parseRoute({ pathname: '/stats', search: '?filter=tbr&sort=title&author=a1&tag=favorites&book=wrk_9' });
  assert.equal(onStats.view, 'stats');
  assert.deepEqual(onStats.filters, DEFAULT_SHELF_FILTERS);
  assert.equal(onStats.book, 'wrk_9');
  assert.equal(formatRoute(onStats), '/stats?book=wrk_9');

  // Missing/null inputs do not throw.
  assert.deepEqual(parseRoute(null), defaultRoute());
  assert.deepEqual(parseRoute({}), defaultRoute());
  assert.equal(formatRoute(null), '/shelf');
  assert.equal(formatRoute({ view: 'bogus' }), '/shelf');
});

test('sameRoute compares canonical routes regardless of raw representation', () => {
  const a = parseRoute({ pathname: '/', search: '?filter=all' });
  const b = parseRoute({ pathname: '/shelf', search: '' });
  assert.equal(sameRoute(a, b), true);
  assert.equal(sameRoute(a, parseRoute({ pathname: '/shelf', search: '?sort=updated' })), false);
  assert.equal(sameRoute(a, parseRoute({ pathname: '/shelf', search: '?filter=tbr' })), false);
});

test('viewLabel and viewTitle produce consistent titles for every view and settings section', () => {
  const cases = [
    [{ view: 'shelf' }, 'Shelf', 'Shelf · OnShelf'],
    [{ view: 'scan' }, 'Scan & Check', 'Scan & Check · OnShelf'],
    [{ view: 'series' }, 'Series', 'Series · OnShelf'],
    [{ view: 'authors' }, 'Authors', 'Authors · OnShelf'],
    [{ view: 'stats' }, 'Stats', 'Stats · OnShelf'],
    [{ view: 'settings', settingsSection: 'personal' }, 'Settings', 'Settings · OnShelf'],
    [{ view: 'settings', settingsSection: 'data' }, 'Import & Export', 'Import & Export · OnShelf'],
    [{ view: 'settings', settingsSection: 'household' }, 'Household', 'Household · OnShelf'],
    [null, 'Shelf', 'Shelf · OnShelf']
  ];

  for (const [route, label, title] of cases) {
    assert.equal(viewLabel(route), label);
    assert.equal(viewTitle(route), title);
  }
});

test('isEditableTarget detects form controls and contenteditable elements', () => {
  assert.equal(isEditableTarget({ tagName: 'INPUT' }), true);
  assert.equal(isEditableTarget({ tagName: 'textarea' }), true);
  assert.equal(isEditableTarget({ tagName: 'SELECT' }), true);
  assert.equal(isEditableTarget({ tagName: 'DIV', isContentEditable: true }), true);
  assert.equal(isEditableTarget({ tagName: 'SPAN', closest: () => ({}) }), true);
  assert.equal(isEditableTarget({ tagName: 'BUTTON', isContentEditable: false, closest: () => null }), false);
  assert.equal(isEditableTarget(null), false);
});
