import test from 'node:test';
import assert from 'node:assert/strict';
import {
  CONTRIBUTION_NOTE_MAX_BYTES,
  CONTRIBUTION_SCOPE_MAX_CHARS,
  buildContributionPostBody,
  formatCompactExclusionCaption,
  formatContributionError,
  formatExcludedWarningsNotice,
  parseRetryAfterSeconds,
  summarizeNonManualWarnings,
  utf8ByteLength,
  validateContributionNote,
  validateContributionScope
} from './openwarnings_contribution.mjs';

test('UTF-8 byte note cap (240 bytes) and scope cap (64 chars) validate cleanly with plain-English errors', () => {
  assert.equal(utf8ByteLength('hello'), 5);
  assert.equal(utf8ByteLength('é'), 2);
  assert.equal(utf8ByteLength('📚'), 4);

  const exactAscii = 'a'.repeat(CONTRIBUTION_NOTE_MAX_BYTES);
  assert.equal(validateContributionNote(exactAscii).valid, true);
  assert.equal(validateContributionNote(exactAscii).bytes, 240);

  const overAscii = validateContributionNote('a'.repeat(CONTRIBUTION_NOTE_MAX_BYTES + 1));
  assert.equal(overAscii.valid, false);
  assert.equal(overAscii.bytes, 241);
  assert.doesNotMatch(overAscii.error, /byte|utf-?8/i);
  assert.match(overAscii.error, /shorten/i);

  // 60 four-byte emoji = 240 bytes (valid), 61 = 244 bytes (invalid even though length < 240).
  assert.equal(validateContributionNote('📚'.repeat(60)).valid, true);
  const overEmoji = validateContributionNote('📚'.repeat(61));
  assert.equal(overEmoji.valid, false);
  assert.equal(overEmoji.bytes, 244);

  // Two-byte accented characters: 120 = 240 bytes (valid), 121 = 242 bytes (invalid).
  assert.equal(validateContributionNote('é'.repeat(120)).valid, true);
  assert.equal(validateContributionNote('é'.repeat(121)).valid, false);

  // Scope cap (64 UTF-16 code units).
  assert.equal(CONTRIBUTION_SCOPE_MAX_CHARS, 64);
  assert.equal(validateContributionScope('a'.repeat(64)).valid, true);
  const overScope = validateContributionScope('a'.repeat(65));
  assert.equal(overScope.valid, false);
  assert.equal(overScope.length, 65);
  assert.match(overScope.error, /64 characters/);
  assert.doesNotMatch(overScope.error, /byte|utf-?8/i);

  assert.equal(validateContributionScope('é'.repeat(64)).valid, true);
  assert.equal(validateContributionScope('é'.repeat(65)).valid, false);
  assert.equal(validateContributionScope('📚'.repeat(32)).valid, true);
  assert.equal(validateContributionScope('📚'.repeat(33)).valid, false);
});

