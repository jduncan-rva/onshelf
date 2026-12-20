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
 * Restores focus to the original trigger element if still connected,
 * otherwise focuses the last matching fallback element.
 */
export function restoreFocus(trigger, fallbackSelector = '[data-focus-fallback]') {
  if (trigger && trigger.isConnected && typeof trigger.focus === 'function') {
    trigger.focus();
    return;
  }
  if (typeof document === 'undefined' || !fallbackSelector) return;
  const fallbacks = Array.from(document.querySelectorAll(fallbackSelector));
  const last = fallbacks[fallbacks.length - 1];
  if (last && typeof last.focus === 'function') {
    last.focus();
  }
}
