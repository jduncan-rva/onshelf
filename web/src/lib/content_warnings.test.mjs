import test from 'node:test';
import assert from 'node:assert/strict';
import {
  CONTENT_WARNING_SEVERITIES,
  buildContentWarningPayload,
  filterWarningSuggestions,
  formatWarningBadgeText,
  formatWarningSummary,
  formatWarningTimestamp,
  highestSeverity,
  isDuplicateWarningLabel,
  popoverPlacement,
  severityLabel,
  severityRank,
  sortContentWarnings,
  warningSourceLabel,
  warningToneStyle
} from './content_warnings.mjs';

test('severity helpers order graphic before moderate, minor, and unset', () => {
  assert.deepEqual(
    CONTENT_WARNING_SEVERITIES.map((s) => s.value),
    ['', 'minor', 'moderate', 'graphic']
  );
  assert.ok(severityRank('graphic') < severityRank('moderate'));
  assert.ok(severityRank('moderate') < severityRank('minor'));
  assert.ok(severityRank('minor') < severityRank(''));
  assert.equal(severityLabel('graphic'), 'Graphic');
  assert.equal(severityLabel('MODERATE'), 'Moderate');
  assert.equal(severityLabel('minor'), 'Minor');
  assert.equal(severityLabel(''), '');
  assert.equal(severityLabel('unknown'), '');
  assert.equal(highestSeverity([{ severity: 'minor' }, { severity: 'graphic' }, { severity: '' }]), 'graphic');
  assert.equal(highestSeverity([{ severity: '' }]), '');
  assert.equal(highestSeverity([]), '');
});

test('sortContentWarnings orders by severity then label case-insensitively without mutating input', () => {
  const input = [
    { label: 'Grief', severity: '' },
    { label: 'Violence', severity: 'moderate' },
    { label: 'Animal death', severity: 'graphic' },
    { label: 'alcoholism', severity: 'minor' },
    { label: 'Abandonment', severity: 'minor' }
  ];
  const sorted = sortContentWarnings(input);
  assert.deepEqual(
    sorted.map((w) => `${w.severity}:${w.label}`),
    ['graphic:Animal death', 'moderate:Violence', 'minor:Abandonment', 'minor:alcoholism', ':Grief']
  );
  assert.equal(input[0].label, 'Grief');
});

test('formatWarningBadgeText and formatWarningSummary stay honest and compact', () => {
  assert.equal(formatWarningBadgeText({ label: 'Animal death', severity: 'graphic' }), 'Animal death · Graphic');
  assert.equal(formatWarningBadgeText({ label: 'Grief', severity: '' }), 'Grief');

  assert.equal(formatWarningSummary([]), '');
  assert.equal(formatWarningSummary(null), '');
  assert.equal(
    formatWarningSummary([
      { label: 'Grief', severity: '' },
      { label: 'Animal abuse', severity: 'graphic' },
      { label: 'Blood', severity: 'moderate' },
      { label: 'Alcohol', severity: 'minor' }
    ]),
    'Animal abuse (Graphic), Blood (Moderate), Alcohol (Minor) + 1 more'
  );
  assert.equal(
    formatWarningSummary([{ label: 'Grief', severity: '' }], 3),
    'Grief'
  );
});

test('filterWarningSuggestions merges, dedupes case-insensitively, excludes existing, and ranks matches', () => {
  const vocab = {
    canonical: [
      { label: 'Animal abuse', domain: 'Animals' },
      { label: 'Animal death', domain: 'Animals' },
      { label: 'Grief', domain: 'Death & Grief' },
      { label: 'Violence', domain: 'Violence & Gore' }
    ],
    household: [
      { label: 'animal death', count: 4 },
      { label: 'Spiders', count: 2 },
      { label: 'Grief', count: 1 }
    ]
  };

  // Empty query puts household-used warnings first by count, merges duplicates, excludes existing.
  const initial = filterWarningSuggestions(vocab, '', [{ label: 'GRIEF' }], 10);
  assert.deepEqual(
    initial.map((s) => ({ label: s.label, domain: s.domain, count: s.count, source: s.source })),
    [
      { label: 'Animal death', domain: 'Animals', count: 4, source: 'both' },
      { label: 'Spiders', domain: '', count: 2, source: 'household' },
      { label: 'Animal abuse', domain: 'Animals', count: 0, source: 'canonical' },
      { label: 'Violence', domain: 'Violence & Gore', count: 0, source: 'canonical' }
    ]
  );

  // Domain query matches canonical entries.
  const domainMatches = filterWarningSuggestions(vocab, 'gore', [], 5);
  assert.deepEqual(domainMatches.map((s) => s.label), ['Violence']);

  // Limit is enforced and exact/prefix matches outrank substring matches.
  const limited = filterWarningSuggestions(
    { canonical: [{ label: 'Emotional abuse', domain: 'Abuse' }, { label: 'Abuse', domain: 'Abuse' }], household: [] },
    'abuse',
    [],
    1
  );
  assert.deepEqual(limited.map((s) => s.label), ['Abuse']);
});

