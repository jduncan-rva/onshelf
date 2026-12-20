<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import { api } from '../lib/api';
  import { filterAuthors, nextAuthorSort, sortAuthors } from '../lib/authors.mjs';
  import type { AuthorListItem } from '../lib/types';

  type SortKey = 'name' | 'total_works' | 'owned_works' | 'read_works';
  type SortDir = 'asc' | 'desc';

  interface Column {
    key: SortKey;
    label: string;
    align: 'left' | 'right';
    title?: string;
    srHint?: string;
  }

  const columns: Column[] = [
    { key: 'name', label: 'Author', align: 'left' },
    { key: 'total_works', label: 'Books', align: 'right', title: 'Total catalog works' },
    { key: 'owned_works', label: 'Owned', align: 'right', title: 'Household copies', srHint: 'household copies' },
    { key: 'read_works', label: 'Read', align: 'right', title: 'Your reads', srHint: 'your reads' }
  ];

  interface Props {
    refreshTick: number;
    onSelectAuthor: (authorId: string) => void;
  }
  let { refreshTick, onSelectAuthor }: Props = $props();

  let authors = $state<AuthorListItem[]>([]);
  let q = $state('');
  let sortKey = $state<SortKey>('name');
  let sortDir = $state<SortDir>('asc');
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

  function toggleSort(key: SortKey) {
    const next = nextAuthorSort(sortKey, sortDir, key);
    sortKey = next.key;
    sortDir = next.dir;
  }

  function ariaSortFor(key: SortKey): 'ascending' | 'descending' | 'none' {
    if (sortKey !== key) return 'none';
    return sortDir === 'asc' ? 'ascending' : 'descending';
  }

  let visible = $derived(sortAuthors(filterAuthors(authors, q), sortKey, sortDir));
</script>

