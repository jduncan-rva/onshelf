<script lang="ts">
  import { onMount } from 'svelte';
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import { validateSearchLink } from '../lib/searchLinks.mjs';
  import type { SearchLink } from '../lib/types';

  let links = $state<SearchLink[] | null>(null);
  let error = $state('');
  let busy = $state(false);
  let submitted = $state(false);
  let errors = $derived((links ?? []).map(validateSearchLink));
  onMount(() => { void load(); });
  async function load() {
    error = '';
    try { links = (await api<{ links: SearchLink[] }>('/api/v1/household/search-links')).links ?? []; }
    catch (err) { error = err instanceof Error ? err.message : 'Could not load search links'; }
  }
  async function save() {
    submitted = true;
    if (!links || errors.some((item) => item.label || item.url_template)) return;
    busy = true;
    error = '';
    try {
      links = (await api<{ links: SearchLink[] }>('/api/v1/household/search-links', { method: 'PUT', body: JSON.stringify({ links: links.map((link) => ({ label: link.label.trim(), url_template: link.url_template.trim() })) }) })).links ?? [];
      submitted = false;
      feedback.success('Search links saved');
    } catch (err) { error = err instanceof Error ? err.message : 'Could not save search links'; }
    finally { busy = false; }
  }
  function remove(index: number) {
    const label = links?.[index]?.label || 'this link';
    confirmer.ask({ title: `Remove “${label}”?`, message: 'The link will be removed when you save your changes.', confirmLabel: 'Remove link', run: async () => { links = links?.filter((_, i) => i !== index) ?? []; } });
  }
</script>

<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
  <div><h2 class="text-base font-semibold" style="color: var(--ink);">External search links</h2><p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">Add up to five search links for everyone in the household.</p></div>
  <div class="space-y-4">
    <p class="text-xs" style="color: var(--ink-muted);">Use {'{query}'}, {'{title}'}, {'{author}'}, or {'{isbn}'} in the URL. Values are encoded when opened.</p>
    {#if error}<p role="alert" class="text-sm" style="color: var(--danger);">{error}</p>{/if}
    {#if links === null}
      {#if error}<button type="button" class="btn-secondary min-h-11 px-3" onclick={load}>Retry</button>{:else}<p role="status">Loading search links…</p>{/if}
    {:else}
      <form onsubmit={(event) => { event.preventDefault(); void save(); }} class="space-y-4" novalidate>
        {#each links as link, i}
          <div class="space-y-2 border-b pb-4" style="border-color: var(--border);">
            <label for="search-label-{i}" class="block text-xs font-medium">Label</label>
            <input id="search-label-{i}" bind:value={link.label} disabled={busy} class="input-field min-h-11 w-full px-3 text-sm" />
            {#if submitted && errors[i].label}<p role="alert" class="text-xs" style="color: var(--danger);">{errors[i].label}</p>{/if}
            <label for="search-url-{i}" class="block text-xs font-medium">URL template</label>
            <input id="search-url-{i}" bind:value={link.url_template} disabled={busy} class="input-field min-h-11 w-full px-3 text-sm" />
            {#if submitted && errors[i].url_template}<p role="alert" class="text-xs" style="color: var(--danger);">{errors[i].url_template}</p>{/if}
            <button type="button" disabled={busy} onclick={() => remove(i)} class="min-h-11 text-sm hover:underline" style="color: var(--danger);">Remove {link.label || 'link'}</button>
          </div>
        {/each}
        <div class="flex flex-wrap gap-2"><button type="button" disabled={busy || links.length >= 5} onclick={() => { links = [...links, { label: '', url_template: '' }]; }} class="btn-secondary min-h-11 rounded-lg px-3 text-sm">Add link</button><button type="submit" disabled={busy} class="btn-primary min-h-11 rounded-lg px-4 text-sm">{busy ? 'Saving…' : 'Save links'}</button></div>
      </form>
    {/if}
  </div>
</section>
