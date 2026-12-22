import test from 'node:test';
import assert from 'node:assert/strict';
import {
  FOCUSABLE_SELECTOR,
  captureFocusNeighbors,
  createPendingFocusRestore,
  createScrollLock,
  findWorkTrigger,
  hasExternalFocus,
  nextTrapTarget,
  restoreDialogFallback,
  restoreFocus,
  trapTabKey
} from './dialog.mjs';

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

test('restoreFocus prefers connected trigger, then surviving neighbor, then last fallback selector with preventScroll', () => {
  const prevDoc = globalThis.document;
  try {
    const calls = [];
    const makeEl = (id, isConnected = true) => ({
      id,
      isConnected,
      focus: (opts) => { calls.push({ id, opts }); }
    });
    const connected = makeEl('trigger', true);
    const detached = makeEl('detached', false);
    const detachedNeighbor = makeEl('n-gone', false);
    const liveNeighbor = makeEl('n-live', true);
    const fb1 = makeEl('fb1', true);
    const fb2 = makeEl('fb2', true);
    globalThis.document = { querySelectorAll: () => [fb1, fb2] };

    assert.equal(restoreFocus(connected, undefined, [liveNeighbor]), connected);
    assert.deepEqual(calls, [{ id: 'trigger', opts: { preventScroll: true } }]);

    calls.length = 0;
    assert.equal(restoreFocus(detached, undefined, [detachedNeighbor, liveNeighbor]), liveNeighbor);
    assert.deepEqual(calls, [{ id: 'n-live', opts: { preventScroll: true } }]);

    calls.length = 0;
    assert.equal(restoreFocus(detached, undefined, [detachedNeighbor]), fb2);
    assert.deepEqual(calls, [{ id: 'fb2', opts: { preventScroll: true } }]);

    calls.length = 0;
    assert.equal(restoreFocus(null), fb2);
    assert.deepEqual(calls, [{ id: 'fb2', opts: { preventScroll: true } }]);
  } finally {
    globalThis.document = prevDoc;
  }
});

test('captureFocusNeighbors orders following siblings before preceding siblings and prefers data-work-id', () => {
  const makeCard = (id) => {
    const btn = { id, isConnected: true };
    const article = {
      querySelector: (sel) => (sel === '[data-work-id]' ? btn : null)
    };
    return { article, btn };
  };
  const c0 = makeCard('w0');
  const c1 = makeCard('w1');
  const c2 = makeCard('w2');
  const c3 = makeCard('w3');
  const grid = { children: [c0.article, c1.article, c2.article, c3.article] };
  for (const c of [c0, c1, c2, c3]) {
    c.article.parentElement = grid;
    c.btn.closest = () => c.article;
  }

  assert.deepEqual(
    captureFocusNeighbors(c1.btn).map((el) => el.id),
    ['w2', 'w3', 'w0']
  );
  assert.deepEqual(
    captureFocusNeighbors(c3.btn).map((el) => el.id),
    ['w2', 'w1', 'w0']
  );
  assert.deepEqual(captureFocusNeighbors({}), []);
});

test('createScrollLock is ref-counted, idempotent, preserves initial scroll across overlapping locks, and restores styles before scrollTo', () => {
  const scrollCalls = [];
  const doc = {
    body: {
      style: {
        overflow: 'auto',
        position: '',
        top: '',
        left: '',
        right: '',
        width: ''
      }
    },
    documentElement: {
      style: { overflow: '' },
      scrollTop: 0,
      scrollLeft: 0
    }
  };
  const win = {
    scrollY: 640,
    scrollX: 0,
    scrollTo: (opts) => {
      scrollCalls.push({
        opts,
        positionDuringScroll: doc.body.style.position,
        overflowDuringScroll: doc.body.style.overflow,
        htmlOverflowDuringScroll: doc.documentElement.style.overflow
      });
      win.scrollY = opts.top;
      win.scrollX = opts.left;
    }
  };

  const lock = createScrollLock();
  assert.equal(lock.activeCount(), 0);

  const release1 = lock.lock(doc, win);
  assert.equal(lock.activeCount(), 1);
  assert.equal(doc.body.style.position, 'fixed');
  assert.equal(doc.body.style.top, '-640px');
  assert.equal(doc.body.style.left, '0px');
  assert.equal(doc.body.style.overflow, 'hidden');
  assert.equal(doc.documentElement.style.overflow, 'hidden');

  // Overlapping lock sees scrollY 0 while fixed, must NOT clobber saved 640.
  win.scrollY = 0;
  const release2 = lock.lock(doc, win);
  assert.equal(lock.activeCount(), 2);

  // Releasing one lock keeps body locked.
  release1();
  release1(); // idempotent
  assert.equal(lock.activeCount(), 1);
  assert.equal(doc.body.style.position, 'fixed');
  assert.equal(scrollCalls.length, 0);

  // Releasing final lock restores styles BEFORE instant scrollTo.
  release2();
  assert.equal(lock.activeCount(), 0);
  assert.equal(doc.body.style.position, '');
  assert.equal(doc.body.style.top, '');
  assert.equal(doc.body.style.left, '');
  assert.equal(doc.body.style.right, '');
  assert.equal(doc.body.style.width, '');
  assert.equal(doc.body.style.overflow, 'auto');
  assert.equal(doc.documentElement.style.overflow, '');
  assert.deepEqual(scrollCalls, [
    {
      opts: { top: 640, left: 0, behavior: 'instant' },
      positionDuringScroll: '',
      overflowDuringScroll: 'auto',
      htmlOverflowDuringScroll: ''
    }
  ]);

  // Missing DOM globals safely no-op.
  const noop = lock.lock(null, null);
  assert.equal(lock.activeCount(), 0);
  noop();
});

