/**
 * Pure content-warning helpers shared by ContentWarnings, ContentWarningDetail,
 * ScanResultSheet, OfflineVerdict, and Node tests.
 */
import { safeExternalUrl } from './format.mjs';
import { formatOpenWarningsTimestamp } from './openwarnings.mjs';

export const VERIFIED_NONE_COPY = 'No content warnings reported (reviewed).';

export const CONTENT_WARNING_SEVERITIES = [
  { value: '', label: 'Unset' },
  { value: 'minor', label: 'Minor' },
  { value: 'moderate', label: 'Moderate' },
  { value: 'graphic', label: 'Graphic' }
];

const SEVERITY_ORDER = {
  graphic: 0,
  moderate: 1,
  minor: 2,
  '': 3
};

const VALID_SEVERITIES = new Set(['', 'minor', 'moderate', 'graphic']);

export function severityRank(severity) {
  const key = typeof severity === 'string' ? severity.trim().toLowerCase() : '';
  return key in SEVERITY_ORDER ? SEVERITY_ORDER[key] : SEVERITY_ORDER[''];
}

export function severityLabel(severity) {
  switch (typeof severity === 'string' ? severity.trim().toLowerCase() : '') {
    case 'graphic':
      return 'Graphic';
    case 'moderate':
      return 'Moderate';
    case 'minor':
      return 'Minor';
    default:
      return '';
  }
}

export function highestSeverity(warnings) {
  if (!Array.isArray(warnings) || warnings.length === 0) return '';
  let best = '';
  let bestRank = SEVERITY_ORDER[''];
  for (const w of warnings) {
    const rank = severityRank(w?.severity);
    if (rank < bestRank) {
      bestRank = rank;
      best = String(w?.severity ?? '').trim().toLowerCase();
    }
  }
  return best;
}

export function sortContentWarnings(warnings) {
  if (!Array.isArray(warnings)) return [];
  return [...warnings].sort((a, b) => {
    const rankDiff = severityRank(a?.severity) - severityRank(b?.severity);
    if (rankDiff !== 0) return rankDiff;
    return String(a?.label ?? '').localeCompare(String(b?.label ?? ''), undefined, { sensitivity: 'base' });
  });
}

export function isOpenWarningsWarning(warning) {
  return warning?.origin === 'openwarnings';
}

export function shouldShowVerifiedNone(status, warnings) {
  if (status !== 'verified_none') return false;
  if (!Array.isArray(warnings)) return true;
  return warnings.every((w) => String(w?.label ?? '').trim() === '');
}

/**
 * Resolves content warnings and review status for a CheckResult, preferring
 * top-level overlay fields and falling back to the matched work when unset.
 */
export function resolveCheckContentWarnings(result) {
  const warnings =
    Array.isArray(result?.content_warnings) && result.content_warnings.length > 0
      ? result.content_warnings
      : Array.isArray(result?.work?.content_warnings)
        ? result.work.content_warnings
        : [];
  const status = result?.content_warning_status || result?.work?.content_warning_status || '';
  return { warnings, status };
}

export function formatWarningBadgeText(warning) {
  const parts = [String(warning?.label ?? '').trim()];
  const sev = severityLabel(warning?.severity);
  if (sev) parts.push(sev);
  if (warning?.spoiler === true) parts.push('Spoiler');
  return parts.filter(Boolean).join(' · ');
}

export function warningBadgeAriaLabel(warning) {
  const parts = [String(warning?.label ?? '').trim()];
  const sev = severityLabel(warning?.severity);
  if (sev) parts.push(`${sev} severity`);
  if (warning?.spoiler === true) parts.push('spoiler');
  return `${parts.filter(Boolean).join(', ')}. View details.`;
}

function formatSummaryEntry(warning) {
  const label = String(warning?.label ?? '').trim();
  const details = [];
  const sev = severityLabel(warning?.severity);
  if (sev) details.push(sev);
  if (warning?.spoiler === true) details.push('spoiler');
  return details.length > 0 ? `${label} (${details.join(', ')})` : label;
}

