import test from 'node:test';
import assert from 'node:assert/strict';
import {
  CATALOG_MODES,
  DEFAULT_SHELF_FILTERS,
  PRIMARY_NAV_ITEMS,
  SETTINGS_SECTIONS,
  SHELF_FORMAT_FILTERS,
  SHELF_OWNERSHIP_FILTERS,
  SHELF_PROVIDER_FILTERS,
  SHELF_READING_STATES,
  SHELF_SORTS,
  TBR_DEFAULT_SORT,
  TBR_SORTS,
  catalogModeRoute,
  defaultRoute,
  defaultShelfFilters,
  effectiveTbrSort,
  formatRoute,
  isCatalogView,
  isEditableTarget,
  isWishlistFilters,
  navItemIdForView,
  enforceRouteAccess,
  normalizeRoute,
  normalizeShelfFilters,
  normalizeTbrFilters,
  parseRoute,
  sameRoute,
  stepIncomingScanQuery,
  viewLabel,
  viewTitle
} from './route.mjs';

function fromHref(href, options) {
  const url = new URL(href, 'https://onshelf.local');
  return parseRoute({ pathname: url.pathname, search: url.search }, options);
}

test('PRIMARY_NAV_ITEMS defines five primary views with Reading as the landing view', () => {
  assert.deepEqual(
    PRIMARY_NAV_ITEMS.map((item) => ({ id: item.id, label: item.label, path: item.path })),
    [
      { id: 'reading', label: 'Reading', path: '/' },
      { id: 'tbr', label: 'TBR', path: '/tbr' },
      { id: 'scan', label: 'Scan', path: '/scan' },
      { id: 'catalog', label: 'Catalog', path: '/shelf' },
      { id: 'stats', label: 'Stats', path: '/stats' }
    ]
  );
  for (const item of PRIMARY_NAV_ITEMS) assert.equal(item.shortLabel, item.label);
});

test('"/" is the Reading view and round-trips with ?book=; /shelf stays Catalog Books', () => {
  assert.deepEqual(parseRoute({ pathname: '/', search: '' }), { view: 'reading', filters: defaultShelfFilters(), book: null });
  assert.deepEqual(defaultRoute(), parseRoute({ pathname: '/', search: '' }));
  assert.equal(formatRoute(defaultRoute()), '/');
  assert.equal(viewLabel(defaultRoute()), 'Reading');
  assert.equal(viewTitle({ view: 'reading' }), 'Reading · OnShelf');
  assert.equal(navItemIdForView('reading'), 'reading');

  const withBook = fromHref('/?book=wrk_1');
  assert.deepEqual(withBook, { view: 'reading', filters: defaultShelfFilters(), book: 'wrk_1' });
  assert.equal(formatRoute(withBook), '/?book=wrk_1');
  assert.deepEqual(fromHref(formatRoute(withBook)), withBook);

  assert.equal(parseRoute({ pathname: '/shelf', search: '' }).view, 'shelf');
  assert.equal(navItemIdForView(parseRoute({ pathname: '/shelf', search: '' }).view), 'catalog');
});

test('CATALOG_MODES, isCatalogView, navItemIdForView, and catalogModeRoute manage catalog navigation', () => {
  assert.deepEqual(CATALOG_MODES, [
    { view: 'shelf', label: 'Books' },
    { view: 'series', label: 'Series' },
    { view: 'authors', label: 'Authors' }
  ]);

  assert.equal(isCatalogView('shelf'), true);
  assert.equal(isCatalogView('series'), true);
  assert.equal(isCatalogView('authors'), true);
  assert.equal(isCatalogView('tbr'), false);
  assert.equal(isCatalogView('scan'), false);
  assert.equal(isCatalogView('stats'), false);
  assert.equal(isCatalogView('settings'), false);
  assert.equal(isCatalogView(null), false);

  assert.equal(navItemIdForView('shelf'), 'catalog');
  assert.equal(navItemIdForView('series'), 'catalog');
  assert.equal(navItemIdForView('authors'), 'catalog');
  assert.equal(navItemIdForView('tbr'), 'tbr');
  assert.equal(navItemIdForView('scan'), 'scan');
  assert.equal(navItemIdForView('stats'), 'stats');
  assert.equal(navItemIdForView('settings'), 'settings');

  const fromShelf = catalogModeRoute(
    {
      view: 'shelf',
      filters: { ...DEFAULT_SHELF_FILTERS, q: '  Earthsea  ', ownership: 'owned', sort: 'title', genre: ['Fantasy'] },
      book: 'wrk_1'
    },
    'series'
  );
  assert.deepEqual(fromShelf, {
    view: 'series',
    filters: { ...DEFAULT_SHELF_FILTERS, q: 'Earthsea' },
    book: null
  });
  assert.equal('author' in fromShelf, false);

  const fromAuthorDetail = catalogModeRoute(
    {
      view: 'authors',
      filters: { ...DEFAULT_SHELF_FILTERS, q: 'Le Guin' },
      author: 'auth_9',
      book: 'wrk_2'
    },
    'authors'
  );
  assert.deepEqual(fromAuthorDetail, {
    view: 'authors',
    filters: { ...DEFAULT_SHELF_FILTERS, q: 'Le Guin' },
    book: null
  });
  assert.equal('author' in fromAuthorDetail, false);

  assert.deepEqual(catalogModeRoute(null, 'shelf'), { view: 'shelf', filters: defaultShelfFilters(), book: null });
  assert.deepEqual(catalogModeRoute({ filters: { q: 'Dune' } }, 'bogus'), {
    view: 'shelf',
    filters: { ...DEFAULT_SHELF_FILTERS, q: 'Dune' },
    book: null
  });
});

