/**
 * Pure OpenWarnings CC0-1.0 contribution helpers shared by OpenWarningsContributeModal,
 * ContentWarnings, and Node unit tests.
 */
import { safeExternalUrl } from './format.mjs';

export const CONTRIBUTION_NOTE_MAX_BYTES = 240;
export const CONTRIBUTION_SCOPE_MAX_CHARS = 64;
export const OPENWARNINGS_REPO_URL = 'https://github.com/jduncan-rva/openwarnings';
export const OPENWARNINGS_SUBMIT_TEMPLATE = 'submit-warning.yml';
export const CC0_LICENSE_URL = 'https://creativecommons.org/publicdomain/zero/1.0/';

const VALID_SEVERITIES = new Set(['', 'minor', 'moderate', 'graphic']);
const encoder = new TextEncoder();

export function utf8ByteLength(value) {
  return encoder.encode(String(value ?? '')).length;
}

export function normalizeContributionSeverity(value) {
  const s = String(value ?? '').trim().toLowerCase();
  return VALID_SEVERITIES.has(s) ? s : '';
}

export function validateContributionNote(note) {
  const trimmed = String(note ?? '').trim();
  const bytes = utf8ByteLength(trimmed);
  if (bytes > CONTRIBUTION_NOTE_MAX_BYTES) {
    return {
      valid: false,
      bytes,
      max: CONTRIBUTION_NOTE_MAX_BYTES,
      error: `Note is ${bytes} UTF-8 bytes; maximum is ${CONTRIBUTION_NOTE_MAX_BYTES}.`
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
      error: `Scope is ${length} characters; maximum is ${CONTRIBUTION_SCOPE_MAX_CHARS}.`
    };
  }
  return { valid: true, length, max: CONTRIBUTION_SCOPE_MAX_CHARS, error: '' };
}

