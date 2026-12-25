<script lang="ts">
  import AudiobookIndicator from './AudiobookIndicator.svelte';
  import BookCover from './BookCover.svelte';
  import CoverRail from './CoverRail.svelte';
  import DiscoverRail from './DiscoverRail.svelte';
  import Skeleton from './Skeleton.svelte';
  import UpNextQueue from './UpNextQueue.svelte';
  import UpNextToggle from './UpNextToggle.svelte';
  import { api } from '../lib/api';
  import { isSafeCoverUrl } from '../lib/cover.mjs';
  import { isEmptyLibrary, nextInSeries, tbrRediscovery, yearPulse } from '../lib/readingDesk.mjs';
  import { missingVolumeContext } from '../lib/series.mjs';
  import { compactAfterRemoval, formatUpNextBadge, removeWorkFromQueue } from '../lib/upNext.mjs';
  import type { MissingVolumeSelection, SeriesDetail, StatsResponse, UpNextResponse, WorkSummary, WorksResponse } from '../lib/types';

  interface Props {
    refreshTick: number;
    onSelectWork: (id: string) => void;
    onOpenAdd: () => void;
    onSelectMissing: (selection: MissingVolumeSelection, trigger?: HTMLElement | null) => void;
    onOpenTbr: () => void;
    onOpenStats: () => void;
    onOpenScan: () => void;
    onOpenImport: () => void;
  }
  let { refreshTick, onSelectWork, onOpenAdd, onSelectMissing, onOpenTbr, onOpenStats, onOpenScan, onOpenImport }: Props = $props();

  const TBR_LIMIT = 12;

  type Rail<T> = { loading: boolean; error: string; data: T | null };
  const idle = <T,>(): Rail<T> => ({ loading: true, error: '', data: null });

  let stats = $state<Rail<StatsResponse>>(idle());
  let reading = $state<Rail<WorkSummary[]>>(idle());
  let upNext = $state<Rail<WorkSummary[]>>(idle());
  let series = $state<Rail<SeriesDetail[]>>(idle());
  let tbr = $state<Rail<WorkSummary[]>>(idle());
  let reorder = $state(false);

  // Each rail loads independently; a failed rail keeps its own inline retry.
  async function load<T>(rail: Rail<T>, fetcher: () => Promise<T>, signal: AbortSignal) {
    rail.loading = true;
    rail.error = '';
    try {
      const data = await fetcher();
      if (!signal.aborted) rail.data = data;
    } catch (err) {
      if (signal.aborted) return;
      rail.error = err instanceof Error ? err.message : 'Request failed';
    } finally {
      if (!signal.aborted) rail.loading = false;
    }
  }

  const loaders = {
    stats: (s: AbortSignal) => load(stats, () => api<StatsResponse>('/api/v1/stats', { signal: s }), s),
    reading: (s: AbortSignal) => load(reading, async () => (await api<WorksResponse>('/api/v1/works?reading_state=reading&limit=20', { signal: s })).works, s),
    upNext: (s: AbortSignal) => load(upNext, async () => (await api<UpNextResponse>('/api/v1/up-next', { signal: s })).works, s),
    series: (s: AbortSignal) => load(series, async () => (await api<{ series: SeriesDetail[] }>('/api/v1/series', { signal: s })).series, s),
    tbr: (s: AbortSignal) => load(tbr, async () => (await api<WorksResponse>(`/api/v1/works?reading_state=tbr&sort=added&limit=${TBR_LIMIT * 2}`, { signal: s })).works, s)
  };

  let retryCtrl: AbortController | null = null;
  function retry(name: keyof typeof loaders) {
    retryCtrl?.abort();
    retryCtrl = new AbortController();
    void loaders[name](retryCtrl.signal);
  }

  $effect(() => {
    void refreshTick;
    const ctrl = new AbortController();
    for (const run of Object.values(loaders)) void run(ctrl.signal);
    return () => ctrl.abort();
  });

  let pulse = $derived(stats.data ? yearPulse(stats.data) : null);
  let empty = $derived(stats.data ? isEmptyLibrary(stats.data) : false);
  let nextItems = $derived(series.data ? nextInSeries(series.data) : []);
  let tbrItems = $derived(tbr.data ? tbrRediscovery(tbr.data, upNext.data ?? [], TBR_LIMIT) : []);
  let upNextPositions = $derived(
    new Map((upNext.data ?? []).map((w, i) => [w.id, i + 1]))
  );

  function handleUpNextChange(change: { kind: 'added'; queue: WorkSummary[] } | { kind: 'removed'; workId: string; position: number }) {
    if (change.kind === 'added') {
      upNext.data = change.queue;
    } else {
      upNext.data = removeWorkFromQueue(compactAfterRemoval(upNext.data ?? [], change.workId, change.position), change.workId);
    }
  }

  function author(w: WorkSummary) {
    return w.authors[0]?.name ?? '';
  }
  function seriesPosition(w: WorkSummary) {
    const s = w.series[0];
    if (!s) return '';
    return s.position_label ? `${s.name} #${s.position_label}` : s.name;
  }