test('?q= round-trips on /series and /authors while excluding other shelf params', () => {
  const series = parseRoute({
    pathname: '/series',
    search: '?q=%20Earthsea%20&ownership=owned&sort=title&genre=Fantasy&book=wrk_4'
  });
  assert.deepEqual(series, {
    view: 'series',
    filters: { ...DEFAULT_SHELF_FILTERS, q: 'Earthsea' },
    book: 'wrk_4'
  });
  assert.equal(formatRoute(series), '/series?q=Earthsea&book=wrk_4');
  assert.deepEqual(fromHref(formatRoute(series)), series);

  assert.equal(
    formatRoute({ view: 'series', filters: { ...DEFAULT_SHELF_FILTERS, q: '   ', ownership: 'owned' }, book: null }),
    '/series'
  );

  const authors = parseRoute({
    pathname: '/authors',
    search: '?q=Le+Guin&author=auth_9&ownership=owned&tag=fav&book=wrk_5'
  });
  assert.deepEqual(authors, {
    view: 'authors',
    filters: { ...DEFAULT_SHELF_FILTERS, q: 'Le Guin' },
    author: 'auth_9',
    book: 'wrk_5'
  });
  assert.equal(formatRoute(authors), '/authors?q=Le+Guin&author=auth_9&book=wrk_5');
  assert.deepEqual(fromHref(formatRoute(authors)), authors);

  const authorsSearchOnly = parseRoute({ pathname: '/authors', search: '?q=Butler' });
  assert.equal(formatRoute(authorsSearchOnly), '/authors?q=Butler');
  assert.equal('author' in authorsSearchOnly, false);

  // Non-catalog views still ignore ?q=.
  const stats = parseRoute({ pathname: '/stats', search: '?q=Dune' });
  assert.equal(stats.filters.q, '');
  assert.equal(formatRoute(stats), '/stats');
});

test('/scan?q= parses, trims, omits empty q, ignores shelf params, and round-trips with and without book', () => {
  const bare = parseRoute({ pathname: '/scan', search: '?q=%20dune%20&ownership=owned&sort=title&genre=Sci-Fi' });
  assert.deepEqual(bare, {
    view: 'scan',
    filters: { ...DEFAULT_SHELF_FILTERS, q: 'dune' },
    book: null
  });
  assert.equal(formatRoute(bare), '/scan?q=dune');
  assert.deepEqual(fromHref(formatRoute(bare)), bare);

  const withBook = parseRoute({ pathname: '/scan', search: '?q=Dune+Messiah&book=wrk_3&format=audiobook' });
  assert.deepEqual(withBook, {
    view: 'scan',
    filters: { ...DEFAULT_SHELF_FILTERS, q: 'Dune Messiah' },
    book: 'wrk_3'
  });
  assert.equal(formatRoute(withBook), '/scan?q=Dune+Messiah&book=wrk_3');
  assert.deepEqual(fromHref(formatRoute(withBook)), withBook);

  // Empty and whitespace-only q are omitted cleanly (with and without book).
  assert.equal(formatRoute(parseRoute({ pathname: '/scan', search: '?q=' })), '/scan');
  assert.equal(formatRoute(parseRoute({ pathname: '/scan', search: '?q=%20%20' })), '/scan');
  assert.equal(formatRoute({ view: 'scan', filters: { ...DEFAULT_SHELF_FILTERS, q: '   ' }, book: null }), '/scan');
  assert.equal(formatRoute({ view: 'scan', filters: { ...DEFAULT_SHELF_FILTERS, q: '   ' }, book: 'wrk_3' }), '/scan?book=wrk_3');
  assert.equal(
    sameRoute(parseRoute({ pathname: '/scan', search: '' }), parseRoute({ pathname: '/scan', search: '?q=%20%20' })),
    true
  );
  assert.equal(
    sameRoute(parseRoute({ pathname: '/scan', search: '?q=dune' }), parseRoute({ pathname: '/scan', search: '?q=%20dune%20' })),
    true
  );
});

test('stepIncomingScanQuery runs once per unseen query, waits while paused, and never repeats after execution', () => {
  // Empty initial query does nothing.
  let cur = stepIncomingScanQuery(null, '', false);
  assert.deepEqual(cur, { state: { filled: '', executed: '' }, fill: false, run: false, query: '' });

  // Fresh /scan?q=dune fills and runs once.
  cur = stepIncomingScanQuery(cur.state, '  dune  ', false);
  assert.deepEqual(cur, { state: { filled: 'dune', executed: 'dune' }, fill: true, run: true, query: 'dune' });

  // Identical / whitespace-only route update does not refill or re-run.
  cur = stepIncomingScanQuery(cur.state, 'dune', false);
  assert.deepEqual(cur, { state: { filled: 'dune', executed: 'dune' }, fill: false, run: false, query: 'dune' });

  // Opening and closing Book Detail over an already-checked result never re-runs.
  cur = stepIncomingScanQuery(cur.state, 'dune', true);
  assert.equal(cur.fill, false);
  assert.equal(cur.run, false);
  cur = stepIncomingScanQuery(cur.state, 'dune', false);
  assert.equal(cur.fill, false);
  assert.equal(cur.run, false);

  // Reloading /scan?q=dune&book=wrk_3 fills while paused, waits, then runs once when Book Detail closes.
  cur = stepIncomingScanQuery({ filled: '', executed: '' }, 'dune', true);
  assert.deepEqual(cur, { state: { filled: 'dune', executed: '' }, fill: true, run: false, query: 'dune' });

  // Repeated paused update stays pending without refilling.
  cur = stepIncomingScanQuery(cur.state, 'dune', true);
  assert.deepEqual(cur, { state: { filled: 'dune', executed: '' }, fill: false, run: false, query: 'dune' });

  // Closing Book Detail runs the pending query exactly once.
  cur = stepIncomingScanQuery(cur.state, 'dune', false);
  assert.deepEqual(cur, { state: { filled: 'dune', executed: 'dune' }, fill: false, run: true, query: 'dune' });

  // Subsequent pause/unpause cycle still does not repeat.
  cur = stepIncomingScanQuery(cur.state, 'dune', true);
  assert.equal(cur.run, false);
  cur = stepIncomingScanQuery(cur.state, 'dune', false);
  assert.equal(cur.run, false);

  // Switching to a new query while paused fills immediately and runs once unpaused.
  cur = stepIncomingScanQuery(cur.state, 'foundation', true);
  assert.deepEqual(cur, { state: { filled: 'foundation', executed: '' }, fill: true, run: false, query: 'foundation' });
  cur = stepIncomingScanQuery(cur.state, 'foundation', false);
  assert.deepEqual(cur, { state: { filled: 'foundation', executed: 'foundation' }, fill: false, run: true, query: 'foundation' });

  // Clearing to /scan resets so revisiting /scan?q=dune runs again.
  cur = stepIncomingScanQuery(cur.state, '   ', false);
  assert.deepEqual(cur, { state: { filled: '', executed: '' }, fill: false, run: false, query: '' });
  cur = stepIncomingScanQuery(cur.state, 'dune', false);
  assert.equal(cur.fill, true);
  assert.equal(cur.run, true);
});

