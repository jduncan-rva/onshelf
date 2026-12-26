/**
 * Pure OpenWarnings direct-suggestion helpers shared by OpenWarningsContributeModal,
 * ContentWarnings, and Node unit tests.
 */
export const CONTRIBUTION_NOTE_MAX_BYTES = 240;
export const CONTRIBUTION_SCOPE_MAX_CHARS = 64;
export const CC0_LICENSE_URL = 'https://creativecommons.org/publicdomain/zero/1.0/';

const VALID_SEVERITIES = new Set(['', 'minor', 'moderate', 'graphic']);
const encoder = new TextEncoder();

export function utf8ByteLength(value) {
  return encoder.encode(String(value ?? '')).length;
}

export function validateContributionNote(note) {
  const trimmed = String(note ?? '').trim();
  const bytes = utf8ByteLength(trimmed);
  if (bytes > CONTRIBUTION_NOTE_MAX_BYTES) {
    return {
      valid: false,
      bytes,
      max: CONTRIBUTION_NOTE_MAX_BYTES,
      error: 'This note is too long — shorten it a little before sending.'
    };
  }
  return { valid: true, bytes, max: CONTRIBUTION_NOTE_MAX_BYTES, error: '' };
}

export function validateContributionScope(scope) {
  const trimmed = String(scope ?? '').trim();
  const length = trimmed.length;
  if (length > CONTRIBUTION_SCOPE_MAX_CHARS) {
    return {
      valid: false,
      length,
      max: CONTRIBUTION_SCOPE_MAX_CHARS,
      error: `Keep this detail short (${CONTRIBUTION_SCOPE_MAX_CHARS} characters or fewer).`
    };
  }
  return { valid: true, length, max: CONTRIBUTION_SCOPE_MAX_CHARS, error: '' };
}

function selectedWarningsOf(items) {
  if (!Array.isArray(items)) return [];
  return items.filter((w) => w && w.selected !== false);
}

/**
 * Validates reader selections, note/scope caps, and confirmation, then shapes the exact
 * POST /api/v1/works/{id}/content-warnings/contribution body. The server rebuilds public
 * book metadata and separates canonical vs custom labels by local_id.
 */
export function buildContributionPostBody(items, { cc0Confirmed = false, originalObservation = false } = {}) {
  const selected = selectedWarningsOf(items);
  if (selected.length === 0) {
    return { error: 'Select at least one warning to suggest.' };
  }

  const warnings = [];
  for (const item of selected) {
    const localId = String(item?.local_id ?? '').trim();
    if (!localId) {
      return { error: "One of the selected warnings couldn't be read. Close this dialog and try again." };
    }
    if (item.unmapped) {
      warnings.push({
        local_id: localId,
        severity: '',
        spoiler: false,
        scope: '',
        note: ''
      });
      continue;
    }
    const label = item.canonical_label || item.label || 'Warning';
    const rawSeverity = String(item.severity ?? '').trim().toLowerCase();
    if (!VALID_SEVERITIES.has(rawSeverity)) {
      return { error: `Choose a valid severity for “${label}”.` };
    }
    const scopeCheck = validateContributionScope(item.scope);
    if (!scopeCheck.valid) {
      return { error: `${label}: ${scopeCheck.error}` };
    }
    const noteCheck = validateContributionNote(item.note);
    if (!noteCheck.valid) {
      return { error: `${label}: ${noteCheck.error}` };
    }
    warnings.push({
      local_id: localId,
      severity: rawSeverity,
      spoiler: Boolean(item.spoiler),
      scope: String(item.scope ?? '').trim(),
      note: String(item.note ?? '').trim()
    });
  }

  if (cc0Confirmed !== true || originalObservation !== true) {
    return { error: 'Check the confirmation box before sending your suggestion.' };
  }

  return {
    body: {
      warnings,
      cc0_confirmed: true,
      original_observation: true
    }
  };
}

/**
 * Counts non-manual warnings on a WorkDetail's warnings array for the quiet
 * omission caption beside the Book Detail trigger.
 */
