<script lang="ts">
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

  async function load() {
    loading = true;
    try {
      const res = await api<{ authors: AuthorListItem[] }>('/api/v1/authors');
      authors = res.authors;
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
    <input type="search" bind:value={q} placeholder="Filter authors…" class="input-field w-64 px-3 py-2 text-sm" />
  </header>

  {#if loading}
    <p class="py-12 text-center text-sm" style="color: var(--ink-muted);">Loading authors…</p>
  {:else if filtered.length === 0}
    <p class="py-12 text-center text-sm" style="color: var(--ink-muted);">No authors found.</p>
  {:else}
    <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
      {#each filtered as a (a.id)}
        <button
          type="button"
          onclick={() => onSelectAuthor(a.id)}
          class="flex items-center justify-between rounded-xl border px-4 py-3.5 text-left transition-colors hover:border-[var(--pine)]"
          style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);"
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