test('parseRoute and formatRoute round-trip every primary view', () => {
  const cases = [
    { pathname: '/', expectedView: 'reading', canonical: '/' },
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
  assert.deepEqual(SETTINGS_SECTIONS, ['personal', 'data', 'household', 'instance']);

  const sections = [
    { path: '/settings', section: 'personal' },
    { path: '/settings/data', section: 'data' },
    { path: '/settings/household', section: 'household' },
    { path: '/settings/instance', section: 'instance' }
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

  // Household stays family-admin-only, independent of instance admin status.
  assert.equal(enforceRouteAccess(household, true), household);
  assert.equal(enforceRouteAccess(household, true, false), household);
  assert.equal(enforceRouteAccess(household, true, true), household);
  for (const isInstanceAdmin of [undefined, false, true]) {
    const enforced = enforceRouteAccess(household, false, isInstanceAdmin);
    assert.equal(enforced.settingsSection, 'personal');
    assert.equal(enforced.book, 'wrk_42');
    assert.equal(formatRoute(enforced), '/settings?book=wrk_42');
  }

  const instance = parseRoute({ pathname: '/settings/instance', search: '?book=wrk_99' });
  assert.equal(instance.settingsSection, 'instance');
  assert.equal(formatRoute(instance), '/settings/instance?book=wrk_99');

  // Instance strictly requires is_instance_admin === true, independent of family role.
  assert.equal(enforceRouteAccess(instance, false, true), instance);
  assert.equal(enforceRouteAccess(instance, true, true), instance);
  for (const [isAdmin, isInstanceAdmin] of [
    [true, false],
    [false, false],
    [true, undefined],
    [false, undefined],
    [true, null],
    [true, 1],
    [true, 'true']
  ]) {
    const enforced = enforceRouteAccess(instance, isAdmin, isInstanceAdmin);
    assert.equal(enforced.settingsSection, 'personal');
    assert.equal(enforced.book, 'wrk_99');
    assert.equal(formatRoute(enforced), '/settings?book=wrk_99');
  }
  const omittedFlag = enforceRouteAccess(instance, true);
  assert.equal(omittedFlag.settingsSection, 'personal');
  assert.equal(omittedFlag.book, 'wrk_99');
  assert.equal(formatRoute(omittedFlag), '/settings?book=wrk_99');
});

test('parseRoute and formatRoute round-trip author detail routes', () => {
  const detail = parseRoute({ pathname: '/authors', search: '?author=auth_9' });
  assert.equal(detail.view, 'authors');
  assert.equal(detail.author, 'auth_9');
  assert.equal(detail.book, null);
  assert.equal(formatRoute(detail), '/authors?author=auth_9');
  assert.deepEqual(fromHref(formatRoute(detail)), detail);

  const withBook = parseRoute({ pathname: '/authors', search: '?author=auth_9&book=wrk_12' });
  assert.equal(withBook.author, 'auth_9');
  assert.equal(withBook.book, 'wrk_12');
  assert.equal(formatRoute(withBook), '/authors?author=auth_9&book=wrk_12');
  assert.deepEqual(fromHref(formatRoute(withBook)), withBook);
});

test('shelf two-axis filters parse, normalize, omit defaults, and round-trip', () => {
  const parsed = parseRoute({
    pathname: '/shelf',
    search: '?q=Dune&ownership=owned&reading_state=tbr&format=audiobook&sort=title&genre=Sci-Fi&author=auth_7&tag=comfort+read&series=ser_1'
  });
  assert.deepEqual(parsed, {
    view: 'shelf',
    filters: {
      ...DEFAULT_SHELF_FILTERS,
      q: 'Dune',
      ownership: 'owned',
      reading_state: 'tbr',
      format: 'audiobook',
      sort: 'title',
      genre: ['Sci-Fi'],
      author: 'auth_7',
      tag: ['comfort read'],
      series: 'ser_1'
    },
    book: null
  });
  const href = formatRoute(parsed);
  assert.equal(href, '/shelf?q=Dune&ownership=owned&reading_state=tbr&format=audiobook&sort=title&genre=Sci-Fi&author=auth_7&tag=comfort+read&series=ser_1');
  assert.deepEqual(fromHref(href), parsed);

  // Every valid ownership, reading_state, cross-axis pair, format filter, and sort enum survives round-trip.
  for (const ownership of SHELF_OWNERSHIP_FILTERS) {
    for (const reading_state of SHELF_READING_STATES) {
      const route = { view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS, ownership, reading_state }, book: null };
      const r = fromHref(formatRoute(route));
      assert.equal(r.filters.ownership, ownership);
      assert.equal(r.filters.reading_state, reading_state);
    }
  }
  assert.deepEqual(SHELF_FORMAT_FILTERS, ['all', 'physical', 'ebook', 'audiobook']);
  assert.deepEqual(SHELF_PROVIDER_FILTERS, ['all', 'kindle']);
  for (const fmt of SHELF_FORMAT_FILTERS) {
    const formatted = formatRoute({ view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS, format: fmt }, book: null });
    assert.equal(formatted, fmt === 'all' ? '/shelf' : `/shelf?ownership=owned&format=${fmt}`);
    const parsedFmt = fromHref(formatted);
    assert.equal(parsedFmt.filters.format, fmt);
    assert.equal(parsedFmt.filters.ownership, fmt === 'all' ? 'all' : 'owned');
  }
  for (const prov of SHELF_PROVIDER_FILTERS) {
    const formatted = formatRoute({ view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS, provider: prov }, book: null });
    assert.equal(formatted, prov === 'all' ? '/shelf' : `/shelf?ownership=owned&provider=${prov}`);
    const parsedProv = fromHref(formatted);
    assert.equal(parsedProv.filters.provider, prov);
    assert.equal(parsedProv.filters.ownership, prov === 'all' ? 'all' : 'owned');
  }
  const ebookKindle = parseRoute({ pathname: '/shelf', search: '?format=EBOOK&provider=KINDLE' });
  assert.deepEqual(ebookKindle.filters, {
    ...DEFAULT_SHELF_FILTERS,
    ownership: 'owned',
    format: 'ebook',
    provider: 'kindle'
  });
  assert.equal(formatRoute(ebookKindle), '/shelf?ownership=owned&format=ebook&provider=kindle');
  assert.deepEqual(fromHref(formatRoute(ebookKindle)), ebookKindle);
  assert.deepEqual(parseRoute({ pathname: '/shelf', search: '?ownership=not_owned&provider=kindle' }).filters, {
    ...DEFAULT_SHELF_FILTERS,
    ownership: 'not_owned',
    provider: 'all'
  });
  assert.equal(formatRoute(parseRoute({ pathname: '/shelf', search: '?ownership=not_owned&format=ebook&provider=kindle' })), '/shelf?ownership=not_owned');
  assert.equal(parseRoute({ pathname: '/shelf', search: '?provider=kobo' }).filters.provider, 'all');
  assert.equal(parseRoute({ pathname: '/stats', search: '?provider=kindle' }).filters.provider, 'all');
  for (const s of SHELF_SORTS) {
    const r = fromHref(formatRoute({ view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS, sort: s }, book: null }));
    assert.equal(r.filters.sort, s);
  }

  // Wishlist is strictly the live intersection of not_owned + tbr.
  assert.equal(isWishlistFilters({ ownership: 'not_owned', reading_state: 'tbr' }), true);
  assert.equal(isWishlistFilters({ ownership: 'owned', reading_state: 'tbr' }), false);
  assert.equal(isWishlistFilters({ ownership: 'all', reading_state: 'tbr' }), false);
  assert.equal(isWishlistFilters({ ownership: 'not_owned', reading_state: 'read' }), false);

  // Case-insensitive format normalization, scoping to Owned, and dropping stranded format on not_owned.
  assert.deepEqual(parseRoute({ pathname: '/shelf', search: '?format=PHYSICAL' }).filters, {
    ...DEFAULT_SHELF_FILTERS,
    ownership: 'owned',
    format: 'physical'
  });
  assert.deepEqual(parseRoute({ pathname: '/shelf', search: '?ownership=not_owned&format=physical' }).filters, {
    ...DEFAULT_SHELF_FILTERS,
    ownership: 'not_owned',
    format: 'all'
  });
  assert.equal(formatRoute(parseRoute({ pathname: '/shelf', search: '?ownership=not_owned&format=audiobook' })), '/shelf?ownership=not_owned');
  assert.equal(parseRoute({ pathname: '/shelf', search: '?format=all' }).filters.format, 'all');
  assert.equal(formatRoute(parseRoute({ pathname: '/shelf', search: '?format=all' })), '/shelf');
  assert.equal(parseRoute({ pathname: '/shelf', search: '?format=bogus' }).filters.format, 'all');
  assert.equal(parseRoute({ pathname: '/stats', search: '?format=audiobook' }).filters.format, 'all');

  // Case-insensitive axis normalization.
  assert.deepEqual(
    parseRoute({ pathname: '/shelf', search: '?ownership=NOT_OWNED&reading_state=READ' }).filters,
    { ...DEFAULT_SHELF_FILTERS, ownership: 'not_owned', reading_state: 'read' }
  );

  // Default values are omitted from formatted URLs.
  assert.equal(
    formatRoute({ view: 'shelf', filters: { q: '  ', ownership: 'all', reading_state: 'all', sort: '', genre: '', author: '', tag: '   ' }, book: null }),
    '/shelf'
  );
  // Explicit sort=added round-trips alone and alongside other filters/search.
  const explicitAdded = parseRoute({
    pathname: '/shelf',
    search: '?q=Dune&ownership=owned&format=physical&sort=added&genre=Sci-Fi&author=auth_7&tag=re-read&series=ser_1&book=wrk_3'
  });
  assert.equal(explicitAdded.filters.sort, 'added');
  assert.equal(
    formatRoute(explicitAdded),
    '/shelf?q=Dune&ownership=owned&format=physical&sort=added&genre=Sci-Fi&author=auth_7&tag=re-read&series=ser_1&book=wrk_3'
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
    formatRoute({ view: 'shelf', filters: { ...DEFAULT_SHELF_FILTERS, reading_state: 'tbr', sort: 'title' }, book: null }),
    '/shelf?reading_state=tbr&sort=title'
  );
  assert.equal(
    formatRoute(parseRoute({ pathname: '/shelf', search: '?reading_state=up_next' })),
    '/shelf?reading_state=up_next'
  );
  assert.equal(
    formatRoute(parseRoute({ pathname: '/shelf', search: '?ownership=not_owned&reading_state=tbr' })),
    '/shelf?ownership=not_owned&reading_state=tbr'
  );
  assert.equal(parseRoute({ pathname: '/stats', search: '?ownership=not_owned&reading_state=tbr' }).filters.ownership, 'all');
  assert.equal(parseRoute({ pathname: '/stats', search: '?ownership=not_owned&reading_state=tbr' }).filters.reading_state, 'all');
  assert.equal(
    formatRoute(parseRoute({ pathname: '/shelf', search: '?tag=+re-read+' })),
    '/shelf?tag=re-read'
  );
  assert.deepEqual(normalizeShelfFilters({ ownership: 'owned', reading_state: 'dnf' }), {
    ...DEFAULT_SHELF_FILTERS,
    ownership: 'owned',
    reading_state: 'dnf'
  });
});

