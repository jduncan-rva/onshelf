<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import BookCover from './BookCover.svelte';
  import UpNextQueue from './UpNextQueue.svelte';
  import { api } from '../lib/api';
  import { formatRating, statusLabel } from '../lib/format.mjs';
  import { canReorderUpNext, formatUpNextBadge } from '../lib/upNext.mjs';
  import type { GenreCount, UpNextResponse, WorkSummary } from '../lib/types';

  type ShelfFilter = 'all' | 'owned' | 'owned_unread' | 'up_next' | 'tbr' | 'reading' | 'read' | 'dnf';
  type ShelfSort = 'updated' | 'title' | 'author' | 'rating' | 'finished';

  interface ShelfFilters {
    q: string;
    filter: ShelfFilter;
    sort: ShelfSort;
    genre: string;
    author: string;
  }

  interface Props {
    q: string;
    filter: ShelfFilter;
    sort: ShelfSort;
    genre: string;
    authorId: string;
    refreshTick: number;
    onFiltersChange: (next: ShelfFilters, mode?: 'push' | 'replace') => void;
    onSelectWork: (id: string) => void;
    onOpenAdd: () => void;
  }
  let { q, filter, sort, genre, authorId, refreshTick, onFiltersChange, onSelectWork, onOpenAdd }: Props = $props();

  let works = $state<WorkSummary[]>([]);
  let total = $state(0);
  let loading = $state(true);
  let loadError = $state('');
  let searchDraft = $state('');
  let genres = $state<GenreCount[]>([]);
  let genreError = $state('');
  let fetchSeq = 0;

  let queueMode = $derived(canReorderUpNext({ filter, query: q, authorId, genre }));
  let queueFiltered = $derived(filter === 'up_next' && !queueMode);

  $effect(() => {
    searchDraft = q;
  });

  function updateFilters(patch: Partial<ShelfFilters>, mode: 'push' | 'replace' = 'push') {
    onFiltersChange(
      {
        q: patch.q !== undefined ? patch.q : searchDraft.trim(),
        filter: patch.filter !== undefined ? patch.filter : filter,
        sort: patch.sort !== undefined ? patch.sort : sort,
        genre: patch.genre !== undefined ? patch.genre : genre,
        author: patch.author !== undefined ? patch.author : authorId
      },
      mode
    );
  }

  function submitSearch(e: SubmitEvent) {
    e.preventDefault();
    const trimmed = searchDraft.trim();
    if (trimmed !== q) {
      updateFilters({ q: trimmed }, 'push');
    } else {
      void fetchWorks();
    }
  }

  function onSearchInput() {
    if (searchDraft === '' && q !== '') {
      updateFilters({ q: '' }, 'replace');
    }
  }

  async function fetchWorks() {
    const seq = ++fetchSeq;
    loading = true;
    loadError = '';
    try {
      if (canReorderUpNext({ filter, query: q, authorId, genre })) {
        const ur = await api<UpNextResponse>('/api/v1/up-next');
        if (seq !== fetchSeq) return;
        works = ur.works;
        total = ur.total;
        return;
      }
      const p = new URLSearchParams();
      if (q.trim()) p.set('q', q.trim());
      if (filter !== 'all') p.set('filter', filter);
      if (authorId) p.set('author_id', authorId);
      if (genre) p.set('genre', genre);
      if (filter === 'up_next') p.set('sort', 'up_next');
      else if (sort) p.set('sort', sort);
      const wr = await api<{ works: WorkSummary[]; total: number }>(`/api/v1/works?${p.toString()}`);
      if (seq !== fetchSeq) return;
      works = wr.works;
      total = wr.total;
    } catch (err) {
      if (seq !== fetchSeq) return;
      loadError = err instanceof Error ? err.message : 'Could not load your shelf';
    } finally {
      if (seq === fetchSeq) loading = false;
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
    void q;
    void filter;
    void sort;
    void genre;
    void authorId;
    void queueMode;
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

  const filterOptions: { value: ShelfFilter; label: string }[] = [
    { value: 'all', label: 'All' },
    { value: 'owned', label: 'Owned' },
    { value: 'owned_unread', label: 'Owned & Unread' },
    { value: 'up_next', label: 'Up Next' },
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
        {#if authorId}
          · <button type="button" onclick={() => updateFilters({ author: '' }, 'push')} class="touch-target underline" style="color: var(--pine-ink);">Clear author filter</button>
        {/if}
      </p>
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
      <form onsubmit={submitSearch} class="relative min-w-[220px] flex-1 max-w-md">
        <svg class="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2" style="color: var(--ink-faint);" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><path stroke-linecap="round" stroke-linejoin="round" d="m21 21-4.35-4.35m0 0A7.5 7.5 0 1 0 6.05 6.05a7.5 7.5 0 0 0 10.6 10.6Z" /></svg>
        <input
          id="shelf-search"
          name="q"
          type="search"
          aria-label="Search library"
          bind:value={searchDraft}
          oninput={onSearchInput}
          placeholder="Search title, author, series, ISBN, or tag…"
          class="input-field w-full py-2 pl-9 pr-3 text-sm"
        />
      </form>

      {#if genres.length > 0 || genre}
        <select
          id="shelf-genre"
          name="genre"
          aria-label="Filter by genre"
          value={genre}
          onchange={(e) => updateFilters({ genre: e.currentTarget.value }, 'push')}
          class="input-field pl-3 pr-7 py-2 text-xs"
        >
          <option value="">All genres</option>
          {#if genre && !genres.some((g) => g.label === genre)}
            <option value={genre}>{genre}</option>
          {/if}
          {#each genres as g (g.label)}
            <option value={g.label}>{g.label} ({g.count})</option>
          {/each}
        </select>
      {/if}

      <select
        id="shelf-sort"
        disabled={filter === 'up_next'}
        hidden={filter === 'up_next'}
        name="sort"
        aria-label="Sort books"
        value={sort}
        onchange={(e) => updateFilters({ sort: e.currentTarget.value as ShelfSort }, 'push')}
        class="input-field pl-3 pr-7 py-2 text-xs"
      >
        <option value="updated">Recently updated</option>
        <option value="title">Title (A–Z)</option>
        <option value="author">Author (A–Z)</option>
        <option value="rating">Highest rated</option>
        <option value="finished">Recently finished</option>
      </select>
    </div>

    <div class="flex flex-wrap gap-1.5">
      {#each filterOptions as opt (opt.value)}
        <button
          type="button"
          onclick={() => updateFilters({ filter: opt.value }, 'push')}
          aria-pressed={filter === opt.value}
          class="min-h-[44px] rounded-full border px-4 py-1 text-xs font-medium transition-colors"
          style={filter === opt.value
            ? 'background-color: var(--pine); color: var(--pine-on); border-color: var(--pine);'
            : 'background-color: var(--surface); color: var(--ink-body); border-color: var(--border);'}
        >
          {opt.label}
        </button>
      {/each}
    </div>
  </div>

  {#if queueFiltered}
    <p class="text-xs" style="color: var(--ink-muted);">Clear the search, author, or genre filter to reorder your Up Next queue.</p>
  {/if}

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
  {:else if queueMode && works.length === 0}
    <div class="rounded-2xl border border-dashed px-6 py-16 text-center" style="border-color: var(--border-strong);">
      <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">Your Up Next queue is empty</p>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">Browse TBR or All books and add a title to Up Next from its details.</p>
      <div class="mt-4 flex justify-center gap-2">
        <button type="button" onclick={() => updateFilters({ filter: 'tbr' }, 'push')} class="btn-secondary min-h-[44px] rounded-xl px-4 py-2 text-sm font-medium">Browse TBR</button>
        <button type="button" onclick={() => updateFilters({ filter: 'all' }, 'push')} class="btn-secondary min-h-[44px] rounded-xl px-4 py-2 text-sm font-medium">Browse all books</button>
      </div>
    </div>
  {:else if queueMode}
    <UpNextQueue {works} {onSelectWork} onChanged={(w) => { works = w; total = w.length; }} />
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
          class="group flex flex-col text-left transition-transform duration-150 hover:-translate-y-0.5"
        >
          <div class="relative w-full">
            <BookCover title={work.title} author={work.authors[0]?.name ?? ''} coverUrl={work.cover_url} />
          </div>
          <div class="mt-2.5 space-y-1">
            <div class="font-serif-editorial text-sm font-semibold leading-snug line-clamp-2 group-hover:underline" style="color: var(--ink);">
              {work.title}
            </div>
            <div class="text-xs line-clamp-1" style="color: var(--ink-muted);">
              {work.authors.map((a) => a.name).join(', ') || 'Unknown author'}
            </div>
            <div class="flex flex-wrap items-center gap-1.5 pt-0.5">
              {#if work.up_next_position}
                <span class="font-mono-meta rounded-full px-2 py-0.5 text-[10px] font-semibold" style="background-color: var(--brass-soft); color: var(--brass-ink);">
                  {formatUpNextBadge(work.up_next_position)}
                </span>
              {/if}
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