export function summarizeNonManualWarnings(warnings) {
  let closedSource = 0;
  let dataset = 0;
  if (!Array.isArray(warnings)) return { closedSource, dataset, total: 0 };
  for (const w of warnings) {
    if (!w) continue;
    if (w.origin === 'openwarnings') {
      dataset += 1;
      continue;
    }
    const src = String(w.source ?? '').trim().toLowerCase();
    if (src && src !== 'manual') {
      closedSource += 1;
    }
  }
  return { closedSource, dataset, total: closedSource + dataset };
}

/**
 * Compact one-line caption explaining omitted non-manual warnings next to the trigger.
 */
export function formatCompactExclusionCaption(counts = {}) {
  const closed = Math.max(0, Math.trunc(Number(counts?.closedSource ?? counts?.excluded_closed_source_count ?? 0) || 0));
  const dataset = Math.max(0, Math.trunc(Number(counts?.dataset ?? counts?.excluded_dataset_count ?? 0) || 0));
  const identical = Math.max(0, Math.trunc(Number(counts?.identical ?? counts?.excluded_identical_count ?? 0) || 0));
  const parts = [];
  if (closed > 0) parts.push(`${closed} imported`);
  if (dataset > 0) parts.push(`${dataset} dataset`);
  if (identical > 0) parts.push(`${identical} already matched`);
  if (parts.length === 0) return '';
  return `Manual warnings only (${parts.join(', ')} omitted).`;
}

/**
 * Plain-English exclusion note shown inside the review modal when any warnings
 * were omitted from the suggestion list.
 */
export function formatExcludedWarningsNotice(counts = {}) {
  const closed = Math.max(0, Math.trunc(Number(counts?.excluded_closed_source_count ?? 0) || 0));
  const dataset = Math.max(0, Math.trunc(Number(counts?.excluded_dataset_count ?? 0) || 0));
  const identical = Math.max(0, Math.trunc(Number(counts?.excluded_identical_count ?? 0) || 0));
  const reasons = [];
  if (closed > 0) {
    reasons.push(
      `${closed} ${closed === 1 ? 'warning' : 'warnings'} imported from closed sites (such as StoryGraph) can't be shared.`
    );
  }
  if (dataset > 0) {
    reasons.push(
      `${dataset} ${dataset === 1 ? 'warning is' : 'warnings are'} already in OpenWarnings.`
    );
  }
  if (identical > 0) {
    reasons.push(
      `${identical} ${identical === 1 ? 'warning matches' : 'warnings match'} an existing OpenWarnings entry.`
    );
  }
  return reasons.join(' ');
}

export function parseRetryAfterSeconds(headerValue, bodySeconds) {
  const fromBody = Number(bodySeconds);
  if (Number.isFinite(fromBody) && fromBody > 0) return Math.ceil(fromBody);
  const raw = String(headerValue ?? '').trim();
  if (!raw) return null;
  const fromHeader = Number(raw);
  if (Number.isFinite(fromHeader) && fromHeader > 0) return Math.ceil(fromHeader);
  return null;
}

/**
 * Maps HTTP failures to plain-English reader messages (BRAND.md §8).
 * Never surfaces endpoints, queues, env vars, GitHub Issues, or YAML.
 */
export function formatContributionError(status, data, retryAfterHeader = '') {
  if (status === 429) {
    const seconds = parseRetryAfterSeconds(retryAfterHeader, data?.retry_after_seconds);
    if (seconds) {
      return `Too many suggestions were sent recently. Try again in ${seconds} ${seconds === 1 ? 'second' : 'seconds'}.`;
    }
    return 'Too many suggestions were sent recently. Wait a moment and try again.';
  }
  if (status === 409) {
    return "Suggestions aren't available right now. Try again later.";
  }
  if (status === 503) {
    return 'OpenWarnings is busy right now. Wait a moment and try again.';
  }
  if (status === 502) {
    return "Couldn't reach OpenWarnings right now. Try again in a moment.";
  }
  if (status === 400) {
    return "Your suggestion couldn't be sent. Check your selected warnings and notes, then try again.";
  }
  if (status === 404) {
    return "This book couldn't be found. Close this dialog and refresh the page.";
  }
  return "Couldn't send your suggestion. Try again in a moment.";
}
