<script lang="ts">
  import { onMount } from 'svelte';
  import { api } from '../lib/api';
  import { feedback } from '../lib/feedback.mjs';
  import { copyISBN, expandSearchLinks } from '../lib/searchLinks.mjs';
  import type { SearchLink } from '../lib/types';

  let { title = '', author = '', isbn = '', query = '', owned = false, heading = '' }: { title?: string; author?: string; isbn?: string; query?: string; owned?: boolean; heading?: string } = $props();
  let links = $state<SearchLink[]>([]);
  let copyError = $state<{ message: string; isbn: string } | null>(null);
  let expanded = $derived(expandSearchLinks(links, { title, author, isbn, query, owned }));
  onMount(() => {
    let active = true;
    api<{ links: SearchLink[] }>('/api/v1/household/search-links').then((response) => {
      if (active) links = response.links ?? [];
    }).catch(() => { /* Optional actions are hidden when unavailable. */ });
    return () => { active = false; };
  });
  async function copy(value: string) {
    copyError = null;
    const res = await copyISBN(value);
    if (res.ok) feedback.success(`Copied ISBN ${res.value}`);
    else copyError = { message: res.error ?? 'Could not copy ISBN.', isbn: value };
  }
</script>

{#snippet linkChips()}
  <div class="flex flex-wrap gap-2" aria-label={heading || 'External search links'}>
    {#each expanded as link}
      <a href={link.url} target="_blank" rel="noopener noreferrer" class="link-chip" onclick={() => { if (link.copyIsbn) void copy(link.isbn); }}>
        <span class="link-chip-label">{link.label}</span>
        {#if link.copyIsbn}
          <svg class="link-chip-icon link-chip-cue" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M15.666 3.888A2.25 2.25 0 0 0 13.5 2.25h-3c-1.03 0-1.9.693-2.166 1.638m7.332 0c.055.194.084.4.084.612v0a.75.75 0 0 1-.75.75H9a.75.75 0 0 1-.75-.75v0c0-.212.03-.418.084-.612m7.332 0c.646.049 1.288.11 1.927.184 1.1.128 1.907 1.077 1.907 2.185V19.5a2.25 2.25 0 0 1-2.25 2.25H6.75A2.25 2.25 0 0 1 4.5 19.5V6.257c0-1.108.806-2.057 1.907-2.185a48.208 48.208 0 0 1 1.927-.184" /></svg>
          <span class="sr-only">(copies ISBN {link.isbn})</span>
        {/if}
        <svg class="link-chip-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M13.5 6H5.25A2.25 2.25 0 0 0 3 8.25v10.5A2.25 2.25 0 0 0 5.25 21h10.5A2.25 2.25 0 0 0 18 18.75V10.5m-10.5 6L21 3m0 0h-5.25M21 3v5.25" /></svg><span class="sr-only">(opens in new tab)</span>
      </a>
    {/each}
  </div>
{/snippet}

{#if expanded.length}
  {#if heading}
    <div class="space-y-2 border-t pt-4" style="border-color: var(--border);">
      <h3 class="subsection-heading">{heading}</h3>
      {@render linkChips()}
    </div>
  {:else}
    {@render linkChips()}
  {/if}
  {#if copyError}
    <div role="alert" class="alert alert-error mt-2 text-xs">
      <span class="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span>{copyError.message}</span>
        <code class="font-mono-meta select-all font-semibold tabular-nums">{copyError.isbn}</code>
      </span>
      <button type="button" onclick={() => { copyError = null; }} class="btn-quiet text-xs underline" style="color: var(--danger);">Dismiss</button>
    </div>
  {/if}
{/if}
