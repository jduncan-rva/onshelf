import test from 'node:test';
import assert from 'node:assert/strict';
import { emptyImpression, toggleImpression } from './impression.mjs';

test('chips toggle and enforce maximum and disjoint facets', () => {
  let impression = emptyImpression(null);
  for (const mood of ['dark', 'funny', 'tense']) impression = toggleImpression(impression, 'moods', mood, 'read').value;
  assert.match(toggleImpression(impression, 'moods', 'sad', 'read').error, /at most 3/);
  impression = toggleImpression(impression, 'moods', 'dark', 'read').value;
  assert.deepEqual(impression.moods, ['funny', 'tense']);
  impression = toggleImpression(impression, 'worked', 'plot', 'read').value;
  assert.match(toggleImpression(impression, 'dragged', 'plot', 'read').error, /cannot both/);
});
test('DNF rules and single selection', () => {
  const impression = emptyImpression(null);
  assert.match(toggleImpression(impression, 'dnf_reason', 'content', 'read').error, /DNF/);
  assert.match(toggleImpression(impression, 'keep', 'reread', 'dnf').error, /DNF/);
  const selected = toggleImpression(impression, 'pace', 'slow', 'read').value;
  assert.equal(toggleImpression(selected, 'pace', 'slow', 'read').value.pace, null);
});