test('buildContributionPostBody enforces confirmation, selection, severity, and caps without sending client metadata', () => {
  const sample = [
    {
      local_id: 'cw_1',
      label: 'Grief',
      canonical_id: 'death.grief',
      canonical_label: 'Grief',
      severity: 'moderate',
      spoiler: true,
      scope: 'chapter 3',
      note: 'Discussed directly.',
      unmapped: false,
      selected: true
    },
    {
      local_id: 'cw_2',
      label: 'Custom trope',
      canonical_id: '',
      canonical_label: '',
      severity: 'graphic',
      spoiler: true,
      scope: 'ending',
      note: 'Ignored for unmapped',
      unmapped: true,
      selected: true
    },
    {
      local_id: 'cw_3',
      label: 'Excluded by user',
      canonical_id: 'violence.gore',
      severity: 'graphic',
      unmapped: false,
      selected: false
    }
  ];

  // Missing either or both confirmations fails with plain-English message.
  assert.match(buildContributionPostBody(sample, { cc0Confirmed: false, originalObservation: false }).error, /confirmation box/i);
  assert.match(buildContributionPostBody(sample, { cc0Confirmed: true, originalObservation: false }).error, /confirmation box/i);
  assert.match(buildContributionPostBody(sample, { cc0Confirmed: false, originalObservation: true }).error, /confirmation box/i);

  // Empty selection fails.
  assert.match(
    buildContributionPostBody([{ ...sample[0], selected: false }], { cc0Confirmed: true, originalObservation: true }).error,
    /Select at least one/
  );

  // Invalid severity fails.
  assert.match(
    buildContributionPostBody([{ ...sample[0], severity: 'extreme' }], { cc0Confirmed: true, originalObservation: true }).error,
    /valid severity/
  );

  // Oversized multi-byte note fails for canonical warning without byte jargon.
  const noteFail = buildContributionPostBody(
    [{ ...sample[0], note: 'é'.repeat(121) }],
    { cc0Confirmed: true, originalObservation: true }
  );
  assert.match(noteFail.error, /shorten/i);
  assert.doesNotMatch(noteFail.error, /byte|utf-?8/i);

  // Valid request sends local_id-only warnings plus both required confirmation flags.
  const built = buildContributionPostBody(sample, { cc0Confirmed: true, originalObservation: true });
  assert.equal(built.error, undefined);
  assert.deepEqual(built.body, {
    warnings: [
      { local_id: 'cw_1', severity: 'moderate', spoiler: true, scope: 'chapter 3', note: 'Discussed directly.' },
      { local_id: 'cw_2', severity: '', spoiler: false, scope: '', note: '' }
    ],
    cc0_confirmed: true,
    original_observation: true
  });
  assert.equal('title' in built.body, false);
  assert.equal('unmapped_labels' in built.body, false);
});

test('exclusion summaries and plain-English error helpers avoid technical jargon', () => {
  const summary = summarizeNonManualWarnings([
    { origin: 'openwarnings', source: 'openwarnings' },
    { origin: 'local', source: 'StoryGraph' },
    { origin: 'local', source: 'manual' },
    { origin: 'local', source: '' }
  ]);
  assert.deepEqual(summary, { closedSource: 1, dataset: 1, total: 2 });
  assert.equal(formatCompactExclusionCaption(summary), 'Manual warnings only (1 imported, 1 dataset omitted).');
  assert.equal(formatCompactExclusionCaption({}), '');

  const notice = formatExcludedWarningsNotice({
    excluded_closed_source_count: 2,
    excluded_dataset_count: 1,
    excluded_identical_count: 1
  });
  assert.match(notice, /StoryGraph/);
  assert.match(notice, /already in OpenWarnings/);
  assert.match(notice, /match/);
  assert.equal(formatExcludedWarningsNotice({}), '');

  assert.equal(parseRetryAfterSeconds('45', undefined), 45);
  assert.equal(parseRetryAfterSeconds('', 12), 12);
  assert.equal(parseRetryAfterSeconds('invalid', 0), null);

  const jargon = /endpoint|queue|env\b|ONSHELF_|github|yaml|\.yaml|intake/i;
  const errors = [
    formatContributionError(429, { retry_after_seconds: 30, error: 'intake queue full' }, ''),
    formatContributionError(429, { error: 'rate limit on endpoint' }, '1'),
    formatContributionError(429, { error: 'rate limited' }, ''),
    formatContributionError(409, { error: 'ONSHELF_DISABLE_ENRICHMENT=1' }, ''),
    formatContributionError(503, { error: 'intake queue is full' }, ''),
    formatContributionError(502, { error: 'bad gateway to intake endpoint' }, ''),
    formatContributionError(400, { error: 'note exceeds 240 UTF-8 bytes' }, ''),
    formatContributionError(404, { error: 'work not found' }, ''),
    formatContributionError(500, { error: 'github yaml failure' }, '')
  ];
  assert.match(errors[0], /30 seconds/);
  assert.match(errors[1], /1 second/);
  for (const msg of errors) {
    assert.ok(msg.length > 0);
    assert.doesNotMatch(msg, jargon, `error leaked technical jargon: ${msg}`);
  }
});