test('legacy ?filter= links translate to equivalent canonical ownership and reading_state URLs', () => {
  const cases = [
    ['?filter=all', '/shelf', { ownership: 'all', reading_state: 'all' }],
    ['?filter=owned', '/shelf?ownership=owned', { ownership: 'owned', reading_state: 'all' }],
    ['?filter=owned_unread', '/shelf?ownership=owned&reading_state=unread', { ownership: 'owned', reading_state: 'unread' }],
    ['?filter=up_next', '/shelf?reading_state=up_next', { ownership: 'all', reading_state: 'up_next' }],
    ['?filter=tbr', '/shelf?reading_state=tbr', { ownership: 'all', reading_state: 'tbr' }],
    ['?filter=unowned_tbr', '/shelf?ownership=not_owned&reading_state=tbr', { ownership: 'not_owned', reading_state: 'tbr' }],
    ['?filter=unowned_tbr&sort=title', '/shelf?ownership=not_owned&reading_state=tbr&sort=title', { ownership: 'not_owned', reading_state: 'tbr', sort: 'title' }],
    ['?filter=reading', '/shelf?reading_state=reading', { ownership: 'all', reading_state: 'reading' }],
    ['?filter=read', '/shelf?reading_state=read', { ownership: 'all', reading_state: 'read' }],
    ['?filter=dnf', '/shelf?reading_state=dnf', { ownership: 'all', reading_state: 'dnf' }]
  ];

  for (const [search, canonical, expected] of cases) {
    const parsed = parseRoute({ pathname: '/shelf', search });
    assert.deepEqual(parsed.filters, { ...DEFAULT_SHELF_FILTERS, ...expected }, search);
    assert.equal(formatRoute(parsed), canonical, search);
    assert.deepEqual(fromHref(canonical), parsed, search);
  }

  // Explicit new axis params override the corresponding legacy axis.
  const overridden = parseRoute({ pathname: '/shelf', search: '?filter=unowned_tbr&ownership=owned' });
  assert.equal(overridden.filters.ownership, 'owned');
  assert.equal(overridden.filters.reading_state, 'tbr');
  assert.equal(formatRoute(overridden), '/shelf?ownership=owned&reading_state=tbr');

  // Legacy filter on non-shelf view is ignored.
  assert.deepEqual(parseRoute({ pathname: '/stats', search: '?filter=unowned_tbr' }).filters, DEFAULT_SHELF_FILTERS);
  // Stranded format with legacy unowned_tbr drops cleanly.
  assert.equal(formatRoute(parseRoute({ pathname: '/shelf', search: '?filter=unowned_tbr&format=physical' })), '/shelf?ownership=not_owned&reading_state=tbr');
});

