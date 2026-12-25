import test from 'node:test';
import assert from 'node:assert/strict';
import {
  clampQuarterRating,
  stepQuarterRating,
  starFillPercent,
  ratingFromStarRatio,
  formatDuration,
  secondsToDurationParts,
  parseDurationParts,
  buildCopyPayload,
  buildReadRunPayload,
  isPhysicalFormat,
  defaultOwnedForStatus,
  defaultManualStatus,
  resolveManualCreateStatus,
  normalizeISBNKey,
  isValidISBN,
  buildUpdateWorkPayload,
  buildCreateWorkPayload,
  computeWorkVerdict
} from './book_workflows.mjs';

test('quarter-star helpers clamp, step, fill, and map ratios accurately', () => {
  assert.equal(clampQuarterRating(null), null);
  assert.equal(clampQuarterRating(''), null);
  assert.equal(clampQuarterRating(0), null);
  assert.equal(clampQuarterRating(-1), null);
  assert.equal(clampQuarterRating(NaN), null);
  assert.equal(clampQuarterRating(3.13), 3.25);
  assert.equal(clampQuarterRating(5.5), 5);
  assert.equal(clampQuarterRating(0.25), 0.25);

  assert.equal(stepQuarterRating(null, 0.25), 0.25);
  assert.equal(stepQuarterRating(null, -0.25), null);
  assert.equal(stepQuarterRating(0.25, -0.25), null);
  assert.equal(stepQuarterRating(4.75, 0.25), 5);
  assert.equal(stepQuarterRating(5, 0.25), 5);

  assert.equal(starFillPercent(3.75, 1), 100);
  assert.equal(starFillPercent(3.75, 4), 75);
  assert.equal(starFillPercent(3.75, 5), 0);
  assert.equal(starFillPercent(null, 1), 0);

  assert.equal(ratingFromStarRatio(1, 0.1), 0.25);
  assert.equal(ratingFromStarRatio(1, 0.4), 0.5);
  assert.equal(ratingFromStarRatio(2, 0.7), 1.75);
  assert.equal(ratingFromStarRatio(5, 0.9), 5);
});

test('duration helpers format, split, and validate hours/minutes', () => {
  assert.equal(formatDuration(null), '');
  assert.equal(formatDuration(0), '');
  assert.equal(formatDuration(-60), '');
  assert.equal(formatDuration(2700), '45m');
  assert.equal(formatDuration(10800), '3h');
  assert.equal(formatDuration(45000), '12h 30m');

  assert.deepEqual(secondsToDurationParts(null), { hours: '', minutes: '' });
  assert.deepEqual(secondsToDurationParts(45000), { hours: '12', minutes: '30' });
  assert.deepEqual(secondsToDurationParts(10800), { hours: '3', minutes: '' });
  assert.deepEqual(secondsToDurationParts(2700), { hours: '', minutes: '45' });

  assert.deepEqual(parseDurationParts('', ''), { seconds: null });
  assert.deepEqual(parseDurationParts('12', '30'), { seconds: 45000 });
  assert.deepEqual(parseDurationParts('3', ''), { seconds: 10800 });
  assert.ok(parseDurationParts('0', '0').error);
  assert.ok(parseDurationParts('-1', '10').error);
  assert.ok(parseDurationParts('1.5', '0').error);
});

test('buildCopyPayload validates quantity and preserves acquired_at', () => {
  assert.ok(buildCopyPayload({ quantity: 0 }).error);
  assert.ok(buildCopyPayload({ quantity: '1.5' }).error);

  const res = buildCopyPayload(
    { format: 'hardcover', quantity: '2', lent_to: 'Sam', notes: ' Signed ' },
    { acquired_at: '2024-03-10' }
  );
  assert.deepEqual(res, {
    payload: {
      format: 'hardcover',
      quantity: 2,
      lent_to: 'Sam',
      notes: 'Signed',
      acquired_at: '2024-03-10'
    }
  });
});

