<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import { api } from '../lib/api';
  import type { AuthorListItem } from '../lib/types';

  interface Props {
    refreshTick: number;
    onSelectAuthor: (authorId: string) => void;
  }
  let { refreshTick, onSelectAuthor }: Props = $props();

  let authors = $state<AuthorListItem[]>([]);
  let q = $state('');
  let loading = $state(true);
  let loadError = $state('');

  async function load() {
    loading = true;
    loadError = '';
    try {
      const res = await api<{ authors: AuthorListItem[] }>('/api/v1/authors');
      authors = res.authors;
    } catch (err) {
      loadError = err instanceof Error ? err.message : 'Could not load authors';
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void refreshTick;
    void load();
  });

  let filtered = $derived(
    q.trim()
      ? authors.filter((a) => a.name.toLowerCase().includes(q.trim().toLowerCase()))
      : authors
  );
</script>

<div class="space-y-6">
  <header class="flex flex-wrap items-end justify-between gap-4">
    <div>
      <h1 class="font-serif-editorial text-3xl font-semibold tracking-tight" style="color: var(--ink);">Authors</h1>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);"><span class="font-mono-meta">{authors.length}</span> authors across your library</p>
    </div>
    <input type="search" aria-label="Filter authors" bind:value={q} placeholder="Filter authors…" class="input-field w-64 px-3 py-2 text-sm" />
  </header>

  {#if loadError}
    <div role="alert" class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{loadError}</div>
  {:else if loading && authors.length === 0}
    <div class="grid grid-cols-1 gap-x-6 sm:grid-cols-2 lg:grid-cols-3" aria-busy="true">
      <span class="sr-only" role="status">Loading authors…</span>
      {#each Array(9) as _}
        <div class="flex items-center justify-between gap-3 border-b px-2 py-3.5" style="border-color: var(--border);">
          <Skeleton class="h-4 w-32" />
          <Skeleton class="h-3 w-20" />
        </div>
      {/each}
    </div>
  {:else if filtered.length === 0}
    <p class="py-12 text-center text-sm" style="color: var(--ink-muted);">No authors found.</p>
  {:else}
    <div class="grid grid-cols-1 gap-x-6 sm:grid-cols-2 lg:grid-cols-3">
      {#each filtered as a (a.id)}
        <button
          type="button"
          onclick={() => onSelectAuthor(a.id)}
          class="flex min-h-11 items-center justify-between gap-3 border-b px-2 py-3.5 text-left transition-colors duration-150 hover:bg-[var(--panel-hover)]"
          style="border-color: var(--border);"
        >
          <span class="font-serif-editorial text-base font-medium" style="color: var(--ink);">{a.name}</span>
          <span class="font-mono-meta text-xs" style="color: var(--ink-muted);">
            {a.owned_works} owned · {a.read_works} read
          </span>
        </button>
      {/each}
    </div>
  {/if}
</div>
