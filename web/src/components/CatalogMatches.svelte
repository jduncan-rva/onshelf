<script lang="ts">
  import { untrack } from 'svelte';
  import AuthorAvatar from './AuthorAvatar.svelte';
  import { api } from '../lib/api';
  import { formatAuthorBookSummary } from '../lib/authors.mjs';
  import { catalogMatches, formatSeriesMatchSummary } from '../lib/catalog.mjs';
  import type { AuthorListItem, SeriesDetail } from '../lib/types';

  interface Props {
    q: string;
    refreshTick: number;
    onSelectAuthor: (id: string) => void;
    onOpenSeries: (series: { id: string; name: string }) => void;
  }
  let { q, refreshTick, onSelectAuthor, onOpenSeries }: Props = $props();

  let authors = $state<AuthorListItem[]>([]);
  let series = $state<SeriesDetail[]>([]);
  let loadError = $state('');
  let loadedTick = -1;
  let controller: AbortController | null = null;

  async function load() {
    controller?.abort();
    const ctrl = new AbortController();
    controller = ctrl;
    try {
      const [a, s] = await Promise.all([
        api<{ authors: AuthorListItem[] }>('/api/v1/authors', { signal: ctrl.signal }),
        api<{ series: SeriesDetail[] }>('/api/v1/series', { signal: ctrl.signal })
      ]);
      if (ctrl.signal.aborted) return;
      authors = a.authors;
      series = s.series;
      loadError = '';
    } catch (err) {
      if (ctrl.signal.aborted) return;
      loadError = err instanceof Error ? err.message : 'Could not load authors and series';
    }
  }

  // Load once per refreshTick, only while a query is active.
  $effect(() => {
    const tick = refreshTick;
    if (!q.trim() || untrack(() => loadedTick) === tick) return;
    loadedTick = tick;
    void load();
  });

  $effect(() => () => controller?.abort());

  let matches = $derived(catalogMatches({ authors, series, q }));
  let hasMatches = $derived(matches.authors.length + matches.series.length > 0);
</script>

{#if q.trim()}
  {#if loadError}
    <p role="status" class="text-xs" style="color: var(--ink-muted);">Author and series matches unavailable: {loadError}</p>
  {:else if hasMatches}
    <section aria-label="Matching authors and series" class="flex flex-col">
      {#each matches.authors as author (author.id)}
        <button
          type="button"
          onclick={() => onSelectAuthor(author.id)}
          class="flex min-h-11 items-center gap-3 border-b py-1.5 text-left"
          style="border-color: var(--border);"
        >
          <AuthorAvatar name={author.name} photoUrl={author.photo_url} size="sm" />
          <span class="min-w-0 flex-1">
            <span class="font-title block truncate text-sm" style="color: var(--ink);">{author.name}</span>
            <span class="font-mono-meta block truncate text-xs" style="color: var(--ink-muted);">Author · {formatAuthorBookSummary(author)}</span>
          </span>
        </button>
      {/each}
      {#each matches.series as s (s.id)}
        <button
          type="button"
          onclick={() => onOpenSeries({ id: s.id, name: s.name })}
          class="flex min-h-11 items-center gap-3 border-b py-1.5 text-left"
          style="border-color: var(--border);"
        >
          <span class="min-w-0 flex-1">
            <span class="font-title block truncate text-sm" style="color: var(--ink);">{s.name}</span>
            <span class="font-mono-meta block truncate text-xs" style="color: var(--ink-muted);">Series · {formatSeriesMatchSummary(s)}</span>
          </span>
        </button>
      {/each}
    </section>
  {/if}
{/if}
