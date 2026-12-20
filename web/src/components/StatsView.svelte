<script lang="ts">
  import { api } from '../lib/api';
  import { formatBookCount, formatHours, monthShortLabel } from '../lib/format.mjs';
  import type { StatsResponse } from '../lib/types';
  import GoalsPanel from './GoalsPanel.svelte';

  interface Props {
    refreshTick: number;
    onSelectWork: (id: string) => void;
  }
  let { refreshTick, onSelectWork }: Props = $props();

  let year = $state(String(new Date().getFullYear()));
  let stats = $state<StatsResponse | null>(null);
  let metric = $state<'books' | 'pages'>('books');

  async function load() {
    stats = await api<StatsResponse>(`/api/v1/stats?year=${encodeURIComponent(year)}`);
  }

  $effect(() => {
    void refreshTick;
    void year;
    void load();
  });

  let maxMonth = $derived(
    stats
      ? Math.max(1, ...stats.books_by_month.map((m) => (metric === 'books' ? m.books : m.pages)))
      : 1
  );
  let monthBars = $derived(
    stats
      ? stats.books_by_month.map((m) => {
          const val = metric === 'books' ? m.books : m.pages;
          return {
            month: m.month,
            label: monthShortLabel(m.month),
            val,
            pct: Math.max(val > 0 ? 8 : 2, Math.round((val / maxMonth) * 100))
          };
        })
      : []
  );
  let maxRating = $derived(
    stats ? Math.max(1, ...stats.rating_distribution.map((r) => r.count)) : 1
  );
  let ratingBars = $derived(
    stats
      ? stats.rating_distribution.map((r) => ({
          label: r.label,
          count: r.count,
          pct: Math.max(r.count > 0 ? 10 : 3, Math.round((r.count / maxRating) * 100))
        }))
      : []
  );
</script>

