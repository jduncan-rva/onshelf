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
  enrichmentStatusInfo,
  overrideFieldLabel,
  isPhysicalFormat,
  defaultOwnedForFormat,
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

test('buildReadRunPayload validates status, pages, and duration', () => {
  assert.ok(buildReadRunPayload({ status: 'invalid' }).error);
  assert.ok(buildReadRunPayload({ status: 'finished', pages_read: '0' }).error);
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
    pages_read: '320',
    duration_hours: '9',
    duration_minutes: '15'
  });
  assert.deepEqual(res, {
    payload: {
      status: 'finished',
      format: 'audiobook',
      started_at: '2025-01-01',
      finished_at: '2025-01-10',
      pages_read: 320,
      duration_seconds: 33300
    }
  });
});

test('enrichmentStatusInfo and overrideFieldLabel map statuses and keys', () => {
  assert.deepEqual(enrichmentStatusInfo('complete'), { label: 'Enriched', tone: 'pine', detail: '' });
  assert.deepEqual(enrichmentStatusInfo('enriched'), { label: 'Enriched', tone: 'pine', detail: '' });
  assert.deepEqual(enrichmentStatusInfo('pending'), { label: 'Pending enrichment', tone: 'brass', detail: '' });
  assert.deepEqual(enrichmentStatusInfo('failed', 'timeout'), { label: 'Enrichment failed', tone: 'danger', detail: 'timeout' });
  assert.equal(enrichmentStatusInfo('').tone, 'neutral');

  assert.equal(overrideFieldLabel('description'), 'Synopsis');
  assert.equal(overrideFieldLabel('first_published_year'), 'First published year');
  assert.equal(overrideFieldLabel('custom_key'), 'custom_key');
});

test('format and ownership helpers handle physical vs digital formats', () => {
  assert.equal(isPhysicalFormat('hardcover'), true);
  assert.equal(isPhysicalFormat('Paperback'), true);
  assert.equal(isPhysicalFormat('ebook'), false);
  assert.equal(isPhysicalFormat('audiobook'), false);

  assert.equal(defaultOwnedForFormat('ebook', true, false), false);
  assert.equal(defaultOwnedForFormat('audiobook', true, true), false);
  assert.equal(defaultOwnedForFormat('hardcover', false, false), true);
  assert.equal(defaultOwnedForFormat('hardcover', false, true), false);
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