test('encoded, case-variant, and unavailable tags round-trip while preserving other Shelf filters', () => {
  const specialTag = 'sci-fi / space&time+1 #café';
  const encodedHref = `/shelf?q=Dune&ownership=owned&reading_state=up_next&format=physical&sort=rating&genre=Sci-Fi&author=auth_7&tag=${encodeURIComponent(specialTag)}&series=ser_1&book=wrk_9`;
  const parsed = fromHref(encodedHref);
  assert.deepEqual(parsed.filters.tag, [specialTag]);
  assert.equal(parsed.filters.ownership, 'owned');
  assert.equal(parsed.filters.reading_state, 'up_next');
  assert.equal(parsed.filters.format, 'physical');
  assert.equal(parsed.filters.sort, 'rating');
  assert.deepEqual(parsed.filters.genre, ['Sci-Fi']);
  assert.equal(parsed.filters.author, 'auth_7');
  assert.equal(parsed.filters.series, 'ser_1');
  assert.equal(parsed.filters.q, 'Dune');
  assert.equal(parsed.book, 'wrk_9');

  const roundTripped = fromHref(formatRoute(parsed));
  assert.deepEqual(roundTripped, parsed);

  // Leading/trailing whitespace trims without altering case or special characters.
  const caseVariant = parseRoute({ pathname: '/shelf', search: '?tag=%20%20COMFORT%20READ%20%20&reading_state=tbr&genre=Fantasy' });
  assert.deepEqual(caseVariant.filters, {
    ...DEFAULT_SHELF_FILTERS,
    tag: ['COMFORT READ'],
    reading_state: 'tbr',
    genre: ['Fantasy']
  });

  // Clearing only the tag preserves every other filter; setting another filter preserves the tag.
  const clearedTag = { ...parsed, filters: { ...parsed.filters, tag: [] } };
  assert.deepEqual(fromHref(formatRoute(clearedTag)).filters, {
    ...parsed.filters,
    tag: []
  });
  const updatedFilter = { ...caseVariant, filters: { ...caseVariant.filters, format: 'audiobook', sort: 'title' } };
  assert.deepEqual(fromHref(formatRoute(updatedFilter)).filters.tag, ['COMFORT READ']);
  assert.equal(fromHref(formatRoute(updatedFilter)).filters.ownership, 'owned');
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
    '/shelf?ownership=owned&reading_state=unread&sort=rating&book=wrk_2',
    '/scan?book=wrk_3',
    '/series?book=wrk_4',
    '/authors?book=wrk_5',
    '/stats?book=wrk_6',
    '/settings?book=wrk_7',
    '/settings/data?book=wrk_8',
    '/settings/household?book=wrk_9',
    '/settings/instance?book=wrk_10'
  ];

  for (const href of urls) {
    const parsed = fromHref(href);
    assert.ok(parsed.book && parsed.book.startsWith('wrk_'));
    assert.equal(formatRoute(parsed), href);
    assert.deepEqual(fromHref(formatRoute(parsed)), parsed);
  }
});

test('invalid and unknown paths, enum values, trailing slashes, and stray params are sanitized', () => {
  // Unknown paths fall back to the default (Reading) route.
  for (const badPath of ['/unknown', '/import', '/settings/bogus', '/a/b/c', '']) {
    const parsed = parseRoute({ pathname: badPath, search: '' });
    assert.deepEqual(parsed, defaultRoute());
    assert.equal(formatRoute(parsed), '/');
  }

  // Trailing slashes normalize cleanly.
  assert.equal(parseRoute({ pathname: '/series/', search: '' }).view, 'series');
  assert.equal(parseRoute({ pathname: '/settings/data/', search: '' }).settingsSection, 'data');
  assert.equal(parseRoute({ pathname: '/settings/instance/', search: '' }).settingsSection, 'instance');

  // Invalid filter/sort values and unknown query params drop cleanly.
  const messy = parseRoute({
    pathname: '/shelf',
    search: '?filter=not_a_status&ownership=maybe&reading_state=later&sort=random&q=%20%20&book=%20&sso_error=cancelled&utm=1'
  });
  assert.deepEqual(messy, { view: 'shelf', filters: defaultShelfFilters(), book: null });
  assert.equal(formatRoute(messy), '/shelf');

  // Shelf filters on non-shelf views are ignored and not formatted.
  const onStats = parseRoute({ pathname: '/stats', search: '?ownership=owned&reading_state=tbr&sort=title&author=a1&tag=favorites&book=wrk_9' });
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
  const a = parseRoute({ pathname: '/shelf', search: '?filter=all' });
  const b = parseRoute({ pathname: '/shelf', search: '?ownership=all&reading_state=all' });
  assert.equal(sameRoute(a, b), true);
  assert.equal(sameRoute(parseRoute({ pathname: '/shelf', search: '?filter=unowned_tbr' }), parseRoute({ pathname: '/shelf', search: '?ownership=not_owned&reading_state=tbr' })), true);
  assert.equal(sameRoute(a, parseRoute({ pathname: '/shelf', search: '?sort=updated' })), false);
  assert.equal(sameRoute(a, parseRoute({ pathname: '/shelf', search: '?reading_state=tbr' })), false);
});