test('findWorkTrigger matches exact data-work-id independently of activeElement', () => {
  const elA = { getAttribute: (name) => (name === 'data-work-id' ? 'work"a' : null) };
  const elB = { getAttribute: (name) => (name === 'data-work-id' ? 'work-b' : null) };
  const doc = { querySelectorAll: (sel) => (sel === '[data-work-id]' ? [elA, elB] : []) };

  assert.equal(findWorkTrigger('work-b', doc), elB);
  assert.equal(findWorkTrigger('work"a', doc), elA);
  assert.equal(findWorkTrigger('missing', doc), null);
  assert.equal(findWorkTrigger('', doc), null);
});

test('hasExternalFocus ignores null, body, documentElement, and excluded container descendants', () => {
  const body = { id: 'body' };
  const html = { id: 'html' };
  const inside = { id: 'inside' };
  const outside = { id: 'outside' };
  const dialog = { contains: (el) => el === inside };

  assert.equal(hasExternalFocus({ activeElement: null, body, documentElement: html }), false);
  assert.equal(hasExternalFocus({ activeElement: body, body, documentElement: html }), false);
  assert.equal(hasExternalFocus({ activeElement: html, body, documentElement: html }), false);
  assert.equal(hasExternalFocus({ activeElement: dialog, body, documentElement: html }, dialog), false);
  assert.equal(hasExternalFocus({ activeElement: inside, body, documentElement: html }, dialog), false);
  assert.equal(hasExternalFocus({ activeElement: outside, body, documentElement: html }, dialog), true);
});

test('createPendingFocusRestore restores surviving neighbor only when detached and focus did not move elsewhere', () => {
  const prevDoc = globalThis.document;
  try {
    const calls = [];
    const makeCard = (id) => {
      const btn = {
        id,
        isConnected: true,
        hasAttribute: (name) => name === 'data-work-id',
        focus: (opts) => { calls.push({ id, opts }); }
      };
      const article = { querySelector: (sel) => (sel === '[data-work-id]' ? btn : null) };
      return { btn, article };
    };
    const c1 = makeCard('w1');
    const c2 = makeCard('w2');
    const grid = { children: [c1.article, c2.article] };
    for (const c of [c1, c2]) {
      c.article.parentElement = grid;
      c.btn.closest = () => c.article;
    }
    const body = { id: 'body' };
    const doc = { activeElement: c1.btn, body, documentElement: { id: 'html' }, querySelectorAll: () => [] };
    globalThis.document = doc;

    // Still connected -> no focus change.
    const restoreConnected = createPendingFocusRestore(doc);
    assert.equal(restoreConnected(), null);
    assert.deepEqual(calls, []);

    // Detached and browser reset focus to body -> focuses surviving neighbor with preventScroll.
    const restoreDetached = createPendingFocusRestore(doc);
    c1.btn.isConnected = false;
    doc.activeElement = body;
    assert.equal(restoreDetached(), c2.btn);
    assert.deepEqual(calls, [{ id: 'w2', opts: { preventScroll: true } }]);

    // Detached but user moved focus elsewhere -> does not steal focus.
    calls.length = 0;
    const searchInput = { id: 'shelf-search' };
    doc.activeElement = searchInput;
    assert.equal(restoreDetached(), null);
    assert.deepEqual(calls, []);

    // Non-card active element -> returns null.
    assert.equal(createPendingFocusRestore(doc), null);
  } finally {
    globalThis.document = prevDoc;
  }
});

test('restoreDialogFallback uses preventScroll and does not override surviving external focus', () => {
  const calls = [];
  const body = { id: 'body' };
  const html = { id: 'html' };
  const dialogBtn = { id: 'dialog-btn' };
  const dialog = { contains: (el) => el === dialogBtn };
  const neighbor = { id: 'neighbor', isConnected: true };
  const trigger = {
    id: 'trigger',
    isConnected: true,
    focus: (opts) => { calls.push({ id: 'trigger', opts }); }
  };
  const fallback = {
    id: 'main',
    tabIndex: 0,
    matches: () => false,
    focus: (opts) => { calls.push({ id: 'main', opts, tabIndex: fallback.tabIndex }); }
  };
  const doc = {
    activeElement: dialogBtn,
    body,
    documentElement: html,
    querySelectorAll: () => [fallback]
  };

  // Connected trigger restores with preventScroll.
  assert.equal(restoreDialogFallback(trigger, dialog, '[data-focus-fallback]', doc), trigger);
  assert.deepEqual(calls, [{ id: 'trigger', opts: { preventScroll: true } }]);

  // Detached trigger with external focus already restored -> leaves it alone.
  calls.length = 0;
  trigger.isConnected = false;
  doc.activeElement = neighbor;
  assert.equal(restoreDialogFallback(trigger, dialog, '[data-focus-fallback]', doc), null);
  assert.deepEqual(calls, []);

  // Detached trigger without external focus -> sets tabIndex=-1 and focuses fallback with preventScroll.
  doc.activeElement = dialogBtn;
  assert.equal(restoreDialogFallback(trigger, dialog, '[data-focus-fallback]', doc), fallback);
  assert.deepEqual(calls, [{ id: 'main', opts: { preventScroll: true }, tabIndex: -1 }]);
});
