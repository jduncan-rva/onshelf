/**
 * Shared overlay focus-trap and focus-restore helpers.
 */

export const FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])'
].join(', ');

/**
 * Pure wrap-around focus target selector for Tab / Shift+Tab inside a trap.
 * Returns the element to focus when focus should wrap (or enter the trap), or null otherwise.
 */
export function nextTrapTarget(focusables, activeElement, shiftKey) {
  if (!Array.isArray(focusables) || focusables.length === 0) return null;
  const first = focusables[0];
  const last = focusables[focusables.length - 1];
  const idx = focusables.indexOf(activeElement);

  if (idx === -1) {
    return shiftKey ? last : first;
  }
  if (shiftKey && idx === 0) {
    return last;
  }
  if (!shiftKey && idx === focusables.length - 1) {
    return first;
  }
  return null;
}

function isVisibleFocusable(el) {
  if (!el || el.disabled) return false;
  if (el.getAttribute?.('aria-hidden') === 'true') return false;
  if (el.getAttribute?.('tabindex') === '-1') return false;
  if (typeof el.getClientRects === 'function' && el.getClientRects().length === 0) return false;
  if (typeof getComputedStyle === 'function') {
    const style = getComputedStyle(el);
    if (style.display === 'none' || style.visibility === 'hidden') return false;
  }
  return true;
}

/**
 * Traps Tab / Shift+Tab focus within `container` (safe inside `position: fixed` overlays).
 */
export function trapTabKey(event, container) {
  if (!event || event.key !== 'Tab' || !container) return;
  const focusables = Array.from(container.querySelectorAll(FOCUSABLE_SELECTOR)).filter(isVisibleFocusable);
  if (focusables.length === 0) {
    event.preventDefault();
    return;
  }
  const active = typeof document !== 'undefined' ? document.activeElement : null;
  const target = nextTrapTarget(focusables, active, Boolean(event.shiftKey));
  if (target) {
    event.preventDefault();
    target.focus?.();
  }
}

/**
 * Creates a ref-counted scroll lock that freezes the background document without
 * collapsing scrollable height or losing scroll position on mobile sheets.
 */
export function createScrollLock() {
  let count = 0;
  let saved = null;

  function applyLock(doc, win) {
    const body = doc.body;
    const html = doc.documentElement;
    const scrollY = Number(win.scrollY ?? win.pageYOffset ?? html?.scrollTop ?? 0) || 0;
    const scrollX = Number(win.scrollX ?? win.pageXOffset ?? html?.scrollLeft ?? 0) || 0;
    saved = {
      doc,
      win,
      scrollX,
      scrollY,
      bodyOverflow: body.style.overflow,
      bodyPosition: body.style.position,
      bodyTop: body.style.top,
      bodyLeft: body.style.left,
      bodyRight: body.style.right,
      bodyWidth: body.style.width,
      htmlOverflow: html?.style ? html.style.overflow : null
    };
    if (html?.style) html.style.overflow = 'hidden';
    body.style.overflow = 'hidden';
    body.style.position = 'fixed';
    body.style.top = scrollY ? `-${scrollY}px` : '0px';
    body.style.left = scrollX ? `-${scrollX}px` : '0px';
    body.style.right = '0';
    body.style.width = '100%';
  }

  function releaseLock() {
    if (!saved) return;
    const prev = saved;
    saved = null;
    const body = prev.doc.body;
    const html = prev.doc.documentElement;
    if (html?.style && prev.htmlOverflow !== null) {
      html.style.overflow = prev.htmlOverflow;
    }
    body.style.overflow = prev.bodyOverflow;
    body.style.position = prev.bodyPosition;
    body.style.top = prev.bodyTop;
    body.style.left = prev.bodyLeft;
    body.style.right = prev.bodyRight;
    body.style.width = prev.bodyWidth;
    prev.win.scrollTo?.({ top: prev.scrollY, left: prev.scrollX, behavior: 'instant' });
  }

  return {
    lock(doc = globalThis.document, win = globalThis.window) {
      if (!doc?.body?.style || !win) return () => {};
      if (count === 0) applyLock(doc, win);
      count += 1;
      let released = false;
      return () => {
        if (released) return;
        released = true;
        count = Math.max(0, count - 1);
        if (count === 0) releaseLock();
      };
    },
    activeCount() {
      return count;
    }
  };
}

const defaultScrollLock = createScrollLock();

