<script lang="ts">
  import { MOODS, FACETS, DNF_REASONS, KEEP, PACE, label, emptyImpression, toggleImpression } from '../lib/impression.mjs';
  import type { Impression, UserBook } from '../lib/types';
  let { userBook, status, onsave }: { userBook: UserBook; status: UserBook['status']; onsave: (value: Impression) => Promise<string> } = $props();
  let editing = $state(false);
  let busy = $state(false);
  let error = $state('');
  let summary = $state('');
  function edit() { summary = userBook.impression?.summary ?? ''; error = ''; editing = !editing; }
  async function save(value: Impression) {
    busy = true; error = await onsave(value); busy = false;
  }
  async function toggle(field: string, item: string) {
    const result = toggleImpression(userBook.impression, field, item, status);
    if (result.error) { error = result.error; return; }
    await save(result.value);
  }
  const groups = [{ field: 'moods', title: 'Moods', values: MOODS }, { field: 'pace', title: 'Pace', values: PACE }, { field: 'worked', title: 'Worked', values: FACETS }, { field: 'dragged', title: 'Dragged', values: FACETS }, { field: 'dnf_reason', title: 'DNF reason', values: DNF_REASONS }, { field: 'keep', title: 'Keep', values: KEEP }];
  function selected(field: string, value: string) {
    const current = userBook.impression?.[field as keyof Impression];
    return Array.isArray(current) ? current.includes(value) : current === value;
  }
  let hasChips = $derived(
    Boolean(
      userBook.impression?.moods?.length ||
      userBook.impression?.pace ||
      userBook.impression?.worked?.length ||
      userBook.impression?.dragged?.length ||
      userBook.impression?.dnf_reason ||
      userBook.impression?.keep
    )
  );
</script>
<section class="mt-4 border-t pt-4" style="border-color: var(--border);">
  <div class="flex items-center justify-between gap-2"><h4 class="subsection-heading">Impression</h4><button type="button" class="btn-quiet px-2.5 text-xs" aria-expanded={editing} onclick={edit}>{editing ? 'Done' : 'Edit impression'}</button></div>
  {#if userBook.impression?.summary}<p class="font-serif-editorial mt-2" style="color: var(--ink-body);">{userBook.impression.summary}</p>{/if}
  {#if !editing && hasChips}
    <div class="mt-2 flex flex-wrap gap-2 text-xs" style="color: var(--ink-muted);">
      {#each groups as group}{#each group.values as value}{#if selected(group.field, value)}<span class="rounded-full border px-3 py-1" style="border-color: var(--border);">{label(value)}</span>{/if}{/each}{/each}
    </div>
  {/if}
  {#if userBook.impression_overflow?.moods?.length || userBook.impression_overflow?.pace}
    <p class="mt-2 text-xs" style="color: var(--ink-muted);">Imported values: {[...(userBook.impression_overflow?.moods ?? []), userBook.impression_overflow?.pace].filter(Boolean).join(' · ')}</p>
  {/if}
  {#if editing}
    <div class="mt-3 space-y-3">
      <div><label for="impression-summary" class="field-label">Summary (up to 140 characters)</label><textarea id="impression-summary" maxlength="140" rows="2" bind:value={summary} class="input-field font-serif-editorial mt-1.5 w-full"></textarea><button type="button" class="btn-quiet" disabled={busy || summary === (userBook.impression?.summary ?? '')} onclick={() => save({ ...emptyImpression(userBook.impression), summary })}>Save summary</button></div>
      {#each groups as group}
        {#if group.field !== 'dnf_reason' || status === 'dnf'}
          <fieldset><legend class="field-label">{group.title}</legend><div class="mt-1 flex flex-wrap gap-1">
            {#each group.values as value}<button type="button" class="min-h-11 rounded-full border px-3 text-sm capitalize" style="border-color: var(--border); background: {selected(group.field, value) ? 'var(--pine-soft)' : 'var(--panel)'}; color: var(--ink);" aria-pressed={selected(group.field, value)} disabled={busy || (group.field === 'keep' && value === 'reread' && status === 'dnf')} onclick={() => toggle(group.field, value)}>{label(value)}</button>{/each}
          </div></fieldset>
        {/if}
      {/each}
      {#if error}<p role="alert" style="color: var(--danger);">{error}</p>{/if}
    </div>
  {/if}
</section>