test('viewLabel and viewTitle produce consistent titles for every view and settings section', () => {
  const cases = [
    [{ view: 'reading' }, 'Reading', 'Reading · OnShelf'],
    [{ view: 'shelf' }, 'Catalog', 'Catalog · OnShelf'],
    [{ view: 'tbr' }, 'TBR', 'TBR · OnShelf'],
    [{ view: 'scan' }, 'Scan & Check', 'Scan & Check · OnShelf'],
    [{ view: 'series' }, 'Catalog', 'Catalog · OnShelf'],
    [{ view: 'authors' }, 'Catalog', 'Catalog · OnShelf'],
    [{ view: 'stats' }, 'Stats', 'Stats · OnShelf'],
    [{ view: 'settings', settingsSection: 'personal' }, 'Settings', 'Settings · OnShelf'],
    [{ view: 'settings', settingsSection: 'data' }, 'Import & Export', 'Import & Export · OnShelf'],
    [{ view: 'settings', settingsSection: 'household' }, 'Household', 'Household · OnShelf'],
    [{ view: 'settings', settingsSection: 'instance' }, 'Instance', 'Instance · OnShelf'],
    [null, 'Reading', 'Reading · OnShelf']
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

test('impression filters round-trip, normalize, sanitize invalid values, stay shelf-scoped, and compose', () => {
  const cases = [
    ['mood', 'dark'],
    ['pace', 'slow'],
    ['worked', 'atmosphere'],
    ['dragged', 'pacing'],
    ['dnf_reason', 'wrong_time'],
    ['keep', 'one_and_done']
  ];

  for (const [key, value] of cases) {
    const route = parseRoute({ pathname: '/shelf', search: `?${key}=${value.toUpperCase()}` });
    assert.equal(route.filters[key], value);
    const href = formatRoute(route);
    assert.equal(href, `/shelf?${key}=${value}`);
    assert.deepEqual(fromHref(href), route);

    // Non-shelf view ignores impression filters.
    const statsRoute = parseRoute({ pathname: '/stats', search: `?${key}=${value}` });
    assert.equal(statsRoute.filters[key], '');
    assert.equal(formatRoute(statsRoute), '/stats');
  }

  // All six compose with Ownership, Reading State, Format, Genre, Tag, Author, Series, Search, Sort, and book.
  const combined = parseRoute({
    pathname: '/shelf',
    search:
      '?q=Dune&ownership=owned&reading_state=dnf&format=audiobook&sort=rating&genre=Sci-Fi&author=auth_7&tag=re-read&series=ser_1&mood=tense&pace=medium&worked=writing&dragged=ending&dnf_reason=lost_interest&keep=unhaul&book=wrk_9'
  });
  assert.equal(combined.filters.mood, 'tense');
  assert.equal(combined.filters.pace, 'medium');
  assert.equal(combined.filters.worked, 'writing');
  assert.equal(combined.filters.dragged, 'ending');
  assert.equal(combined.filters.dnf_reason, 'lost_interest');
  assert.equal(combined.filters.keep, 'unhaul');
  const combinedHref = formatRoute(combined);
  assert.deepEqual(fromHref(combinedHref), combined);

  // Removing a single impression filter preserves all others.
  const withoutMood = { ...combined, filters: { ...combined.filters, mood: '' } };
  const withoutMoodParsed = fromHref(formatRoute(withoutMood));
  assert.equal(withoutMoodParsed.filters.mood, '');
  assert.equal(withoutMoodParsed.filters.pace, 'medium');
  assert.equal(withoutMoodParsed.filters.worked, 'writing');
  assert.equal(withoutMoodParsed.filters.dragged, 'ending');
  assert.equal(withoutMoodParsed.filters.dnf_reason, 'lost_interest');
  assert.equal(withoutMoodParsed.filters.keep, 'unhaul');
  assert.equal(withoutMoodParsed.filters.reading_state, 'dnf');

  // Invalid impression values are sanitized cleanly.
  const invalid = parseRoute({
    pathname: '/shelf',
    search: '?mood=bogus&pace=glacial&worked=font&dragged=cover&dnf_reason=aliens&keep=burn'
  });
  assert.deepEqual(invalid, { view: 'shelf', filters: defaultShelfFilters(), book: null });
  assert.equal(formatRoute(invalid), '/shelf');
});

test('structured filters round-trip repeated genre/tag, text, length, and rating params cleanly', () => {
  const href =
    '/shelf?title=Earthsea&author_name=Le+Guin&genre=Fantasy&genre=Sci-Fi&tag=cozy&tag=standalone&length=short&min_pages=120&max_pages=299&min_duration_minutes=60&max_duration_minutes=479&min_rating=4.25&max_rating=5&rated=true';
  const parsed = fromHref(href);
  assert.deepEqual(parsed.filters, {
    ...DEFAULT_SHELF_FILTERS,
    title: 'Earthsea',
    author_name: 'Le Guin',
    genre: ['Fantasy', 'Sci-Fi'],
    tag: ['cozy', 'standalone'],
    length: 'short',
    min_pages: '120',
    max_pages: '299',
    min_duration_minutes: '60',
    max_duration_minutes: '479',
    min_rating: '4.25',
    max_rating: '5',
    rated: 'true'
  });
  const formatted = formatRoute(parsed);
  assert.equal(formatted, href);
  assert.deepEqual(fromHref(formatted), parsed);

  // Deduplication keeps first spelling; SQLite ASCII-only folding keeps distinct non-ASCII case variants for tags.
  const deduped = parseRoute({
    pathname: '/shelf',
    search: '?genre=Fantasy&genre=fantasy&genre=+&tag=Cozy&tag=cozy&tag=caf%C3%A9&tag=CAF%C3%89'
  });
  assert.deepEqual(deduped.filters.genre, ['Fantasy']);
  assert.deepEqual(deduped.filters.tag, ['Cozy', 'café', 'CAFÉ']);

  // Invalid hand-edited values normalize away honestly.
  const sanitized = parseRoute({
    pathname: '/shelf',
    search: '?length=novella&min_pages=-5&max_pages=300.5&min_duration_minutes=1e3&max_duration_minutes=abc&min_rating=0&max_rating=4.3&rated=maybe'
  });
  assert.deepEqual(sanitized, { view: 'shelf', filters: defaultShelfFilters(), book: null });
  assert.equal(formatRoute(sanitized), '/shelf');

  // Case-insensitive valid length/rated and canonical rating/integer formatting.
  const normalized = parseRoute({
    pathname: '/shelf',
    search: '?length=MEDIUM&min_pages=0300&min_rating=4.50&max_rating=5.00&rated=FALSE'
  });
  assert.equal(normalized.filters.length, 'medium');
  assert.equal(normalized.filters.min_pages, '300');
  assert.equal(normalized.filters.min_rating, '4.5');
  assert.equal(normalized.filters.max_rating, '5');
  assert.equal(normalized.filters.rated, 'false');
  assert.equal(formatRoute(normalized), '/shelf?length=medium&min_pages=300&min_rating=4.5&max_rating=5&rated=false');

  // Non-shelf views ignore structured filters.
  const stats = parseRoute({
    pathname: '/stats',
    search: '?title=Dune&author_name=Herbert&genre=Sci-Fi&tag=fav&length=long&min_pages=500&min_rating=4&rated=true'
  });
  assert.deepEqual(stats.filters, DEFAULT_SHELF_FILTERS);
  assert.equal(formatRoute(stats), '/stats');
});

test('/tbr parses, formats, omits defaults, enforces TBR-only params, and preserves /shelf?reading_state=tbr', () => {
  // Bare /tbr and trailing slash implicitly set reading_state=tbr without serializing it.
  const bare = parseRoute({ pathname: '/tbr', search: '' });
  assert.deepEqual(bare, {
    view: 'tbr',
    filters: { ...DEFAULT_SHELF_FILTERS, reading_state: 'tbr' },
    book: null
  });
  assert.equal(formatRoute(bare), '/tbr');
  assert.equal(parseRoute({ pathname: '/tbr/', search: '' }).view, 'tbr');

  // Full allowed query params round-trip cleanly; reading_state is never serialized.
  const fullHref = '/tbr?q=Dune&ownership=owned&format=audiobook&sort=year&genre=Sci-Fi&genre=Classic&tag=cozy&tag=summer&book=wrk_42';
  const full = fromHref(fullHref);
  assert.deepEqual(full, {
    view: 'tbr',
    filters: {
      ...DEFAULT_SHELF_FILTERS,
      q: 'Dune',
      ownership: 'owned',
      reading_state: 'tbr',
      format: 'audiobook',
      sort: 'year',
      genre: ['Sci-Fi', 'Classic'],
      tag: ['cozy', 'summer']
    },
    book: 'wrk_42'
  });
  assert.equal(formatRoute(full), fullHref);
  assert.deepEqual(fromHref(formatRoute(full)), full);

  // Wishlist on /tbr is /tbr?ownership=not_owned, and stranded format is dropped.
  const wishlist = parseRoute({ pathname: '/tbr', search: '?ownership=not_owned&format=physical' });
  assert.equal(wishlist.filters.reading_state, 'tbr');
  assert.equal(wishlist.filters.ownership, 'not_owned');
  assert.equal(wishlist.filters.format, 'all');
  assert.equal(isWishlistFilters(wishlist.filters), true);
  assert.equal(formatRoute(wishlist), '/tbr?ownership=not_owned');

  // Format and provider alone promote ownership to owned, matching Shelf.
  assert.equal(formatRoute(parseRoute({ pathname: '/tbr', search: '?format=physical' })), '/tbr?ownership=owned&format=physical');
  assert.equal(formatRoute(parseRoute({ pathname: '/tbr', search: '?format=ebook' })), '/tbr?ownership=owned&format=ebook');
  assert.equal(formatRoute(parseRoute({ pathname: '/tbr', search: '?provider=kindle' })), '/tbr?ownership=owned&provider=kindle');
  const tbrEbookKindle = parseRoute({ pathname: '/tbr', search: '?format=ebook&provider=kindle' });
  assert.equal(tbrEbookKindle.filters.ownership, 'owned');
  assert.equal(tbrEbookKindle.filters.reading_state, 'tbr');
  assert.equal(tbrEbookKindle.filters.format, 'ebook');
  assert.equal(tbrEbookKindle.filters.provider, 'kindle');
  assert.equal(formatRoute(tbrEbookKindle), '/tbr?ownership=owned&format=ebook&provider=kindle');
  assert.deepEqual(fromHref(formatRoute(tbrEbookKindle)), tbrEbookKindle);
  assert.equal(formatRoute(parseRoute({ pathname: '/tbr', search: '?ownership=not_owned&format=ebook&provider=kindle' })), '/tbr?ownership=not_owned');

  // Non-TBR params (reading_state, ratings, length, impressions, author, series, title, author_name) are ignored.
  const stripped = parseRoute({
    pathname: '/tbr',
    search: '?reading_state=read&filter=owned&title=X&author_name=Y&author=a1&series=s1&length=short&min_pages=100&min_rating=4&rated=true&mood=dark&sort=rating'
  });
  assert.deepEqual(stripped, bare);
  assert.equal(formatRoute(stripped), '/tbr');
  assert.equal(formatRoute({ view: 'tbr', filters: { ...DEFAULT_SHELF_FILTERS, reading_state: 'read', sort: 'finished' }, book: null }), '/tbr');

  // TBR sort options, defaulting to 'added' (omitted when !q), and relevance taking over when q is set.
  assert.equal(TBR_DEFAULT_SORT, 'added');
  assert.deepEqual(TBR_SORTS, ['added', 'title', 'author', 'updated', 'year']);
  for (const s of TBR_SORTS) {
    const r = parseRoute({ pathname: '/tbr', search: `?sort=${s}` });
    assert.equal(r.filters.sort, s === 'added' ? '' : s);
    assert.equal(formatRoute(r), s === 'added' ? '/tbr' : `/tbr?sort=${s}`);
  }
  assert.equal(sameRoute(parseRoute({ pathname: '/tbr', search: '' }), parseRoute({ pathname: '/tbr', search: '?sort=added' })), true);

  // With q set, omitted sort yields relevance; explicit sort=added is preserved so it overrides relevance.
  const searchDefault = parseRoute({ pathname: '/tbr', search: '?q=Dune' });
  assert.equal(searchDefault.filters.sort, '');
  assert.equal(formatRoute(searchDefault), '/tbr?q=Dune');
  const searchExplicitAdded = parseRoute({ pathname: '/tbr', search: '?q=Dune&sort=added' });
  assert.equal(searchExplicitAdded.filters.sort, 'added');
  assert.equal(formatRoute(searchExplicitAdded), '/tbr?q=Dune&sort=added');
  assert.equal(sameRoute(searchDefault, searchExplicitAdded), false);
  // Clearing q drops default sort=added back to omitted.
  assert.deepEqual(normalizeTbrFilters({ q: '', sort: 'added' }), { ...DEFAULT_SHELF_FILTERS, reading_state: 'tbr', sort: '' });
  // Case-insensitive sort normalization.
  assert.equal(parseRoute({ pathname: '/tbr', search: '?sort=YEAR' }).filters.sort, 'year');

  assert.equal(effectiveTbrSort('', ''), 'added');
  assert.equal(effectiveTbrSort('added', ''), 'added');
  assert.equal(effectiveTbrSort('year', ''), 'year');
  assert.equal(effectiveTbrSort('rating', ''), 'added');
  assert.equal(effectiveTbrSort('', 'Dune'), '');
  assert.equal(effectiveTbrSort('added', 'Dune'), 'added');
  assert.equal(effectiveTbrSort('title', 'Dune'), 'title');
  assert.equal(effectiveTbrSort('finished', 'Dune'), '');

  // Back-compat: /shelf?reading_state=tbr keeps working unchanged.
  const legacyShelfTbr = parseRoute({ pathname: '/shelf', search: '?reading_state=tbr' });
  assert.equal(legacyShelfTbr.view, 'shelf');
  assert.equal(legacyShelfTbr.filters.reading_state, 'tbr');
  assert.equal(formatRoute(legacyShelfTbr), '/shelf?reading_state=tbr');
  assert.ok(SHELF_SORTS.includes('year'));
  assert.equal(formatRoute(parseRoute({ pathname: '/shelf', search: '?sort=year' })), '/shelf?sort=year');
});

test('normalizeRoute enforces TBR scope across navigation, ownership switches, resets, and leaves other views unchanged', () => {
  // Navigating to /tbr with defaultShelfFilters() (reading_state: 'all') yields reading_state: 'tbr' and clean /tbr URL.
  const navigated = normalizeRoute({ view: 'tbr', filters: defaultShelfFilters(), book: null });
  assert.deepEqual(navigated, parseRoute({ pathname: '/tbr', search: '' }));
  assert.equal(navigated.filters.reading_state, 'tbr');
  assert.equal(formatRoute(navigated), '/tbr');

  const withBook = normalizeRoute({ view: 'tbr', filters: defaultShelfFilters(), book: 'wrk_7' });
  assert.equal(withBook.filters.reading_state, 'tbr');
  assert.equal(withBook.book, 'wrk_7');
  assert.equal(formatRoute(withBook), '/tbr?book=wrk_7');

  // Switching ownership tabs (All / Owned / Wishlist) keeps reading_state: 'tbr' and matches a hard reload.
  for (const [ownership, expectedHref] of [
    ['all', '/tbr'],
    ['owned', '/tbr?ownership=owned'],
    ['not_owned', '/tbr?ownership=not_owned']
  ]) {
    const switched = normalizeRoute({
      view: 'tbr',
      filters: { ...defaultShelfFilters(), ownership, reading_state: 'all', format: ownership === 'not_owned' ? 'physical' : 'all' },
      book: null
    });
    assert.equal(switched.filters.reading_state, 'tbr');
    assert.equal(switched.filters.ownership, ownership);
    assert.equal(switched.filters.format, 'all');
    assert.equal(isWishlistFilters(switched.filters), ownership === 'not_owned');
    assert.equal(formatRoute(switched), expectedHref);
    assert.deepEqual(switched, fromHref(expectedHref));
  }

  // Filter panel reset, clear-all patch (preserving ownership), chip dismissal, and stray non-TBR params keep TBR scope.
  const panelReset = normalizeRoute({
    view: 'tbr',
    filters: {
      ...defaultShelfFilters(),
      ownership: 'all',
      reading_state: 'all',
      format: 'all',
      genre: [],
      tag: [],
      sort: '',
      mood: 'dark',
      min_rating: '4'
    },
    book: null
  });
  assert.deepEqual(panelReset, navigated);
  assert.equal(formatRoute(panelReset), '/tbr');

  const clearAllKeepingOwnership = normalizeRoute({
    view: 'tbr',
    filters: { ...defaultShelfFilters(), ownership: 'owned', reading_state: 'all', sort: 'rating', author: 'auth_1' },
    book: null
  });
  assert.deepEqual(clearAllKeepingOwnership, parseRoute({ pathname: '/tbr', search: '?ownership=owned' }));
  assert.equal(formatRoute(clearAllKeepingOwnership), '/tbr?ownership=owned');

  const chipDismissed = normalizeRoute({
    view: 'tbr',
    filters: { ...defaultShelfFilters(), q: 'Dune', ownership: 'owned', reading_state: 'all', genre: [], tag: ['cozy'] },
    book: null
  });
  assert.equal(chipDismissed.filters.reading_state, 'tbr');
  assert.equal(chipDismissed.filters.q, 'Dune');
  assert.equal(chipDismissed.filters.ownership, 'owned');
  assert.deepEqual(chipDismissed.filters.tag, ['cozy']);
  assert.equal(formatRoute(chipDismissed), '/tbr?q=Dune&ownership=owned&tag=cozy');

  const missingFilters = normalizeRoute({ view: 'tbr', book: null });
  assert.deepEqual(missingFilters, navigated);

  // Other views are returned unchanged by reference.
  const shelfRoute = { view: 'shelf', filters: defaultShelfFilters(), book: null };
  assert.equal(normalizeRoute(shelfRoute), shelfRoute);
  const readingRoute = defaultRoute();
  assert.equal(normalizeRoute(readingRoute), readingRoute);
  const statsRoute = { view: 'stats', filters: { ...defaultShelfFilters(), reading_state: 'read' }, book: null };
  assert.equal(normalizeRoute(statsRoute), statsRoute);
  assert.equal(normalizeRoute(null), null);
  assert.equal(normalizeRoute(undefined), undefined);
});
