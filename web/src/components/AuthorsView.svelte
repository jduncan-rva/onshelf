<script lang="ts">
  import AuthorAvatar from './AuthorAvatar.svelte';
  import AuthorDetailView from './AuthorDetailView.svelte';
  import Skeleton from './Skeleton.svelte';
  import { api } from '../lib/api';
  import {
    filterAuthors,
    formatAuthorBookSummary,
    nextAuthorSort,
    sortAuthors
  } from '../lib/authors.mjs';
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
    selectedAuthorId?: string | null;
    onSelectAuthor: (authorId: string) => void;
    onBackToAuthors?: () => void;
    onOpenInShelf?: (authorId: string) => void;
    onSelectWork?: (workId: string) => void;
    onAddMissing?: (prefill: { seriesName: string; seriesPosition: number }) => void;
  }
  let {
    refreshTick,
    selectedAuthorId = null,
    onSelectAuthor,
    onBackToAuthors = () => {},
    onOpenInShelf = () => {},
    onSelectWork = () => {},
    onAddMissing = () => {}
  }: Props = $props();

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

{#if selectedAuthorId}
  <AuthorDetailView
    authorId={selectedAuthorId}
    {refreshTick}
    onBack={onBackToAuthors}
    {onOpenInShelf}
    {onSelectWork}
    {onAddMissing}
  />
{:else}
  <div class="space-y-4 md:space-y-6">
    <header class="page-header">
      <div>
        <h1 class="page-title sr-only md:not-sr-only">Authors</h1>
        <p class="page-subtitle md:mt-1">
          <span class="font-mono-meta">{authors.length}</span> authors<span class="hidden sm:inline"> across your library · Owned counts household copies; Read counts your reads.</span>
        </p>
      </div>

      <div class="flex w-full items-center gap-2 sm:w-auto">
        <div class="flex min-w-0 flex-1 items-center gap-1.5 sm:flex-none">
          <label for="authors-filter" class="field-label sr-only shrink-0 sm:not-sr-only">Filter</label>
          <div class="relative flex min-w-0 flex-1 items-center">
            <svg class="pointer-events-none absolute left-3 h-4 w-4" style="color: var(--ink-faint);" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
              <path stroke-linecap="round" stroke-linejoin="round" d="m21 21-4.35-4.35m0 0A7.5 7.5 0 1 0 6.05 6.05a7.5 7.5 0 0 0 10.6 10.6Z" />
            </svg>
            <input
              id="authors-filter"
              type="search"
              bind:value={q}
              placeholder="Filter authors…"
              class="input-field search-input w-full pl-9 sm:w-64"
            />
          </div>
        </div>
        <div class="flex shrink-0 items-center gap-1.5 sm:hidden">
          <label for="authors-sort" class="sr-only">Sort by</label>
          <select
            id="authors-sort"
            value={sortKey}
            onchange={(e) => {
              const key = (e.currentTarget as HTMLSelectElement).value as SortKey;
              if (key !== sortKey) toggleSort(key);
            }}
            class="input-field"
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
            class="btn-secondary inline-flex min-w-11 shrink-0 items-center justify-center px-0"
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
    </header>

    {#if loadError}
      <div role="alert" class="alert alert-error"><span>{loadError}</span><button type="button" onclick={load} class="btn-quiet">Retry</button></div>
    {:else if loading && authors.length === 0}
      <div aria-busy="true">
        <span class="sr-only" role="status">Loading authors…</span>
        <ul class="divide-y border-y sm:hidden" style="border-color: var(--border);">
          {#each Array(9) as _}
            <li class="flex items-center gap-3 py-3" style="border-color: var(--border);">
              <Skeleton class="h-10 w-10 shrink-0 rounded-full" />
              <div class="min-w-0 flex-1 space-y-2">
                <Skeleton class="h-4 w-44 max-w-full" />
                <Skeleton class="h-3 w-36 max-w-full" />
              </div>
            </li>
          {/each}
        </ul>
        <div class="hidden overflow-x-auto sm:block">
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
                  <td class="py-3 pr-3">
                    <div class="flex items-center gap-3">
                      <Skeleton class="h-10 w-10 shrink-0 rounded-full" />
                      <Skeleton class="h-4 w-40 max-w-full" />
                    </div>
                  </td>
                  <td class="py-3 pl-3"><Skeleton class="ml-auto h-3.5 w-8" /></td>
                  <td class="py-3 pl-3"><Skeleton class="ml-auto h-3.5 w-8" /></td>
                  <td class="py-3 pl-3"><Skeleton class="ml-auto h-3.5 w-8" /></td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </div>
    {:else if authors.length === 0}
      <p class="py-12 text-center text-sm" style="color: var(--ink-muted);">No authors yet.</p>
    {:else if visible.length === 0}
      <p class="py-12 text-center text-sm" style="color: var(--ink-muted);">
        No authors match “{q.trim()}”.
      </p>
    {:else}
      <!-- Mobile single-column hairline list with circular headshot preview -->
      <ul class="divide-y border-y sm:hidden" style="border-color: var(--border);" aria-label="Authors">
        {#each visible as a (a.id)}
          <li style="border-color: var(--border);">
            <button
              type="button"
              onclick={() => onSelectAuthor(a.id)}
              class="flex min-h-14 w-full items-center gap-3 py-2.5 text-left"
            >
              <AuthorAvatar name={a.name} photoUrl={a.photo_url} size="sm" />
              <span class="flex min-w-0 flex-1 flex-col gap-0.5">
                <span class="font-serif-editorial truncate text-base font-medium leading-snug" style="color: var(--ink);">{a.name}</span>
                <span class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">
                  {formatAuthorBookSummary(a)}
                </span>
              </span>
              <svg class="h-4 w-4 shrink-0" style="color: var(--ink-faint);" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M9 6l6 6-6 6" />
              </svg>
            </button>
          </li>
        {/each}
      </ul>

      <!-- Desktop 4-column sortable hairline table -->
      <div class="hidden overflow-x-auto sm:block">
        <table class="w-full border-collapse text-sm">
          <thead>
            <tr class="border-b text-xs" style="border-color: var(--border); color: var(--ink-muted);">
              {#each columns as col (col.key)}
                <th
                  scope="col"
                  aria-sort={ariaSortFor(col.key)}
                  class="py-1 font-medium {col.align === 'left' ? 'pr-3 text-left' : 'pl-3 text-right'}"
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
                <th scope="row" class="p-0 pr-3 text-left font-normal">
                  <button
                    type="button"
                    onclick={() => onSelectAuthor(a.id)}
                    class="flex min-h-14 w-full items-center gap-3 px-1 py-2 text-left"
                  >
                    <AuthorAvatar name={a.name} photoUrl={a.photo_url} size="sm" />
                    <span class="font-serif-editorial text-base font-medium" style="color: var(--ink);">{a.name}</span>
                  </button>
                </th>
                <td class="font-mono-meta whitespace-nowrap px-3 py-2 text-right text-xs tabular-nums" style="color: var(--ink-body);">
                  {a.total_works}
                </td>
                <td class="font-mono-meta whitespace-nowrap px-3 py-2 text-right text-xs tabular-nums" style="color: var(--ink-body);">
                  {a.owned_works}
                </td>
                <td class="font-mono-meta whitespace-nowrap py-2 pl-3 text-right text-xs tabular-nums" style="color: var(--ink-body);">
                  {a.read_works}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </div>
{/if}