<div class="space-y-6">
  <header class="flex flex-wrap items-end justify-between gap-4">
    <div>
      <h1 class="font-serif-editorial text-3xl font-semibold tracking-tight" style="color: var(--ink);">Authors</h1>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">
        <span class="font-mono-meta">{authors.length}</span> authors across your library · Owned counts household copies; Read counts your reads.
      </p>
    </div>

    <div class="flex flex-wrap items-end gap-3">
      <div class="flex flex-col gap-1">
        <label for="authors-filter" class="text-xs font-medium" style="color: var(--ink-muted);">Filter</label>
        <input
          id="authors-filter"
          type="search"
          bind:value={q}
          placeholder="Author name…"
          class="input-field min-h-11 w-56 px-3 py-2 text-sm sm:w-64"
        />
      </div>
      <div class="flex flex-col gap-1">
        <label for="authors-sort" class="text-xs font-medium" style="color: var(--ink-muted);">Sort by</label>
        <div class="flex items-center gap-1.5">
          <select
            id="authors-sort"
            value={sortKey}
            onchange={(e) => {
              const key = (e.currentTarget as HTMLSelectElement).value as SortKey;
              if (key !== sortKey) toggleSort(key);
            }}
            class="input-field min-h-11 py-2 pl-3 pr-7 text-sm"
          >
            {#each columns as col (col.key)}
              <option value={col.key}>{col.label}</option>
            {/each}
          </select>
          <button
            type="button"
            onclick={() => { sortDir = sortDir === 'asc' ? 'desc' : 'asc'; }}
            aria-label={sortDir === 'asc' ? 'Sort ascending (switch to descending)' : 'Sort descending (switch to ascending)'}
            title={sortDir === 'asc' ? 'Ascending' : 'Descending'}
            class="btn-secondary inline-flex min-h-11 min-w-11 items-center justify-center rounded-[0.625rem]"
          >
            <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              {#if sortDir === 'asc'}
                <path d="M12 19V5m0 0-5 5m5-5 5 5" />
              {:else}
                <path d="M12 5v14m0 0-5-5m5 5 5-5" />
              {/if}
            </svg>
          </button>
        </div>
      </div>
    </div>
  </header>

  {#if loadError}
    <div role="alert" class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{loadError}</div>
  {:else if loading && authors.length === 0}
    <div class="overflow-x-auto" aria-busy="true">
      <span class="sr-only" role="status">Loading authors…</span>
      <table class="w-full border-collapse text-sm">
        <thead>
          <tr class="border-b text-xs" style="border-color: var(--border); color: var(--ink-muted);">
            {#each columns as col (col.key)}
              <th
                scope="col"
                class="py-2 font-medium {col.align === 'left' ? 'pr-3 text-left' : 'pl-3 text-right'}"
              >
                {col.label}
              </th>
            {/each}
          </tr>
        </thead>
        <tbody>
          {#each Array(9) as _}
            <tr class="border-b" style="border-color: var(--border);">
              <td class="py-3 pr-3"><Skeleton class="h-4 w-40 max-w-full" /></td>
              <td class="py-3 pl-3"><Skeleton class="ml-auto h-3.5 w-8" /></td>
              <td class="py-3 pl-3"><Skeleton class="ml-auto h-3.5 w-8" /></td>
              <td class="py-3 pl-3"><Skeleton class="ml-auto h-3.5 w-8" /></td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {:else if authors.length === 0}
    <p class="py-12 text-center text-sm" style="color: var(--ink-muted);">No authors yet.</p>
  {:else if visible.length === 0}
    <p class="py-12 text-center text-sm" style="color: var(--ink-muted);">
      No authors match “{q.trim()}”.
    </p>
  {:else}
    <div class="overflow-x-auto">
      <table class="w-full border-collapse text-sm">
        <thead>
          <tr class="border-b text-xs" style="border-color: var(--border); color: var(--ink-muted);">
            {#each columns as col (col.key)}
              <th
                scope="col"
                aria-sort={ariaSortFor(col.key)}
                class="py-1 font-medium {col.align === 'left' ? 'pr-2 text-left sm:pr-3' : 'pl-2 text-right sm:pl-3'}"
              >
                <button
                  type="button"
                  title={col.title}
                  onclick={() => toggleSort(col.key)}
                  class="inline-flex min-h-11 items-center gap-1 whitespace-nowrap rounded px-1 py-1.5 font-medium transition-colors duration-150 hover:text-[var(--ink)] {col.align === 'right' ? 'flex-row-reverse' : ''}"
                  style="color: {sortKey === col.key ? 'var(--ink)' : 'var(--ink-muted)'};"
                >
                  <span>{col.label}{#if col.srHint}<span class="sr-only"> ({col.srHint})</span>{/if}</span>
                  {#if sortKey === col.key}
                    <svg class="h-3.5 w-3.5 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                      {#if sortDir === 'asc'}
                        <path d="M6 15l6-6 6 6" />
                      {:else}
                        <path d="M6 9l6 6 6-6" />
                      {/if}
                    </svg>
                  {:else}
                    <svg class="h-3.5 w-3.5 shrink-0 opacity-40" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                      <path d="M8 9l4-4 4 4M8 15l4 4 4-4" />
                    </svg>
                  {/if}
                </button>
              </th>
            {/each}
          </tr>
        </thead>
        <tbody>
          {#each visible as a (a.id)}
            <tr
              class="border-b transition-colors duration-150 hover:bg-[var(--panel-hover)]"
              style="border-color: var(--border);"
            >
              <th scope="row" class="p-0 pr-2 text-left font-normal sm:pr-3">
                <button
                  type="button"
                  onclick={() => onSelectAuthor(a.id)}
                  class="font-serif-editorial flex min-h-11 w-full items-center px-1 py-2 text-left text-base font-medium"
                  style="color: var(--ink);"
                >
                  {a.name}
                </button>
              </th>
              <td class="font-mono-meta whitespace-nowrap px-2 py-2 text-right text-xs tabular-nums sm:px-3" style="color: var(--ink-body);">
                {a.total_works}
              </td>
              <td class="font-mono-meta whitespace-nowrap px-2 py-2 text-right text-xs tabular-nums sm:px-3" style="color: var(--ink-body);">
                {a.owned_works}
              </td>
              <td class="font-mono-meta whitespace-nowrap py-2 pl-2 text-right text-xs tabular-nums sm:pl-3" style="color: var(--ink-body);">
                {a.read_works}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</div>
