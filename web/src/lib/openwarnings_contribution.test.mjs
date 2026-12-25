import test from 'node:test';
import assert from 'node:assert/strict';
import {
  CONTRIBUTION_NOTE_MAX_BYTES,
  CONTRIBUTION_SCOPE_MAX_CHARS,
  buildContributionIntakePayload,
  buildContributionPostBody,
  buildGitHubIssueUrl,
  formatCompactExclusionCaption,
  formatContributionError,
  formatContributionYaml,
  formatExcludedWarningsNotice,
  parseRetryAfterSeconds,
  safeContributionLink,
  sanitizePublicWork,
  slugifyContributionFilename,
  summarizeNonManualWarnings,
  utf8ByteLength,
  validateContributionNote,
  validateContributionScope
} from './openwarnings_contribution.mjs';

test('UTF-8 byte validation enforces 240-byte note cap including multi-byte characters', () => {
  assert.equal(utf8ByteLength('hello'), 5);
  assert.equal(utf8ByteLength('é'), 2);
  assert.equal(utf8ByteLength('📚'), 4);

  const exactAscii = 'a'.repeat(CONTRIBUTION_NOTE_MAX_BYTES);
  assert.equal(validateContributionNote(exactAscii).valid, true);
  assert.equal(validateContributionNote(exactAscii).bytes, 240);

  const overAscii = 'a'.repeat(CONTRIBUTION_NOTE_MAX_BYTES + 1);
  const asciiErr = validateContributionNote(overAscii);
  assert.equal(asciiErr.valid, false);
  assert.equal(asciiErr.bytes, 241);
  assert.match(asciiErr.error, /241 UTF-8 bytes/);

  // 60 four-byte emoji = 240 bytes (valid), 61 = 244 bytes (invalid even though length < 240).
  const exactEmoji = '📚'.repeat(60);
  assert.equal(exactEmoji.length < 240, true);
  assert.equal(validateContributionNote(exactEmoji).valid, true);
  assert.equal(validateContributionNote(exactEmoji).bytes, 240);

  const overEmoji = '📚'.repeat(61);
  assert.equal(overEmoji.length < 240, true);
  const emojiErr = validateContributionNote(overEmoji);
  assert.equal(emojiErr.valid, false);
  assert.equal(emojiErr.bytes, 244);

  // Two-byte accented characters: 120 = 240 bytes (valid), 121 = 242 bytes (invalid).
  assert.equal(validateContributionNote('é'.repeat(120)).valid, true);
  assert.equal(validateContributionNote('é'.repeat(121)).valid, false);

  // Scope cap (64 JS string characters, UTF-16 code units).
  assert.equal(CONTRIBUTION_SCOPE_MAX_CHARS, 64);
  const scopeExact = validateContributionScope('a'.repeat(CONTRIBUTION_SCOPE_MAX_CHARS));
  assert.equal(scopeExact.valid, true);
  assert.equal(scopeExact.length, 64);
  assert.equal(scopeExact.max, 64);

  const scopeOver = validateContributionScope('a'.repeat(CONTRIBUTION_SCOPE_MAX_CHARS + 1));
  assert.equal(scopeOver.valid, false);
  assert.equal(scopeOver.length, 65);
  assert.match(scopeOver.error, /65 characters; maximum is 64/);

  // Multi-byte BMP chars count as 1 char each (64 'é' = 128 UTF-8 bytes, still valid).
  assert.equal(validateContributionScope('é'.repeat(64)).valid, true);
  assert.equal(validateContributionScope('é'.repeat(65)).valid, false);

  // Surrogate-pair emoji count as 2 UTF-16 code units (matches JS intake string length).
  assert.equal(validateContributionScope('📚'.repeat(32)).valid, true);
  assert.equal(validateContributionScope('📚'.repeat(33)).valid, false);
});

