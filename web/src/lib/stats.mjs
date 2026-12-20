/**
 * Stats view helpers: year discovery, multi-year comparison rows, and
 * latest-request-only async handling. Shared by StatsView and node unit tests.
 */

/** Server-discovered years plus the selected/current ones, deduplicated, newest first. */
export function yearOptions(availableYears, ...extra) {
  const set = new Set([...(availableYears ?? []), ...extra].filter(Boolean));
  return [...set].sort((a, b) => (a < b ? 1 : a > b ? -1 : 0));
}

/** One row per discoverable year (newest first); years without dated completions are zero rows. */
export function yearComparisonRows(availableYears, booksByYear) {
  const byYear = new Map((booksByYear ?? []).map((y) => [y.year, y]));
  return yearOptions(availableYears, ...byYear.keys()).map((year) => {
    const y = byYear.get(year);
    return {
      year,
      books: y?.books ?? 0,
      pages: y?.pages ?? 0,
      listening_seconds: y?.listening_seconds ?? 0
    };
  });
}

/**
 * Only the most recently begun request is "latest". begin() aborts the previous
 * request; cancel() invalidates everything (component cleanup).
 */
export function createLatestRequest() {
  let seq = 0;
  let controller = null;
  return {
    begin() {
      controller?.abort();
      controller = new AbortController();
      const id = ++seq;
      return { signal: controller.signal, isLatest: () => id === seq };
    },
    cancel() {
      seq++;
      controller?.abort();
      controller = null;
    }
  };
}

/**
 * Runs fetcher(signal) as the latest request. Stale results/errors are ignored and
 * never touch loading. Callbacks: onStart, onSuccess(data), onError(err), onSettled.
 */
export async function runLatest(latest, fetcher, { onStart, onSuccess, onError, onSettled }) {
  const req = latest.begin();
  onStart?.();
  try {
    const data = await fetcher(req.signal);
    if (req.isLatest()) onSuccess?.(data);
  } catch (err) {
    if (req.isLatest()) onError?.(err);
  } finally {
    if (req.isLatest()) onSettled?.();
  }
}
