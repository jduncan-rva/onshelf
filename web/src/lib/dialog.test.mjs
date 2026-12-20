import test from 'node:test';
import assert from 'node:assert/strict';
import { FOCUSABLE_SELECTOR, nextTrapTarget, trapTabKey, restoreFocus } from './dialog.mjs';

test('FOCUSABLE_SELECTOR covers standard interactive elements', () => {
  assert.match(FOCUSABLE_SELECTOR, /button:not\(\[disabled\]\)/);
  assert.match(FOCUSABLE_SELECTOR, /a\[href\]/);
  assert.match(FOCUSABLE_SELECTOR, /input:not\(\[disabled\]\):not\(\[type="hidden"\]\)/);
});

test('nextTrapTarget wraps at boundaries and ignores middle elements', () => {
  const a = { id: 'a' };
  const b = { id: 'b' };
  const c = { id: 'c' };
  const list = [a, b, c];

  assert.equal(nextTrapTarget([], a, false), null);
  assert.equal(nextTrapTarget(list, c, false), a);
  assert.equal(nextTrapTarget(list, a, true), c);
  assert.equal(nextTrapTarget(list, b, false), null);
  assert.equal(nextTrapTarget(list, b, true), null);
  assert.equal(nextTrapTarget(list, { id: 'outside' }, false), a);
  assert.equal(nextTrapTarget(list, { id: 'outside' }, true), c);
});

test('trapTabKey wraps focus safely without relying on offsetParent', () => {
  const prevDoc = globalThis.document;
  try {
    let focused = null;
    const makeEl = (id, { rects = 1, disabled = false, ariaHidden = null } = {}) => ({
      id,
      disabled,
      getAttribute: (name) => (name === 'aria-hidden' ? ariaHidden : null),
      getClientRects: () => Array.from({ length: rects }),
      focus: () => { focused = id; }
    });

    const first = makeEl('first');
    const hidden = makeEl('hidden', { rects: 0 });
    const ariaHidden = makeEl('aria-hidden', { ariaHidden: 'true' });
    const last = makeEl('last');
    const container = {
      querySelectorAll: () => [first, hidden, ariaHidden, last]
    };

    globalThis.document = { activeElement: last };
    let prevented = false;
    trapTabKey({ key: 'Tab', shiftKey: false, preventDefault: () => { prevented = true; } }, container);
    assert.equal(prevented, true);
    assert.equal(focused, 'first');

    globalThis.document = { activeElement: first };
    prevented = false;
    trapTabKey({ key: 'Tab', shiftKey: true, preventDefault: () => { prevented = true; } }, container);
    assert.equal(prevented, true);
    assert.equal(focused, 'last');

    // Non-Tab keys are ignored
    prevented = false;
    focused = null;
    trapTabKey({ key: 'Enter', shiftKey: false, preventDefault: () => { prevented = true; } }, container);
    assert.equal(prevented, false);
    assert.equal(focused, null);
  } finally {
    globalThis.document = prevDoc;
  }
});

test('restoreFocus prefers connected trigger and falls back to last selector match', () => {
  const prevDoc = globalThis.document;
  try {
    let focused = null;
    const connected = { isConnected: true, focus: () => { focused = 'trigger'; } };
    const detached = { isConnected: false, focus: () => { focused = 'detached'; } };
    const fb1 = { focus: () => { focused = 'fb1'; } };
    const fb2 = { focus: () => { focused = 'fb2'; } };
    globalThis.document = { querySelectorAll: () => [fb1, fb2] };

    restoreFocus(connected);
    assert.equal(focused, 'trigger');

    focused = null;
    restoreFocus(detached);
    assert.equal(focused, 'fb2');

    focused = null;
    restoreFocus(null);
    assert.equal(focused, 'fb2');
  } finally {
    globalThis.document = prevDoc;
  }
});