/**
 * Acquires the shared document scroll lock (safe for overlapping overlays).
 * Returns an idempotent release function that restores scroll position once the last lock releases.
 */
export function lockBodyScroll(doc = globalThis.document, win = globalThis.window) {
  return defaultScrollLock.lock(doc, win);
}

/**
 * Returns true when focus currently rests on a real connected element outside `excluded`
 * (not null, body, documentElement, or a descendant of `excluded`).
 */
export function hasExternalFocus(doc = globalThis.document, excluded = null) {
  const active = doc?.activeElement;
  if (!active || active === doc.body || active === doc.documentElement) return false;
  if (excluded && (active === excluded || excluded.contains?.(active))) return false;
  return true;
}

/**
 * Finds the rendered book card or Up Next row trigger for `workId` without
 * relying on browser pointer-click focus behavior (e.g. mobile/iOS Safari).
 */
export function findWorkTrigger(workId, doc = globalThis.document) {
  if (!workId || !doc || typeof doc.querySelectorAll !== 'function') return null;
  return Array.from(doc.querySelectorAll('[data-work-id]')).find(
    (el) => el?.getAttribute?.('data-work-id') === workId
  ) ?? null;
}

/**
 * Captures surviving neighboring item controls around a trigger element so focus
 * can land next to where the item lived if an edit removes or deletes it.
 */
export function captureFocusNeighbors(
  trigger,
  itemSelector = 'article, li',
  targetSelector = '[data-work-id], button:not([disabled]), a[href]'
) {
  const item = trigger?.closest?.(itemSelector);
  const parent = item?.parentElement;
  if (!item || !parent?.children) return [];
  const items = Array.from(parent.children);
  const idx = items.indexOf(item);
  if (idx === -1) return [];
  const ordered = [...items.slice(idx + 1), ...items.slice(0, idx).reverse()];
  return ordered
    .map((el) => el?.querySelector?.('[data-work-id]') || el?.querySelector?.(targetSelector))
    .filter((el) => el && el !== trigger);
}

function focusWithoutScroll(el) {
  if (!el || typeof el.focus !== 'function') return null;
  el.focus({ preventScroll: true });
  return el;
}

/**
 * Captures the currently focused book card/row before an in-place refresh mutates the list.
 * Returns a callback to run after DOM update that moves focus to a surviving neighbor only
 * if that card was detached and the user did not move focus elsewhere.
 */
export function createPendingFocusRestore(doc = globalThis.document) {
  const active = doc?.activeElement;
  if (!active?.hasAttribute?.('data-work-id')) return null;
  const neighbors = captureFocusNeighbors(active);
  return () => {
    if (active.isConnected || hasExternalFocus(doc)) return null;
    return restoreFocus(null, undefined, neighbors);
  };
}

/**
 * Restores focus without scrolling the page: tries the original trigger if still connected,
 * then the first connected surviving neighbor, then the last matching fallback selector.
 */
export function restoreFocus(trigger, fallbackSelector = '[data-focus-fallback]', fallbackTargets = null) {
  if (trigger && trigger.isConnected && typeof trigger.focus === 'function') {
    return focusWithoutScroll(trigger);
  }
  if (Array.isArray(fallbackTargets)) {
    const neighbor = fallbackTargets.find((el) => el && el.isConnected && typeof el.focus === 'function');
    if (neighbor) return focusWithoutScroll(neighbor);
  }
  if (typeof document === 'undefined' || !fallbackSelector) return null;
  const fallbacks = Array.from(document.querySelectorAll(fallbackSelector));
  return focusWithoutScroll(fallbacks[fallbacks.length - 1]);
}

/**
 * Restores focus when a top-layer confirmation dialog closes without scrolling or
 * overriding focus that another overlay already restored to a surviving element.
 */
export function restoreDialogFallback(
  trigger,
  dialogEl,
  fallbackSelector = '[data-focus-fallback]',
  doc = globalThis.document
) {
  if (trigger && trigger.isConnected && typeof trigger.focus === 'function') {
    return focusWithoutScroll(trigger);
  }
  if (hasExternalFocus(doc, dialogEl)) return null;
  if (!doc || !fallbackSelector) return null;
  const target = Array.from(doc.querySelectorAll(fallbackSelector)).at(-1);
  if (!target || typeof target.focus !== 'function') return null;
  if (!target.matches?.('button, a, input, select, textarea, [tabindex]')) {
    target.tabIndex = -1;
  }
  return focusWithoutScroll(target);
}
