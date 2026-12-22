import test from 'node:test';
import assert from 'node:assert/strict';
import {
  MOODS,
  emptyImpression,
  hasSavedImpression,
  impressionChips,
  impressionOverflowValues,
  impressionSheetSubtitle,
  impressionSheetTitle,
  keepOptionsForStatus,
  statusCleanedImpression,
  toggleImpression,
  validateImpression
} from './impression.mjs';

test('canonical moods and facets toggle, dedupe, and enforce limits and disjointness', () => {
  assert.equal(MOODS.length, 14);
  assert.equal(new Set(MOODS).size, 14);

  let impression = emptyImpression({ moods: ['dark', 'dark'] });
  assert.deepEqual(impression.moods, ['dark'], 'emptyImpression deduplicates arrays');

  impression = toggleImpression(impression, 'moods', 'funny', 'read').value;
  impression = toggleImpression(impression, 'moods', 'tense', 'read').value;
  assert.deepEqual(impression.moods, ['dark', 'funny', 'tense']);
  assert.match(toggleImpression(impression, 'moods', 'sad', 'read').error, /at most 3/);

  impression = toggleImpression(impression, 'moods', 'dark', 'read').value;
  assert.deepEqual(impression.moods, ['funny', 'tense']);
  assert.deepEqual(toggleImpression(impression, 'moods', 'challenging', 'tbr').value.moods, ['funny', 'tense', 'challenging']);

  impression = toggleImpression(impression, 'worked', 'plot', 'read').value;
  assert.match(toggleImpression(impression, 'dragged', 'plot', 'read').error, /cannot both/);
  for (const facet of ['writing', 'pacing']) impression = toggleImpression(impression, 'worked', facet, 'read').value;
  assert.match(toggleImpression(impression, 'worked', 'ending', 'read').error, /at most 3/);
});

test('DNF rules, keep options, headings, and single selection', () => {
  const impression = emptyImpression(null);
  assert.match(toggleImpression(impression, 'dnf_reason', 'content', 'read').error, /DNF/);
  assert.match(toggleImpression(impression, 'dnf_reason', 'content', 'tbr').error, /DNF/);
  assert.match(toggleImpression(impression, 'keep', 'reread', 'dnf').error, /DNF/);
  assert.equal(toggleImpression(impression, 'dnf_reason', 'content', 'dnf').value.dnf_reason, 'content');
  assert.equal(toggleImpression(impression, 'keep', 'reread', 'reading').value.keep, 'reread');

  const selected = toggleImpression(impression, 'pace', 'slow', 'read').value;
  assert.equal(toggleImpression(selected, 'pace', 'slow', 'read').value.pace, null);

  assert.deepEqual(keepOptionsForStatus('dnf').map((o) => o.value), ['one_and_done', 'unhaul']);
  for (const st of ['none', 'tbr', 'reading', 'read']) {
    assert.deepEqual(keepOptionsForStatus(st).map((o) => o.value), ['reread', 'one_and_done', 'unhaul']);
  }

  for (const st of ['none', 'tbr', 'reading', 'read', 'dnf']) {
    assert.equal(impressionSheetTitle(st), 'Impression');
  }
  assert.equal(impressionSheetSubtitle('read', 'auto'), 'Finished reading');
  assert.equal(impressionSheetSubtitle('dnf', 'auto'), 'Did not finish');
  assert.equal(impressionSheetSubtitle('read', 'manual'), '');
  assert.equal(impressionSheetSubtitle('dnf', 'manual'), '');
  assert.equal(impressionSheetSubtitle('tbr', 'auto'), '');

  assert.equal(statusCleanedImpression({ dnf_reason: 'pacing', keep: 'one_and_done' }, 'read').dnf_reason, null);
  assert.equal(statusCleanedImpression({ dnf_reason: 'pacing', keep: 'reread' }, 'dnf').keep, null);
  assert.equal(statusCleanedImpression({ dnf_reason: 'pacing', keep: 'reread' }, 'dnf').dnf_reason, 'pacing');

  assert.equal(validateImpression({ moods: ['dark', 'funny', 'tense'], worked: ['plot'], dragged: ['pacing'], dnf_reason: 'pacing', keep: 'unhaul' }, 'dnf'), '');
  assert.match(validateImpression({ moods: ['dark', 'funny', 'tense', 'sad'] }, 'read'), /at most 3/);
  assert.match(validateImpression({ worked: ['plot'], dragged: ['plot'] }, 'read'), /cannot both/);
  assert.match(validateImpression({ dnf_reason: 'content' }, 'read'), /DNF/);
  assert.match(validateImpression({ keep: 'reread' }, 'dnf'), /DNF/);
});

test('read-only display helpers cover all statuses including empty, summary-only, and overflow-only', () => {
  for (const status of ['none', 'tbr', 'reading', 'read', 'dnf']) {
    assert.equal(hasSavedImpression({ status, impression: null, impression_overflow: null }), false);
    assert.equal(hasSavedImpression({ status, impression: emptyImpression({ summary: '   ' }), impression_overflow: null }), false);

    const summaryOnly = { status, impression: emptyImpression({ summary: 'Quiet and moving.' }), impression_overflow: null };
    assert.equal(hasSavedImpression(summaryOnly), true);
    assert.deepEqual(impressionChips(summaryOnly.impression), []);
    assert.deepEqual(impressionOverflowValues(summaryOnly), []);

    const overflowOnly = { status, impression: null, impression_overflow: { moods: ['bittersweet'], pace: 'variable' } };
    assert.equal(hasSavedImpression(overflowOnly), true);
    assert.deepEqual(impressionChips(overflowOnly.impression), []);
    assert.deepEqual(impressionOverflowValues(overflowOnly), ['bittersweet', 'variable']);

    const chipped = {
      status,
      impression: {
        summary: '',
        moods: ['dark', 'dark'],
        pace: 'slow',
        worked: ['writing'],
        dragged: ['pacing'],
        dnf_reason: status === 'dnf' ? 'content' : null,
        keep: status === 'dnf' ? 'unhaul' : 'one_and_done'
      },
      impression_overflow: null
    };
    assert.equal(hasSavedImpression(chipped), true);
    const texts = impressionChips(chipped.impression).map((c) => c.text);
    assert.deepEqual(texts, [
      'dark',
      'slow pace',
      'Worked: writing',
      'Dragged: pacing',
      ...(status === 'dnf' ? ['DNF: content', 'Unhaul'] : ['One & done'])
    ]);
  }
});
