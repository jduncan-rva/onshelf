// An omitted key preserves the saved secret; an empty string explicitly clears it.
export function llmPayload(settings, key, clear = false) {
  const { enabled, base_url, model_id, suppress_reasoning } = settings;
  return { enabled, base_url, model_id, suppress_reasoning, ...(clear ? { api_key: '' } : key ? { api_key: key } : {}) };
}

export function extractionLabel(extraction) {
  if (!extraction) return 'Not requested';
  return ({ pending: 'Queued', processing: 'Processing', completed: 'Completed', failed: 'Failed' })[extraction.status] ?? extraction.status;
}
