import { test } from 'node:test';
import assert from 'node:assert/strict';
import { buildSeriesStrip, filterSeries, seriesGapPrefill, scrollFadeState } from './series.mjs';

test('strip preserves decimal order and puts trailing gaps before unpositioned books', () => {
  const entries = [1, 2, 2.5, 3, undefined].map(position => ({ position }));
  const slots = buildSeriesStrip({ entries, missing_positions: [4] });
  assert.deepEqual(slots.map(s => s.kind === 'gap' ? `gap ${s.pos}` : s.label), ['1', '2', '2.5', '3', 'gap 4', '—']);
});

test('filters by name and missing volumes without reordering', () => {
  const list = [{ name: 'Earth Sea', missing_positions: [2] }, { name: 'Earth', missing_positions: [] }, { name: 'Sky', missing_positions: [1] }];
  assert.deepEqual(filterSeries(list, { q: ' EARTH ', missingOnly: false }), list.slice(0, 2));
  assert.deepEqual(filterSeries(list, { q: '', missingOnly: true }), [list[0], list[2]]);
  assert.deepEqual(filterSeries(list, { q: 'earth', missingOnly: true }), [list[0]]);
  assert.deepEqual(filterSeries(list, { q: '', missingOnly: false }), list);
});

test('gap prefill and scroll fades', () => {
  assert.deepEqual(seriesGapPrefill({ name: 'Saga' }, 2.5), { seriesName: 'Saga', seriesPosition: 2.5 });
  for (const [scrollLeft, scrollWidth, clientWidth, expected] of [[0, 300, 100, [false, true]], [100, 300, 100, [true, true]], [200, 300, 100, [true, false]], [0, 100, 100, [false, false]], [0.5, 101, 100, [false, false]]]) {
    assert.deepEqual(scrollFadeState({ scrollLeft, scrollWidth, clientWidth }), { left: expected[0], right: expected[1] });
  }
});