/**
 * Returns a compact summary string for ScanResultSheet and OfflineVerdict,
 * or '' when there are no warnings. Never returns "safe" or "no warnings" copy.
 */
export function formatWarningSummary(warnings, maxLabels = 3) {
  const sorted = sortContentWarnings(warnings).filter((w) => String(w?.label ?? '').trim() !== '');
  if (sorted.length === 0) return '';
  const limit = Math.max(1, Math.trunc(Number(maxLabels) || 3));
  const shown = sorted.slice(0, limit).map(formatSummaryEntry);
  const remaining = sorted.length - shown.length;
  return remaining > 0 ? `${shown.join(', ')} + ${remaining} more` : shown.join(', ');
}

export function warningSourceLabel(source) {
  const trimmed = String(source ?? '').trim();
  if (!trimmed || trimmed.toLowerCase() === 'manual') return 'Manual';
  return trimmed;
}

export function warningProvenanceLabel(warning) {
  const list = Array.isArray(warning?.sources) ? warning.sources : [];
  const names = [...new Set(list.map((s) => String(s ?? '').trim()).filter(Boolean))];
  if (names.length > 0) return names.join(', ');
  if (Array.isArray(warning?.assertions) && warning.assertions.length > 0) {
    const assertionLabels = [
      ...new Set(warning.assertions.map((a) => String(a?.source_label || a?.source_id || '').trim()).filter(Boolean))
    ];
    if (assertionLabels.length > 0) return assertionLabels.join(', ');
  }
  if (isOpenWarningsWarning(warning)) return 'OpenWarnings';
  return warningSourceLabel(warning?.source);
}

export function formatWarningTimestamp(value, opts) {
  return formatOpenWarningsTimestamp(value, opts);
}

/**
 * Checks whether a trimmed label collides case-insensitively with an existing warning
 * on the same work (optionally ignoring the warning currently being edited).
 */
export function isDuplicateWarningLabel(existingWarnings, label, ignoreId = '') {
  const key = String(label ?? '').trim().toLowerCase();
  if (!key || !Array.isArray(existingWarnings)) return false;
  return existingWarnings.some((w) => {
    if (ignoreId && w?.id === ignoreId) return false;
    return String(w?.label ?? '').trim().toLowerCase() === key;
  });
}

function normalizeAliases(aliases, labelKey) {
  if (!Array.isArray(aliases)) return [];
  const seen = new Set();
  const out = [];
  for (const raw of aliases) {
    const alias = String(raw ?? '').trim();
    if (!alias) continue;
    const key = alias.toLowerCase();
    if (key === labelKey || seen.has(key)) continue;
    seen.add(key);
    out.push(alias);
  }
  return out;
}

function normalizeStringList(values) {
  if (!Array.isArray(values)) return [];
  return values.map((v) => String(v ?? '').trim()).filter(Boolean);
}

function mergeVocabulary(vocabulary) {
  const map = new Map();
  const canonical = Array.isArray(vocabulary?.canonical) ? vocabulary.canonical : [];
  for (const item of canonical) {
    if (item?.deprecated) continue;
    const label = String(item?.label ?? '').trim();
    if (!label) continue;
    const key = label.toLowerCase();
    if (map.has(key)) continue;
    map.set(key, {
      id: String(item?.id ?? '').trim(),
      label,
      domain: String(item?.domain ?? '').trim(),
      domain_id: String(item?.domain_id ?? '').trim(),
      parent: String(item?.parent ?? '').trim(),
      parent_label: String(item?.parent_label ?? '').trim(),
      aliases: normalizeAliases(item?.aliases, key),
      media_types: normalizeStringList(item?.media_types),
      count: 0,
      source: 'canonical'
    });
  }
  const household = Array.isArray(vocabulary?.household) ? vocabulary.household : [];
  for (const item of household) {
    const label = String(item?.label ?? '').trim();
    if (!label) continue;
    const key = label.toLowerCase();
    const count = Number.isFinite(Number(item?.count)) ? Math.max(0, Math.trunc(Number(item.count))) : 0;
    const existing = map.get(key);
    if (existing) {
      existing.count = Math.max(existing.count, count);
      existing.source = 'both';
    } else {
      map.set(key, {
        id: '',
        label,
        domain: '',
        domain_id: '',
        parent: '',
        parent_label: '',
        aliases: [],
        media_types: [],
        count,
        source: 'household'
      });
    }
  }
  return [...map.values()];
}

