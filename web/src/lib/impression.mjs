export const MOODS = ['adventurous', 'challenging', 'dark', 'emotional', 'funny', 'hopeful', 'informative', 'inspiring', 'lighthearted', 'mysterious', 'reflective', 'relaxing', 'sad', 'tense'];
export const FACETS = ['writing', 'characters', 'plot', 'pacing', 'atmosphere', 'ending', 'ideas', 'narration'];
export const DNF_REASONS = ['wrong_time', 'pacing', 'writing', 'characters', 'narration', 'lost_interest', 'content'];
export const KEEP = ['reread', 'one_and_done', 'unhaul'];
export const KEEP_OPTIONS = [
  { value: 'reread', label: 'Reread' },
  { value: 'one_and_done', label: 'One & done' },
  { value: 'unhaul', label: 'Unhaul' }
];
export const PACE = ['slow', 'medium', 'fast'];
export const label = (value) => value.replaceAll('_', ' ');
export const keepLabel = (value) => KEEP_OPTIONS.find((opt) => opt.value === value)?.label ?? label(value);
export const keepOptionsForStatus = (status) => (status === 'dnf' ? KEEP_OPTIONS.filter((opt) => opt.value !== 'reread') : KEEP_OPTIONS);
export function impressionSheetTitle() {
  return 'Impression';
}
export function impressionSheetSubtitle(status, mode = 'auto') {
  if (mode !== 'auto') return '';
  if (status === 'read') return 'Finished reading';
  if (status === 'dnf') return 'Did not finish';
  return '';
}
export const uniqueValues = (values) => [...new Set(Array.isArray(values) ? values : [])];
export function emptyImpression(value) {
  return {
    summary: value?.summary ?? '',
    moods: uniqueValues(value?.moods),
    pace: value?.pace ?? null,
    worked: uniqueValues(value?.worked),
    dragged: uniqueValues(value?.dragged),
    dnf_reason: value?.dnf_reason ?? null,
    keep: value?.keep ?? null
  };
}
export function statusCleanedImpression(value, status) {
  const base = emptyImpression(value);
  if (status !== 'dnf') base.dnf_reason = null;
  if (status === 'dnf' && base.keep === 'reread') base.keep = null;
  return base;
}
export function validateImpression(value, status) {
  const imp = emptyImpression(value);
  for (const field of ['moods', 'worked', 'dragged']) {
    if (imp[field].length > 3) return `Choose at most 3 ${field}.`;
  }
  if (imp.worked.some((v) => imp.dragged.includes(v))) {
    return 'A facet cannot both work and drag.';
  }
  if (imp.dnf_reason && status !== 'dnf') {
    return 'A DNF reason requires DNF status.';
  }
  if (imp.keep === 'reread' && status === 'dnf') {
    return 'Reread is not available for DNF.';
  }
  return '';
}
export function impressionOverflowValues(userBook) {
  const overflow = userBook?.impression_overflow;
  return [...(Array.isArray(overflow?.moods) ? overflow.moods : []), overflow?.pace].filter(Boolean);
}
export function impressionChips(impression) {
  if (!impression) return [];
  const chips = [];
  for (const value of uniqueValues(impression.moods)) chips.push({ field: 'moods', value, text: label(value) });
  if (impression.pace) chips.push({ field: 'pace', value: impression.pace, text: `${label(impression.pace)} pace` });
  for (const value of uniqueValues(impression.worked)) chips.push({ field: 'worked', value, text: `Worked: ${label(value)}` });
  for (const value of uniqueValues(impression.dragged)) chips.push({ field: 'dragged', value, text: `Dragged: ${label(value)}` });
  if (impression.dnf_reason) chips.push({ field: 'dnf_reason', value: impression.dnf_reason, text: `DNF: ${label(impression.dnf_reason)}` });
  if (impression.keep) chips.push({ field: 'keep', value: impression.keep, text: keepLabel(impression.keep) });
  return chips;
}
export function hasSavedImpression(userBook) {
  return Boolean(
    userBook?.impression?.summary?.trim() ||
    impressionChips(userBook?.impression).length > 0 ||
    impressionOverflowValues(userBook).length > 0
  );
}
export function toggleImpression(value, field, item, status) {
  const next = emptyImpression(value);
  if (['moods', 'worked', 'dragged'].includes(field)) {
    const list = next[field];
    if (list.includes(item)) next[field] = list.filter((v) => v !== item);
    else {
      if (list.length >= 3) return { error: `Choose at most 3 ${field}.` };
      if (field === 'worked' && next.dragged.includes(item) || field === 'dragged' && next.worked.includes(item)) return { error: 'A facet cannot both work and drag.' };
      next[field] = [...list, item];
    }
  } else {
    if (field === 'dnf_reason' && status !== 'dnf') return { error: 'A DNF reason requires DNF status.' };
    if (field === 'keep' && item === 'reread' && status === 'dnf') return { error: 'Reread is not available for DNF.' };
    next[field] = next[field] === item ? null : item;
  }
  return { value: next };
}
