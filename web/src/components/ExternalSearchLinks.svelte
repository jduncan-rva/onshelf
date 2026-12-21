<script lang="ts">
  import { onMount } from 'svelte';
  import { api } from '../lib/api';
  import { expandSearchLinks } from '../lib/searchLinks.mjs';
  import type { SearchLink } from '../lib/types';

  let { title = '', author = '', isbn = '', query = '' }: { title?: string; author?: string; isbn?: string; query?: string } = $props();
  let links = $state<SearchLink[]>([]);
  let expanded = $derived(expandSearchLinks(links, { title, author, isbn, query }));
  onMount(() => {
    let active = true;
    api<{ links: SearchLink[] }>('/api/v1/household/search-links').then((response) => {
      if (active) links = response.links ?? [];
    }).catch(() => { /* Optional actions are hidden when unavailable. */ });
    return () => { active = false; };
  });
</script>

{#if expanded.length}
  <div class="flex flex-wrap gap-x-4" aria-label="External search links">
    {#each expanded as link}
      <a href={link.url} target="_blank" rel="noopener noreferrer" class="inline-flex min-h-11 items-center gap-1 text-sm font-medium hover:underline" style="color: var(--ink-muted);">{link.label} <span aria-hidden="true">↗</span></a>
    {/each}
  </div>
{/if}
