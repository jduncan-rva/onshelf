<script lang="ts">
  import AudiobookIndicator from './AudiobookIndicator.svelte';
  import BookCover from './BookCover.svelte';
  import { statusLabel } from '../lib/format.mjs';
  import { buildSeriesStrip, missingVolumeContext, scrollFadeState } from '../lib/series.mjs';
  import type { MissingVolumeSelection, SeriesDetail } from '../lib/types';

  interface Props {
    series: SeriesDetail;
    fallbackAuthor?: string;
    onSelectWork: (id: string) => void;
    onSelectMissing: (selection: MissingVolumeSelection, trigger?: HTMLElement | null) => void;
  }
  let { series, fallbackAuthor = '', onSelectWork, onSelectMissing }: Props = $props();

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
  <div class="mb-3 flex flex-wrap items-baseline justify-between gap-2">
    <div>
      <h2 class="section-heading">{series.name}</h2>
      <p class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink-muted);">
        {series.owned_books} owned · {series.read_books} read{#if series.missing_positions.length > 0}{' · '}<span style="color: var(--brass-ink);">Missing #{series.missing_positions.join(', #')}</span>{/if}
      </p>
    </div>
  </div>

  <div class="strip-wrapper relative overflow-hidden">
    <div class="series-strip-scroll overflow-x-auto pb-1 snap-x snap-proximity" {@attach fades}>
      <div class="flex w-max gap-3 sm:gap-4">
        {#each buildSeriesStrip(series) as slot}
          {#if slot.kind === 'gap'}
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
