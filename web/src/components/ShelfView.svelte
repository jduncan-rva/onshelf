<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import BookCover from './BookCover.svelte';
  import { api } from '../lib/api';
  import { formatRating, statusLabel } from '../lib/format.mjs';
  import type { GenreCount, WorkSummary } from '../lib/types';

  interface Props {
    initialAuthorId?: string;
    initialAuthorName?: string;
    initialSeriesId?: string;
    initialSeriesName?: string;
    initialTag?: string;
    onClearSeries?: () => void;
    onClearTag?: () => void;
    refreshTick: number;
    onSelectWork: (id: string) => void;
    onOpenAdd: () => void;
    onClearAuthor?: () => void;
  }
  let { initialAuthorId = '', initialAuthorName = '', initialSeriesId = '', initialSeriesName = '', initialTag = '', onClearSeries, onClearTag, refreshTick, onSelectWork, onOpenAdd, onClearAuthor }: Props = $props();

  let works = $state<WorkSummary[]>([]);
  let total = $state(0);
  let loading = $state(true);
  let loadError = $state('');
  let query = $state('');
  let filter = $state<'all' | 'owned' | 'owned_unread' | 'tbr' | 'reading' | 'read' | 'dnf'>('all');
  let sort = $state<'updated' | 'title' | 'author' | 'rating' | 'finished'>('updated');
  let genre = $state('');
  let genres = $state<GenreCount[]>([]);
  let genreError = $state('');
  let authorId = $state('');

  $effect(() => {
    authorId = initialAuthorId;
  });

  async function fetchWorks() {
    loading = true;
    loadError = '';
    try {
      const p = new URLSearchParams();
      if (query.trim()) p.set('q', query.trim());
      if (filter !== 'all') p.set('filter', filter);
      if (authorId) p.set('author_id', authorId);
      if (initialSeriesId) p.set('series_id', initialSeriesId);
      if (initialTag) p.set('tag', initialTag);
      if (genre) p.set('genre', genre);
      if (sort) p.set('sort', sort);
      const wr = await api<{ works: WorkSummary[]; total: number }>(`/api/v1/works?${p.toString()}`);
      works = wr.works;
      total = wr.total;
    } catch (err) {
      loadError = err instanceof Error ? err.message : 'Could not load your shelf';
    } finally {
      loading = false;
    }
  }

  async function fetchGenres() {
    try {
      const gr = await api<{ genres: GenreCount[] }>('/api/v1/genres');
      genres = gr.genres;
      genreError = '';
    } catch (err) {
      genreError = err instanceof Error ? err.message : 'Could not load genres';
    }
  }

  $effect(() => {
    void refreshTick;
    void fetchGenres();
  });

  $effect(() => {
    void refreshTick;
    void filter;
    void sort;
    void genre;
    void authorId;
    void initialSeriesId;
    void initialTag;
    void fetchWorks();
  });

  function statusStyle(status: string) {
    switch (status) {
      case 'tbr': return 'background-color: var(--brass-soft); color: var(--brass-ink);';
      case 'reading': return 'background-color: var(--reading-soft); color: var(--reading);';
      case 'read': return 'background-color: var(--read-soft); color: var(--read);';
      case 'dnf': return 'background-color: var(--dnf-soft); color: var(--dnf);';
      default: return 'background-color: var(--panel); color: var(--ink-muted);';
    }
  }

  const filterOptions: { value: typeof filter; label: string }[] = [
    { value: 'all', label: 'All' },
    { value: 'owned', label: 'Owned' },
    { value: 'owned_unread', label: 'Owned & Unread' },
    { value: 'tbr', label: 'TBR' },
    { value: 'reading', label: 'Reading' },
    { value: 'read', label: 'Read' },
    { value: 'dnf', label: 'DNF' }
  ];
</script>