test('buildReadRunPayload validates status and duration', () => {
  assert.ok(buildReadRunPayload({ status: 'invalid' }).error);
  assert.ok(buildReadRunPayload({ status: 'finished', duration_hours: '-2' }).error);
  const existing = { duration_seconds: 3601 };
  assert.equal(buildReadRunPayload({ status: 'reading', duration_hours: '1', duration_minutes: '' }, existing).payload.duration_seconds, 3601);
  assert.equal(buildReadRunPayload({ status: 'reading', duration_hours: '1', duration_minutes: '2' }, existing).payload.duration_seconds, 3720);
  assert.equal(buildReadRunPayload({ status: 'reading', duration_hours: '', duration_minutes: '' }, existing).payload.duration_seconds, null);
  assert.ok(buildReadRunPayload({ status: 'reading', duration_hours: '-1', duration_minutes: '' }, existing).error);

  const res = buildReadRunPayload({
    status: 'finished',
    format: 'audiobook',
    started_at: '2025-01-01',
    finished_at: '2025-01-10',
    duration_hours: '9',
    duration_minutes: '15'
  });
  assert.deepEqual(res, {
    payload: {
      status: 'finished',
      format: 'audiobook',
      started_at: '2025-01-01',
      finished_at: '2025-01-10',
      pages_read: null,
      duration_seconds: 33300
    }
  });
});

test('format and ownership helpers default TBR to unowned and respect explicit choice', () => {
  assert.equal(isPhysicalFormat('hardcover'), true);
  assert.equal(isPhysicalFormat('Paperback'), true);
  assert.equal(isPhysicalFormat('ebook'), false);
  assert.equal(isPhysicalFormat('audiobook'), false);

  // Untouched TBR defaults to unowned (including switching back from a checked status)
  assert.equal(defaultOwnedForStatus('tbr', false, false), false);
  assert.equal(defaultOwnedForStatus('tbr', true, false), false);
  assert.equal(defaultOwnedForStatus(' TBR ', true, false), false);

  // Untouched non-TBR statuses default to owned
  for (const status of ['reading', 'read', 'dnf', 'none']) {
    assert.equal(defaultOwnedForStatus(status, false, false), true);
    assert.equal(defaultOwnedForStatus(status, true, false), true);
  }

  // Explicit user choice wins across all status changes
  for (const status of ['tbr', 'reading', 'read', 'dnf', 'none']) {
    assert.equal(defaultOwnedForStatus(status, true, true), true);
    assert.equal(defaultOwnedForStatus(status, false, true), false);
  }

  // Payloads match ownership choice across all formats
  for (const format of ['hardcover', 'paperback', 'ebook', 'audiobook']) {
    const untouchedTbr = buildCreateWorkPayload(
      { title: 'Dune', format, status: 'tbr', owned: defaultOwnedForStatus('tbr', false, false) }
    );
    assert.equal(untouchedTbr.owned, false);
    assert.equal(untouchedTbr.status, 'tbr');
    assert.equal(untouchedTbr.format, format);

    const checkedTbr = buildCreateWorkPayload(
      { title: 'Dune', format, status: 'tbr', owned: defaultOwnedForStatus('tbr', true, true) }
    );
    assert.equal(checkedTbr.owned, true);
    assert.equal(checkedTbr.status, 'tbr');

    const uncheckedRead = buildCreateWorkPayload(
      { title: 'Dune', format, status: 'read', owned: defaultOwnedForStatus('read', false, true) }
    );
    assert.equal(uncheckedRead.owned, false);
    assert.equal(uncheckedRead.status, 'read');

    const explicitOwnedTbr = buildCreateWorkPayload(
      { title: 'Dune', format, status: 'tbr', owned: defaultOwnedForStatus('tbr', true, true) }
    );
    assert.equal(explicitOwnedTbr.owned, true);
    assert.equal(explicitOwnedTbr.status, 'tbr');
  }

});

test('isValidISBN validates ISBN-10 and ISBN-13 checksums', () => {
  assert.equal(normalizeISBNKey(' 978-0-441-17271-9 '), '9780441172719');
  assert.equal(isValidISBN('978-0-441-17271-9'), true);
  assert.equal(isValidISBN('9780441172719'), true);
  assert.equal(isValidISBN('0-441-17271-7'), true);
  assert.equal(isValidISBN('080442957X'), true);
  assert.equal(isValidISBN('0-8044-2957-x'), true);
  assert.equal(isValidISBN('9780441172710'), false);
  assert.equal(isValidISBN('0441172718'), false);
  assert.equal(isValidISBN('not-an-isbn'), false);
  assert.equal(isValidISBN(''), false);
});

