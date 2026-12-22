export const MOODS = ['adventurous', 'challenging', 'dark', 'emotional', 'funny', 'hopeful', 'informative', 'inspiring', 'lighthearted', 'mysterious', 'reflective', 'relaxing', 'sad', 'tense'];
export const FACETS = ['writing', 'characters', 'plot', 'pacing', 'atmosphere', 'ending', 'ideas', 'narration'];
export const DNF_REASONS = ['wrong_time', 'pacing', 'writing', 'characters', 'narration', 'lost_interest', 'content'];
export const KEEP = ['reread', 'one_and_done', 'unhaul'];
export const PACE = ['slow', 'medium', 'fast'];
export const label = (value) => value.replaceAll('_', ' ');
export function emptyImpression(value) {
  return { summary: value?.summary ?? '', moods: [...(value?.moods ?? [])], pace: value?.pace ?? null, worked: [...(value?.worked ?? [])], dragged: [...(value?.dragged ?? [])], dnf_reason: value?.dnf_reason ?? null, keep: value?.keep ?? null };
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
