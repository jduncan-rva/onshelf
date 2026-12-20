<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import { api } from '../lib/api';
  import { formatBookCount, formatHours, formatRating, monthShortLabel } from '../lib/format.mjs';
  import { backlogComparison, createLatestRequest, formatRatingRows, labelCountRows, lengthDistributionRows, runLatest, yearComparisonRows, yearOptions } from '../lib/stats.mjs';
  import type { StatsResponse } from '../lib/types';
  import GoalsPanel from './GoalsPanel.svelte';

  interface Props {
    refreshTick: number;
    onSelectWork: (id: string) => void;
  }
  let { refreshTick, onSelectWork }: Props = $props();

  const currentYear = String(new Date().getFullYear());
  let year = $state(currentYear);
  let stats = $state<StatsResponse | null>(null);
  let loading = $state(false);
  let loadError = $state<string | null>(null);
  let metric = $state<'books' | 'pages'>('books');
  const latest = createLatestRequest();
  let lengthScope = $state<'year' | 'all_time'>('year');
  let labelScope = $state<'year' | 'all_time'>('year');
  let ratingScope = $state<'year' | 'all_time'>('year');

  function load() {
    const requested = year;
    return runLatest(
      latest,
      (signal) =>
        api<StatsResponse>(`/api/v1/stats?year=${encodeURIComponent(requested)}`, { signal }),
      {
        onStart: () => { loading = true; loadError = null; },
        onSuccess: (data) => { stats = data; },
        onError: (err) => { loadError = err instanceof Error ? err.message : String(err); },
        onSettled: () => { loading = false; }
      }
    );
  }

  $effect(() => {
    void refreshTick;
    void year;
    void load();
  });
  $effect(() => () => latest.cancel());

  // Never present a previous year's data as the newly selected year.
  let current = $derived(stats && stats.year === year ? stats : null);
  let options = $derived(yearOptions(stats?.available_years, currentYear, year));
  let comparison = $derived(stats ? yearComparisonRows(stats.available_years, stats.books_by_year) : []);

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
  let lengthRows = $derived(
    current ? lengthDistributionRows(current.length_distribution[lengthScope]) : []
  );
  let lengthEmpty = $derived(lengthRows.every((r) => r.count === 0));
  let labelLists = $derived(
    current
      ? [
          { id: 'genres-list-heading', title: 'Genres', noun: 'genres', rows: labelCountRows(current.genre_breakdown[labelScope]) },
          { id: 'tags-list-heading', title: 'Your tags', noun: 'tags', rows: labelCountRows(current.tag_breakdown[labelScope]) }
        ]
      : []
  );
  let formatRatingRowsView = $derived(
    stats ? formatRatingRows(stats.rating_by_format[ratingScope]) : []
  );
  let backlog = $derived(
    stats ? backlogComparison(stats.summary.owned_unread, stats.summary.unowned_tbr) : null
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
      <select id="stats-year" name="year" aria-label="Stats year" bind:value={year} class="input-field font-mono-meta min-h-11 pl-3 pr-7 py-1.5 text-sm">
        {#each options as yr (yr)}
          <option value={yr}>{yr}</option>
        {/each}
      </select>
    </div>
  </header>

  {#if loadError}
    <div role="alert" class="flex flex-wrap items-center justify-between gap-3 rounded-2xl border p-4 text-sm" style="border-color: var(--border); background-color: var(--panel); color: var(--ink);">
      <span>Couldn't load stats for {year}: {loadError}</span>
      <button type="button" onclick={() => void load()} class="btn-secondary touch-target min-h-11 rounded-lg px-4 text-sm font-medium">Retry</button>
    </div>
  {/if}

  {#if current}
    {@const stats = current}
    {#key stats.year}
      <GoalsPanel {stats} year={stats.year} onChanged={load} />
    {/key}

    <!-- Summary cards -->
    <div class="grid grid-cols-2 gap-4 lg:grid-cols-5">
      {#each [
        { label: 'Owned works', value: stats.summary.owned_works, sub: `${stats.summary.owned_copies} total copies` },
        { label: 'Owned & Unread', value: stats.summary.owned_unread, sub: 'household works unread by you' },
        { label: `Read in ${stats.year}`, value: stats.summary.read_this_year, sub: `${stats.summary.pages_this_year.toLocaleString()} pages` },
        { label: 'Total read runs', value: stats.summary.read_runs_total, sub: `${stats.summary.read_works} unique works` },
        { label: 'Average rating', value: stats.summary.average_rating ? `★ ${stats.summary.average_rating.toFixed(2)}` : '—', sub: 'quarter-star scale' }
      ] as card}
        <div class="border-t pt-4" style="border-color: var(--border);">
          <div class="text-xs font-medium" style="color: var(--ink-muted);">{card.label}</div>
          <div class="font-mono-meta mt-1.5 text-2xl font-semibold" style="color: var(--ink);">{card.value}</div>
          <div class="mt-0.5 text-[11px]" style="color: var(--ink-faint);">{card.sub}</div>
        </div>
      {/each}
    </div>

    <!-- Completed audiobook durations (media length, not measured playback) -->
    <section class="border-t pt-5" style="border-color: var(--border);">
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
    </section>

    <!-- DNF (Did not finish) summary -->
    <section class="border-t pt-5" style="border-color: var(--border);">
      <div class="flex flex-wrap items-end justify-between gap-x-8 gap-y-4">
        <div class="max-w-prose">
          <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Did not finish (DNF)</h2>
          <p class="mt-1 text-xs" style="color: var(--ink-muted);">
            Historical counts use logged DNF runs (all time includes undated runs). Current works marked DNF are a separate snapshot and are not added to those totals.
          </p>
        </div>
        <div class="flex flex-wrap items-end gap-x-8 gap-y-4">
          <dl class="flex flex-wrap gap-x-8 gap-y-3">
            <div>
              <dt class="text-xs" style="color: var(--ink-muted);">Logged in {stats.year}</dt>
              <dd class="font-mono-meta mt-1 text-2xl font-semibold tabular-nums" style="color: var(--ink);">{stats.dnf_summary.year}</dd>
            </div>
            <div>
              <dt class="text-xs" style="color: var(--ink-muted);">Logged all time</dt>
              <dd class="font-mono-meta mt-1 text-2xl font-semibold tabular-nums" style="color: var(--ink);">{stats.dnf_summary.all_time}</dd>
            </div>
          </dl>
          <dl class="border-t pt-4 sm:border-l sm:border-t-0 sm:pl-8 sm:pt-0" style="border-color: var(--border);">
            <div>
              <dt class="text-xs" style="color: var(--ink-muted);">Currently DNF (works)</dt>
              <dd class="font-mono-meta mt-1 text-2xl font-semibold tabular-nums" style="color: var(--ink);">{stats.dnf_summary.current_works}</dd>
            </div>
          </dl>
        </div>
      </div>
    </section>

    <!-- Unread backlog (present-day snapshot) -->
    {#if backlog}
      <section class="border-t pt-5" style="border-color: var(--border);">
        <div class="flex flex-wrap items-end justify-between gap-x-8 gap-y-4">
          <div class="max-w-prose">
            <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Unread backlog</h2>
            <p class="mt-1 text-xs" style="color: var(--ink-muted);">
              Today's counts — not tied to {stats.year}. Ownership history isn't tracked. “Owned &amp; unread” counts household works you haven't marked reading, read, or DNF (none or TBR); “Wanted, not owned” counts your TBR works with no household copy.
            </p>
          </div>
          <dl class="flex flex-wrap gap-x-8 gap-y-3">
            <div>
              <dt class="flex items-center gap-1.5 text-xs" style="color: var(--ink-muted);">
                <span class="inline-block h-2 w-2 rounded-full" style="background-color: var(--pine);" aria-hidden="true"></span>
                Household owned, unread by you
              </dt>
              <dd class="font-mono-meta mt-1 text-2xl font-semibold tabular-nums" style="color: var(--ink);">
                {backlog.ownedUnread}
                {#if backlog.total > 0}
                  <span class="ml-1 text-xs font-normal" style="color: var(--ink-faint);">{backlog.ownedPct}%</span>
                {/if}
              </dd>
            </div>
            <div>
              <dt class="flex items-center gap-1.5 text-xs" style="color: var(--ink-muted);">
                <span class="inline-block h-2 w-2 rounded-full" style="background-color: var(--brass);" aria-hidden="true"></span>
                Your TBR, no household copy
              </dt>
              <dd class="font-mono-meta mt-1 text-2xl font-semibold tabular-nums" style="color: var(--ink);">
                {backlog.unownedTbr}
                {#if backlog.total > 0}
                  <span class="ml-1 text-xs font-normal" style="color: var(--ink-faint);">{backlog.unownedPct}%</span>
                {/if}
              </dd>
            </div>
          </dl>
        </div>
        <div class="mt-4">
          {#if backlog.total === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No owned unread books or unowned TBR items right now.</p>
          {:else}
            <div
              class="flex h-2.5 w-full overflow-hidden rounded-full"
              style="background-color: var(--panel);"
              role="img"
              aria-label="Household owned, unread by you {backlog.ownedUnread} ({backlog.ownedPct}%), Your TBR, no household copy {backlog.unownedTbr} ({backlog.unownedPct}%)"
            >
              {#if backlog.ownedUnread > 0}
                <div
                  class="h-full transition-all duration-200"
                  style="width: {backlog.ownedPct}%; background-color: var(--pine);"
                ></div>
              {/if}
              {#if backlog.unownedTbr > 0}
                <div
                  class="h-full transition-all duration-200"
                  style="width: {backlog.unownedPct}%; background-color: var(--brass);"
                ></div>
              {/if}
            </div>
          {/if}
        </div>
      </section>
    {/if}

    <!-- Monthly chart -->
    <section class="border-t pt-6" style="border-color: var(--border);">
      <div class="mb-5 flex items-center justify-between">
        <div>
          <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Finished by month · {stats.year}</h2>
          <p class="text-xs" style="color: var(--ink-muted);">Comparing completed reading runs across the calendar year.</p>
        </div>
        <div class="flex rounded-lg border p-0.5" style="border-color: var(--border); background-color: var(--panel);">
          <button
            type="button"
            onclick={() => { metric = 'books'; }}
            class="touch-target rounded-md px-2.5 py-1 text-xs font-medium"
            style={metric === 'books' ? 'background-color: var(--surface); color: var(--ink);' : 'color: var(--ink-muted);'}
          >Books</button>
          <button
            type="button"
            onclick={() => { metric = 'pages'; }}
            class="touch-target rounded-md px-2.5 py-1 text-xs font-medium"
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

    <!-- Book lengths (completed runs by page count; flat tier 0 canvas) -->
    <section aria-labelledby="book-lengths-heading" class="border-t pt-5" style="border-color: var(--border);">
      <div class="mb-4 flex flex-wrap items-start justify-between gap-3">
        <div class="max-w-prose">
          <h2 id="book-lengths-heading" class="text-lg font-semibold tracking-tight" style="color: var(--ink);">Book lengths</h2>
          <p class="mt-1 text-xs" style="color: var(--ink-muted);">
            Completed runs (including rereads) grouped by page count. Uses the linked edition, then recorded run pages, then another edition of the same book; otherwise shown as unknown length.
          </p>
        </div>
        <div
          role="group"
          aria-label="Book lengths time range"
          class="inline-flex rounded-lg border p-0.5"
          style="border-color: var(--border); background-color: var(--panel);"
        >
          {#each [['year', stats.year], ['all_time', 'All time']] as [key, label]}
            <button
              type="button"
              aria-pressed={lengthScope === key}
              onclick={() => { lengthScope = key as 'year' | 'all_time'; }}
              class="touch-target min-h-11 min-w-11 rounded-md px-3 text-xs font-medium focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--pine)]"
              style={lengthScope === key ? 'background-color: var(--surface); color: var(--ink);' : 'color: var(--ink-muted);'}
            >{label}</button>
          {/each}
        </div>
      </div>
      {#if lengthEmpty}
        <p class="text-sm" style="color: var(--ink-muted);">No finished reads {lengthScope === 'year' ? `in ${stats.year}` : 'yet'}.</p>
      {:else}
        <ul class="space-y-3" aria-label="Completed runs by book length">
          {#each lengthRows as row}
            <li class="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1.5 sm:grid-cols-[12.5rem_1fr_auto]">
              <span class="text-xs font-medium" style="color: var(--ink-body);">{row.label}</span>
              <span class="font-mono-meta text-right text-xs tabular-nums sm:order-3" style="color: var(--ink);">{formatBookCount(row.count)}</span>
              <div class="col-span-2 h-2.5 overflow-hidden rounded-full sm:col-span-1 sm:order-2" style="background-color: var(--panel);" aria-hidden="true">
                <div
                  class="h-full rounded-full transition-[width] duration-150 motion-reduce:transition-none"
                  style="width: {row.pct}%; background-color: var(--pine);"
                ></div>
              </div>
            </li>
          {/each}
        </ul>
      {/if}
    </section>

    <!-- Genres & tags (finished runs; tags are private to the caller; flat tier 0 canvas) -->
    <section aria-labelledby="genres-tags-heading" class="border-t pt-5" style="border-color: var(--border);">
      <div class="mb-4 flex flex-wrap items-start justify-between gap-3">
        <div class="max-w-prose">
          <h2 id="genres-tags-heading" class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Genres &amp; tags</h2>
          <p class="mt-1 text-xs" style="color: var(--ink-muted);">
            Counts finished runs (including rereads) using each book's current catalog genres and your own current private tags. Unlabeled runs do not appear.
          </p>
        </div>
        <div
          role="group"
          aria-label="Genres and tags time range"
          class="inline-flex rounded-lg border p-0.5"
          style="border-color: var(--border); background-color: var(--panel);"
        >
          {#each [['year', stats.year], ['all_time', 'All time']] as [key, label]}
            <button
              type="button"
              aria-pressed={labelScope === key}
              onclick={() => { labelScope = key as 'year' | 'all_time'; }}
              class="touch-target min-h-11 min-w-11 rounded-md px-3 text-xs font-medium focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--pine)]"
              style={labelScope === key ? 'background-color: var(--surface); color: var(--ink);' : 'color: var(--ink-muted);'}
            >{label}</button>
          {/each}
        </div>
      </div>
      <div class="grid grid-cols-1 gap-6 md:grid-cols-2">
        {#each labelLists as list (list.id)}
          <div>
            <h3 id={list.id} class="mb-2.5 text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">{list.title}</h3>
            {#if list.rows.length === 0}
              <p class="text-sm" style="color: var(--ink-muted);">No {list.noun} on finished runs {labelScope === 'year' ? `in ${stats.year}` : 'yet'}.</p>
            {:else}
              <ul class="space-y-3" aria-labelledby={list.id}>
                {#each list.rows as row (row.label)}
                  <li class="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1.5 sm:grid-cols-[minmax(7.5rem,11rem)_1fr_auto]">
                    <span class="break-words text-xs font-medium" style="color: var(--ink-body);">{row.label}</span>
                    <span class="font-mono-meta text-right text-xs tabular-nums sm:order-3" style="color: var(--ink);">{row.count === 1 ? '1 run' : `${row.count} runs`}</span>
                    <div class="col-span-2 h-2.5 overflow-hidden rounded-full sm:col-span-1 sm:order-2" style="background-color: var(--panel);" aria-hidden="true">
                      <div
                        class="h-full rounded-full transition-[width] duration-150 motion-reduce:transition-none"
                        style="width: {row.pct}%; background-color: var(--pine);"
                      ></div>
                    </div>
                  </li>
                {/each}
              </ul>
            {/if}
          </div>
        {/each}
      </div>
    </section>

    <!-- Ratings by format (rated works with a finished read in the format; ratings are private to you) -->
    <section class="border-t pt-5" style="border-color: var(--border);">
      <div class="mb-4 flex flex-wrap items-start justify-between gap-3">
        <div class="max-w-prose">
          <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Ratings by format</h2>
          <p class="mt-1 text-xs" style="color: var(--ink-muted);">
            Average rating per format. Uses each book's current rating, private to you.
          </p>
        </div>
        <div class="flex rounded-lg border p-0.5" style="border-color: var(--border); background-color: var(--panel);">
          {#each [['year', stats.year], ['all_time', 'All time']] as [key, label]}
            <button
              type="button"
              onclick={() => { ratingScope = key as 'year' | 'all_time'; }}
              class="touch-target rounded-md px-2.5 py-1 text-xs font-medium"
              style={ratingScope === key ? 'background-color: var(--surface); color: var(--ink);' : 'color: var(--ink-muted);'}
            >{label}</button>
          {/each}
        </div>
      </div>
      {#if formatRatingRowsView.length === 0}
        <p class="text-xs" style="color: var(--ink-faint);">No rated finished reads {ratingScope === 'year' ? `in ${stats.year}` : 'yet'}.</p>
      {:else}
        <div class="space-y-2">
          {#each formatRatingRowsView as row}
            <div class="font-mono-meta grid grid-cols-[7.5rem_1fr_auto] items-center gap-3 text-xs">
              <span class="truncate capitalize" title={row.label} style="color: var(--ink-muted);">{row.label}</span>
              <div class="h-2.5 rounded-full" style="background-color: var(--panel);">
                <div
                  class="h-full rounded-full transition-all duration-200"
                  style="width: {row.pct}%; background-color: var(--brass);"
                ></div>
              </div>
              <span class="text-right tabular-nums whitespace-nowrap" style="color: var(--ink);">★ {formatRating(row.average)} · {formatBookCount(row.count)}</span>
            </div>
          {/each}
        </div>
      {/if}
    </section>

    <div class="grid grid-cols-1 gap-6 lg:grid-cols-2">
      <!-- Rating distribution -->
      <section class="border-t pt-5" style="border-color: var(--border);">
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
      <section class="border-t pt-5 space-y-5" style="border-color: var(--border);">
        <div>
          <h2 class="font-serif-editorial mb-1 text-lg font-semibold" style="color: var(--ink);">By year</h2>
          {#if comparison.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No dated reading history yet.</p>
          {:else}
            <p class="mb-2 text-xs" style="color: var(--ink-muted);">Completed runs with a known finish month. Year-only or undated history is not counted.</p>
            <div class="overflow-x-auto">
              <table class="w-full text-sm">
                <thead>
                  <tr class="text-left text-xs" style="color: var(--ink-muted);">
                    <th scope="col" class="py-1.5 pr-3 font-medium">Year</th>
                    <th scope="col" class="px-2 py-1.5 text-right font-medium">Books</th>
                    <th scope="col" class="px-2 py-1.5 text-right font-medium">Pages</th>
                    <th scope="col" class="py-1.5 pl-2 text-right font-medium">Listening hours</th>
                  </tr>
                </thead>
                <tbody>
                  {#each comparison as row (row.year)}
                    <tr class="border-t" style="border-color: var(--border);">
                      <th scope="row" class="font-mono-meta py-2 pr-3 text-left font-medium tabular-nums" style="color: var(--ink);">{row.year}</th>
                      <td class="font-mono-meta px-2 py-2 text-right tabular-nums" style="color: var(--ink-body);">{row.books}</td>
                      <td class="font-mono-meta px-2 py-2 text-right tabular-nums" style="color: var(--ink-body);">{row.pages.toLocaleString()}</td>
                      <td class="font-mono-meta py-2 pl-2 text-right tabular-nums" style="color: var(--ink-body);">{formatHours(row.listening_seconds)}</td>
                    </tr>
                  {/each}
                </tbody>
              </table>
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
      <section class="border-t pt-5" style="border-color: var(--border);">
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
  {:else if loading && !loadError}
    <div class="grid grid-cols-2 gap-4 lg:grid-cols-5" aria-busy="true">
      <span class="sr-only" role="status">Loading stats…</span>
      {#each Array(5) as _}
        <div class="space-y-2 border-t pt-4" style="border-color: var(--border);">
          <Skeleton class="h-3 w-24" />
          <Skeleton class="h-7 w-16" />
          <Skeleton class="h-3 w-28" />
        </div>
      {/each}
    </div>
  {/if}
</div>
