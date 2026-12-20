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

  let active = $state<string | null>(null);
  let activeBar = $derived(bars.find((b) => b.key === active) ?? null);
</script>

<figure class="m-0" aria-label={ariaLabel}>
  <div class="stats-chart-scroll overflow-x-auto">
    <div class="flex gap-2" style="min-width: calc({bars.length} * {minColWidth});">
      <div class="font-mono-meta flex h-40 w-10 shrink-0 flex-col justify-between text-right text-[10px] tabular-nums" style="color: var(--ink-faint);" aria-hidden="true">
        <span>{format(max)}</span>
        <span>0</span>
      </div>
      <ul class="m-0 grid min-w-0 flex-1 list-none gap-1 p-0" style="grid-template-columns: repeat({bars.length}, minmax(0, 1fr));">
        {#each bars as bar (bar.key)}
          <li
            tabindex="0"
            aria-label="{bar.label}: {format(bar.value)} {unit}"
            class="stats-col group relative flex min-h-11 flex-col rounded-md"
            onmouseenter={() => { active = bar.key; }}
            onmouseleave={() => { active = null; }}
            onfocus={() => { active = bar.key; }}
            onblur={() => { active = null; }}
            onclick={() => { active = bar.key; }}
          >
            <div class="relative h-40 border-b" style="border-color: var(--border-strong, var(--border));">
              <div
                class="stats-bar absolute inset-x-0 bottom-0 mx-auto w-full max-w-10 rounded-t-sm transition-[height] duration-150"
                style="height: {bar.pct}%; background-color: {color};"
              ></div>
            </div>
            <span class="font-mono-meta mt-1.5 text-center text-[10px]" style="color: var(--ink-faint);" aria-hidden="true">{bar.label}</span>
            <span class="font-mono-meta text-center text-[10px] tabular-nums" style="color: var(--ink-muted);" aria-hidden="true">{format(bar.value)}</span>
          </li>
        {/each}
      </ul>
    </div>
  </div>
  <figcaption class="font-mono-meta mt-2 min-h-5 text-xs" style="color: var(--ink-muted);" aria-hidden="true">
    {#if activeBar}{activeBar.label}: {format(activeBar.value)} {unit}{:else}Hover, focus or tap a column for its exact value.{/if}
  </figcaption>
</figure>

<style>
  .stats-col:hover,
  .stats-col:focus-visible {
    background-color: var(--panel);
  }
  @media (prefers-reduced-motion: reduce) {
    .stats-bar {
      transition: none;
    }
  }
</style>