<div class="space-y-6">
  <header class="flex flex-wrap items-end justify-between gap-4">
    <div>
      <h1 class="font-serif-editorial text-3xl font-semibold tracking-tight" style="color: var(--ink);">
        Your Shelf
      </h1>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">
        <span class="font-mono-meta">{total}</span> {total === 1 ? 'book' : 'books'} matching this view
        {#if authorId && onClearAuthor}
          · <button type="button" onclick={onClearAuthor} class="touch-target underline" style="color: var(--pine-ink);">Author: {initialAuthorName || authorId} ×</button>
        {/if}
      </p>
      {#if initialSeriesId}<button type="button" class="touch-target px-2" onclick={onClearSeries}>Series: {initialSeriesName || initialSeriesId} ×</button>{/if}
      {#if initialTag}<button type="button" class="touch-target px-2" onclick={onClearTag}>Tag: {initialTag} ×</button>{/if}
    </div>
    <button type="button" onclick={onOpenAdd} class="btn-primary touch-target rounded-xl px-4 py-2 text-sm font-semibold">
      + Add book
    </button>
  </header>

  <!-- Filter bar -->
  <div class="space-y-3">
    {#if genreError}
      <div role="alert" class="rounded-lg px-3 py-2 text-xs" style="background-color: var(--danger-soft); color: var(--danger);">{genreError}</div>
    {/if}
    <div class="flex flex-wrap items-center gap-2">
      <form onsubmit={(e) => { e.preventDefault(); void fetchWorks(); }} class="relative min-w-[220px] flex-1 max-w-md">
        <svg class="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2" style="color: var(--ink-faint);" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5"><path stroke-linecap="round" stroke-linejoin="round" d="m21 21-4.35-4.35m0 0A7.5 7.5 0 1 0 6.05 6.05a7.5 7.5 0 0 0 10.6 10.6Z" /></svg>
        <input
          id="shelf-search"
          name="q"
          type="search"
          aria-label="Search library"
          bind:value={query}
          placeholder="Search title, author, series, ISBN, or tag…"
          class="input-field w-full py-2 pl-9 pr-3 text-sm"
        />
      </form>

      {#if genres.length > 0 || genre}
        <select id="shelf-genre" name="genre" aria-label="Filter by genre" bind:value={genre} class="input-field pl-3 pr-7 py-2 text-xs">
          <option value="">All genres</option>
          {#each genres as g (g.label)}
            <option value={g.label}>{g.label} ({g.count})</option>
          {/each}
        </select>
      {/if}

      <select id="shelf-sort" name="sort" aria-label="Sort books" bind:value={sort} class="input-field pl-3 pr-7 py-2 text-xs">
        <option value="updated">Recently updated</option>
        <option value="title">Title (A–Z)</option>
        <option value="author">Author (A–Z)</option>
        <option value="rating">Highest rated</option>
        <option value="finished">Recently finished</option>
      </select>
    </div>

    <div class="flex flex-wrap gap-1.5">
      {#each filterOptions as opt}
        <button
          type="button"
          onclick={() => { filter = opt.value; }}
          class="rounded-full border px-3 py-1 text-xs font-medium transition-colors"
          style={filter === opt.value
            ? 'background-color: var(--pine); color: var(--pine-on); border-color: var(--pine);'
            : 'background-color: var(--surface); color: var(--ink-body); border-color: var(--border);'}
        >
          {opt.label}
        </button>
      {/each}
    </div>
  </div>

  <!-- Cover wall -->
  {#if loadError}
    <div role="alert" class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{loadError}</div>
  {:else if loading && works.length === 0}
    <div class="grid grid-cols-2 gap-x-5 gap-y-7 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6" aria-busy="true">
      <span class="sr-only" role="status">Loading your shelf…</span>
      {#each Array(12) as _}
        <div class="space-y-2.5">
          <Skeleton class="aspect-[2/3] w-full" />
          <Skeleton class="h-3.5 w-4/5" />
          <Skeleton class="h-3 w-3/5" />
        </div>
      {/each}
    </div>
  {:else if works.length === 0}
    <div class="rounded-2xl border border-dashed px-6 py-16 text-center" style="border-color: var(--border-strong);">
      <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">Nothing on this shelf yet</p>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">Add a book manually or import a StoryGraph CSV export to populate your cover wall.</p>
      <button type="button" onclick={onOpenAdd} class="btn-primary touch-target mt-4 rounded-xl px-4 py-2 text-sm font-semibold">+ Add your first book</button>
    </div>
  {:else}
    <div class="grid grid-cols-2 gap-x-5 gap-y-7 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6">
      {#each works as work (work.id)}
        <button
          type="button"
          onclick={() => onSelectWork(work.id)}
          class="group flex flex-col text-left"
        >
          <div class="relative w-full">
            <BookCover title={work.title} author={work.authors[0]?.name ?? ''} coverUrl={work.cover_url} />
          </div>
          <div class="mt-2.5 space-y-1">
            <div class="font-serif-editorial text-sm font-semibold leading-snug line-clamp-2 group-hover:underline" style="color: var(--ink);">
              {work.title}
            </div>
            <div class="font-serif-editorial text-xs line-clamp-1" style="color: var(--ink-muted);">
              {work.authors.map((a) => a.name).join(', ') || 'Unknown author'}
            </div>
            <div class="flex flex-wrap items-center gap-1.5 pt-0.5">
              {#if work.owned}
                <span class="rounded-full px-2 py-0.5 text-[10px] font-semibold" style="background-color: var(--pine-soft); color: var(--pine-ink);">Owned</span>
              {/if}
              {#if work.user_status !== 'none'}
                <span class="rounded-full px-2 py-0.5 text-[10px] font-semibold" style={statusStyle(work.user_status)}>
                  {statusLabel(work.user_status)}
                </span>
              {/if}
              {#if work.user_rating}
                <span class="font-mono-meta text-[11px] font-semibold" style="color: var(--brass-ink);">
                  ★ {formatRating(work.user_rating)}
                </span>
              {/if}
            </div>
          </div>
        </button>
      {/each}
    </div>
  {/if}
</div>
