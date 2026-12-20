<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import BookCover from './BookCover.svelte';
  import { api } from '../lib/api';
  import { statusLabel } from '../lib/format.mjs';
  import type { SeriesDetail } from '../lib/types';

  interface Props {
    refreshTick: number;
    onSelectWork: (id: string) => void;
  }
  let { refreshTick, onSelectWork }: Props = $props();

  let seriesList = $state<SeriesDetail[]>([]);
  let loading = $state(true);
  let loadError = $state('');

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

  function buildStrip(s: SeriesDetail) {
    type Slot = { kind: 'book'; label: string; entry: SeriesDetail['entries'][number] } | { kind: 'gap'; pos: number };
    const slots: Slot[] = [];
    const gaps = [...s.missing_positions].sort((a, b) => a - b);
    let gi = 0;
    for (const e of s.entries) {
      while (gi < gaps.length && e.position !== undefined && gaps[gi] < e.position) {
        slots.push({ kind: 'gap', pos: gaps[gi] });
        gi++;
      }
      slots.push({ kind: 'book', label: e.position_label || (e.position !== undefined ? String(e.position) : '—'), entry: e });
    }
    while (gi < gaps.length) {
      slots.push({ kind: 'gap', pos: gaps[gi] });
      gi++;
    }
    return slots;
  }
</script>

<div class="space-y-8">
  <header>
    <h1 class="font-serif-editorial text-3xl font-semibold tracking-tight" style="color: var(--ink);">Series</h1>
    <p class="mt-1 text-sm" style="color: var(--ink-muted);">Reading order with decimal slots and missing-volume gap detection.</p>
  </header>

  {#if loadError}
    <div role="alert" class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{loadError}</div>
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
  {:else}
    <div class="space-y-6">
      {#each seriesList as s (s.id)}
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

          <div class="flex gap-4 overflow-x-auto pb-2">
            {#each buildStrip(s) as slot}
              {#if slot.kind === 'gap'}
                <div class="flex w-32 shrink-0 flex-col">
                  <div
                    class="flex aspect-[2/3] w-full flex-col items-center justify-center rounded-[6px] border-2 border-dashed text-center"
                    style="border-color: color-mix(in oklch, var(--brass) 55%, transparent); background-color: var(--brass-soft); color: var(--brass-ink);"
                  >
                    <span class="font-mono-meta text-lg font-semibold">#{slot.pos}</span>
                    <span class="mt-1 text-[10px] font-semibold uppercase tracking-wide">Missing</span>
                  </div>
                </div>
              {:else}
                <button
                  type="button"
                  onclick={() => onSelectWork(slot.entry.work.id)}
                  class="flex w-32 shrink-0 flex-col text-left transition-transform hover:-translate-y-0.5"
                >
                  <div class="relative w-full">
                    <BookCover
                      title={slot.entry.work.title}
                      author={slot.entry.work.authors[0]?.name ?? ''}
                      coverUrl={slot.entry.work.cover_url}
                    />
                    <span
                      class="font-mono-meta absolute left-1.5 top-1.5 rounded-md px-1.5 py-0.5 text-[10px] font-semibold"
                      style="background-color: var(--surface); color: var(--ink);"
                    >
                      #{slot.label}
                    </span>
                    {#if slot.entry.work.owned}
                      <span class="absolute right-1.5 top-1.5 rounded-md px-1.5 py-0.5 text-[9px] font-semibold" style="background-color: var(--pine); color: var(--pine-on);">
                        OWN
                      </span>
                    {/if}
                  </div>
                  <span class="font-serif-editorial mt-2 text-xs font-semibold line-clamp-2" style="color: var(--ink);">
                    {slot.entry.work.title}
                  </span>
                  <span class="text-[10px]" style="color: var(--ink-muted);">
                    {statusLabel(slot.entry.work.user_status)}
                  </span>
                </button>
              {/if}
            {/each}
          </div>
        </section>
      {/each}
    </div>
  {/if}
</div>
