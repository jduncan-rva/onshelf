<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import SeriesStrip from './SeriesStrip.svelte';
  import { api } from '../lib/api';
  import { filterSeries } from '../lib/series.mjs';
  import type { SeriesDetail } from '../lib/types';

  interface Props {
    refreshTick: number;
    onSelectWork: (id: string) => void;
    onAddMissing: (prefill: { seriesName: string; seriesPosition: number }) => void;
  }
  let { refreshTick, onSelectWork, onAddMissing }: Props = $props();

  let seriesList = $state<SeriesDetail[]>([]);
  let loading = $state(true);
  let loadError = $state('');
  let q = $state('');
  let missingOnly = $state(false);
  let filtered = $derived(filterSeries(seriesList, { q, missingOnly }));

  async function load() {
    loading = true;
    loadError = '';
    try {
      const res = await api<{ series: SeriesDetail[] }>('/api/v1/series');
      seriesList = res.series;
    } catch (err) {
      loadError = err instanceof Error ? err.message : 'Could not load series';
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void refreshTick;
    void load();
  });
</script>

<div class="space-y-4 md:space-y-6">
  <header class="page-header">
    <div>
      <h1 class="page-title sr-only md:not-sr-only">Series</h1>
      <p class="page-subtitle hidden md:mt-1 md:block">Books grouped by series in reading order.</p>
    </div>
  </header>

  {#if seriesList.length > 0 || q || missingOnly}
    <div class="flex items-center gap-2 sm:gap-2.5">
      <div class="flex min-w-0 flex-1 items-center gap-1.5 sm:gap-2">
        <label for="series-search" class="field-label sr-only shrink-0 sm:not-sr-only">Search</label>
        <div class="relative flex min-w-0 flex-1 items-center">
          <svg class="pointer-events-none absolute left-3 h-4 w-4" style="color: var(--ink-faint);" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
            <path stroke-linecap="round" stroke-linejoin="round" d="m21 21-4.35-4.35m0 0A7.5 7.5 0 1 0 6.05 6.05a7.5 7.5 0 0 0 10.6 10.6Z" />
          </svg>
          <input
            id="series-search"
            type="search"
            bind:value={q}
            placeholder="Search series…"
            class="input-field search-input w-full pl-9 {q ? 'pr-11' : 'pr-3'}"
          />
          {#if q}
            <button
              type="button"
              onclick={() => { q = ''; }}
              aria-label="Clear series search"
              class="absolute right-0 flex h-full min-w-11 items-center justify-center rounded-r-[10px]"
              style="color: var(--ink-muted);"
            >
              <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M6 18 18 6M6 6l12 12" />
              </svg>
            </button>
          {/if}
        </div>
      </div>
      <button
        type="button"
        aria-pressed={missingOnly}
        onclick={() => { missingOnly = !missingOnly; }}
        class="shelf-wishlist-btn shrink-0"
      >
        Gaps only
      </button>
    </div>
  {/if}

  {#if loadError}
    <div role="alert" class="alert alert-error">{loadError} <button type="button" onclick={load} class="btn-quiet">Retry</button></div>
  {:else if loading && seriesList.length === 0}
    <div class="space-y-5" aria-busy="true">
      <span class="sr-only" role="status">Loading series…</span>
      {#each Array(2) as _}
        <div class="space-y-3">
          <Skeleton class="h-5 w-48" />
          <div class="flex gap-3 overflow-hidden sm:gap-4">
            {#each Array(5) as _}
              <Skeleton class="aspect-[2/3] w-[6.5rem] shrink-0 sm:w-32" />
            {/each}
          </div>
        </div>
      {/each}
    </div>
  {:else if seriesList.length === 0}
    <div class="rounded-2xl border border-dashed px-6 py-16 text-center" style="border-color: var(--border-strong);">
      <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">No series tracked yet</p>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">Assign a series name and number on any book record to track gaps and reading progress.</p>
    </div>
  {:else if filtered.length === 0}
    <p class="py-8 text-center text-sm" style="color: var(--ink-muted);">No series match your filters.</p>
  {:else}
    <div class="space-y-5 md:space-y-6">
      {#each filtered as s (s.id)}
        <SeriesStrip series={s} {onSelectWork} {onAddMissing} />
      {/each}
    </div>
  {/if}
</div>