test('buildContentWarningPayload validates label, severity, and source_url scheme', () => {
  assert.deepEqual(buildContentWarningPayload({ label: '   ' }), { error: 'Enter a warning label.' });
  assert.deepEqual(buildContentWarningPayload({ label: 'Gore', severity: 'extreme' }), {
    error: 'Choose a valid severity.'
  });
  assert.deepEqual(
    buildContentWarningPayload({ label: 'Gore', severity: 'graphic', source_url: 'javascript:alert(1)' }),
    { error: 'Source URL must start with http:// or https://.' }
  );
  assert.deepEqual(
    buildContentWarningPayload({
      label: '  Animal death  ',
      severity: 'Graphic',
      note: '  Chapter 4  ',
      source_url: '  https://app.thestorygraph.com/books/123  '
    }),
    {
      payload: {
        label: 'Animal death',
        severity: 'graphic',
        note: 'Chapter 4',
        source_url: 'https://app.thestorygraph.com/books/123'
      }
    }
  );
  assert.deepEqual(buildContentWarningPayload({ label: 'Spiders' }), {
    payload: {
      label: 'Spiders',
      severity: '',
      note: '',
      source_url: ''
    }
  });
});

test('isDuplicateWarningLabel ignores the edited warning id and compares case-insensitively', () => {
  const list = [{ id: 'w1', label: 'Animal death' }, { id: 'w2', label: 'Grief' }];
  assert.equal(isDuplicateWarningLabel(list, ' animal death '), true);
  assert.equal(isDuplicateWarningLabel(list, 'Animal death', 'w1'), false);
  assert.equal(isDuplicateWarningLabel(list, 'Grief', 'w1'), true);
  assert.equal(isDuplicateWarningLabel(list, 'Spiders'), false);
});

test('warningSourceLabel and formatWarningTimestamp handle defaults and invalid values', () => {
  assert.equal(warningSourceLabel(''), 'Manual');
  assert.equal(warningSourceLabel('manual'), 'Manual');
  assert.equal(warningSourceLabel('StoryGraph'), 'StoryGraph');

  assert.equal(formatWarningTimestamp(0), '');
  assert.equal(formatWarningTimestamp(null), '');
  assert.equal(formatWarningTimestamp(-5), '');
  const formatted = formatWarningTimestamp(Date.UTC(2026, 0, 15, 14, 30), { locale: 'en-US', timeZone: 'UTC' });
  assert.match(formatted, /Jan 15, 2026/);
});

test('popoverPlacement clamps desktop popover inside viewport and flips above near bottom edge', () => {
  const below = popoverPlacement({ top: 100, bottom: 132, left: 40 }, { width: 1000, height: 800 }, { width: 320, height: 240 });
  assert.deepEqual(below, { top: 140, left: 40 });

  const flipped = popoverPlacement({ top: 700, bottom: 732, left: 820 }, { width: 1000, height: 800 }, { width: 320, height: 240 });
  assert.deepEqual(flipped, { top: 452, left: 668 });
});

test('warningToneStyle uses semantic Terracotta/Umber tokens without hex literals', () => {
  for (const sev of ['graphic', 'moderate', 'minor', '']) {
    const style = warningToneStyle(sev);
    assert.match(style, /var\(--(danger|dnf)/);
    assert.doesNotMatch(style, /#[0-9a-fA-F]{3,8}\b/);
  }
});