test('buildUpdateWorkPayload sends only changed fields and validates inputs', () => {
  const initial = {
    title: 'Dune',
    authors: 'Frank Herbert',
    isbn: '9780441172719',
    first_published_year: '1965',
    series_name: 'Dune',
    series_position: '1',
    page_count: '412',
    genres: 'Science fiction, American',
    description: 'Desert planet.',
    genresList: ['Science fiction, American']
  };

  assert.deepEqual(buildUpdateWorkPayload({ ...initial }, initial), {
    payload: {},
    changed: false
  });

  // Hyphenation-only ISBN change is a no-op
  assert.deepEqual(buildUpdateWorkPayload({ ...initial, isbn: '978-0-441-17271-9' }, initial), {
    payload: {},
    changed: false
  });

  // Only changed fields: authors (with set_authors), isbn, first_published_year
  assert.deepEqual(
    buildUpdateWorkPayload({
      ...initial,
      authors: 'Frank Herbert, Brian Herbert',
      isbn: '0-441-17271-7',
      first_published_year: '1966'
    }, initial),
    {
      payload: {
        authors: ['Frank Herbert', 'Brian Herbert'],
        set_authors: true,
        isbn: '0-441-17271-7',
        first_published_year: 1966
      },
      changed: true
    }
  );

  // Clearing ISBN sends empty string ""
  assert.deepEqual(buildUpdateWorkPayload({ ...initial, isbn: '   ' }, initial), {
    payload: { isbn: '' },
    changed: true
  });

  // Clearing series sends clear_series: true
  assert.deepEqual(buildUpdateWorkPayload({ ...initial, series_name: '' }, initial), {
    payload: { clear_series: true },
    changed: true
  });

  // Changing genres sends parsed list
  assert.deepEqual(buildUpdateWorkPayload({ ...initial, genres: 'Sci-Fi, Classic' }, initial), {
    payload: { genres: ['Sci-Fi', 'Classic'] },
    changed: true
  });

  // Changing index tags normalizes lowercase, deduplicates, and emits sparse field
  assert.deepEqual(
    buildUpdateWorkPayload({ ...initial, index_tags: 'Desert Planet, desert planet, Ecology ', indexTagsList: [] }, { ...initial, index_tags: '', indexTagsList: [] }),
    {
      payload: { index_tags: ['desert planet', 'ecology'] },
      changed: true
    }
  );
  assert.deepEqual(
    buildUpdateWorkPayload({ ...initial, index_tags: 'Ecology, desert planet', indexTagsList: ['ecology', 'desert planet'] }, { ...initial, index_tags: 'ecology, desert planet', indexTagsList: ['ecology', 'desert planet'] }),
    {
      payload: {},
      changed: false
    }
  );

  // Validation errors
  assert.ok(buildUpdateWorkPayload({ ...initial, isbn: 'not-an-isbn' }, initial).error);
  assert.ok(buildUpdateWorkPayload({ ...initial, first_published_year: '0' }, initial).error);
  assert.ok(buildUpdateWorkPayload({ ...initial, first_published_year: 'abc' }, initial).error);
  assert.ok(buildUpdateWorkPayload({ ...initial, title: '   ' }, initial).error);
  assert.ok(buildUpdateWorkPayload({ ...initial, page_count: '-5' }, initial).error);
});

test('buildCreateWorkPayload emits only allowed CreateWorkInput keys', () => {
  const allowed = new Set([
    'title', 'authors', 'description', 'first_published_year', 'openlibrary_work_key',
    'hardcover_book_id', 'series_name', 'series_position', 'isbn', 'format',
    'publisher', 'page_count', 'language', 'cover_source_url', 'owned', 'status'
  ]);
  const candidate = {
    title: 'Dune',
    authors: ['Frank Herbert'],
    description: 'Desert planet.',
    first_published_year: 1965,
    openlibrary_work_key: '/works/OL893415W',
    hardcover_book_id: 42,
    isbn13: '9780441172719',
    publisher: 'Chilton',
    page_count: 412,
    language: 'eng',
    cover_url: 'https://covers.example/dune.jpg',
    genres: ['Sci-Fi'],
    source: 'openlibrary'
  };
  const payload = buildCreateWorkPayload({ owned: true, status: 'tbr', format: 'hardcover' }, candidate);
  for (const key of Object.keys(payload)) {
    assert.ok(allowed.has(key), `unexpected key: ${key}`);
  }
  assert.equal(payload.cover_source_url, 'https://covers.example/dune.jpg');
  assert.equal(payload.isbn, '9780441172719');
  assert.equal(payload.language, 'eng');
  assert.equal(payload.hardcover_book_id, 42);
  assert.equal(payload.first_published_year, 1965);
  assert.equal('genres' in payload, false);
  assert.equal('source' in payload, false);
  assert.equal('cover_url' in payload, false);
});