test('sanitizePublicWork strips private fields, deduplicates identifier arrays, and normalizes openlibrary_work', () => {
  const pub = sanitizePublicWork({
    media_type: 'book',
    title: 'The Left Hand of Darkness',
    creators: [{ name: 'Ursula K. Le Guin', role: '' }, { name: '  ' }],
    release_year: 1969,
    identifiers: {
      isbn13: ['9780441478125', ' 9780441478125 ', '', '9780441478132'],
      isbn10: ['0441478123', '  '],
      openlibrary_work: '/works/OL59863W',
      asin: 'B000000000'
    },
    email: 'reader@example.com',
    reflection: 'Private note',
    rating: 4.5,
    tags: ['favorite']
  });

  assert.deepEqual(pub, {
    media_type: 'book',
    title: 'The Left Hand of Darkness',
    creators: [{ name: 'Ursula K. Le Guin', role: 'author' }],
    release_year: 1969,
    identifiers: {
      isbn13: ['9780441478125', '9780441478132'],
      isbn10: ['0441478123'],
      openlibrary_work: ['OL59863W']
    }
  });

  // Empty identifier namespaces are omitted completely.
  const emptyIds = sanitizePublicWork({
    title: 'No IDs',
    creators: [],
    identifiers: { isbn13: ['  '], isbn10: [], openlibrary_work: '' }
  });
  assert.equal('identifiers' in emptyIds, false);
});