function matchAlias(aliases, query) {
  let best = null;
  for (const alias of aliases) {
    const lower = alias.toLowerCase();
    let score = -1;
    if (lower === query) score = 2;
    else if (lower.startsWith(query)) score = 4;
    else if (lower.includes(query)) score = 5;
    if (score >= 0 && (!best || score < best.score)) {
      best = { alias, score };
    }
  }
  return best;
}

function suggestionMatch(item, query) {
  if (!query) return { score: item.count > 0 ? 0 : 1, matched_alias: '' };
  const label = item.label.toLowerCase();
  if (label === query) return { score: 0, matched_alias: '' };
  if (label.startsWith(query)) return { score: 1, matched_alias: '' };
  const aliasMatch = matchAlias(item.aliases, query);
  if (aliasMatch && aliasMatch.score === 2) return { score: 2, matched_alias: aliasMatch.alias };
  if (label.includes(query)) return { score: 3, matched_alias: '' };
  if (aliasMatch) return { score: aliasMatch.score, matched_alias: aliasMatch.alias };
  if (item.domain.toLowerCase().includes(query)) return { score: 6, matched_alias: '' };
  if (item.parent_label.toLowerCase().includes(query)) return { score: 7, matched_alias: '' };
  return null;
}

/**
 * Formats domain, optional parent label, and household usage count for a typeahead suggestion.
 */
export function formatSuggestionMeta(item) {
  const domain = String(item?.domain ?? '').trim();
  const parentLabel = String(item?.parent_label ?? '').trim();
  const count = Number.isFinite(Number(item?.count)) ? Math.max(0, Math.trunc(Number(item.count))) : 0;
  const context =
    domain && parentLabel && parentLabel.toLowerCase() !== domain.toLowerCase()
      ? `${domain} › ${parentLabel}`
      : domain || parentLabel;
  if (count > 0 && context) return `${context} · ${count}`;
  if (count > 0) return `${count} ${count === 1 ? 'book' : 'books'}`;
  return context;
}

/**
 * Merges and deduplicates canonical + household warning suggestions (case-insensitive),
 * skips deprecated canonical entries, drops labels already present on the work,
 * filters by label, alias, domain, or parent label substring, and ranks matches.
 */
export function filterWarningSuggestions(vocabulary, query = '', existingWarnings = [], limit = 8) {
  const q = String(query ?? '').trim().toLowerCase();
  const existing = new Set(
    (Array.isArray(existingWarnings) ? existingWarnings : [])
      .map((w) => String(typeof w === 'string' ? w : (w?.label ?? '')).trim().toLowerCase())
      .filter(Boolean)
  );
  const candidates = mergeVocabulary(vocabulary).filter((item) => !existing.has(item.label.toLowerCase()));
  const ranked = [];
  for (const item of candidates) {
    const match = suggestionMatch(item, q);
    if (!match) continue;
    ranked.push({ item: { ...item, matched_alias: match.matched_alias }, score: match.score });
  }
  ranked.sort((a, b) => {
    if (a.score !== b.score) return a.score - b.score;
    if (a.item.count !== b.item.count) return b.item.count - a.item.count;
    return a.item.label.localeCompare(b.item.label, undefined, { sensitivity: 'base' });
  });
  const cap = Math.max(1, Math.trunc(Number(limit) || 8));
  return ranked.slice(0, cap).map((r) => r.item);
}