test('computeWorkVerdict mirrors backend verdict rules', () => {
  assert.deepEqual(computeWorkVerdict(null), { verdict: 'not_in_library', headline: 'Not in your library' });
  assert.deepEqual(computeWorkVerdict({ owned: true, user_status: 'reading' }), { verdict: 'owned_reading', headline: 'Owned · Currently reading' });
  assert.deepEqual(computeWorkVerdict({ owned: true, user_status: 'read' }), { verdict: 'owned_read', headline: 'Owned · Already read' });
  assert.deepEqual(computeWorkVerdict({ owned: true, user_status: 'tbr' }), { verdict: 'owned_unread', headline: 'Owned · Unread (on your TBR)' });
  assert.deepEqual(computeWorkVerdict({ owned: true, user_status: 'dnf' }), { verdict: 'owned_unread', headline: 'Owned · Marked DNF' });
  assert.deepEqual(computeWorkVerdict({ owned: true, user_status: 'none' }), { verdict: 'owned_unread', headline: 'Owned · Unread' });
  assert.deepEqual(computeWorkVerdict({ owned: true, owned_formats: ['audiobook'], user_status: 'none' }), { verdict: 'owned_unread', headline: 'Owned (audiobook only) · Unread' });
  assert.deepEqual(computeWorkVerdict({ owned: true, owned_formats: ['audiobook'], user_status: 'reading' }), { verdict: 'owned_reading', headline: 'Owned (audiobook only) · Currently reading' });
  assert.deepEqual(computeWorkVerdict({ owned: true, owned_formats: ['hardcover'], user_status: 'tbr' }), { verdict: 'owned_unread', headline: 'Owned (print) · Unread (on your TBR)' });
  assert.deepEqual(computeWorkVerdict({ owned: true, owned_formats: ['audiobook', 'paperback'], user_status: 'read' }), { verdict: 'owned_read', headline: 'Owned (print + audiobook) · Already read' });
  assert.deepEqual(computeWorkVerdict({ owned: true, copies: [{ format: 'ebook' }], user_status: 'none' }), { verdict: 'owned_unread', headline: 'Owned (ebook) · Unread' });
  assert.deepEqual(computeWorkVerdict({ owned: false, user_book: { status: 'tbr' } }), { verdict: 'not_owned_tbr', headline: 'Not owned · On your TBR' });
  assert.deepEqual(computeWorkVerdict({ owned: false, user_book: { status: 'reading' } }), { verdict: 'not_owned_tbr', headline: 'Not owned · Currently reading' });
  assert.deepEqual(computeWorkVerdict({ owned: false, user_book: { status: 'read' } }), { verdict: 'not_owned_read', headline: 'Not owned · Already read' });
  assert.deepEqual(computeWorkVerdict({ owned: false, user_book: { status: 'dnf' } }), { verdict: 'not_owned_read', headline: 'Not owned · Marked DNF' });
  assert.deepEqual(computeWorkVerdict({ owned: false, user_book: { status: 'none' } }), { verdict: 'not_in_library', headline: 'Not owned · Not on your shelf' });
});

