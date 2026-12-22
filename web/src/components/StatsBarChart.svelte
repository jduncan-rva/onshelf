<script lang="ts">
  // Vertical bar chart: bar height is value / common max of the plot area (no floor).
  // Each column is a full-height focusable target; hover, focus and tap all fill the readout.
  interface Bar {
    key: string;
    label: string;
    value: number;
    pct: number;
  }
  interface Props {
    bars: Bar[];
    max: number;
    unit: string; // plural noun for the exact readout, e.g. "books"
    color: string; // CSS color, normally a semantic token
    ariaLabel: string;
    minColWidth?: string;
    format?: (n: number) => string;
  }
  let { bars, max, unit, color, ariaLabel, minColWidth = '2.25rem', format = (n) => n.toLocaleString() }: Props = $props();

  import { scrollFadeState } from '../lib/series.mjs';

  let active = $state<string | null>(null);
  let activeBar = $derived(bars.find((b) => b.key === active) ?? null);

  function chartFades(node: HTMLElement) {
    const update = () => {
      const state = scrollFadeState(node);
      node.parentElement?.classList.toggle('fade-left', state.left);
      node.parentElement?.classList.toggle('fade-right', state.right);
    };
    const observer = new ResizeObserver(update);
    observer.observe(node);
    node.addEventListener('scroll', update, { passive: true });
    update();
    return () => {
      observer.disconnect();
      node.removeEventListener('scroll', update);
    };
  }
</script>

<figure class="m-0" aria-label={ariaLabel}>
  <div class="stats-chart-wrap relative">
  <div class="stats-chart-scroll overflow-x-auto py-1 pr-1" style="--chart-col-width: {minColWidth};" {@attach chartFades}>
    <!-- min-width accounts for w-10 axis (2.5rem), gap-2 (0.5rem), all columns, and gap-1 (0.25rem) between columns. -->
    <div class="flex gap-2" style="min-width: calc(2.5rem + 0.5rem + {bars.length} * max(var(--chart-col-width), var(--chart-touch-min, 0px)) + {Math.max(0, bars.length - 1)} * 0.25rem);">
      <div class="font-mono-meta flex h-40 w-10 shrink-0 flex-col justify-between text-right text-xs tabular-nums" style="color: var(--ink-faint);" aria-hidden="true">
        <span>{format(max)}</span>
        <span>0</span>
      </div>
      <div class="relative min-w-0 flex-1">
        <ul class="m-0 grid min-w-0 list-none gap-1 p-0" style="grid-template-columns: repeat({bars.length}, minmax(0, 1fr));">
          {#each bars as bar (bar.key)}
            <li class="min-w-0">
              <button
                type="button"
                aria-label="{bar.label}: {format(bar.value)} {unit}"
                class="stats-col flex h-full min-h-11 w-full flex-col items-stretch justify-start rounded-md border-0 bg-transparent p-0 text-left"
                onmouseenter={() => { active = bar.key; }}
                onmouseleave={() => { active = null; }}
                onfocus={() => { active = bar.key; }}
                onblur={() => { active = null; }}
                onclick={() => { active = bar.key; }}
              >
                <span class="relative block h-40 w-full">
                  <span
                    class="stats-bar absolute inset-x-0 bottom-0 mx-auto block w-full max-w-10 rounded-t-sm transition-[height] duration-150"
                    style="height: {bar.pct}%; background-color: {color};"
                  ></span>
                </span>
                <span class="font-mono-meta mt-1.5 block w-full text-center text-xs" style="color: var(--ink-faint);" aria-hidden="true">{bar.label}</span>
                <span class="font-mono-meta block w-full text-center text-xs tabular-nums" style="color: var(--ink-muted);" aria-hidden="true">{format(bar.value)}</span>
              </button>
            </li>
          {/each}
        </ul>
        <div
          class="pointer-events-none absolute inset-x-0 top-40 h-px"
          style="background-color: var(--border-strong, var(--border));"
          aria-hidden="true"
        ></div>
      </div>
    </div>
  </div>
  </div>
  <figcaption class="font-mono-meta mt-2 min-h-5 text-xs" style="color: var(--ink-muted);" aria-hidden="true">
    {#if activeBar}{activeBar.label}: {format(activeBar.value)} {unit}{:else}Tap or focus a column for its exact value.{/if}
  </figcaption>
</figure>

<style>
  @media (pointer: coarse) {
    .stats-chart-scroll { --chart-touch-min: 2.75rem; }
  }
  .stats-chart-wrap::before,
  .stats-chart-wrap::after {
    content: '';
    position: absolute;
    top: 0;
    bottom: 0;
    width: 1.5rem;
    pointer-events: none;
    z-index: 1;
    opacity: 0;
    transition: opacity 140ms ease;
  }
  .stats-chart-wrap::before { left: 0; background: linear-gradient(to right, var(--bg), transparent); }
  .stats-chart-wrap::after { right: 0; background: linear-gradient(to left, var(--bg), transparent); }
  .stats-chart-wrap:global(.fade-left)::before,
  .stats-chart-wrap:global(.fade-right)::after { opacity: 1; }
  @media (hover: hover) {
    .stats-col:hover {
      background-color: var(--panel);
    }
  }
  .stats-col:focus-visible {
    background-color: var(--panel);
  }
  @media (prefers-reduced-motion: reduce) {
    .stats-bar {
      transition: none;
    }
  }
</style>
