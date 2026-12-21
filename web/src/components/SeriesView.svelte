<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import BookCover from './BookCover.svelte';
  import AudiobookIndicator from './AudiobookIndicator.svelte';
  import { api } from '../lib/api';
  import { statusLabel } from '../lib/format.mjs';
  import { buildSeriesStrip, filterSeries, seriesGapPrefill, scrollFadeState } from '../lib/series.mjs';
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

  function fades(node: HTMLElement) {
    const update = () => {
      const state = scrollFadeState(node);
      node.parentElement?.classList.toggle('fade-left', state.left);
      node.parentElement?.classList.toggle('fade-right', state.right);
    };
    const observer = new ResizeObserver(update);
    observer.observe(node);
    if (node.firstElementChild) observer.observe(node.firstElementChild);
    node.addEventListener('scroll', update);
    update();
    return () => { observer.disconnect(); node.removeEventListener('scroll', update); };
  }
</script>

<div class="space-y-8">
  <header>
    <h1 class="font-serif-editorial text-3xl font-semibold tracking-tight" style="color: var(--ink);">Series</h1>
    <p class="mt-1 text-sm" style="color: var(--ink-muted);">Reading order with decimal slots and missing-volume gap detection.</p>
  </header>

  <div class="flex flex-wrap items-end gap-4">
    <label class="text-sm" style="color: var(--ink);">Search series
      <input type="search" bind:value={q} class="input-field mt-1 block px-3 py-2" />
    </label>
    <label class="flex min-h-11 items-center gap-2 text-sm" style="color: var(--ink);">
      <input type="checkbox" bind:checked={missingOnly} class="accent-[var(--pine)]" /> Missing volumes only
    </label>
  </div>

  {#if loadError}
    <div role="alert" class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{loadError} <button type="button" onclick={load} class="ml-2 underline">Retry</button></div>
  {:else if loading && seriesList.length === 0}
    <div class="space-y-6" aria-busy="true">
      <span class="sr-only" role="status">Loading series…</span>
      {#each Array(2) as _}
        <div class="space-y-3">
          <Skeleton class="h-5 w-48" />
          <div class="flex gap-3">
            {#each Array(5) as _}
              <Skeleton class="aspect-[2/3] w-32 shrink-0" />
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
    <p style="color: var(--ink-muted);">No series match your filters.</p>
  {:else}
    <div class="space-y-6">
      {#each filtered as s (s.id)}
        <section class="border-t pt-5" style="border-color: var(--border);">
          <div class="mb-4 flex flex-wrap items-baseline justify-between gap-2">
            <div>
              <h2 class="font-serif-editorial text-xl font-semibold" style="color: var(--ink);">{s.name}</h2>
              <p class="font-mono-meta mt-0.5 text-xs" style="color: var(--ink-muted);">
                {s.owned_books}/{s.total_books} owned · {s.read_books}/{s.total_books} read
                {#if s.missing_positions.length > 0}
                  · <span style="color: var(--brass-ink);">Missing #{s.missing_positions.join(', #')}</span>
                {/if}
              </p>
            </div>
          </div>

          <div class="strip-wrapper relative">
          <div class="overflow-x-auto pb-2" {@attach fades}>
            <div class="flex w-max gap-4">
            {#each buildSeriesStrip(s) as slot}
              {#if slot.kind === 'gap'}
                <button type="button" onclick={() => onAddMissing(seriesGapPrefill(s, slot.pos))} aria-label={`Add missing #${slot.pos} of ${s.name}`} class="flex w-32 shrink-0 flex-col rounded-md text-left">
                  <div
                    class="flex aspect-[2/3] w-full flex-col items-center justify-center rounded-[6px] border-2 border-dashed text-center"
                    style="border-color: color-mix(in oklch, var(--brass) 55%, transparent); background-color: var(--brass-soft); color: var(--brass-ink);"
                  >
                    <span class="font-mono-meta text-lg font-semibold">#{slot.pos}</span>
                    <span class="mt-1 text-[10px] font-semibold uppercase tracking-wide">Missing</span>
                  </div>
                </button>
              {:else}
                <div class="relative w-32 shrink-0">
                  <button
                    type="button"
                    onclick={() => onSelectWork(slot.entry.work.id)}
                    class="flex w-full flex-col rounded-[6px] text-left"
                  >
                    <BookCover
                      title={slot.entry.work.title}
                      author={slot.entry.work.authors[0]?.name ?? ''}
                      coverUrl={slot.entry.work.cover_url}
                    />
                    <span class="font-mono-meta mt-2 text-xs" style="color: var(--ink-muted);">#{slot.label}{slot.entry.work.owned ? ' · OWN' : ''}</span>
                    <span class="font-serif-editorial mt-2 text-xs font-semibold line-clamp-2" style="color: var(--ink);">
                      {slot.entry.work.title}
                    </span>
                    <span class="text-[10px]" style="color: var(--ink-muted);">
                      {statusLabel(slot.entry.work.user_status)}
                    </span>
                  </button>
                  <AudiobookIndicator
                    title={slot.entry.work.title}
                    ownedFormats={slot.entry.work.owned_formats}
                    audiobookshelfUrl={slot.entry.work.audiobookshelf_url}
                  />
                </div>
              {/if}
            {/each}
            </div>
          </div>
          </div>
        </section>
      {/each}
    </div>
  {/if}
</div>

<style>
  .strip-wrapper::before, .strip-wrapper::after {
    content: '';
    position: absolute;
    top: 0;
    height: 192px;
    width: 24px;
    pointer-events: none;
    z-index: 1;
    opacity: 0;
  }
  .strip-wrapper::before { left: 0; background: linear-gradient(to right, var(--bg), transparent); }
  .strip-wrapper::after { right: 0; background: linear-gradient(to left, var(--bg), transparent); }
  .strip-wrapper:global(.fade-left)::before, .strip-wrapper:global(.fade-right)::after { opacity: 1; }
</style>