test('quarter-star keyboard and pick helpers step, jump, clear and toggle', async () => {
  const { ratingForKey, pickStarRating } = await import('./book_workflows.mjs');
  assert.equal(ratingForKey(null, 'ArrowRight'), 0.25);
  assert.equal(ratingForKey(3, 'ArrowUp'), 3.25);
  assert.equal(ratingForKey(3, 'ArrowLeft'), 2.75);
  assert.equal(ratingForKey(0.25, 'ArrowDown'), null);
  assert.equal(ratingForKey(5, 'ArrowRight'), 5);
  assert.equal(ratingForKey(2, 'End'), 5);
  assert.equal(ratingForKey(2, 'Home'), null);
  assert.equal(ratingForKey(2, 'Backspace'), null);
  assert.equal(ratingForKey(2, 'Tab'), undefined);

  assert.equal(pickStarRating(null, 3.75), 3.75);
  assert.equal(pickStarRating(2, 3.75), 3.75);
  assert.equal(pickStarRating(3.75, 3.75), null);
});

test('addIndexTags and removeIndexTag normalize, deduplicate, cap, and remove case-insensitively', async () => {
  const { addIndexTags, removeIndexTag } = await import('./book_workflows.mjs');

  assert.equal(addIndexTags([], '   ').error, 'Enter a tag to add.');
  assert.equal(addIndexTags([], 'x'.repeat(41)).error, 'Tags must be 40 characters or fewer.');

  assert.deepEqual(addIndexTags(['haunted house'], '  Cold   War , haunted house, gothic '), {
    tags: ['haunted house', 'cold war', 'gothic'],
    changed: true
  });
  assert.deepEqual(addIndexTags(['haunted house'], 'HAUNTED HOUSE'), {
    tags: ['haunted house'],
    changed: false
  });

  const twelve = Array.from({ length: 12 }, (_, i) => `tag-${i + 1}`);
  assert.equal(addIndexTags(twelve, 'tag-13').error, 'A book can have at most 12 index tags.');
  assert.deepEqual(addIndexTags(twelve, 'TAG-1'), { tags: twelve, changed: false });

  assert.deepEqual(removeIndexTag(['haunted house', 'cold war'], 'COLD WAR'), {
    tags: ['haunted house'],
    changed: true
  });
  assert.deepEqual(removeIndexTag(['haunted house'], 'missing'), {
    tags: ['haunted house'],
    changed: false
  });
});


test('manual entry defaults to TBR for every format with conditional capture and preserves explicit statuses', () => {
  // Default displayed status is TBR for every ownership and format combination.
  for (const owned of [false, true]) {
    for (const format of ['hardcover', 'paperback', 'ebook', 'audiobook']) {
      assert.equal(defaultManualStatus(owned, format), 'tbr');
    }
  }

  // Untouched entries (owned or unowned, print or digital) send conditional TBR
  // so matched works with an existing nonempty status are never overwritten.
  for (const owned of [false, true]) {
    for (const format of ['hardcover', 'paperback', 'ebook', 'audiobook']) {
      const resolved = resolveManualCreateStatus({ owned, status: defaultManualStatus(owned, format), statusTouched: false });
      const payload = buildCreateWorkPayload({ title: 'Dune', format, owned, ...resolved });
      assert.equal(payload.owned, owned);
      assert.equal(payload.status, 'tbr');
      assert.equal(payload.status_if_unset, true);
    }
  }

  // Explicit status selection passes through without status_if_unset regardless of ownership/format.
  for (const owned of [false, true]) {
    for (const status of ['tbr', 'reading', 'read', 'dnf']) {
      const resolved = resolveManualCreateStatus({ owned, status, statusTouched: true });
      const payload = buildCreateWorkPayload({ title: 'Dune', owned, ...resolved });
      assert.equal(payload.status, status);
      assert.equal(payload.owned, owned);
      assert.equal('status_if_unset' in payload, false);
    }
  }
});

