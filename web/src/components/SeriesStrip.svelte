<script lang="ts">
  import { tick } from 'svelte';
  import AudiobookIndicator from './AudiobookIndicator.svelte';
  import BookCover from './BookCover.svelte';
  import { api } from '../lib/api';
  import { isSafeCoverUrl } from '../lib/cover.mjs';
  import { statusLabel } from '../lib/format.mjs';
  import {
    buildSeriesStrip,
    missingVolumeContext,
    scrollFadeState,
    SERIES_POLL_INTERVAL_MS,
    seriesRefreshPollStep
  } from '../lib/series.mjs';
  import type { MissingVolumeSelection, SeriesDetail } from '../lib/types';

  interface Props {
    series: SeriesDetail;
    fallbackAuthor?: string;
    onSelectWork: (id: string) => void;
    onSelectMissing: (selection: MissingVolumeSelection, trigger?: HTMLElement | null) => void;
    onRefreshed?: () => Promise<unknown> | void;
  }
  let { series, fallbackAuthor = '', onSelectWork, onSelectMissing, onRefreshed }: Props = $props();

  const seriesId = $derived(series.id);
  let enriching = $state(false);
  let enrichMessage = $state('');
  let pollTimer: ReturnType<typeof setTimeout> | null = null;
  let pollGen = 0;

  function clearPoll() {
    pollGen += 1;
    if (pollTimer !== null) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
  }

  $effect(() => {
    void seriesId;
    enriching = false;
    enrichMessage = '';
    clearPoll();
    return () => clearPoll();
  });

  function schedulePoll(startedAt: number, gen: number) {
    if (gen !== pollGen) return;
    pollTimer = setTimeout(async () => {
      pollTimer = null;
      if (gen !== pollGen) return;
      let status: SeriesDetail['bibliography_status'] | undefined;
      try {
        await onRefreshed?.();
        await tick();
        status = series.bibliography_status;
      } catch {
        status = 'pending';
      }
      if (gen !== pollGen) return;
      const step = seriesRefreshPollStep(status, Date.now() - startedAt);
      if (step.action === 'continue') {
        enrichMessage = step.message;
        schedulePoll(startedAt, gen);
      } else {
        enriching = false;
        enrichMessage = step.message;
      }
    }, SERIES_POLL_INTERVAL_MS);
  }

  async function refreshSeries() {
    if (enriching) return;
    clearPoll();
    const gen = pollGen;
    enriching = true;
    enrichMessage = '';
    try {
      const res = await api<{ status: string }>(`/api/v1/series/${encodeURIComponent(series.id)}/enrich`, { method: 'POST' });
      if (gen !== pollGen) return;
      if (res?.status === 'disabled') {
        enriching = false;
        enrichMessage = 'Series lookup is off.';
        return;
      }
      if (res?.status !== 'pending') {
        enriching = false;
        return;
      }
      enrichMessage = 'Refreshing series volumes…';
      schedulePoll(Date.now(), gen);
    } catch (err) {
      if (gen !== pollGen) return;
      enriching = false;
      enrichMessage = err instanceof Error ? err.message : 'Could not refresh series';
    }
  }

  function fades(node: HTMLElement) {
    const update = () => {
      const state = scrollFadeState(node);
      node.parentElement?.classList.toggle('fade-left', state.left);
      node.parentElement?.classList.toggle('fade-right', state.right);
    };
    const observer = new ResizeObserver(update);
    observer.observe(node);
    if (node.firstElementChild) observer.observe(node.firstElementChild);
    node.addEventListener('scroll', update, { passive: true });
    update();
    return () => {
      observer.disconnect();
      node.removeEventListener('scroll', update);
    };
  }
</script>