<div class="space-y-6">
  <header class="flex flex-wrap items-end justify-between gap-4">
    <div>
      <h1 class="font-serif-editorial text-3xl font-semibold tracking-tight" style="color: var(--ink);">Reading Stats</h1>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">Time-series history and shelf overview — zero streaks or gamification.</p>
    </div>
    <div class="flex items-center gap-2">
      <select id="stats-year" name="year" aria-label="Stats year" bind:value={year} class="input-field font-mono-meta pl-3 pr-7 py-1.5 text-sm">
        {#each ['2026', '2025', '2024', '2023', '2022'] as yr}
          <option value={yr}>{yr}</option>
        {/each}
      </select>
    </div>
  </header>

  {#if stats}
    <GoalsPanel {stats} {year} onChanged={load} />

    <!-- Summary cards -->
    <div class="grid grid-cols-2 gap-4 lg:grid-cols-5">
      {#each [
        { label: 'Owned works', value: stats.summary.owned_works, sub: `${stats.summary.owned_copies} total copies` },
        { label: 'Owned & Unread', value: stats.summary.owned_unread, sub: 'physical TBR' },
        { label: `Read in ${stats.year}`, value: stats.summary.read_this_year, sub: `${stats.summary.pages_this_year.toLocaleString()} pages` },
        { label: 'Total read runs', value: stats.summary.read_runs_total, sub: `${stats.summary.read_works} unique works` },
        { label: 'Average rating', value: stats.summary.average_rating ? `★ ${stats.summary.average_rating.toFixed(2)}` : '—', sub: 'quarter-star scale' }
      ] as card}
        <div class="rounded-2xl border p-4" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
          <div class="text-xs font-medium" style="color: var(--ink-muted);">{card.label}</div>
          <div class="font-mono-meta mt-1.5 text-2xl font-semibold" style="color: var(--ink);">{card.value}</div>
          <div class="mt-0.5 text-[11px]" style="color: var(--ink-faint);">{card.sub}</div>
        </div>
      {/each}
    </div>

    <!-- Completed audiobook durations (media length, not measured playback) -->
    <section class="rounded-2xl border p-5" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
      <div class="flex flex-wrap items-end justify-between gap-x-8 gap-y-4">
        <div class="max-w-prose">
          <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Completed audiobooks</h2>
          <p class="mt-1 text-xs" style="color: var(--ink-muted);">
            Total length of audiobooks you finished. This is not measured listening time: unfinished or abandoned listens are not counted, and runs without a known length add nothing.
          </p>
        </div>
        <dl class="flex gap-8">
          <div>
            <dt class="text-xs" style="color: var(--ink-muted);">Finished in {stats.year}</dt>
            <dd class="font-mono-meta mt-1 text-2xl font-semibold tabular-nums" style="color: var(--ink);">{formatHours(stats.summary.listening_seconds_this_year)}</dd>
          </div>
          <div>
            <dt class="text-xs" style="color: var(--ink-muted);">All time</dt>
            <dd class="font-mono-meta mt-1 text-2xl font-semibold tabular-nums" style="color: var(--ink);">{formatHours(stats.summary.listening_seconds_total)}</dd>
          </div>
        </dl>
      </div>
      {#if stats.summary.listening_seconds_this_year === 0}
        <p class="mt-3 text-xs" style="color: var(--ink-faint);">No finished audiobooks dated {stats.year} yet.</p>
      {/if}
    </section>

    <!-- Monthly chart -->
    <section class="rounded-2xl border p-6" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
      <div class="mb-5 flex items-center justify-between">
        <div>
          <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Finished by month · {stats.year}</h2>
          <p class="text-xs" style="color: var(--ink-muted);">Comparing completed reading runs across the calendar year.</p>
        </div>
        <div class="flex rounded-lg border p-0.5" style="border-color: var(--border); background-color: var(--panel);">
          <button
            type="button"
            onclick={() => { metric = 'books'; }}
            class="rounded-md px-2.5 py-1 text-xs font-medium"
            style={metric === 'books' ? 'background-color: var(--surface); color: var(--ink);' : 'color: var(--ink-muted);'}
          >Books</button>
          <button
            type="button"
            onclick={() => { metric = 'pages'; }}
            class="rounded-md px-2.5 py-1 text-xs font-medium"
            style={metric === 'pages' ? 'background-color: var(--surface); color: var(--ink);' : 'color: var(--ink-muted);'}
          >Pages</button>
        </div>
      </div>

      <div class="grid h-48 grid-cols-12 items-end gap-2 pt-4">
        {#each monthBars as bar}
          <div class="flex h-full flex-col items-center justify-end gap-1.5" title="{bar.label}: {bar.val} {metric}">
            <span class="font-mono-meta text-[10px]" style="color: var(--ink-muted);">{bar.val > 0 ? bar.val : ''}</span>
            <div
              class="w-full max-w-10 rounded-t-md transition-all duration-200"
              style="height: {bar.pct}%; background-color: {bar.val > 0 ? 'var(--pine)' : 'var(--panel)'};"
            ></div>
            <span class="font-mono-meta text-[10px]" style="color: var(--ink-faint);">{bar.label}</span>
          </div>
        {/each}
      </div>
    </section>

    <div class="grid grid-cols-1 gap-6 lg:grid-cols-2">
      <!-- Rating distribution -->
      <section class="rounded-2xl border p-5" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
        <h2 class="font-serif-editorial mb-4 text-lg font-semibold" style="color: var(--ink);">Rating distribution</h2>
        <div class="grid h-36 grid-cols-9 items-end gap-2">
          {#each ratingBars as bar}
            <div class="flex h-full flex-col items-center justify-end gap-1">
              <span class="font-mono-meta text-[10px]" style="color: var(--ink-muted);">{bar.count || ''}</span>
              <div class="w-full rounded-t" style="height: {bar.pct}%; background-color: {bar.count > 0 ? 'var(--brass)' : 'var(--panel)'};"></div>
              <span class="font-mono-meta text-[10px]" style="color: var(--ink-faint);">{bar.label}</span>
            </div>
          {/each}
        </div>
      </section>

      <!-- Yearly & Format summary -->
      <section class="rounded-2xl border p-5 space-y-5" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
        <div>
          <h2 class="font-serif-editorial mb-2.5 text-lg font-semibold" style="color: var(--ink);">By year</h2>
          {#if stats.books_by_year.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No dated reads yet.</p>
          {:else}
            <div class="space-y-1.5">
              {#each stats.books_by_year as yb}
                <div class="font-mono-meta flex items-center justify-between text-xs">
                  <span style="color: var(--ink);">{yb.year}</span>
                  <span style="color: var(--ink-muted);">{formatBookCount(yb.books)} · {yb.pages.toLocaleString()} pp. · <span class="tabular-nums">{formatHours(yb.listening_seconds)}</span></span>
                </div>
              {/each}
            </div>
          {/if}
        </div>
        <div class="border-t pt-4" style="border-color: var(--border);">
          <h3 class="mb-2 text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Formats read</h3>
          <div class="flex flex-wrap gap-2">
            {#each stats.format_breakdown as f}
              <span class="font-mono-meta rounded-full border px-2.5 py-1 text-xs capitalize" style="border-color: var(--border); background-color: var(--panel); color: var(--ink-body);">
                {f.label}: {f.count}
              </span>
            {/each}
          </div>
        </div>
      </section>
    </div>

    <!-- Recent runs -->
    {#if stats.recent_runs.length > 0}
      <section class="rounded-2xl border p-5" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
        <h2 class="font-serif-editorial mb-3 text-lg font-semibold" style="color: var(--ink);">Recent reading log</h2>
        <ul>
          {#each stats.recent_runs as rr}
            <li class="flex items-center justify-between border-t py-2.5 text-sm first:border-t-0" style="border-color: var(--border);">
              <button type="button" onclick={() => onSelectWork(rr.work_id)} class="text-left hover:underline">
                <span class="font-serif-editorial font-medium" style="color: var(--ink);">{rr.title}</span>
                <span class="ml-2 text-xs" style="color: var(--ink-muted);">{rr.authors}</span>
              </button>
              <div class="font-mono-meta text-xs" style="color: var(--ink-faint);">
                {rr.finished_at || rr.started_at || 'undated'}
                {#if rr.format} · {rr.format}{/if}
              </div>
            </li>
          {/each}
        </ul>
      </section>
    {/if}
  {/if}
</div>