test('buildCopyPayload handles Kindle add, edit, ASIN validation, and clearing', () => {
  // New Kindle ebook copy with lowercase/spaced ASIN normalizes and emits provider + kindle_asin.
  assert.deepEqual(
    buildCopyPayload({ format: 'ebook', provider: 'kindle', kindle_asin: '  b08n5wrwnw ', quantity: 1 }),
    {
      payload: {
        format: 'ebook',
        quantity: 1,
        lent_to: '',
        notes: '',
        acquired_at: '',
        provider: 'kindle',
        kindle_asin: 'B08N5WRWNW'
      }
    }
  );

  // New Kindle ebook copy without ASIN emits provider only.
  assert.deepEqual(
    buildCopyPayload({ format: 'ebook', provider: 'kindle', kindle_asin: '   ', quantity: 1 }),
    {
      payload: {
        format: 'ebook',
        quantity: 1,
        lent_to: '',
        notes: '',
        acquired_at: '',
        provider: 'kindle'
      }
    }
  );

  // Invalid ASIN returns field-scoped error.
  const badAsin = buildCopyPayload({ format: 'ebook', provider: 'kindle', kindle_asin: 'BABCDEFGHI', quantity: 1 });
  assert.equal(badAsin.field, 'kindle_asin');
  assert.ok(badAsin.error);

  // Plain ebook copy omits provider and kindle_asin.
  const plainEbook = buildCopyPayload({ format: 'ebook', provider: '', kindle_asin: 'B08N5WRWNW', quantity: 1 });
  assert.equal('provider' in plainEbook.payload, false);
  assert.equal('kindle_asin' in plainEbook.payload, false);

  // Non-ebook copy never emits provider='kindle' or kindle_asin.
  const nonEbook = buildCopyPayload({ format: 'paperback', provider: 'kindle', kindle_asin: 'B08N5WRWNW', quantity: 1 });
  assert.equal('provider' in nonEbook.payload, false);
  assert.equal('kindle_asin' in nonEbook.payload, false);

  // Editing an existing Kindle copy: clearing ASIN sends kindle_asin: ''.
  const existingKindle = { id: 'c1', format: 'ebook', provider: 'kindle', kindle_asin: 'B08N5WRWNW', acquired_at: '2025-01-02' };
  assert.deepEqual(
    buildCopyPayload({ format: 'ebook', provider: 'kindle', kindle_asin: '', quantity: 1 }, existingKindle),
    {
      payload: {
        format: 'ebook',
        quantity: 1,
        lent_to: '',
        notes: '',
        acquired_at: '2025-01-02',
        provider: 'kindle',
        kindle_asin: ''
      }
    }
  );

  // Unchecking Kindle on an existing Kindle copy sends provider: '' and omits kindle_asin.
  assert.deepEqual(
    buildCopyPayload({ format: 'ebook', provider: '', kindle_asin: 'B08N5WRWNW', quantity: 1 }, existingKindle),
    {
      payload: {
        format: 'ebook',
        quantity: 1,
        lent_to: '',
        notes: '',
        acquired_at: '2025-01-02',
        provider: ''
      }
    }
  );

  // Converting an existing Kindle copy to paperback sends provider: '' and omits kindle_asin.
  assert.deepEqual(
    buildCopyPayload({ format: 'paperback', provider: 'kindle', kindle_asin: 'B08N5WRWNW', quantity: 1 }, existingKindle),
    {
      payload: {
        format: 'paperback',
        quantity: 1,
        lent_to: '',
        notes: '',
        acquired_at: '2025-01-02',
        provider: ''
      }
    }
  );
});

test('buildCreateWorkPayload emits provider and normalized asin only for owned Kindle ebooks', () => {
  const kindle = buildCreateWorkPayload({
    title: 'Dune',
    format: 'ebook',
    owned: true,
    provider: 'kindle',
    asin: '  b08n5wrwnw ',
    status: 'tbr'
  });
  assert.equal(kindle.provider, 'kindle');
  assert.equal(kindle.asin, 'B08N5WRWNW');

  const kindleNoAsin = buildCreateWorkPayload({
    title: 'Dune',
    format: 'ebook',
    owned: true,
    provider: 'kindle',
    asin: '',
    status: 'read'
  });
  assert.equal(kindleNoAsin.provider, 'kindle');
  assert.equal('asin' in kindleNoAsin, false);

  const unowned = buildCreateWorkPayload({
    title: 'Dune',
    format: 'ebook',
    owned: false,
    provider: 'kindle',
    asin: 'B08N5WRWNW',
    status: 'tbr'
  });
  assert.equal('provider' in unowned, false);
  assert.equal('asin' in unowned, false);

  const print = buildCreateWorkPayload({
    title: 'Dune',
    format: 'hardcover',
    owned: true,
    provider: 'kindle',
    asin: 'B08N5WRWNW',
    status: 'read'
  });
  assert.equal('provider' in print, false);
  assert.equal('asin' in print, false);
});
