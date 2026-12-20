// Shared transient feedback (toasts) and one-at-a-time confirmation state.
// Pure of the DOM: timers are injectable so expiry is unit-testable.

export const TOAST_MS = 4000;
export const ERROR_TOAST_MS = 7000;

function emitter() {
  const listeners = new Set();
  return {
    subscribe(fn) {
      listeners.add(fn);
      return () => listeners.delete(fn);
    },
    emit() {
      for (const fn of [...listeners]) fn();
    }
  };
}

const messageOf = (err, fallback) => (err instanceof Error && err.message ? err.message : fallback);

// One live notice at a time: a new notice replaces the old one and its timer.
export function createFeedback({ setTimer = setTimeout, clearTimer = clearTimeout } = {}) {
  const bus = emitter();
  let toast = null;
  let timer;
  let seq = 0;

  function clear() {
    clearTimer(timer);
    timer = undefined;
    if (toast) {
      toast = null;
      bus.emit();
    }
  }

  function show(kind, message, ms) {
    clearTimer(timer);
    const id = ++seq;
    toast = { id, kind, message };
    timer = setTimer(() => {
      if (toast?.id === id) clear();
    }, ms);
    bus.emit();
    return id;
  }

  return {
    subscribe: bus.subscribe,
    current: () => toast,
    success: (message) => show('success', message, TOAST_MS),
    error: (err, fallback = 'Something went wrong') => show('error', messageOf(err, fallback), ERROR_TOAST_MS),
    dismiss(id) {
      if (toast?.id === id) clear();
    },
    clear
  };
}

// Confirmation request. `run` executes at most once; failure keeps the dialog
// open with the error so nothing is reported as done when it was not.
export function createConfirm() {
  const bus = emitter();
  let state = null;

  const set = (next) => {
    state = next;
    bus.emit();
  };

  return {
    subscribe: bus.subscribe,
    current: () => state,
    // spec: { title, message, confirmLabel, run, trigger?, password? }
    ask(spec) {
      if (state) return false;
      set({ ...spec, busy: false, error: '' });
      return true;
    },
    cancel() {
      if (state && !state.busy) set(null);
    },
    async confirm(...args) {
      const s = state;
      if (!s || s.busy) return false;
      set({ ...s, busy: true, error: '' });
      try {
        await s.run(...args);
      } catch (err) {
        if (state) set({ ...state, busy: false, error: messageOf(err, 'Could not complete the action') });
        return false;
      }
      if (state) set(null);
      return true;
    },
    // Drop any pending confirmation without running it (identity change).
    reset() {
      if (state) set(null);
    }
  };
}

export const feedback = createFeedback();
export const confirmer = createConfirm();