<section class="border-t pt-4 md:pt-5" style="border-color: var(--border);">
  <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
    <div class="min-w-0">
      <h2 class="section-heading">{series.name}</h2>
      <p class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink-muted);">
        {series.owned_books} owned · {series.read_books} read{#if series.missing_positions.length > 0}{' · '}<span style="color: var(--brass-ink);">Missing #{series.missing_positions.join(', #')}</span>{/if}
      </p>
    </div>
    {#if onRefreshed}
      <button
        type="button"
        onclick={refreshSeries}
        disabled={enriching}
        aria-label={`Refresh ${series.name}`}
        class="btn-quiet min-h-11 shrink-0 px-2 text-xs font-medium disabled:opacity-60"
      >
        {enriching ? 'Refreshing…' : 'Refresh'}
      </button>
    {/if}
  </div>
  {#if enrichMessage}
    <p class="mb-3 text-xs" role="status" style="color: var(--ink-muted);">{enrichMessage}</p>
  {/if}

  <div class="strip-wrapper relative overflow-hidden">
    <div class="series-strip-scroll overflow-x-auto pb-1 snap-x snap-proximity" {@attach fades}>
      <div class="flex w-max gap-3 sm:gap-4">
        {#each buildSeriesStrip(series) as slot}
          {#if slot.kind === 'gap' && slot.volume}
            {@const vol = slot.volume}
            {@const hasCover = isSafeCoverUrl(vol.cover_url)}
            {@const borderColor = vol.trailing ? 'var(--border-strong)' : 'color-mix(in oklch, var(--brass) 55%, transparent)'}
            {@const bgColor = vol.trailing ? 'var(--panel)' : 'var(--brass-soft)'}
            {@const numColor = vol.trailing ? 'var(--ink-muted)' : 'var(--brass-ink)'}
            <button
              type="button"
              onclick={(e) => onSelectMissing(missingVolumeContext(series, slot.pos, vol), e.currentTarget)}
              aria-label={vol.trailing ? `${vol.title}, #${slot.pos} of ${series.name} (not in library)` : `Missing #${slot.pos}: ${vol.title} of ${series.name}`}
              class="snap-start flex w-[6.5rem] shrink-0 flex-col rounded-[6px] text-left sm:w-32"
            >
              {#if hasCover}
                <div
                  class="w-full overflow-hidden rounded-[7px] border border-dashed p-[2px]"
                  style="border-color: {borderColor}; background-color: {bgColor};"
                >
                  <BookCover
                    title={vol.title}
                    author={vol.authors[0] ?? fallbackAuthor}
                    coverUrl={vol.cover_url}
                  />
                </div>
              {:else}
                <div
                  class="flex aspect-[2/3] w-full flex-col items-center justify-center rounded-[6px] border-2 border-dashed px-1 text-center"
                  style="border-color: {borderColor}; background-color: {bgColor}; color: {numColor};"
                >
                  <span class="font-mono-meta text-lg font-semibold">#{slot.pos}</span>
                  <span class="mt-1 text-xs font-semibold leading-tight">{vol.trailing ? '+ Wishlist' : '+ Add missing'}</span>
                </div>
              {/if}
              <span class="font-mono-meta mt-1.5 text-xs tabular-nums" style="color: {numColor};">#{slot.pos}</span>
              <span class="font-serif-editorial mt-0.5 text-xs font-semibold leading-snug line-clamp-2" style="color: var(--ink-body);">
                {vol.title}
              </span>
              <span class="mt-0.5 text-xs" style="color: var(--ink-muted);">{vol.trailing ? 'Not in library' : 'Missing'}</span>
            </button>
          {:else if slot.kind === 'gap'}
            <button
              type="button"
              onclick={(e) => onSelectMissing(missingVolumeContext(series, slot.pos), e.currentTarget)}
              aria-label={`Missing #${slot.pos} of ${series.name}`}
              class="snap-start flex w-[6.5rem] shrink-0 flex-col rounded-md text-left sm:w-32"
            >
              <div
                class="flex aspect-[2/3] w-full flex-col items-center justify-center rounded-[6px] border-2 border-dashed px-1 text-center"
                style="border-color: color-mix(in oklch, var(--brass) 55%, transparent); background-color: var(--brass-soft); color: var(--brass-ink);"
              >
                <span class="font-mono-meta text-lg font-semibold">#{slot.pos}</span>
                <span class="mt-1 text-xs font-semibold leading-tight">+ Add missing</span>
              </div>
            </button>
          {:else}
            {@const meta = [slot.entry.work.owned ? 'Owned' : '', statusLabel(slot.entry.work.user_status)].filter(Boolean).join(' · ')}
            <div class="snap-start relative w-[6.5rem] shrink-0 sm:w-32">
              <button
                type="button"
                onclick={() => onSelectWork(slot.entry.work.id)}
                class="flex w-full flex-col rounded-[6px] text-left"
              >
                <BookCover
                  title={slot.entry.work.title}
                  author={slot.entry.work.authors[0]?.name ?? fallbackAuthor}
                  coverUrl={slot.entry.work.cover_url}
                />
                <span class="font-mono-meta mt-1.5 text-xs tabular-nums" style="color: var(--ink-muted);">#{slot.label}</span>
                <span class="font-serif-editorial mt-0.5 text-xs font-semibold leading-snug line-clamp-2" style="color: var(--ink);">
                  {slot.entry.work.title}
                </span>
                {#if meta}
                  <span class="mt-0.5 text-xs" style="color: var(--ink-muted);">{meta}</span>
                {/if}
              </button>
              <AudiobookIndicator ownedFormats={slot.entry.work.owned_formats} />
            </div>
          {/if}
        {/each}
      </div>
    </div>
  </div>
</section>

<style>
  .series-strip-scroll {
    scrollbar-width: none;
  }
  .series-strip-scroll::-webkit-scrollbar {
    display: none;
  }
  .strip-wrapper::before, .strip-wrapper::after {
    content: '';
    position: absolute;
    top: 0;
    bottom: 0;
    width: 24px;
    pointer-events: none;
    z-index: 1;
    opacity: 0;
  }
  .strip-wrapper::before { left: 0; background: linear-gradient(to right, var(--bg), transparent); }
  .strip-wrapper::after { right: 0; background: linear-gradient(to left, var(--bg), transparent); }
  .strip-wrapper:global(.fade-left)::before, .strip-wrapper:global(.fade-right)::after { opacity: 1; }
</style>
