<script lang="ts">
  import { untrack } from 'svelte';
  import Skeleton from './Skeleton.svelte';
  import BookCover from './BookCover.svelte';
  import AudiobookIndicator from './AudiobookIndicator.svelte';
  import BuyBackStepper from './BuyBackStepper.svelte';
  import UpNextQueue from './UpNextQueue.svelte';
  import { api } from '../lib/api';
  import { formatRating, statusLabel } from '../lib/format.mjs';
  import {
    SEARCH_DEBOUNCE_MS,
    SHELF_PAGE_SIZE,
    buildWorksUrl,
    createDebouncer,
    describeShelfFilters,
    formatShelfCount,
    hasActiveShelfFilters,
    hasMoreWorks,
    mergeWorksPage,
    resolveAuthorName,
    snapshotShelfFilters
  } from '../lib/shelf.mjs';
  import { createLatestRequest, runLatest } from '../lib/stats.mjs';
  import { canReorderUpNext, formatUpNextBadge } from '../lib/upNext.mjs';
  import type { AuthorListItem, GenreCount, UpNextResponse, WorkSummary } from '../lib/types';

  type ShelfFilter = 'all' | 'owned' | 'owned_unread' | 'up_next' | 'tbr' | 'reading' | 'read' | 'dnf';
  type ShelfFormatFilter = 'all' | 'physical' | 'audiobook';
  type ShelfSort = 'updated' | 'title' | 'author' | 'rating' | 'finished';

  interface ShelfFilters {
    q: string;
    filter: ShelfFilter;
    format: ShelfFormatFilter;
    sort: ShelfSort;
    genre: string;
    author: string;
    tag: string;
    series: string;
  }

  interface Props {
    q: string;
    filter: ShelfFilter;
    format: ShelfFormatFilter;
    sort: ShelfSort;
    genre: string;
    authorId: string;
    tag: string;
    seriesId: string;
    seriesName: string;
    refreshTick: number;
    onFiltersChange: (next: ShelfFilters, mode?: 'push' | 'replace') => void;
    onSelectWork: (id: string) => void;
    onOpenAdd: () => void;
  }
  let { q, filter, format, sort, genre, authorId, tag, seriesId, seriesName, refreshTick, onFiltersChange, onSelectWork, onOpenAdd }: Props = $props();

  let works = $state<WorkSummary[]>([]);
  let total = $state(0);
  let loading = $state(true);
  let loadingMore = $state(false);
  let loadError = $state('');
  let loadMoreError = $state('');

  let searchDraft = $state('');
  let tagDraft = $state('');
  let mobileFiltersOpen = $state(false);
  let buybackOpen = $state(false);
  let buybackTrigger = $state<HTMLButtonElement | null>(null);
  let buybackSnapshot = $state<ReturnType<typeof snapshotShelfFilters> | null>(null);
  let buybackSummary = $state('');

  let genres = $state<GenreCount[]>([]);
  let genreError = $state('');
  let authors = $state<AuthorListItem[]>([]);
  let authorsLoading = $state(true);
  let authorError = $state('');

  const worksLatest = createLatestRequest();
  const genresLatest = createLatestRequest();
  const authorsLatest = createLatestRequest();

  let prevRouteKey = '';

  const searchDebouncer = createDebouncer((nextQ: string) => {
    if (nextQ !== q) {
      commitFilters({ q: nextQ }, 'replace');
    }
  }, SEARCH_DEBOUNCE_MS);

  let queueMode = $derived(canReorderUpNext({ filter, format, query: q, authorId, genre, tag, seriesId }));
  let queueFiltered = $derived(filter === 'up_next' && !queueMode);
  let hasActiveFilters = $derived(hasActiveShelfFilters({ q, filter, format, genre, author: authorId, tag, series: seriesId }));
  let hasChipFilters = $derived(Boolean(q || genre || authorId || tag || seriesId));
  let activeChipCount = $derived(
    (q ? 1 : 0) + (genre ? 1 : 0) + (authorId ? 1 : 0) + (tag ? 1 : 0) + (seriesId ? 1 : 0) + (filter !== 'all' ? 1 : 0) + (format !== 'all' ? 1 : 0)
  );
  let secondaryActiveCount = $derived(
    (genre ? 1 : 0) + (tag ? 1 : 0) + (filter !== 'up_next' && sort !== 'updated' ? 1 : 0)
  );
  let activeAuthorName = $derived(resolveAuthorName(authors, authorId));
  let authorChipLabel = $derived(
    activeAuthorName || (authorsLoading ? 'Loading…' : 'Selected author')
  );
  let countLabel = $derived(formatShelfCount(works.length, total, { queueMode, loading, error: loadError }));
  let canLoadMore = $derived(!queueMode && !loading && !loadError && hasMoreWorks(works.length, total));
  let remainingCount = $derived(Math.max(0, total - works.length));

  function commitFilters(patch: Partial<ShelfFilters>, mode: 'push' | 'replace' = 'push') {
    onFiltersChange(
      {
        q: patch.q !== undefined ? patch.q : searchDraft.trim(),
        filter: patch.filter !== undefined ? patch.filter : filter,
        format: patch.format !== undefined ? patch.format : format,
        sort: patch.sort !== undefined ? patch.sort : sort,
        genre: patch.genre !== undefined ? patch.genre : genre,
        author: patch.author !== undefined ? patch.author : authorId,
        tag: patch.tag !== undefined ? patch.tag : tag,
        series: patch.series !== undefined ? patch.series : seriesId
      },
      mode
    );
  }

  function updateFilters(patch: Partial<ShelfFilters>, mode: 'push' | 'replace' = 'push') {
    searchDebouncer.cancel();
    commitFilters(patch, mode);
  }

  function submitSearch(e: SubmitEvent) {
    e.preventDefault();
    searchDebouncer.cancel();
    const trimmed = searchDraft.trim();
    if (trimmed !== q) {
      commitFilters({ q: trimmed }, 'push');
    } else {
      void loadWorks(0);
    }
  }

  function onSearchInput() {
    const trimmed = searchDraft.trim();
    if (trimmed === '') {
      searchDebouncer.cancel();
      if (q !== '') {
        commitFilters({ q: '' }, 'replace');
      }
      return;
    }
    if (trimmed === q) {
      searchDebouncer.cancel();
      return;
    }
    searchDebouncer.schedule(trimmed);
  }

  function clearSearch() {
    searchDebouncer.cancel();
    searchDraft = '';
    if (q !== '') {
      commitFilters({ q: '' }, 'replace');
    }
  }

  function submitTag(e: SubmitEvent) {
    e.preventDefault();
    const trimmed = tagDraft.trim();
    if (trimmed !== tag) {
      updateFilters({ tag: trimmed }, 'push');
    }
  }

  function onTagInput() {
    if (tagDraft.trim() === '' && tag !== '') {
      updateFilters({ tag: '' }, 'replace');
    }
  }

  function clearTag() {
    tagDraft = '';
    if (tag !== '') {
      updateFilters({ tag: '' }, 'push');
    }
  }

  function clearAllFilters() {
    searchDebouncer.cancel();
    searchDraft = '';
    tagDraft = '';
    commitFilters({ q: '', filter: 'all', format: 'all', genre: '', author: '', tag: '', series: '' }, 'push');
  }

  function clearQueueFilters() {
    searchDebouncer.cancel();
    searchDraft = '';
    tagDraft = '';
    commitFilters({ q: '', filter: 'up_next', format: 'all', genre: '', author: '', tag: '', series: '' }, 'push');
  }

  function openBuyBack() {
    const snap = snapshotShelfFilters({ q, filter, format, sort, genre, authorId, seriesId, tag });
    buybackSnapshot = snap;
    buybackSummary = describeShelfFilters(snap, { authorName: activeAuthorName, seriesName });
    buybackOpen = true;
  }

  function loadWorks(offset: number) {
    const isReset = offset <= 0;
    const isQueue = canReorderUpNext({ filter, format, query: q, authorId, genre, tag, seriesId });

    return runLatest(
      worksLatest,
      async (signal) => {
        if (isQueue && isReset) {
          return api<UpNextResponse>('/api/v1/up-next', { signal });
        }
        const url = buildWorksUrl({
          q,
          filter,
          format,
          sort,
          genre,
          authorId,
          tag,
          seriesId,
          limit: SHELF_PAGE_SIZE,
          offset
        });
        return api<{ works: WorkSummary[]; total: number }>(url, { signal });
      },
      {
        onStart: () => {
          if (isReset) {
            works = [];
            total = 0;
            loading = true;
            loadingMore = false;
            loadError = '';
            loadMoreError = '';
          } else {
            loadingMore = true;
            loadMoreError = '';
          }
        },
        onSuccess: (res) => {
          works = mergeWorksPage(works, res.works, offset);
          total = Number.isFinite(res.total) ? res.total : works.length;
        },
        onError: (err) => {
          const msg = err instanceof Error ? err.message : 'Could not load your shelf';
          if (isReset) {
            loadError = msg;
          } else {
            loadMoreError = msg;
          }
        },
        onSettled: () => {
          if (isReset) {
            loading = false;
          } else {
            loadingMore = false;
          }
        }
      }
    );
  }

  function fetchGenres() {
    return runLatest(
      genresLatest,
      (signal) => api<{ genres: GenreCount[] }>('/api/v1/genres', { signal }),
      {
        onSuccess: (gr) => {
          genres = gr.genres;
          genreError = '';
        },
        onError: (err) => {
          genreError = err instanceof Error ? err.message : 'Could not load genres';
        }
      }
    );
  }

  function fetchAuthors() {
    return runLatest(
      authorsLatest,
      (signal) => api<{ authors: AuthorListItem[] }>('/api/v1/authors', { signal }),
      {
        onStart: () => {
          authorsLoading = true;
        },
        onSuccess: (ar) => {
          authors = ar.authors;
          authorError = '';
        },
        onError: (err) => {
          authorError = err instanceof Error ? err.message : 'Could not load authors';
        },
        onSettled: () => {
          authorsLoading = false;
        }
      }
    );
  }

  // Cancel pending live search drafts and sync inputs whenever the route changes (including back/forward).
  $effect(() => {
    const routeKey = JSON.stringify([q, filter, format, sort, genre, authorId, tag]);
    if (routeKey !== prevRouteKey) {
      const isFirst = prevRouteKey === '';
      prevRouteKey = routeKey;
      searchDebouncer.cancel();
      if (isFirst) {
        searchDraft = q;
        tagDraft = tag;
      } else {
        untrack(() => {
          if (searchDraft.trim() !== q) searchDraft = q;
          if (tagDraft.trim() !== tag) tagDraft = tag;
        });
      }
    }
  });

  // Cancel timers and in-flight requests on unmount.
  $effect(() => {
    return () => {
      searchDebouncer.cancel();
      worksLatest.cancel();
      genresLatest.cancel();
      authorsLatest.cancel();
    };
  });

  $effect(() => {
    void refreshTick;
    untrack(() => {
      void fetchGenres();
      void fetchAuthors();
    });
  });

  $effect(() => {
    void refreshTick;
    void q;
    void filter;
    void format;
    void sort;
    void genre;
    void authorId;
    void tag;
    void seriesId;
    void queueMode;
    untrack(() => {
      void loadWorks(0);
    });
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

  const formatOptions: { value: ShelfFormatFilter; label: string }[] = [
    { value: 'all', label: 'All' },
    { value: 'physical', label: 'Physical' },
    { value: 'audiobook', label: 'Audio' }
  ];
</script>

<div class="space-y-6">
  <header class="flex flex-wrap items-end justify-between gap-4">
    <div>
      <h1 class="text-2xl font-semibold tracking-tight sm:text-3xl" style="color: var(--ink);">
        Your Shelf
      </h1>
      <p class="mt-1 text-sm tabular-nums" style="color: var(--ink-muted);" aria-live="polite">
        <span class={loading || loadError ? '' : 'font-mono-meta'}>{countLabel}</span>
      </p>
      {#if seriesId}<button type="button" class="touch-target px-2" onclick={() => updateFilters({ series: '' })}>Series: {seriesName || seriesId} ×</button>{/if}
    </div>
    <div class="flex flex-wrap items-center gap-2">
      <button
        type="button"
        bind:this={buybackTrigger}
        onclick={openBuyBack}
        disabled={loading || Boolean(loadError) || works.length === 0}
        class="btn-secondary touch-target min-h-11 rounded-xl px-4 py-2 text-sm font-semibold"
      >
        BuyBack check
      </button>
      <button type="button" onclick={onOpenAdd} class="btn-primary touch-target min-h-11 rounded-xl px-4 py-2 text-sm font-semibold">
        + Add book
      </button>
    </div>
  </header>

  <!-- Sticky translucent filter toolbar -->
  <section
    aria-label="Shelf filters"
    class="shelf-toolbar sticky -mx-5 border-b px-5 py-3 sm:-mx-8 sm:px-8"
  >
    <div class="space-y-2.5">
      {#if genreError}
        <div role="alert" class="flex flex-wrap items-center justify-between gap-2 rounded-lg px-3 py-2 text-xs" style="background-color: var(--danger-soft); color: var(--danger);">
          <span>Could not load genres: {genreError}</span>
          <button type="button" onclick={() => void fetchGenres()} class="touch-target font-semibold underline">Retry</button>
        </div>
      {/if}
      {#if authorError && authorId}
        <div role="alert" class="flex flex-wrap items-center justify-between gap-2 rounded-lg px-3 py-2 text-xs" style="background-color: var(--danger-soft); color: var(--danger);">
          <span>Could not resolve author name: {authorError}</span>
          <button type="button" onclick={() => void fetchAuthors()} class="touch-target font-semibold underline">Retry</button>
        </div>
      {/if}

      <div class="flex flex-col gap-2.5 md:flex-row md:items-end">
        <!-- Search + mobile Filters toggle -->
        <div class="flex min-w-0 flex-1 items-end gap-2">
          <form onsubmit={submitSearch} class="min-w-0 flex-1">
            <label for="shelf-search" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">
              Search
            </label>
            <div class="relative flex items-center">
              <svg class="pointer-events-none absolute left-3 h-4 w-4" style="color: var(--ink-faint);" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
                <path stroke-linecap="round" stroke-linejoin="round" d="m21 21-4.35-4.35m0 0A7.5 7.5 0 1 0 6.05 6.05a7.5 7.5 0 0 0 10.6 10.6Z" />
              </svg>
              <input
                id="shelf-search"
                name="q"
                type="search"
                bind:value={searchDraft}
                oninput={onSearchInput}
                placeholder="Title, author, series, ISBN…"
                class="input-field search-input min-h-11 w-full py-2 pl-9 text-sm {searchDraft ? 'pr-11' : 'pr-3'}"
              />
              {#if searchDraft}
                <button
                  type="button"
                  onclick={clearSearch}
                  aria-label="Clear search"
                  class="absolute right-0 flex h-11 w-11 items-center justify-center rounded-r-[10px]"
                  style="color: var(--ink-muted);"
                >
                  <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                    <path d="M6 18 18 6M6 6l12 12" />
                  </svg>
                </button>
              {/if}
            </div>
          </form>

          <button
            type="button"
            onclick={() => { mobileFiltersOpen = !mobileFiltersOpen; }}
            aria-expanded={mobileFiltersOpen}
            aria-controls="shelf-secondary-filters"
            class="btn-secondary flex min-h-11 shrink-0 items-center gap-1.5 rounded-[10px] px-3 text-xs font-semibold md:hidden"
          >
            <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <path d="M10.5 6h9.75M10.5 6a1.5 1.5 0 1 1-3 0m3 0a1.5 1.5 0 1 0-3 0M3.75 6H7.5m3 12h9.75m-9.75 0a1.5 1.5 0 0 1-3 0m3 0a1.5 1.5 0 0 0-3 0m-3.75 0H7.5m9-6h3.75m-3.75 0a1.5 1.5 0 0 1-3 0m3 0a1.5 1.5 0 0 0-3 0m-9.75 0h9.75" />
            </svg>
            <span>Filters</span>
            {#if secondaryActiveCount > 0}
              <span class="font-mono-meta rounded-full px-1.5 py-0.5 text-[10px]" style="background-color: var(--pine-soft); color: var(--pine-ink);">
                {secondaryActiveCount}
              </span>
            {/if}
          </button>
        </div>

        <!-- Secondary controls: Genre, Tag, Sort -->
        <div
          id="shelf-secondary-filters"
          class="{mobileFiltersOpen ? 'grid grid-cols-1 gap-2.5 sm:grid-cols-2' : 'hidden'} md:flex md:flex-wrap md:items-end md:gap-2"
        >
          {#if genres.length > 0 || genre}
            <div class="min-w-[140px]">
              <label for="shelf-genre" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">
                Genre
              </label>
              <select
                id="shelf-genre"
                name="genre"
                value={genre}
                onchange={(e) => updateFilters({ genre: e.currentTarget.value }, 'push')}
                class="input-field min-h-11 w-full py-2 pl-3 pr-7 text-xs"
              >
                <option value="">All genres</option>
                {#if genre && !genres.some((g) => g.label === genre)}
                  <option value={genre}>{genre}</option>
                {/if}
                {#each genres as g (g.label)}
                  <option value={g.label}>{g.label} ({g.count})</option>
                {/each}
              </select>
            </div>
          {/if}

          <form onsubmit={submitTag} class="min-w-[170px] sm:col-span-2 md:w-52 md:col-span-1">
            <label for="shelf-tag" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">
              Tag (exact)
            </label>
            <div class="flex items-center gap-1.5">
              <div class="relative flex min-w-0 flex-1 items-center">
                <input
                  id="shelf-tag"
                  name="tag"
                  type="text"
                  bind:value={tagDraft}
                  oninput={onTagInput}
                  placeholder="Exact tag…"
                  class="input-field min-h-11 w-full py-2 pl-3 text-xs {tagDraft || tag ? 'pr-11' : 'pr-3'}"
                />
                {#if tagDraft || tag}
                  <button
                    type="button"
                    onclick={clearTag}
                    aria-label="Clear tag filter"
                    class="absolute right-0 flex h-11 w-11 items-center justify-center rounded-r-[10px]"
                    style="color: var(--ink-muted);"
                  >
                    <svg class="h-3.5 w-3.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                      <path d="M6 18 18 6M6 6l12 12" />
                    </svg>
                  </button>
                {/if}
              </div>
              <button
                type="submit"
                class="btn-secondary min-h-11 shrink-0 rounded-[10px] px-3 text-xs font-semibold"
              >
                Apply
              </button>
            </div>
          </form>

          {#if filter !== 'up_next'}
            <div class="min-w-[155px]">
              <label for="shelf-sort" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">
                Sort
              </label>
              <select
                id="shelf-sort"
                name="sort"
                value={sort}
                onchange={(e) => updateFilters({ sort: e.currentTarget.value as ShelfSort }, 'push')}
                class="input-field min-h-11 w-full py-2 pl-3 pr-7 text-xs"
              >
                <option value="updated">Recently updated</option>
                <option value="title">Title (A–Z)</option>
                <option value="author">Author (A–Z)</option>
                <option value="rating">Highest rated</option>
                <option value="finished">Recently finished</option>
              </select>
            </div>
          {/if}
        </div>
      </div>

      <!-- Status and format filter pills -->
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div
          role="group"
          aria-label="Reading and ownership status"
          class="flex gap-1.5 overflow-x-auto pb-0.5 md:flex-wrap md:overflow-visible"
        >
          {#each filterOptions as opt (opt.value)}
            <button
              type="button"
              onclick={() => updateFilters({ filter: opt.value }, 'push')}
              aria-pressed={filter === opt.value}
              class="min-h-11 shrink-0 rounded-full border px-4 py-1 text-xs font-medium transition-colors"
              style={filter === opt.value
                ? 'background-color: var(--pine); color: var(--pine-on); border-color: var(--pine);'
                : 'background-color: transparent; color: var(--ink-body); border-color: var(--border);'}
            >
              {opt.label}
            </button>
          {/each}
        </div>

        <div
          role="group"
          aria-label="Owned copy format"
          class="flex shrink-0 items-center gap-1 rounded-full border p-0.5"
          style="border-color: var(--border); background-color: var(--panel);"
        >
          {#each formatOptions as opt (opt.value)}
            <button
              type="button"
              onclick={() => updateFilters({ format: opt.value }, 'push')}
              aria-pressed={format === opt.value}
              class="min-h-11 shrink-0 rounded-full px-3.5 text-xs font-medium transition-colors"
              style={format === opt.value
                ? 'background-color: var(--pine); color: var(--pine-on);'
                : 'background-color: transparent; color: var(--ink-body);'}
            >
              {opt.label}
            </button>
          {/each}
        </div>
      </div>

      <!-- Active named filter chips -->
      {#if hasChipFilters}
        <div class="flex flex-wrap items-center gap-1.5 pt-0.5" aria-label="Active filters">
          {#if q}
            <button
              type="button"
              onclick={clearSearch}
              class="touch-target inline-flex min-h-11 items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium"
              style="border-color: var(--border-strong); color: var(--ink-body);"
              aria-label={`Clear search filter ${q}`}
            >
              <span>Search: “{q}”</span>
              <svg class="h-3.5 w-3.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 18 18 6M6 6l12 12" /></svg>
            </button>
          {/if}
          {#if authorId}
            <button
              type="button"
              onclick={() => updateFilters({ author: '' }, 'push')}
              class="touch-target inline-flex min-h-11 items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium"
              style="border-color: var(--border-strong); color: var(--ink-body);"
              aria-label={`Clear author filter ${authorChipLabel}`}
            >
              <span>Author: <span class="font-serif-editorial">{authorChipLabel}</span></span>
              <svg class="h-3.5 w-3.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 18 18 6M6 6l12 12" /></svg>
            </button>
          {/if}
          {#if genre}
            <button
              type="button"
              onclick={() => updateFilters({ genre: '' }, 'push')}
              class="touch-target inline-flex min-h-11 items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium"
              style="border-color: var(--border-strong); color: var(--ink-body);"
              aria-label={`Clear genre filter ${genre}`}
            >
              <span>Genre: {genre}</span>
              <svg class="h-3.5 w-3.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 18 18 6M6 6l12 12" /></svg>
            </button>
          {/if}
          {#if tag}
            <button
              type="button"
              onclick={clearTag}
              class="touch-target inline-flex min-h-11 items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium"
              style="border-color: var(--border-strong); color: var(--ink-body);"
              aria-label={`Clear tag filter ${tag}`}
            >
              <span>Tag: {tag}</span>
              <svg class="h-3.5 w-3.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 18 18 6M6 6l12 12" /></svg>
            </button>
          {/if}
          {#if activeChipCount > 1}
            <button
              type="button"
              onclick={clearAllFilters}
              class="touch-target min-h-11 px-2 text-xs font-semibold underline"
              style="color: var(--pine-ink);"
            >
              Clear all
            </button>
          {/if}
        </div>
      {/if}
    </div>
  </section>

  {#if queueFiltered}
    <div class="flex flex-wrap items-center justify-between gap-2 border-b pb-3 text-xs" style="border-color: var(--border); color: var(--ink-muted);">
      <p>Showing a read-only filtered Up Next view. Clear the search, format, author, genre, or tag filter to reorder your full queue.</p>
      <button type="button" onclick={clearQueueFilters} class="touch-target min-h-11 font-semibold underline" style="color: var(--pine-ink);">
        Clear filters to reorder
      </button>
    </div>
  {/if}

  <!-- Cover wall / Up Next queue -->
  {#if loadError}
    <div role="alert" class="rounded-xl border px-4 py-5" style="background-color: var(--danger-soft); border-color: var(--danger); color: var(--danger);">
      <p class="text-sm font-semibold">Could not load your shelf</p>
      <p class="mt-1 text-xs">{loadError}</p>
      <button type="button" onclick={() => void loadWorks(0)} class="btn-secondary touch-target mt-3 min-h-11 rounded-lg px-4 py-2 text-xs font-semibold">
        Retry
      </button>
    </div>
  {:else if loading && works.length === 0}
    {#if queueMode}
      <div class="divide-y border-y" style="border-color: var(--border);" aria-busy="true">
        <span class="sr-only" role="status">Loading your Up Next queue…</span>
        {#each Array(5) as _}
          <div class="flex items-center gap-3 py-3" style="border-color: var(--border);">
            <Skeleton class="h-4 w-8" />
            <Skeleton class="h-11 w-11 rounded-lg" />
            <Skeleton class="aspect-[2/3] w-10" />
            <div class="flex-1 space-y-2">
              <Skeleton class="h-3.5 w-1/2" />
              <Skeleton class="h-3 w-1/3" />
            </div>
          </div>
        {/each}
      </div>
    {:else}
      <div class="grid grid-cols-2 gap-x-5 gap-y-8 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6" aria-busy="true">
        <span class="sr-only" role="status">Loading your shelf…</span>
        {#each Array(12) as _}
          <div class="space-y-2.5">
            <Skeleton class="aspect-[2/3] w-full" />
            <Skeleton class="h-3.5 w-4/5" />
            <Skeleton class="h-3 w-3/5" />
          </div>
        {/each}
      </div>
    {/if}
  {:else if queueMode && works.length === 0}
    <div class="rounded-2xl border border-dashed px-6 py-16 text-center" style="border-color: var(--border-strong);">
      <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">Your Up Next queue is empty</p>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">Browse TBR or All books and add a title to Up Next from its details.</p>
      <div class="mt-4 flex flex-wrap justify-center gap-2">
        <button type="button" onclick={() => updateFilters({ filter: 'tbr' }, 'push')} class="btn-secondary min-h-11 rounded-xl px-4 py-2 text-sm font-medium">Browse TBR</button>
        <button type="button" onclick={() => updateFilters({ filter: 'all' }, 'push')} class="btn-secondary min-h-11 rounded-xl px-4 py-2 text-sm font-medium">Browse all books</button>
      </div>
    </div>
  {:else if queueMode}
    <UpNextQueue {works} {onSelectWork} onChanged={(w) => { works = w; total = w.length; }} />
  {:else if works.length === 0 && hasActiveFilters}
    <div class="rounded-2xl border border-dashed px-6 py-16 text-center" style="border-color: var(--border-strong);">
      <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">No books match these filters</p>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">Try adjusting or clearing your search, status, format, genre, author, or tag filters.</p>
      <button type="button" onclick={clearAllFilters} class="btn-secondary touch-target mt-4 min-h-11 rounded-xl px-4 py-2 text-sm font-semibold">
        Clear all filters
      </button>
    </div>
  {:else if works.length === 0}
    <div class="rounded-2xl border border-dashed px-6 py-16 text-center" style="border-color: var(--border-strong);">
      <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">Nothing on this shelf yet</p>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">Add a book manually or import a StoryGraph or Goodreads CSV export to populate your cover wall.</p>
      <button type="button" onclick={onOpenAdd} class="btn-primary touch-target mt-4 min-h-11 rounded-xl px-4 py-2 text-sm font-semibold">+ Add your first book</button>
    </div>
  {:else}
    <div class="grid grid-cols-2 gap-x-5 gap-y-8 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6">
      {#each works as work (work.id)}
        <article class="group relative flex flex-col">
          <button
            type="button"
            onclick={() => onSelectWork(work.id)}
            class="flex w-full flex-col rounded-[6px] text-left"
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
                {#if work.up_next_position}
                  <span class="font-mono-meta rounded-full px-2 py-0.5 text-[10px] font-semibold tabular-nums" style="background-color: var(--brass-soft); color: var(--brass-ink);">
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
                  <span
                    class="font-mono-meta inline-flex items-center gap-0.5 text-[11px] font-semibold tabular-nums"
                    style="color: var(--brass-ink);"
                    aria-label={`Rated ${formatRating(work.user_rating)} out of 5`}
                  >
                    <svg class="h-3 w-3 shrink-0" style="color: var(--brass);" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
                      <path d="M11.48 3.499a.562.562 0 0 1 1.04 0l2.125 5.111a.563.563 0 0 0 .475.345l5.518.442c.499.04.701.663.321.988l-4.204 3.602a.563.563 0 0 0-.182.557l1.285 5.385a.562.562 0 0 1-.84.61l-4.725-2.885a.562.562 0 0 0-.586 0L6.982 20.54a.562.562 0 0 1-.84-.61l1.285-5.386a.562.562 0 0 0-.182-.557l-4.204-3.602a.562.562 0 0 1 .321-.988l5.518-.442a.563.563 0 0 0 .475-.345L11.48 3.5Z" />
                    </svg>
                    {formatRating(work.user_rating)}
                  </span>
                {/if}
              </div>
            </div>
          </button>
          <AudiobookIndicator
            title={work.title}
            ownedFormats={work.owned_formats}
            audiobookshelfUrl={work.audiobookshelf_url}
          />
        </article>
      {/each}
    </div>

    <!-- Pagination controls -->
    {#if canLoadMore || loadMoreError}
      <div class="flex flex-col items-center gap-3 border-t pt-6" style="border-color: var(--border);">
        {#if loadMoreError}
          <div role="alert" class="flex flex-wrap items-center justify-center gap-3 rounded-xl border px-4 py-3 text-xs" style="background-color: var(--danger-soft); border-color: var(--danger); color: var(--danger);">
            <span>Could not load more books: {loadMoreError}</span>
            <button type="button" onclick={() => void loadWorks(works.length)} class="btn-secondary touch-target min-h-11 rounded-lg px-3.5 text-xs font-semibold">
              Retry
            </button>
          </div>
        {/if}
        {#if canLoadMore}
          <p class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">
            Showing {works.length} of {total} {total === 1 ? 'book' : 'books'}
          </p>
          <button
            type="button"
            disabled={loadingMore}
            onclick={() => void loadWorks(works.length)}
            class="btn-secondary touch-target min-h-11 rounded-xl px-5 py-2.5 text-sm font-semibold"
          >
            {loadingMore ? 'Loading more…' : `Load more (${remainingCount} remaining)`}
          </button>
        {/if}
      </div>
    {:else if total > SHELF_PAGE_SIZE}
      <p class="font-mono-meta border-t pt-5 text-center text-xs tabular-nums" style="border-color: var(--border); color: var(--ink-muted);">
        Showing all {total} books
      </p>
    {/if}
  {/if}
</div>

<BuyBackStepper
  open={buybackOpen}
  filters={buybackSnapshot}
  filterSummary={buybackSummary}
  triggerEl={buybackTrigger}
  onClose={() => { buybackOpen = false; }}
/>
