/**
 * Pure OpenWarnings dataset helpers shared by OpenWarningsSettings and Node unit tests.
 * Never produces raw HTML — notice parsing outputs plain-text segments and validated http(s) links.
 */
import { safeExternalUrl } from './format.mjs';

/** Only strict instance admins may change sync or trigger a refresh; family admins see status only. */
export function canManageOpenWarnings(user) {
  return user?.is_instance_admin === true;
}

export function canRefreshOpenWarnings(status, user, busy = false) {
  return canManageOpenWarnings(user) && !busy && !status?.syncing && !status?.enrichment_disabled;
}

export function formatOpenWarningsCount(value) {
  if (value === null || value === undefined || value === '') return '—';
  const num = Number(value);
  if (!Number.isFinite(num) || num < 0) return '—';
  return new Intl.NumberFormat('en-US').format(Math.trunc(num));
}

function formatDate(date, locale, timeZone) {
  const opts = { year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' };
  if (timeZone) opts.timeZone = timeZone;
  return new Intl.DateTimeFormat(locale, opts).format(date);
}

export function formatOpenWarningsTimestamp(value, { locale = 'en-US', timeZone } = {}) {
  if (value === null || value === undefined || value === '') return '';
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (!trimmed) return '';
    const date = new Date(trimmed);
    return Number.isNaN(date.getTime()) ? trimmed : formatDate(date, locale, timeZone);
  }
  const num = Number(value);
  if (!Number.isFinite(num) || num <= 0) return '';
  const date = new Date(num);
  return Number.isNaN(date.getTime()) ? '' : formatDate(date, locale, timeZone);
}

export function openWarningsStatusLabel(status) {
  if (!status) return '';
  if (status.syncing) return 'Syncing dataset…';
  if (status.enrichment_disabled) return 'Disabled by server configuration';
  if (!status.installed) {
    return status.enabled ? 'Not installed yet' : 'Not installed (sync paused)';
  }
  const ver = String(status.version ?? '').trim();
  const base = ver ? `Installed · ${ver}` : 'Installed';
  return status.enabled ? base : `${base} (sync paused)`;
}

export function taxonomySourceLabel(source) {
  const key = String(source ?? '').trim().toLowerCase();
  if (key === 'dataset') return 'Local dataset';
  if (key === 'embedded') return 'Embedded fallback';
  return String(source ?? '').trim() || 'Unknown';
}

export function customBaseUrlLabel(value) {
  if (typeof value === 'string') {
    const trimmed = value.trim();
    return trimmed ? `Custom mirror: ${trimmed}` : '';
  }
  return value === true ? 'Custom mirror configured' : '';
}

function pushText(segments, text) {
  if (!text) return;
  const last = segments[segments.length - 1];
  if (last && last.type === 'text') {
    last.text += text;
  } else {
    segments.push({ type: 'text', text });
  }
}

function readLinkUrl(line, urlStart) {
  let depth = 0;
  for (let i = urlStart; i < line.length; i++) {
    const ch = line[i];
    if (ch === '(') {
      depth++;
    } else if (ch === ')') {
      if (depth === 0) return { url: line.slice(urlStart, i), end: i + 1 };
      depth--;
    }
  }
  return null;
}

function readMarkdownLink(line, start) {
  const closeBracket = line.indexOf(']', start + 1);
  if (closeBracket < 0 || line[closeBracket + 1] !== '(') return null;
  const label = line.slice(start + 1, closeBracket);
  const parsed = readLinkUrl(line, closeBracket + 2);
  if (!parsed) return null;
  const safeHref = safeExternalUrl(parsed.url);
  if (!safeHref) {
    return { segment: label ? { type: 'text', text: label } : null, end: parsed.end };
  }
  return { segment: { type: 'link', text: label || safeHref, href: safeHref }, end: parsed.end };
}

function hasUnmatchedClosingParen(raw) {
  let depth = 0;
  for (const ch of raw) {
    if (ch === '(') depth++;
    else if (ch === ')') {
      if (depth === 0) return true;
      depth--;
    }
  }
  return false;
}

function readBareUrl(line, start) {
  if (start > 0 && /[a-zA-Z0-9:/]/.test(line[start - 1])) return null;
  if (!line.startsWith('http://', start) && !line.startsWith('https://', start)) return null;
  let end = start;
  while (end < line.length && !/\s/.test(line[end]) && line[end] !== '<' && line[end] !== '>' && line[end] !== '"') {
    end++;
  }
  let raw = line.slice(start, end);
  while (raw.length > 0 && (/[.,;:!?]/.test(raw[raw.length - 1]) || (raw.endsWith(')') && hasUnmatchedClosingParen(raw)))) {
    raw = raw.slice(0, -1);
    end--;
  }
  const safeHref = safeExternalUrl(raw);
  if (!safeHref) return null;
  return { segment: { type: 'link', text: safeHref, href: safeHref }, end };
}

/**
 * Parses one line of NOTICE.md into safe plain-text and validated http(s) link segments.
 * Unsafe URLs (javascript:, data:, vbscript:, etc.) are downgraded to inert text; HTML is never parsed.
 */
export function parseNoticeSegments(line) {
  const text = String(line ?? '');
  const segments = [];
  let i = 0;
  while (i < text.length) {
    const ch = text[i];
    if (ch === '[') {
      const md = readMarkdownLink(text, i);
      if (md) {
        if (md.segment?.type === 'link') segments.push(md.segment);
        else if (md.segment) pushText(segments, md.segment.text);
        i = md.end;
        continue;
      }
    }
    if (ch === 'h') {
      const bare = readBareUrl(text, i);
      if (bare) {
        segments.push(bare.segment);
        i = bare.end;
        continue;
      }
    }
    pushText(segments, ch);
    i++;
  }
  return segments;
}

/**
 * Parses NOTICE.md into structured blocks of safe text/link segments for Svelte interpolation.
 */
export function parseNoticeBlocks(notice) {
  if (typeof notice !== 'string') return [];
  const blocks = [];
  for (const rawLine of notice.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) continue;
    const heading = /^#{1,6}\s+(.*)$/.exec(line);
    if (heading) {
      blocks.push({ kind: 'heading', segments: parseNoticeSegments(heading[1]) });
      continue;
    }
    const item = /^[-*]\s+(.*)$/.exec(line);
    if (item) {
      blocks.push({ kind: 'item', segments: parseNoticeSegments(item[1]) });
      continue;
    }
    blocks.push({ kind: 'paragraph', segments: parseNoticeSegments(line) });
  }
  return blocks;
}
