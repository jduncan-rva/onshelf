<script lang="ts">
  import type { SeriesVolume } from '../lib/types';

  interface Props {
    seriesName: string;
    position: number;
    volume?: SeriesVolume;
    showSeriesName?: boolean;
    class?: string;
    onclick: (e: MouseEvent & { currentTarget: HTMLButtonElement }) => void;
  }
  let {
    seriesName,
    position,
    volume,
    showSeriesName = false,
    class: className = 'w-full',
    onclick
  }: Props = $props();

  let trailing = $derived(Boolean(volume?.trailing));
  let borderColor = $derived(trailing ? 'var(--border-strong)' : 'color-mix(in oklch, var(--brass) 55%, transparent)');
  let bgColor = $derived(trailing ? 'var(--panel)' : 'var(--brass-soft)');
  let numColor = $derived(trailing ? 'var(--ink-muted)' : 'var(--brass-ink)');
  let ariaLabel = $derived(
    volume
      ? (trailing
          ? `${volume.title}, #${position} of ${seriesName} (not in library)`
          : `Missing #${position}: ${volume.title} of ${seriesName}`)
      : `Missing #${position} of ${seriesName}`
  );
</script>

<button
  type="button"
  {onclick}
  aria-label={ariaLabel}
  class="flex flex-col rounded-[6px] text-left {className}"
>
  <div
    class="flex aspect-[2/3] w-full flex-col items-center justify-center rounded-[6px] border-2 border-dashed px-1 text-center"
    style="border-color: {borderColor}; background-color: {bgColor}; color: {numColor};"
  >
    <span class="font-mono-meta text-lg font-semibold tabular-nums">#{position}</span>
    <span class="mt-1 text-xs font-semibold leading-tight">{trailing ? '+ Wishlist' : '+ Add missing'}</span>
  </div>
  {#if volume}
    {#if showSeriesName}
      <span class="font-serif-editorial mt-1.5 text-xs font-semibold leading-snug line-clamp-2" style="color: var(--ink-body);">
        {volume.title}
      </span>
      <span class="font-mono-meta text-xs tabular-nums line-clamp-1" style="color: {numColor};">
        {seriesName} #{position}
      </span>
    {:else}
      <span class="font-mono-meta mt-1.5 text-xs tabular-nums" style="color: {numColor};">#{position}</span>
      <span class="font-serif-editorial mt-0.5 text-xs font-semibold leading-snug line-clamp-2" style="color: var(--ink-body);">
        {volume.title}
      </span>
    {/if}
    <span class="mt-0.5 text-xs" style="color: var(--ink-muted);">{trailing ? 'Not in library' : 'Missing'}</span>
  {:else if showSeriesName}
    <span class="font-mono-meta mt-1.5 text-xs line-clamp-2" style="color: var(--ink-muted);">{seriesName}</span>
  {/if}
</button>
