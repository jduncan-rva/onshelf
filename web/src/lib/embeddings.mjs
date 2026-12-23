// An omitted key preserves the saved secret; an empty string explicitly clears it.
export function providerPayload(settings, key, clear = false) {
  const { enabled, base_url, model_id } = settings;
  return { enabled, base_url, model_id, ...(clear ? { api_key: '' } : key ? { api_key: key } : {}) };
}

// Backfill needs an enabled, saved provider (the server answers 409 otherwise).
export function canBackfill(saved) {
  return Boolean(saved?.enabled && saved.base_url && saved.model_id);
}

// Only a degraded search surfaces a notice; lexical, hybrid and absent modes stay silent.
// Degraded covers every search stage (embedding or reranker), so the fallback copy is stage-neutral.
export function degradedSearchNotice(res) {
  if (res?.search_mode !== 'degraded') return '';
  return res.search_warning || 'Search ranking is unavailable; showing keyword results only.';
}

export function backfillMessage(queued) {
  return queued === 0 ? 'Backfill started; every book already has a current embedding.' : `Backfill started; ${queued} ${queued === 1 ? 'book' : 'books'} queued.`;
}