test('buildContributionPostBody refuses missing confirmations, empty selection, bad severity, and oversized notes', () => {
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

  // Missing either or both confirmations fails.
  assert.match(buildContributionPostBody(sample, { cc0Confirmed: false, originalObservation: false }).error, /CC0-1\.0/);
  assert.match(buildContributionPostBody(sample, { cc0Confirmed: true, originalObservation: false }).error, /CC0-1\.0/);
  assert.match(buildContributionPostBody(sample, { cc0Confirmed: false, originalObservation: true }).error, /CC0-1\.0/);

  // Empty selection fails.
  assert.match(buildContributionPostBody([{ ...sample[0], selected: false }], { cc0Confirmed: true, originalObservation: true }).error, /Select at least one/);

  // Invalid severity fails.
  assert.match(
    buildContributionPostBody([{ ...sample[0], severity: 'extreme' }], { cc0Confirmed: true, originalObservation: true }).error,
    /valid severity/
  );

  // Oversized multi-byte note fails for canonical warning.
  assert.match(
    buildContributionPostBody([{ ...sample[0], note: 'é'.repeat(121) }], { cc0Confirmed: true, originalObservation: true }).error,
    /242 UTF-8 bytes/
  );

  // Valid request shapes POST body with NO work metadata and NO separate client unmapped_labels.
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

test('buildContributionIntakePayload splits canonical warnings from unmapped_labels with verified_none false', () => {
  const work = {
    media_type: 'book',
    title: 'Piranesi',
    creators: [{ name: 'Susanna Clarke', role: 'author' }],
    release_year: 2020,
    identifiers: { isbn13: ['9781635575637', '9781635575644', '9781635575637'], isbn10: ['1635575635'], openlibrary_work: '/works/OL20949326W' },
    reflection: 'Should never appear'
  };
  const items = [
    {
      local_id: 'cw_1',
      label: 'Isolation',
      canonical_id: 'mental_health.isolation',
      severity: 'minor',
      spoiler: false,
      scope: '',
      note: 'Central theme.',
      unmapped: false,
      selected: true
    },
    {
      local_id: 'cw_2',
      label: 'Flooding',
      canonical_id: '',
      unmapped: true,
      selected: true
    },
    {
      local_id: 'cw_3',
      label: 'flooding',
      canonical_id: '',
      unmapped: true,
      selected: true
    },
    {
      local_id: 'cw_4',
      label: 'Unchecked',
      canonical_id: 'danger.fire',
      unmapped: false,
      selected: false
    }
  ];

  const payload = buildContributionIntakePayload(work, items, { cc0Confirmed: true, originalObservation: true });
  assert.deepEqual(payload, {
    media_type: 'book',
    title: 'Piranesi',
    creators: [{ name: 'Susanna Clarke', role: 'author' }],
    release_year: 2020,
    identifiers: { isbn13: ['9781635575637', '9781635575644'], isbn10: ['1635575635'], openlibrary_work: ['OL20949326W'] },
    verified_none: false,
    warnings: [{ id: 'mental_health.isolation', severity: 'minor', note: 'Central theme.' }],
    unmapped_labels: ['Flooding'],
    cc0_confirmed: true,
    original_observation: true
  });
});

test('formatContributionYaml escapes special characters and slugifyContributionFilename sanitizes paths', () => {
  const yaml = formatContributionYaml({
    media_type: 'book',
    title: 'Title: "Quoted"\nLine 2',
    creators: [{ name: 'A. Author', role: 'author' }],
    release_year: 2024,
    identifiers: { isbn13: ['9780000000001', '9780000000002'], openlibrary_work: ['OL12345W'] },
    warnings: [
      { id: 'violence.gore', severity: 'graphic', spoiler: true, scope: 'act 2', note: 'Contains \\ backslash and "quotes"' }
    ],
    unmapped_labels: ['Custom: label']
  });

  assert.match(yaml, /^media_type: book\n/);
  assert.match(yaml, /title: "Title: \\"Quoted\\"\\nLine 2"/);
  assert.match(yaml, /release_year: 2024/);
  assert.match(yaml, /identifiers:\n  isbn13:\n    - "9780000000001"\n    - "9780000000002"\n  openlibrary_work:\n    - "OL12345W"/);
  assert.match(yaml, /verified_none: false/);
  assert.match(yaml, /id: "violence\.gore"/);
  assert.match(yaml, /spoiler: true/);
  assert.match(yaml, /note: "Contains \\\\ backslash and \\"quotes\\""/);
  assert.match(yaml, /unmapped_labels:\n  - "Custom: label"/);

  assert.equal(slugifyContributionFilename('Café: A Story/Part 1!', 2022), 'cafe-a-story-part-1-2022.yaml');
  assert.equal(slugifyContributionFilename('../../etc/passwd'), 'etc-passwd.yaml');
  assert.equal(slugifyContributionFilename('!!!'), 'book.yaml');
});

test('buildGitHubIssueUrl targets jduncan-rva/openwarnings submit-warning.yml template', () => {
  const bookUrl = new URL(buildGitHubIssueUrl({
    title: 'Dune',
    creators: [{ name: 'Frank Herbert', role: 'author' }],
    release_year: 1965,
    identifiers: { isbn13: ['9780441172719', '9780441172726'], openlibrary_work: ['OL893415W'] },
    warnings: [{ id: 'death.murder', severity: 'moderate', spoiler: true, note: 'Political assassination' }],
    unmapped_labels: ['Sandworms'],
    cc0_confirmed: true,
    original_observation: true
  }));

  assert.equal(bookUrl.origin, 'https://github.com');
  assert.equal(bookUrl.pathname, '/jduncan-rva/openwarnings/issues/new');
  assert.equal(bookUrl.searchParams.get('template'), 'submit-warning.yml');
  assert.equal(bookUrl.searchParams.get('title'), '[Book] Dune');
  assert.equal(bookUrl.searchParams.get('identifiers'), 'ISBN-13: 9780441172719, 9780441172726\nOpen Library: OL893415W');
  assert.match(bookUrl.searchParams.get('warnings'), /death\.murder \(moderate, spoiler\): Political assassination/);
  assert.equal(bookUrl.searchParams.get('unmapped_labels'), '- Sandworms');
  assert.match(bookUrl.searchParams.get('cc0_confirmation'), /CC0-1\.0/);

  const taxUrl = new URL(buildGitHubIssueUrl({
    title: 'New Book',
    warnings: [],
    unmapped_labels: ['Rare phobia'],
    cc0_confirmed: false,
    original_observation: false
  }));
  assert.equal(taxUrl.searchParams.get('title'), '[Taxonomy] New Book');
  assert.equal(taxUrl.searchParams.get('cc0_confirmation'), null);
});

test('non-manual exclusion summaries and error/link helpers stay honest', () => {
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
  assert.match(notice, /unmodified OpenWarnings dataset/);
  assert.match(notice, /match/);
  assert.equal(formatExcludedWarningsNotice({}), '');

  assert.equal(parseRetryAfterSeconds('45', undefined), 45);
  assert.equal(parseRetryAfterSeconds('', 12), 12);
  assert.equal(parseRetryAfterSeconds('invalid', 0), null);
  assert.match(formatContributionError(429, { retry_after_seconds: 30 }, ''), /30 seconds/);
  assert.match(formatContributionError(429, {}, '1'), /1 second/);
  assert.match(formatContributionError(409, {}, ''), /GitHub Issue or YAML/);
  assert.match(formatContributionError(503, {}, ''), /queue is full/);

  assert.deepEqual(
    safeContributionLink({ pr_url: 'https://github.com/jduncan-rva/openwarnings/pull/42', pr_number: 42 }),
    { kind: 'pr', url: 'https://github.com/jduncan-rva/openwarnings/pull/42', label: 'Pull request #42' }
  );
  assert.deepEqual(
    safeContributionLink({ issue_url: 'https://github.com/jduncan-rva/openwarnings/issues/99', issue_number: 99 }),
    { kind: 'issue', url: 'https://github.com/jduncan-rva/openwarnings/issues/99', label: 'Issue #99' }
  );
  assert.equal(safeContributionLink({ pr_url: 'javascript:alert(1)' }), null);
});