</script>

{#snippet railError(name: keyof typeof loaders, message: string)}
  <div role="alert" class="alert alert-error flex flex-wrap items-center justify-between gap-2">
    <span>Could not load: {message}</span>
    <button type="button" class="btn-secondary touch-target min-h-11" onclick={() => retry(name)}>Retry</button>
  </div>
{/snippet}

{#snippet railSkeleton()}
  <div class="flex gap-3 overflow-hidden px-1 py-1" aria-hidden="true">
    {#each [0, 1, 2, 3] as i (i)}
      <div class="w-[6.5rem] shrink-0 sm:w-32">
        <Skeleton class="block aspect-[2/3] w-full rounded-[6px]" />
        <Skeleton class="mt-2 block h-3 w-4/5" />
      </div>
    {/each}
  </div>
{/snippet}

{#snippet tile(work: WorkSummary, badge: string, sub: string, showUpNext = false)}
  <div class="relative w-[6.5rem] shrink-0 snap-start sm:w-32" role="listitem">
    <button type="button" onclick={() => onSelectWork(work.id)} class="flex w-full flex-col rounded-[6px] text-left">
      <BookCover title={work.title} author={author(work)} coverUrl={work.cover_url} />
      <span class="font-serif-editorial mt-1.5 text-xs font-semibold leading-snug line-clamp-2" style="color: var(--ink);">{work.title}</span>
      {#if author(work)}
        <span class="font-serif-editorial text-xs leading-snug line-clamp-1" style="color: var(--ink-muted);">{author(work)}</span>
      {/if}
      {#if sub}
        <span class="font-mono-meta text-xs tabular-nums line-clamp-1" style="color: var(--ink-muted);">{sub}</span>
      {/if}
    </button>
    {#if showUpNext}
      <UpNextToggle
        workId={work.id}
        title={work.title}
        position={upNextPositions.get(work.id) ?? null}
        onChange={handleUpNextChange}
      />
    {/if}
    {#if badge}
      <span
        class="font-mono-meta pointer-events-none absolute left-1.5 top-1.5 z-10 rounded px-1.5 py-0.5 text-xs font-semibold tabular-nums"
        style="background-color: var(--brass-soft); color: var(--brass-ink);"
      >{badge}</span>
    {/if}
    <AudiobookIndicator ownedFormats={work.owned_formats} />
  </div>
{/snippet}

<div class="space-y-6 md:space-y-8">
  <header>
    <h1 class="page-title">Reading</h1>
    {#if pulse}
      <button
        type="button"
        onclick={onOpenStats}
        class="font-mono-meta mt-1 inline-flex min-h-11 items-center border-b text-xs tabular-nums"
        style="color: var(--ink-muted); border-color: var(--border);"
      >{pulse}</button>
    {/if}
  </header>

  {#if stats.error}
    {@render railError('stats', stats.error)}
  {/if}

  {#if empty}
    <section class="border-t pt-6 text-center" style="border-color: var(--border);" aria-labelledby="desk-empty">
      <h2 id="desk-empty" class="section-heading">Your shelf is empty</h2>
      <p class="mx-auto mt-1 max-w-md text-sm" style="color: var(--ink-muted);">
        Add a book, scan an ISBN, or import your StoryGraph history to start your desk.
      </p>
      <div class="mt-4 flex flex-wrap items-center justify-center gap-3">
        <button type="button" class="btn-primary touch-target min-h-11" onclick={onOpenAdd}>+ Add your first book</button>
        <button type="button" class="btn-secondary touch-target min-h-11" onclick={onOpenScan}>Scan a book</button>
        <button type="button" class="btn-secondary touch-target min-h-11" onclick={onOpenImport}>Import from StoryGraph</button>
      </div>
    </section>
  {:else}
    <section class="border-t pt-4 md:pt-5" style="border-color: var(--border);" aria-labelledby="desk-reading">
      <h2 id="desk-reading" class="section-heading mb-3">Currently Reading</h2>
      {#if reading.error}
        {@render railError('reading', reading.error)}
      {:else if reading.loading && !reading.data}
        {@render railSkeleton()}
      {:else if (reading.data ?? []).length === 0}
        <p class="text-sm" style="color: var(--ink-muted);">Nothing in progress. Pick something from Up Next or your TBR.</p>
      {:else}
        <CoverRail label="Currently reading">
          {#each reading.data ?? [] as work (work.id)}
            {@render tile(work, '', seriesPosition(work))}
          {/each}
        </CoverRail>
      {/if}
    </section>

    <section class="border-t pt-4 md:pt-5" style="border-color: var(--border);" aria-labelledby="desk-upnext">
      <div class="mb-3 flex items-center justify-between gap-3">
        <h2 id="desk-upnext" class="section-heading">Up Next</h2>
        {#if (upNext.data ?? []).length > 1}
          <button
            type="button"
            class="btn-secondary touch-target min-h-11"
            aria-pressed={reorder}
            onclick={() => { reorder = !reorder; }}
          >{reorder ? 'Done' : 'Reorder'}</button>
        {/if}
      </div>
      {#if upNext.error}
        {@render railError('upNext', upNext.error)}
      {:else if upNext.loading && !upNext.data}
        {@render railSkeleton()}
      {:else if (upNext.data ?? []).length === 0}
        <div class="flex flex-wrap items-center gap-3">
          <p class="text-sm" style="color: var(--ink-muted);">Your queue is empty. Add books from your TBR to line up what's next.</p>
          <button type="button" class="btn-secondary touch-target min-h-11" onclick={onOpenTbr}>Browse TBR</button>
        </div>
      {:else if reorder}
        <UpNextQueue works={upNext.data ?? []} {onSelectWork} onChanged={(w) => { upNext.data = w; }} />
      {:else}
        <CoverRail label="Up Next">
          {#each upNext.data ?? [] as work, i (work.id)}
            {@render tile(work, formatUpNextBadge(work.up_next_position ?? i + 1).replace('Up Next ', ''), seriesPosition(work))}
          {/each}
        </CoverRail>
      {/if}
    </section>

    {#if series.error || (series.loading && !series.data) || nextItems.length > 0}
      <section class="border-t pt-4 md:pt-5" style="border-color: var(--border);" aria-labelledby="desk-series">
        <h2 id="desk-series" class="section-heading mb-3">Next in Series</h2>
        {#if series.error}
          {@render railError('series', series.error)}
        {:else if series.loading && !series.data}
          {@render railSkeleton()}
        {:else}
        <CoverRail label="Next in series">
          {#each nextItems as item (item.kind === 'book' ? item.work.id : `${item.series.id}-${item.position}`)}
            {#if item.kind === 'book'}
              {@render tile(item.work, '', `${item.series.name} #${item.label}`, true)}
            {:else if item.volume}
              {@const vol = item.volume}
              {@const hasCover = isSafeCoverUrl(vol.cover_url)}
              {@const borderColor = vol.trailing ? 'var(--border-strong)' : 'color-mix(in oklch, var(--brass) 55%, transparent)'}
              {@const bgColor = vol.trailing ? 'var(--panel)' : 'var(--brass-soft)'}
              {@const numColor = vol.trailing ? 'var(--ink-muted)' : 'var(--brass-ink)'}
              <div class="w-[6.5rem] shrink-0 snap-start sm:w-32" role="listitem">
                <button
                  type="button"
                  onclick={(e) => onSelectMissing(missingVolumeContext(item.series, item.position, vol), e.currentTarget)}
                  aria-label={vol.trailing ? `${vol.title}, #${item.position} of ${item.series.name} (not in library)` : `Missing #${item.position}: ${vol.title} of ${item.series.name}`}
                  class="flex w-full flex-col rounded-[6px] text-left"
                >
                  {#if hasCover}
                    <div
                      class="w-full overflow-hidden rounded-[7px] border border-dashed p-[2px]"
                      style="border-color: {borderColor}; background-color: {bgColor};"
                    >
                      <BookCover title={vol.title} author={vol.authors[0] ?? ''} coverUrl={vol.cover_url} />
                    </div>
                  {:else}
                    <div
                      class="flex aspect-[2/3] w-full flex-col items-center justify-center rounded-[6px] border-2 border-dashed px-1 text-center"
                      style="border-color: {borderColor}; background-color: {bgColor}; color: {numColor};"
                    >
                      <span class="font-mono-meta text-lg font-semibold">#{item.position}</span>
                      <span class="mt-1 text-xs font-semibold leading-tight">{vol.trailing ? '+ Wishlist' : '+ Add missing'}</span>
                    </div>
                  {/if}
                  <span class="font-serif-editorial mt-1.5 text-xs font-semibold leading-snug line-clamp-2" style="color: var(--ink-body);">{vol.title}</span>
                  <span class="font-mono-meta text-xs tabular-nums line-clamp-1" style="color: {numColor};">{item.series.name} #{item.position}</span>
                  <span class="mt-0.5 text-xs" style="color: var(--ink-muted);">{vol.trailing ? 'Not in library' : 'Missing'}</span>
                </button>
              </div>
            {:else}
              <div class="w-[6.5rem] shrink-0 snap-start sm:w-32" role="listitem">
                <button
                  type="button"
                  onclick={(e) => onSelectMissing(missingVolumeContext(item.series, item.position), e.currentTarget)}
                  aria-label={`Missing #${item.position} of ${item.series.name}`}
                  class="flex w-full flex-col rounded-md text-left"
                >
                  <div
                    class="flex aspect-[2/3] w-full flex-col items-center justify-center rounded-[6px] border-2 border-dashed px-1 text-center"
                    style="border-color: color-mix(in oklch, var(--brass) 55%, transparent); background-color: var(--brass-soft); color: var(--brass-ink);"
                  >
                    <span class="font-mono-meta text-lg font-semibold">#{item.position}</span>
                    <span class="mt-1 text-xs font-semibold leading-tight">+ Add missing</span>
                  </div>
                  <span class="font-mono-meta mt-1.5 text-xs line-clamp-2" style="color: var(--ink-muted);">{item.series.name}</span>
                </button>
              </div>
            {/if}
          {/each}
        </CoverRail>
        {/if}
      </section>
    {/if}

    {#if tbr.error || tbr.loading || tbrItems.length > 0}
      <section class="border-t pt-4 md:pt-5" style="border-color: var(--border);" aria-labelledby="desk-tbr">
        <div class="mb-3 flex items-center justify-between gap-3">
          <h2 id="desk-tbr" class="section-heading">From Your TBR</h2>
          <button type="button" class="btn-secondary touch-target min-h-11" onclick={onOpenTbr}>See all TBR →</button>
        </div>
        {#if tbr.error}
          {@render railError('tbr', tbr.error)}
        {:else if tbr.loading && !tbr.data}
          {@render railSkeleton()}
        {:else}
          <CoverRail label="From your TBR">
            {#each tbrItems as work (work.id)}
              {@render tile(work, '', seriesPosition(work), true)}
            {/each}
          </CoverRail>
        {/if}
      </section>
    {/if}

    <DiscoverRail {refreshTick} onWishlisted={() => retry('tbr')} />
  {/if}
</div>
