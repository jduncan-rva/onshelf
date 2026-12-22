<script lang="ts">
  import { dnfReasonRows, impressionRatingRows } from '../lib/stats.mjs';
  import type { StatsResponse } from '../lib/types';

  type ShelfRoute = ReturnType<typeof import('../lib/stats.mjs').shelfAxesRoute>;
  let { stats, onOpenShelf }: { stats: StatsResponse; onOpenShelf: (route: ShelfRoute) => void } = $props();
  let scope = $state<'year' | 'all_time'>('year');
  let lists = $derived([
    { title: 'Mood profile', rows: impressionRatingRows(stats.mood_breakdown[scope]) },
    { title: 'Craft standouts · Worked', rows: impressionRatingRows(stats.worked_breakdown[scope]) },
    { title: 'Craft friction · Dragged', rows: impressionRatingRows(stats.dragged_breakdown[scope]) },
    { title: 'Pace distribution', rows: impressionRatingRows(stats.pace_breakdown[scope]) }
  ]);
  let hasAnyListData = $derived(lists.some((list) => list.rows.length > 0));
  let reasons = $derived(dnfReasonRows(stats.dnf_reason_breakdown[scope], stats.dnf_reason_breakdown.current_works));

  function openShelf(event: MouseEvent, route: ShelfRoute) {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    onOpenShelf(route);
  }
</script>

<section class="border-t pt-5" style="border-color: var(--border);" aria-labelledby="impressions-heading">
  <div class="mb-4 flex flex-wrap items-start justify-between gap-3">
    <div class="max-w-prose">
      <h2 id="impressions-heading" class="section-heading">Impression breakdowns</h2>
      <p class="section-subtitle">Finished runs use your current impressions; average ratings are based on rated works, not runs.</p>
    </div>
    <div role="group" aria-label="Impression breakdowns time range" class="segmented">
      {#each [['year', stats.year], ['all_time', 'All time']] as [key, label]}
        <button type="button" class="segment-btn" aria-pressed={scope === key} onclick={() => { scope = key as 'year' | 'all_time'; }}>{label}</button>
      {/each}
    </div>
  </div>
  {#if !hasAnyListData}
    <p class="border-t py-4 text-sm" style="border-color: var(--border); color: var(--ink-muted);">
      No mood, craft, or pace impressions on finished runs {scope === 'year' ? `in ${stats.year}` : 'yet'}.
    </p>
  {:else}
    <div class="grid grid-cols-1 gap-x-8 md:grid-cols-2">
      {#each lists as list (list.title)}
        <section class="border-t py-4" style="border-color: var(--border);">
          <h3 class="subsection-heading mb-2.5">{list.title}</h3>
          {#if list.rows.length === 0}
            <p class="text-sm" style="color: var(--ink-muted);">No impressions on finished runs {scope === 'year' ? `in ${stats.year}` : 'yet'}.</p>
          {:else}
            <ul>
              {#each list.rows as row (row.label)}
                <li class="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 border-t py-2 text-sm" style="border-color: var(--border);">
                  <span class="capitalize" style="color: var(--ink-body);">{row.label}</span>
                  <span class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">{row.count} {row.count === 1 ? 'finished run' : 'finished runs'} · {row.average === 'No ratings' ? row.average : `${row.average} avg rating`}</span>
                </li>
              {/each}
            </ul>
          {/if}
        </section>
      {/each}
    </div>
  {/if}
  <section class="border-t pt-4" style="border-color: var(--border);">
    <h3 class="subsection-heading">DNF reasons</h3>
    <p class="section-subtitle mb-3">Historical counts use logged DNF runs attributed to your current reasons (all time includes undated runs). Current works marked DNF are a separate snapshot and are not added to those totals.</p>
    {#if reasons.length === 0}
      <p class="text-sm" style="color: var(--ink-muted);">No DNF reasons {scope === 'year' ? `in ${stats.year} or on current works` : 'yet'}.</p>
    {:else}
      <ul>
        {#each reasons as row (row.label)}
          <li class="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 border-t py-2 text-sm" style="border-color: var(--border);">
            <span class="capitalize" style="color: var(--ink-body);">{row.label}</span>
            <span class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">
              {row.runs} logged {row.runs === 1 ? 'run' : 'runs'} {scope === 'year' ? `in ${stats.year}` : 'all time'} ·
              <a href={row.href} onclick={(event) => openShelf(event, row.route)} class="underline underline-offset-2" style="color: var(--pine);">{row.works} currently DNF {row.works === 1 ? 'work' : 'works'}</a>
            </span>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
</section>
