/**
 * Pure content-warning helpers shared by ContentWarnings, ScanResultSheet, and Node tests.
 */
import { safeExternalUrl } from './format.mjs';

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

export function formatWarningBadgeText(warning) {
  const label = String(warning?.label ?? '').trim();
  const sev = severityLabel(warning?.severity);
  return sev ? `${label} · ${sev}` : label;
}

/**
 * Returns a compact summary string for ScanResultSheet, or '' when there are no warnings.
 * Never returns "safe" or "no warnings" copy.
 */
export function formatWarningSummary(warnings, maxLabels = 3) {
  const sorted = sortContentWarnings(warnings).filter((w) => String(w?.label ?? '').trim() !== '');
  if (sorted.length === 0) return '';
  const limit = Math.max(1, Math.trunc(Number(maxLabels) || 3));
  const shown = sorted.slice(0, limit).map((w) => {
    const label = String(w.label).trim();
    const sev = severityLabel(w.severity);
    return sev ? `${label} (${sev})` : label;
  });
  const remaining = sorted.length - shown.length;
  return remaining > 0 ? `${shown.join(', ')} + ${remaining} more` : shown.join(', ');
}

export function warningSourceLabel(source) {
  const trimmed = String(source ?? '').trim();
  if (!trimmed || trimmed.toLowerCase() === 'manual') return 'Manual';
  return trimmed;
}

export function formatWarningTimestamp(ms, { locale = 'en-US', timeZone } = {}) {
  const num = Number(ms);
  if (!Number.isFinite(num) || num <= 0) return '';
  const date = new Date(num);
  if (Number.isNaN(date.getTime())) return '';
  const opts = { year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' };
  if (timeZone) opts.timeZone = timeZone;
  return new Intl.DateTimeFormat(locale, opts).format(date);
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

function mergeVocabulary(vocabulary) {
  const map = new Map();
  const canonical = Array.isArray(vocabulary?.canonical) ? vocabulary.canonical : [];
  for (const item of canonical) {
    const label = String(item?.label ?? '').trim();
    if (!label) continue;
    const key = label.toLowerCase();
    if (map.has(key)) continue;
    map.set(key, {
      label,
      domain: String(item?.domain ?? '').trim(),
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
      map.set(key, { label, domain: '', count, source: 'household' });
    }
  }
  return [...map.values()];
}

function suggestionScore(item, query) {
  if (!query) return item.count > 0 ? 0 : 1;
  const label = item.label.toLowerCase();
  const domain = item.domain.toLowerCase();
  if (label === query) return 0;
  if (label.startsWith(query)) return 1;
  if (label.includes(query)) return 2;
  if (domain.includes(query)) return 3;
  return -1;
}

/**
 * Merges and deduplicates canonical + household warning suggestions (case-insensitive),
 * drops labels already present on the work, filters by label or domain substring, and ranks.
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
    const score = suggestionScore(item, q);
    if (score < 0) continue;
    ranked.push({ item, score });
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
  return {
    payload: {
      label,
      severity,
      note,
      source_url: sourceUrl
    }
  };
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
