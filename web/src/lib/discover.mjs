/**
 * Pure helpers for the Reading Desk Discover rail, shared by
 * DiscoverRail.svelte and node unit tests.
 */

export function normalizeDiscoverRail(data) {
  return {
    status: data?.status ?? 'unavailable',
    generated_at: data?.generated_at ?? null,
    candidates: Array.isArray(data?.candidates) ? data.candidates : []
  };
}

/**
 * Calm single-line status copy for the Discover rail, or '' when no line
 * is needed (ready with cached candidates). Never returns error-banner copy.
 */
export function discoverStatusCopy(status, candidateCount = 0) {
  const hasItems = candidateCount > 0;
  switch (status) {
    case 'pending':
      return hasItems
        ? 'Refreshing suggestions in the background…'
        : 'Gathering a few suggestions from outside your library…';
    case 'insufficient_history':
      return hasItems
        ? ''
        : 'Finish or rate a few books and suggestions will appear here.';
    case 'unavailable':
      return hasItems
        ? 'Refresh unavailable right now. Showing your last saved suggestions.'
        : 'Suggestions are unavailable right now.';
    case 'ready':
      return hasItems ? '' : 'No new suggestions right now.';
    default:
      return '';
  }
}

/**
 * Transitions the rail to 'pending' while preserving any cached candidates
 * so manual refresh never blanks the shelf.
 */
export function applyRefreshState(rail) {
  return {
    status: 'pending',
    generated_at: rail?.generated_at ?? null,
    candidates: Array.isArray(rail?.candidates) ? rail.candidates : []
  };
}

/**
 * Optimistically removes the candidate with `id` and records its original
 * index so a failed request can restore it in place.
 */
export function removeCandidate(candidates, id) {
  const list = Array.isArray(candidates) ? candidates : [];
  const index = list.findIndex((item) => item?.id === id);
  if (index === -1) {
    return { next: list, removed: null, index: -1 };
  }
  const removed = list[index];
  const next = [...list.slice(0, index), ...list.slice(index + 1)];
  return { next, removed, index };
}

/**
 * Restores a previously removed candidate at its original position
 * (clamped to current list bounds) without duplicating by id.
 */
export function restoreCandidate(candidates, removed, index) {
  const list = Array.isArray(candidates) ? candidates : [];
  if (!removed?.id) return list;
  if (list.some((item) => item?.id === removed.id)) return list;
  const pos = Number.isFinite(index) ? Math.max(0, Math.min(Math.trunc(index), list.length)) : list.length;
  return [...list.slice(0, pos), removed, ...list.slice(pos)];
}

export const DISCOVER_POLL_BASE_MS = 3000;
export const DISCOVER_POLL_MAX_MS = 30000;
export const DISCOVER_POLL_MAX_ATTEMPTS = 10;

/**
 * Returns the delay in ms before the next pending Discover poll for the
 * given zero-based attempt index, or null once the attempt cap is reached.
 */
export function nextDiscoverPollDelay(attempt) {
  if (!Number.isInteger(attempt) || attempt < 0 || attempt >= DISCOVER_POLL_MAX_ATTEMPTS) {
    return null;
  }
  return Math.min(DISCOVER_POLL_BASE_MS * 2 ** attempt, DISCOVER_POLL_MAX_MS);
}

/**
 * Quietly polls `fetchRail(signal)` on the bounded Discover backoff schedule
 * until status leaves 'pending', the attempt cap is reached, or stop() runs.
 * Failed polls are ignored so cached state is preserved and retried within the cap.
 */
export function createDiscoverPoller({
  fetchRail,
  onResult,
  setTimer = setTimeout,
  clearTimer = clearTimeout,
  nextDelay = nextDiscoverPollDelay
}) {
  let timer = null;
  let ctrl = null;
  let gen = 0;

  function stop() {
    gen += 1;
    if (timer !== null) {
      clearTimer(timer);
      timer = null;
    }
    if (ctrl !== null) {
      ctrl.abort();
      ctrl = null;
    }
  }

  function schedule(attempt, runGen) {
    if (runGen !== gen) return;
    const delay = nextDelay(attempt);
    if (delay === null) return;
    timer = setTimer(async () => {
      timer = null;
      if (runGen !== gen) return;
      const ac = new AbortController();
      ctrl = ac;
      try {
        const data = await fetchRail(ac.signal);
        if (ac.signal.aborted || runGen !== gen) return;
        const next = normalizeDiscoverRail(data);
        onResult(next);
        if (next.status === 'pending') {
          schedule(attempt + 1, runGen);
        }
      } catch {
        if (ac.signal.aborted || runGen !== gen) return;
        schedule(attempt + 1, runGen);
      } finally {
        if (ctrl === ac) ctrl = null;
      }
    }, delay);
  }

  return {
    stop,
    start() {
      stop();
      schedule(0, gen);
    },
    currentGen() {
      return gen;
    }
  };
}

export function formatDiscoverAuthor(candidate) {
  if (!Array.isArray(candidate?.authors)) return '';
  return candidate.authors.filter(Boolean).join(', ');
}
