/**
 * Annual reading goal helpers shared by the Stats view and node unit tests.
 */

import { roundHours } from './format.mjs';

function progressRow(label, current, target, unit) {
  return {
    label,
    current,
    target,
    text: `${current} / ${target} ${unit}`,
    pct: Math.min(100, Math.round((current / target) * 100))
  };
}

/**
 * One progress row per target set on stats.goal; [] when no goal is set.
 * Text always shows the real numbers (including over target); pct is capped for bar width.
 */
export function goalProgressRows(stats) {
  const goal = stats?.goal;
  if (!goal) return [];
  const rows = [];
  if (goal.books != null) {
    rows.push(progressRow('books', stats.summary.read_this_year, goal.books, 'books'));
  }
  if (goal.pages != null) {
    rows.push(progressRow('pages', stats.summary.pages_this_year, goal.pages, 'pages'));
  }
  if (goal.listening_hours != null) {
    rows.push(progressRow('hours', roundHours(stats.summary.listening_seconds_this_year), goal.listening_hours, 'hours'));
  }
  return rows;
}

const GOAL_FIELDS = { books: 'books', pages: 'pages', listening_hours: 'listening hours' };

/**
 * Turns raw form values into a PUT payload. Blank fields are omitted; at least one
 * field must be a positive whole number. Returns { payload } or { error }.
 */
export function buildGoalPayload(values) {
  const payload = {};
  for (const [field, label] of Object.entries(GOAL_FIELDS)) {
    const raw = String(values?.[field] ?? '').trim();
    if (raw === '') continue;
    const n = Number(raw);
    if (!/^\d+$/.test(raw) || n <= 0) {
      return { error: `${label} must be a positive whole number` };
    }
    payload[field] = n;
  }
  if (Object.keys(payload).length === 0) {
    return { error: 'Set at least one target' };
  }
  return { payload };
}