/**
 * Validates and builds the POST/PATCH content-warning request payload.
 * When overriding an OpenWarnings warning, pass openwarnings_id.
 * Returns { payload } on success or { error } on invalid input.
 */
export function buildContentWarningPayload(draft = {}) {
  const label = String(draft?.label ?? '').trim();
  if (!label) {
    return { error: 'Enter a warning label.' };
  }
  const severity = String(draft?.severity ?? '').trim().toLowerCase();
  if (!VALID_SEVERITIES.has(severity)) {
    return { error: 'Choose a valid severity.' };
  }
  const note = String(draft?.note ?? '').trim();
  const sourceUrl = String(draft?.source_url ?? '').trim();
  if (sourceUrl && !safeExternalUrl(sourceUrl)) {
    return { error: 'Source URL must start with http:// or https://.' };
  }
  const payload = {
    label,
    severity,
    note,
    source_url: sourceUrl
  };
  const openwarningsId = String(draft?.openwarnings_id ?? '').trim();
  if (openwarningsId) {
    payload.openwarnings_id = openwarningsId;
  }
  return { payload };
}

/**
 * Validates and builds the POST dismissal request payload for an OpenWarnings warning.
 */
export function buildDismissWarningPayload(warning = {}) {
  const warningId = String(warning?.warning_id ?? '').trim();
  const label = String(warning?.label ?? '').trim();
  if (!warningId) {
    return { error: 'Missing warning ID.' };
  }
  if (!label) {
    return { error: 'Missing warning label.' };
  }
  return { payload: { warning_id: warningId, label } };
}

/**
 * Computes a clamped viewport-fixed { top, left } position for a desktop warning detail popover.
 */
export function popoverPlacement(triggerRect, viewport, panelSize = { width: 320, height: 260 }, margin = 12) {
  const vw = Math.max(0, Number(viewport?.width ?? 0));
  const vh = Math.max(0, Number(viewport?.height ?? 0));
  const pw = Math.min(Math.max(0, Number(panelSize?.width ?? 320)), Math.max(0, vw - margin * 2));
  const ph = Math.max(0, Number(panelSize?.height ?? 260));
  const topBelow = Number(triggerRect?.bottom ?? 0) + 8;
  const topAbove = Number(triggerRect?.top ?? 0) - ph - 8;
  let top = topBelow;
  if (topBelow + ph > vh - margin && topAbove >= margin) {
    top = topAbove;
  } else {
    top = Math.max(margin, Math.min(topBelow, Math.max(margin, vh - ph - margin)));
  }
  const left = Math.max(margin, Math.min(Number(triggerRect?.left ?? 0), Math.max(margin, vw - pw - margin)));
  return { top: Math.round(top), left: Math.round(left) };
}

/**
 * Inline CSS style variables/colors for a warning badge using Terracotta/Umber semantic tokens.
 */
export function warningToneStyle(severity) {
  switch (typeof severity === 'string' ? severity.trim().toLowerCase() : '') {
    case 'graphic':
      return 'background-color: var(--danger-soft); border-color: color-mix(in oklch, var(--danger) 42%, transparent); color: var(--danger);';
    case 'moderate':
      return 'background-color: color-mix(in oklch, var(--danger-soft) 50%, var(--dnf-soft)); border-color: color-mix(in oklch, var(--danger) 35%, var(--dnf)); color: color-mix(in oklch, var(--danger) 50%, var(--dnf));';
    case 'minor':
      return 'background-color: var(--dnf-soft); border-color: color-mix(in oklch, var(--dnf) 35%, transparent); color: var(--dnf);';
    default:
      return 'background-color: var(--dnf-soft); border-color: color-mix(in oklch, var(--dnf) 28%, transparent); color: var(--dnf);';
  }
}
