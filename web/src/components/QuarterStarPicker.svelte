<script lang="ts">
  import { formatRating } from '../lib/format.mjs';
  import { pickStarRating, ratingForKey, ratingFromStarRatio, starFillPercent, stepQuarterRating } from '../lib/book_workflows.mjs';

  interface Props {
    value: number | null;
    onchange: (value: number | null) => void;
    labelledby?: string;
  }
  let { value, onchange, labelledby }: Props = $props();
  let hover = $state<number | null>(null);
  const id = `rating-${Math.random().toString(36).slice(2)}`;

  function change(next: number | null) {
    if (next !== value) onchange(next);
  }
  function key(e: KeyboardEvent) {
    const next = ratingForKey(value, e.key);
    if (next === undefined) return;
    e.preventDefault();
    change(next);
  }
  function pointer(e: PointerEvent, star: number) {
    const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
    return ratingFromStarRatio(star, (e.clientX - rect.left) / rect.width);
  }
</script>

<div class="flex flex-wrap items-center gap-x-1">
  <div
    role="slider"
    tabindex="0"
    aria-labelledby={labelledby}
    aria-label={labelledby ? undefined : 'Rating'}
    aria-valuemin="0"
    aria-valuemax="5"
    aria-valuenow={value ?? 0}
    aria-valuetext={value ? `${formatRating(value)} of 5 stars` : 'Unrated'}
    onkeydown={key}
    class="flex touch-none rounded-md"
    onpointerleave={() => (hover = null)}
  >
    {#each [1, 2, 3, 4, 5] as star}
      <div
        class="flex min-h-11 cursor-pointer items-center"
        onpointermove={(e) => (hover = pointer(e, star))}
        onpointerdown={(e) => { hover = null; change(pickStarRating(value, pointer(e, star))); }}
      >
        <svg aria-hidden="true" width="32" height="32" viewBox="0 0 24 24">
          <defs><clipPath id="{id}-{star}"><rect width={24 * starFillPercent(hover ?? value, star) / 100} height="24" /></clipPath></defs>
          <path d="M12 2.5l2.9 5.9 6.5.9-4.7 4.6 1.1 6.5-5.8-3.1-5.8 3.1 1.1-6.5-4.7-4.6 6.5-.9z" fill="none" stroke="var(--brass)" stroke-width="1.5" stroke-linejoin="round" />
          <path d="M12 2.5l2.9 5.9 6.5.9-4.7 4.6 1.1 6.5-5.8-3.1-5.8 3.1 1.1-6.5-4.7-4.6 6.5-.9z" fill="var(--brass)" clip-path="url(#{id}-{star})" />
        </svg>
      </div>
    {/each}
  </div>
  <span class="font-mono-meta ml-1 min-w-[3.5rem] text-sm tabular-nums" style="color: var(--ink-muted);" aria-hidden="true">{value ? formatRating(value) : 'Unrated'}</span>
  <!-- Quiet quarter-step controls keep exact precision on touch without bordered boxes. -->
  <button type="button" class="touch-target min-h-11 min-w-11 rounded-md text-base" style="color: var(--ink-muted);" aria-label="Decrease rating by a quarter star" onclick={() => change(stepQuarterRating(value, -0.25))}>−</button>
  <button type="button" class="touch-target min-h-11 min-w-11 rounded-md text-base" style="color: var(--ink-muted);" aria-label="Increase rating by a quarter star" onclick={() => change(stepQuarterRating(value, 0.25))}>+</button>
  <button type="button" class="touch-target min-h-11 rounded-md px-2 text-xs font-medium hover:underline" style="color: var(--ink-muted);" aria-disabled={!value} onclick={() => change(null)}>Clear rating</button>
</div>
