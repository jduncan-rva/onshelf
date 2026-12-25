<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import SeriesStrip from './SeriesStrip.svelte';
  import CatalogSearchField from './CatalogSearchField.svelte';
  import { api } from '../lib/api';
  import { filterSeries } from '../lib/series.mjs';
  import type { MissingVolumeSelection, SeriesDetail } from '../lib/types';

  interface Props {
    refreshTick: number;
    q: string;
    onQueryChange: (q: string) => void;
    onSelectWork: (id: string) => void;
    onSelectMissing: (selection: MissingVolumeSelection, trigger?: HTMLElement | null) => void;
  }
  let { refreshTick, q, onQueryChange, onSelectWork, onSelectMissing }: Props = $props();

  let seriesList = $state<SeriesDetail[]>([]);
  let loading = $state(true);
  let loadError = $state('');
  let missingOnly = $state(false);
  let filtered = $derived(filterSeries(seriesList, { q, missingOnly }));

  async function load(silent = false) {
    if (!silent) {
      loading = true;
      loadError = '';
    }
    try {
      const res = await api<{ series: SeriesDetail[] }>('/api/v1/series');
      seriesList = res.series;
    } catch (err) {
      if (!silent) {
        loadError = err instanceof Error ? err.message : 'Could not load series';
      }
    } finally {
      if (!silent) loading = false;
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
      <CatalogSearchField
        value={q}
        placeholder="Search series…"
        oninput={(e) => onQueryChange(e.currentTarget.value)}
        onclear={() => onQueryChange('')}
      />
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
    <div role="alert" class="alert alert-error">{loadError} <button type="button" onclick={() => load()} class="btn-quiet">Retry</button></div>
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
        <SeriesStrip series={s} {onSelectWork} {onSelectMissing} onRefreshed={() => load(true)} />
      {/each}
    </div>
  {/if}
</div>
