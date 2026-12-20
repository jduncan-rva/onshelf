<script lang="ts">
  import { formatRating } from '../lib/format.mjs';
  import { stepQuarterRating, starFillPercent, ratingFromStarRatio } from '../lib/book_workflows.mjs';
  let { value = $bindable<number | null>(null) } = $props();
  let hover = $state<number | null>(null);
  const id = `rating-${Math.random().toString(36).slice(2)}`;
  function key(e: KeyboardEvent) {
    if (['ArrowRight', 'ArrowUp'].includes(e.key)) value = stepQuarterRating(value, 0.25);
    else if (['ArrowLeft', 'ArrowDown'].includes(e.key)) value = stepQuarterRating(value, -0.25);
    else if (e.key === 'End') value = 5;
    else if (['Home', 'Delete', 'Backspace'].includes(e.key)) value = null;
    else return;
    e.preventDefault();
  }
  function pointer(e: PointerEvent, star: number) {
    const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
    return ratingFromStarRatio(star, (e.clientX - rect.left) / rect.width);
  }
</script>
<div class="flex flex-wrap items-center gap-2">
  <div role="slider" tabindex="0" aria-label="Rating" aria-valuemin="0" aria-valuemax="5" aria-valuenow={value ?? 0} aria-valuetext={value ? formatRating(value) : 'Unrated'} onkeydown={key} class="flex" onpointerleave={() => hover = null}>
    {#each [1, 2, 3, 4, 5] as star}
      <div class="cursor-pointer py-2" onpointermove={(e) => hover = pointer(e, star)} onpointerdown={(e) => { const next = pointer(e, star); value = value === next ? null : next; }}>
        <svg aria-hidden="true" width="32" height="32" viewBox="0 0 24 24">
          <defs><clipPath id="{id}-{star}"><rect width={24 * starFillPercent(hover ?? value, star) / 100} height="24" /></clipPath></defs>
          <path d="M12 2.5l2.9 5.9 6.5.9-4.7 4.6 1.1 6.5-5.8-3.1-5.8 3.1 1.1-6.5-4.7-4.6 6.5-.9z" fill="none" stroke="var(--brass)" stroke-width="1.5" />
          <path d="M12 2.5l2.9 5.9 6.5.9-4.7 4.6 1.1 6.5-5.8-3.1-5.8 3.1 1.1-6.5-4.7-4.6 6.5-.9z" fill="var(--brass)" clip-path="url(#{id}-{star})" />
        </svg>
      </div>
    {/each}
  </div>
  <span class="font-mono-meta tabular-nums">{value ? formatRating(value) : 'Unrated'}</span>
  <button type="button" class="btn-secondary touch-target px-3" aria-label="Decrease rating" onclick={() => value = stepQuarterRating(value, -0.25)}>−</button>
  <button type="button" class="btn-secondary touch-target px-3" aria-label="Increase rating" onclick={() => value = stepQuarterRating(value, 0.25)}>+</button>
  <button type="button" class="touch-target px-2" onclick={() => value = null}>Clear</button>
</div>