function stripOpenLibraryWorkPrefix(key) {
  const trimmed = String(key ?? '').trim();
  return trimmed.replace(/^\/works\//i, '').replace(/^works\//i, '');
}

function normalizeIdentifierList(value, transform = (s) => s) {
  const rawList = Array.isArray(value) ? value : value == null ? [] : [value];
  const seen = new Set();
  const out = [];
  for (const item of rawList) {
    const normalized = transform(String(item ?? '').trim());
    if (!normalized || seen.has(normalized)) continue;
    seen.add(normalized);
    out.push(normalized);
  }
  return out;
}

/**
 * Keeps only public bibliographic fields allowed in OpenWarnings contributions.
 * Never passes user, reading history, rating, reflection, impression, or tag fields.
 */
export function sanitizePublicWork(work = {}) {
  const creators = Array.isArray(work?.creators)
    ? work.creators
        .map((c) => {
          const name = String(c?.name ?? '').trim();
          if (!name) return null;
          const role = String(c?.role ?? '').trim() || 'author';
          return { name, role };
        })
        .filter(Boolean)
    : [];

  const out = {
    media_type: 'book',
    title: String(work?.title ?? '').trim(),
    creators
  };

  const year = Number(work?.release_year);
  if (Number.isInteger(year) && year > 0) {
    out.release_year = year;
  }

  const rawIds = work?.identifiers && typeof work.identifiers === 'object' ? work.identifiers : {};
  const identifiers = {};
  const isbn13 = normalizeIdentifierList(rawIds.isbn13);
  const isbn10 = normalizeIdentifierList(rawIds.isbn10);
  const olWork = normalizeIdentifierList(rawIds.openlibrary_work, stripOpenLibraryWorkPrefix);
  if (isbn13.length > 0) identifiers.isbn13 = isbn13;
  if (isbn10.length > 0) identifiers.isbn10 = isbn10;
  if (olWork.length > 0) identifiers.openlibrary_work = olWork;
  if (Object.keys(identifiers).length > 0) {
    out.identifiers = identifiers;
  }

  return out;
}

function selectedWarningsOf(items) {
  if (!Array.isArray(items)) return [];
  return items.filter((w) => w && w.selected !== false);
}

/**
 * Validates user selections, note/scope caps, and both required CC0 confirmations,
 * then shapes the exact POST /api/v1/works/{id}/content-warnings/contribution body.
 * No public work metadata or separate unmapped_labels field is sent from the client;
 * the server rebuilds metadata and splits canonical vs unmapped entries by local_id.
 */
export function buildContributionPostBody(items, { cc0Confirmed = false, originalObservation = false } = {}) {
  const selected = selectedWarningsOf(items);
  if (selected.length === 0) {
    return { error: 'Select at least one warning to contribute.' };
  }

  const warnings = [];
  for (const item of selected) {
    const localId = String(item?.local_id ?? '').trim();
    if (!localId) {
      return { error: 'Selected warning is missing a local ID.' };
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
    const rawSeverity = String(item.severity ?? '').trim().toLowerCase();
    if (!VALID_SEVERITIES.has(rawSeverity)) {
      return { error: `Choose a valid severity for “${item.label || item.canonical_label || localId}”.` };
    }
    const scopeCheck = validateContributionScope(item.scope);
    if (!scopeCheck.valid) {
      return { error: `${item.label || item.canonical_label || 'Warning'}: ${scopeCheck.error}` };
    }
    const noteCheck = validateContributionNote(item.note);
    if (!noteCheck.valid) {
      return { error: `${item.label || item.canonical_label || 'Warning'}: ${noteCheck.error}` };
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
    return { error: 'Confirm both the CC0-1.0 dedication and first-hand observation before continuing.' };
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
 * Shapes the OpenWarnings intake-API JSON payload for the collapsible review preview,
 * YAML serialization, and GitHub issue fallback.
 */
export function buildContributionIntakePayload(work, items, { cc0Confirmed = false, originalObservation = false } = {}) {
  const pub = sanitizePublicWork(work);
  const selected = selectedWarningsOf(items);
  const warnings = [];
  const unmappedLabels = [];
  const seenUnmapped = new Set();

  for (const item of selected) {
    if (item.unmapped) {
      const label = String(item.label ?? '').trim();
      const key = label.toLowerCase();
      if (label && !seenUnmapped.has(key)) {
        seenUnmapped.add(key);
        unmappedLabels.push(label);
      }
      continue;
    }
    const canonicalId = String(item.canonical_id ?? '').trim();
    if (!canonicalId) continue;
    const entry = { id: canonicalId };
    const severity = normalizeContributionSeverity(item.severity);
    if (severity) entry.severity = severity;
    if (item.spoiler === true) entry.spoiler = true;
    const scope = String(item.scope ?? '').trim();
    if (scope) entry.scope = scope;
    const note = String(item.note ?? '').trim();
    if (note) entry.note = note;
    warnings.push(entry);
  }

  const payload = {
    media_type: pub.media_type,
    title: pub.title,
    creators: pub.creators
  };
  if (pub.release_year !== undefined) {
    payload.release_year = pub.release_year;
  }
  if (pub.identifiers) {
    payload.identifiers = pub.identifiers;
  }
  payload.verified_none = false;
  payload.warnings = warnings;
  if (unmappedLabels.length > 0) {
    payload.unmapped_labels = unmappedLabels;
  }
  payload.cc0_confirmed = Boolean(cc0Confirmed);
  payload.original_observation = Boolean(originalObservation);
  return payload;
}

/**
 * Checks whether non-manual warnings exist on a WorkDetail's warnings array
 * (used for the quiet omission caption on Book Detail before opening the modal).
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
 * Detailed exclusion notice shown inside the contribution review modal when any
 * warnings were omitted by the closed-ToS firewall or deduplication.
 */
export function formatExcludedWarningsNotice(counts = {}) {
  const closed = Math.max(0, Math.trunc(Number(counts?.excluded_closed_source_count ?? 0) || 0));
  const dataset = Math.max(0, Math.trunc(Number(counts?.excluded_dataset_count ?? 0) || 0));
  const identical = Math.max(0, Math.trunc(Number(counts?.excluded_identical_count ?? 0) || 0));
  const reasons = [];
  if (closed > 0) {
    reasons.push(
      `${closed} ${closed === 1 ? 'warning' : 'warnings'} imported from closed sources (such as StoryGraph) cannot be shared due to source terms.`
    );
  }
  if (dataset > 0) {
    reasons.push(
      `${dataset} unmodified OpenWarnings dataset ${dataset === 1 ? 'warning is' : 'warnings are'} already in the open dataset.`
    );
  }
  if (identical > 0) {
    reasons.push(
      `${identical} manual ${identical === 1 ? 'warning matches' : 'warnings match'} an existing OpenWarnings entry and ${identical === 1 ? 'was' : 'were'} omitted.`
    );
  }
  return reasons.join(' ');
}

function escapeYamlDoubleQuoted(str) {
  return String(str ?? '')
    .replace(/\\/g, '\\\\')
    .replace(/"/g, '\\"')
    .replace(/\r/g, '\\r')
    .replace(/\n/g, '\\n')
    .replace(/\t/g, '\\t');
}

function yamlScalar(value) {
  return `"${escapeYamlDoubleQuoted(value)}"`;
}

/**
 * Formats an intake-shaped contribution payload as OpenWarnings contributions/books/*.yaml.
 * All free-text scalars are double-quoted and escaped to prevent YAML injection.
 */
export function formatContributionYaml(payload = {}) {
  const lines = [];
  lines.push('media_type: book');
  lines.push(`title: ${yamlScalar(payload.title ?? '')}`);

  const creators = Array.isArray(payload.creators) ? payload.creators : [];
  if (creators.length > 0) {
    lines.push('creators:');
    for (const c of creators) {
      lines.push(`  - name: ${yamlScalar(c?.name ?? '')}`);
      lines.push(`    role: ${yamlScalar(c?.role || 'author')}`);
    }
  } else {
    lines.push('creators: []');
  }

  if (Number.isInteger(Number(payload.release_year)) && Number(payload.release_year) > 0) {
    lines.push(`release_year: ${Number(payload.release_year)}`);
  }

  const ids = payload.identifiers && typeof payload.identifiers === 'object' ? payload.identifiers : {};
  const idNamespaces = [
    ['isbn13', normalizeIdentifierList(ids.isbn13)],
    ['isbn10', normalizeIdentifierList(ids.isbn10)],
    ['openlibrary_work', normalizeIdentifierList(ids.openlibrary_work, stripOpenLibraryWorkPrefix)]
  ].filter(([, list]) => list.length > 0);
  if (idNamespaces.length > 0) {
    lines.push('identifiers:');
    for (const [key, list] of idNamespaces) {
      lines.push(`  ${key}:`);
      for (const val of list) {
        lines.push(`    - ${yamlScalar(val)}`);
      }
    }
  }

  lines.push('verified_none: false');

  const warnings = Array.isArray(payload.warnings) ? payload.warnings : [];
  if (warnings.length > 0) {
    lines.push('warnings:');
    for (const w of warnings) {
      lines.push(`  - id: ${yamlScalar(w.id ?? '')}`);
      if (w.severity) lines.push(`    severity: ${yamlScalar(w.severity)}`);
      if (w.spoiler === true) lines.push('    spoiler: true');
      if (w.scope) lines.push(`    scope: ${yamlScalar(w.scope)}`);
      if (w.note) lines.push(`    note: ${yamlScalar(w.note)}`);
    }
  } else {
    lines.push('warnings: []');
  }

  const unmapped = Array.isArray(payload.unmapped_labels) ? payload.unmapped_labels : [];
  if (unmapped.length > 0) {
    lines.push('unmapped_labels:');
    for (const label of unmapped) {
      lines.push(`  - ${yamlScalar(label)}`);
    }
  }

  return `${lines.join('\n')}\n`;
}

/**
 * Generates a safe OpenWarnings contribution filename (`<slug>.yaml` with optional year).
 * Always strips diacritics, path separators, and punctuation.
 */
export function slugifyContributionFilename(title, releaseYear) {
  const raw = String(title ?? '')
    .normalize('NFKD')
    .replace(/[\u0300-\u036f]/g, '')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '');
  let slug = raw.slice(0, 60).replace(/-+$/g, '');
  if (!slug) slug = 'book';
  const year = Number(releaseYear);
  const suffix = Number.isInteger(year) && year >= 1000 && year <= 9999 ? `-${year}` : '';
  return `${slug}${suffix}.yaml`;
}

/**
 * Builds a pre-filled GitHub Issue URL targeting OpenWarnings' submit-warning.yml template.
 */
export function buildGitHubIssueUrl(payload = {}) {
  const url = new URL(`${OPENWARNINGS_REPO_URL}/issues/new`);
  url.searchParams.set('template', OPENWARNINGS_SUBMIT_TEMPLATE);

  const titleText = String(payload.title ?? '').trim() || 'Untitled book';
  const hasCanonical = Array.isArray(payload.warnings) && payload.warnings.length > 0;
  const hasUnmapped = Array.isArray(payload.unmapped_labels) && payload.unmapped_labels.length > 0;
  const issuePrefix = !hasCanonical && hasUnmapped ? '[Taxonomy]' : '[Book]';
  url.searchParams.set('title', `${issuePrefix} ${titleText}`);
  url.searchParams.set('media_type', 'book');
  url.searchParams.set('work_title', titleText);

  const creators = Array.isArray(payload.creators) ? payload.creators : [];
  if (creators.length > 0) {
    url.searchParams.set(
      'creators',
      creators.map((c) => `${c?.name ?? ''} (${c?.role || 'author'})`).join(', ')
    );
  }
  if (Number.isInteger(Number(payload.release_year)) && Number(payload.release_year) > 0) {
    url.searchParams.set('release_year', String(payload.release_year));
  }

  const ids = payload.identifiers && typeof payload.identifiers === 'object' ? payload.identifiers : {};
  const idParts = [];
  const isbn13s = normalizeIdentifierList(ids.isbn13);
  const isbn10s = normalizeIdentifierList(ids.isbn10);
  const olWorks = normalizeIdentifierList(ids.openlibrary_work, stripOpenLibraryWorkPrefix);
  if (isbn13s.length > 0) idParts.push(`ISBN-13: ${isbn13s.join(', ')}`);
  if (isbn10s.length > 0) idParts.push(`ISBN-10: ${isbn10s.join(', ')}`);
  if (olWorks.length > 0) idParts.push(`Open Library: ${olWorks.join(', ')}`);
  if (idParts.length > 0) {
    url.searchParams.set('identifiers', idParts.join('\n'));
  }

  if (hasCanonical) {
    const lines = payload.warnings.map((w) => {
      const meta = [];
      if (w.severity) meta.push(w.severity);
      if (w.spoiler) meta.push('spoiler');
      if (w.scope) meta.push(`scope: ${w.scope}`);
      const head = meta.length > 0 ? `${w.id} (${meta.join(', ')})` : w.id;
      return w.note ? `- ${head}: ${w.note}` : `- ${head}`;
    });
    url.searchParams.set('warnings', lines.join('\n'));
  }
  if (hasUnmapped) {
    url.searchParams.set('unmapped_labels', payload.unmapped_labels.map((l) => `- ${l}`).join('\n'));
  }

  if (payload.cc0_confirmed === true && payload.original_observation === true) {
    url.searchParams.set(
      'cc0_confirmation',
      'Confirmed: CC0-1.0 public-domain dedication and first-hand observation.'
    );
  }

  return url.toString();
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

export function formatContributionError(status, data, retryAfterHeader = '') {
  const serverMsg =
    data && typeof data === 'object' && typeof data.error === 'string' ? data.error.trim() : '';
  if (status === 429) {
    const seconds = parseRetryAfterSeconds(retryAfterHeader, data?.retry_after_seconds);
    if (seconds) {
      return `OpenWarnings intake is rate-limiting submissions. Try again in ${seconds} ${seconds === 1 ? 'second' : 'seconds'}.`;
    }
    return serverMsg || 'OpenWarnings intake is rate-limiting submissions. Please wait and try again.';
  }
  if (status === 409) {
    return serverMsg || 'Direct intake submission is unavailable on this server. Use the GitHub Issue or YAML options below.';
  }
  if (status === 503) {
    return serverMsg || 'OpenWarnings intake is temporarily unavailable or its queue is full. Try again later or use GitHub Issue / YAML below.';
  }
  if (status === 502) {
    return serverMsg || 'OpenWarnings intake could not be reached. Use the GitHub Issue or YAML options below.';
  }
  if (status === 400) {
    return serverMsg || 'The contribution could not be validated. Check your selected warnings and notes.';
  }
  if (status === 404) {
    return serverMsg || 'This book could not be found.';
  }
  return serverMsg || `Contribution failed (${status}).`;
}

export function safeContributionLink(result) {
  const prUrl = safeExternalUrl(result?.pr_url);
  if (prUrl) {
    const label = result?.pr_number ? `Pull request #${result.pr_number}` : 'Open pull request';
    return { kind: 'pr', url: prUrl, label };
  }
  const issueUrl = safeExternalUrl(result?.issue_url);
  if (issueUrl) {
    const label = result?.issue_number ? `Issue #${result.issue_number}` : 'Open GitHub issue';
    return { kind: 'issue', url: issueUrl, label };
  }
  return null;
}
