<script lang="ts">
  import { tick, untrack } from 'svelte';
  import Skeleton from './Skeleton.svelte';
  import BookCover from './BookCover.svelte';
  import AudiobookIndicator from './AudiobookIndicator.svelte';
  import UpNextQueue from './UpNextQueue.svelte';
  import UpNextToggle from './UpNextToggle.svelte';
  import CatalogSearchField from './CatalogSearchField.svelte';
  import CatalogMatches from './CatalogMatches.svelte';
  import ShelfStructuredFilters from './ShelfStructuredFilters.svelte';
  import { api } from '../lib/api';
  import { createPendingFocusRestore, lockBodyScroll } from '../lib/dialog.mjs';
  import { confirmer } from '../lib/feedback.mjs';
  import { formatRating, statusLabel } from '../lib/format.mjs';
  import { effectiveTbrSort, isWishlistFilters } from '../lib/route.mjs';
  import {
    SEARCH_DEBOUNCE_MS,
    SHELF_PAGE_SIZE,
    addFilterListValue,
    buildFacetUrl,
    applyShelfFilterPatch,
    buildImpressionSelectorsState,
    buildMultiGenreSelectorState,
    buildMultiTagSelectorState,
    buildShelfFilterState,
    buildWorksUrl,
    canStartShelfAppend,
    checkHandoffLabel,
    resolveCheckHandoff,
    createDebouncer,
    defaultSortLabel,
    emptyImpressionFacets,
    fetchWorksUpTo,
    formatShelfCount,
    hasActiveShelfFilters,
    hasMoreWorks,
    loadImpressionFacets,
    loadPersonalTags,
    mergeWorksPage,
    normalizeGenreKey,
    normalizeTagKey,
    removeFilterListValue,
    resolveAuthorName,
    shelfOwnershipLabel,
    shelfReadingStateLabel,
    shelfRefreshTarget,
    tbrEmptyState,
    TBR_SORT_OPTIONS,
    validateStructuredFilters
  } from '../lib/shelf.mjs';
  import { degradedSearchNotice } from '../lib/embeddings.mjs';
  import { createLatestRequest, runLatest } from '../lib/stats.mjs';
  import { applyQueuePositions, canReorderUpNext, compactAfterRemoval, formatUpNextBadge } from '../lib/upNext.mjs';
  import type {
    AuthorListItem,
    GenreCount,
    ImpressionFacetsResponse,
    ImpressionFilters,
    LabelCount,
    ShelfFilters,
    ShelfLengthBucket,
    ShelfOwnership,
    ShelfRatedFilter,
    ShelfReadingState,
    ShelfSort,
    UpNextResponse,
    WorksResponse,
    WorkSummary
  } from '../lib/types';

  type FormatFilterOption = 'all' | 'physical' | 'ebook' | 'audiobook';
  type ProviderFilterOption = 'all' | 'kindle';
  type ShelfFilterPatch = Partial<Omit<ShelfFilters, 'format'>> & {
    format?: FormatFilterOption;
    provider?: ProviderFilterOption;
  };

  interface Props {
    q: string;
    title: string;
    authorName: string;
    ownership: ShelfOwnership;
    readingState: ShelfReadingState;
    format: FormatFilterOption;
    provider?: ProviderFilterOption;
    sort: ShelfSort;
    genre: string[];
    authorId: string;
    tag: string[];
    seriesId: string;
    seriesName: string;
    length: ShelfLengthBucket;
    minPages: string;
    maxPages: string;
    minDurationMinutes: string;
    maxDurationMinutes: string;
    minRating: string;
    maxRating: string;
    rated: ShelfRatedFilter;
    mood: string;
    pace: string;
    worked: string;
    dragged: string;
    dnfReason: string;
    keep: string;
    refreshTick: number;
    variant?: 'shelf' | 'tbr';
    onFiltersChange: (next: ShelfFilters, mode?: 'push' | 'replace') => void;
    onSelectWork: (id: string) => void;
    onSelectAuthor: (id: string) => void;
    onOpenSeries: (series: { id: string; name: string }) => void;
    onOpenAdd: () => void;
    onCheckQuery?: (q: string) => void;
  }
  let {
    q,
    title,
    authorName,
    ownership,
    readingState,
    format,
    provider = 'all',
    sort,
    genre,
    authorId,
    tag,
    seriesId,
    seriesName,
    length,
    minPages,
    maxPages,
    minDurationMinutes,
    maxDurationMinutes,
    minRating,
    maxRating,
    rated,
    mood,
    pace,
    worked,
    dragged,
    dnfReason,
    keep,
    refreshTick,
    variant = 'shelf',
    onFiltersChange,
    onSelectWork,
    onSelectAuthor,
    onOpenSeries,
    onOpenAdd,
    onCheckQuery
  }: Props = $props();

  let works = $state<WorkSummary[]>([]);
  let total = $state(0);
  let searchNotice = $state('');
  let loading = $state(true);
  let loadingMore = $state(false);
  let refreshing = $state(false);
  let loadError = $state('');
  let loadMoreError = $state('');
  let refreshError = $state('');

  let searchDraft = $state('');
  let filtersOpen = $state(false);
  let filtersTriggerEl = $state<HTMLButtonElement | null>(null);
  let filtersPanelEl = $state<HTMLDivElement | null>(null);
  let filtersDesktopStyle = $state('');
  let genres = $state<GenreCount[]>([]);
  let genresLoading = $state(true);
  let genresLoaded = $state(false);
  let genreError = $state('');
  let authors = $state<AuthorListItem[]>([]);
  let authorsLoading = $state(true);
  let authorError = $state('');
  let tagState = $state<{ tags: LabelCount[]; loading: boolean; loaded: boolean; error: string }>({
    tags: [],
    loading: true,
    loaded: false,
    error: ''
  });
  let impressionState = $state<{ facets: ImpressionFacetsResponse; loading: boolean; loaded: boolean; error: string }>({
    facets: emptyImpressionFacets() as ImpressionFacetsResponse,
    loading: true,
    loaded: false,
    error: ''
  });

  const worksLatest = createLatestRequest();
  const genresLatest = createLatestRequest();
  const authorsLatest = createLatestRequest();
  const tagsLatest = createLatestRequest();
  const impressionFacetsLatest = createLatestRequest();

  let prevRouteKey = '';

  const searchDebouncer = createDebouncer((nextQ: string) => {
    if (nextQ !== q) {
      commitFilters({ q: nextQ }, 'replace');
    }
  }, SEARCH_DEBOUNCE_MS);

  let isTbr = $derived(variant === 'tbr');
  let tbrEmpty = $derived(tbrEmptyState({ q, ownership, format, provider, genre, tag }));
  let checkLabel = $derived(onCheckQuery && q.trim() ? checkHandoffLabel(resolveCheckHandoff(q, searchDraft).query) : '');
  let isWishlist = $derived(isWishlistFilters({ ownership, reading_state: readingState }));
  let impressionFilters = $derived({ mood, pace, worked, dragged, dnf_reason: dnfReason, keep });
  let structuredFilters = $derived({
    title,
    author_name: authorName,
    length,
    min_pages: minPages,
    max_pages: maxPages,
    min_duration_minutes: minDurationMinutes,
    max_duration_minutes: maxDurationMinutes,
    min_rating: minRating,
    max_rating: maxRating,
    rated
  });
  let structuredErrors = $derived(validateStructuredFilters(structuredFilters));
  let queueMode = $derived(
    canReorderUpNext({
      ownership,
      reading_state: readingState,
      format,
      query: q,
      authorId,
      genre,
      tag,
      seriesId,
      ...structuredFilters,
      ...impressionFilters
    })
  );
  let queueFiltered = $derived(readingState === 'up_next' && !queueMode);
  let hasActiveFilters = $derived(
    hasActiveShelfFilters({
      q,
      ownership,
      reading_state: readingState,
      format,
      provider,
      genre,
      author: authorId,
      tag,
      series: seriesId,
      ...structuredFilters,
      ...impressionFilters
    })
  );
  let activeAuthorName = $derived(resolveAuthorName(authors, authorId));
  let authorChipLabel = $derived(
    activeAuthorName || (authorsLoading ? 'Loading…' : 'Selected author')
  );
  let genreView = $derived(
    buildMultiGenreSelectorState({ genres, activeGenres: genre, loading: genresLoading, loaded: genresLoaded, error: genreError })
  );
  let tagView = $derived(buildMultiTagSelectorState({ ...tagState, activeTags: tag }));
  let impressionView = $derived(buildImpressionSelectorsState({ ...impressionState, filters: impressionFilters }));
  let visibleImpressionSelectors = $derived(
    impressionView.selectors.filter((sel) => sel.options.length > 0 || Boolean(sel.activeValue) || sel.status === 'error')
  );
  let showGenreSelect = $derived(genresLoading || Boolean(genreError) || genres.length > 0 || genre.length > 0);
  let showTagSelect = $derived(tagState.loading || Boolean(tagState.error) || tagState.tags.length > 0 || tag.length > 0);
  let filterState = $derived(
    buildShelfFilterState({
      q,
      ownership: isTbr ? 'all' : ownership,
      reading_state: isTbr ? 'all' : readingState,
      format,
      provider,
      sort,
      genre,
      genreLabels: genreView.labelByKey,
      genreUnavailable: genreView.unavailableMap,
      authorId,
      authorLabel: authorChipLabel,
      seriesId,
      seriesLabel: seriesName || seriesId,
      tag,
      tagLabels: tagView.labelByKey,
      tagUnavailable: tagView.unavailableMap,
      ...structuredFilters,
      ...impressionFilters,
      impressionUnavailable: impressionView.unavailable
    })
  );
  let countLabel = $derived(formatShelfCount(works.length, total, { queueMode, loading, error: loadError, variant }));
  let canLoadMore = $derived(!queueMode && !loading && !loadError && hasMoreWorks(works.length, total));
  let remainingCount = $derived(Math.max(0, total - works.length));

  function commitFilters(patch: ShelfFilterPatch, mode: 'push' | 'replace' = 'push') {
    const next = applyShelfFilterPatch(
      {
        q: searchDraft.trim(),
        ownership,
        reading_state: readingState,
        format,
        provider,
        sort,
        genre,
        author: authorId,
        tag,
        series: seriesId,
        ...structuredFilters,
        ...impressionFilters
      },
      patch
    );
    onFiltersChange(next as ShelfFilters, mode);
  }

  function updateFilters(patch: ShelfFilterPatch, mode: 'push' | 'replace' = 'push') {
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

  function checkQuery() {
    searchDebouncer.cancel();
    const handoff = resolveCheckHandoff(q, searchDraft);
    if (handoff.commit !== null) commitFilters({ q: handoff.commit }, 'replace');
    onCheckQuery?.(handoff.query);
  }

  function clearSearch() {
    searchDebouncer.cancel();
    searchDraft = '';
    if (q !== '') {
      commitFilters({ q: '' }, 'replace');
    }
  }

  function dismissChip(chip: (typeof filterState.chips)[number]) {
    if (chip.key === 'q') {
      clearSearch();
      return;
    }
    updateFilters(chip.clearPatch as Partial<ShelfFilters>, chip.mode as 'push' | 'replace');
  }

  function toggleWishlist() {
    if (isWishlist) {
      updateFilters({ ownership: 'all', reading_state: 'all' }, 'push');
    } else {
      updateFilters({ ownership: 'not_owned', reading_state: 'tbr' }, 'push');
    }
  }

  function resetPanelFilters() {
    const clearImpressions: ImpressionFilters = { mood: '', pace: '', worked: '', dragged: '', dnf_reason: '', keep: '' };
    updateFilters(
      {
        title: '',
        author_name: '',
        ownership: 'all',
        reading_state: 'all',
        format: 'all',
        provider: 'all',
        genre: [],
        tag: [],
        sort: '',
        length: '',
        min_pages: '',
        max_pages: '',
        min_duration_minutes: '',
        max_duration_minutes: '',
        min_rating: '',
        max_rating: '',
        rated: '',
        ...clearImpressions
      },
      'push'
    );
  }

  function clearAllFilters() {
    searchDebouncer.cancel();
    searchDraft = '';
    commitFilters(
      (isTbr ? { ...filterState.resetPatch, ownership } : filterState.resetPatch) as ShelfFilters,
      'push'
    );
  }

  function clearQueueFilters() {
    searchDebouncer.cancel();
    searchDraft = '';
    commitFilters({ ...(filterState.resetPatch as ShelfFilters), reading_state: 'up_next' }, 'push');
  }

  function updateFiltersAnchor() {
    if (typeof window === 'undefined' || window.innerWidth < 768 || !filtersTriggerEl) {
      filtersDesktopStyle = '';
      return;
    }
    const r = filtersTriggerEl.getBoundingClientRect();
    const top = Math.max(8, Math.round(r.bottom + 8));
    const right = Math.max(16, Math.round(window.innerWidth - r.right));
    const maxH = Math.max(240, window.innerHeight - top - 16);
    filtersDesktopStyle = `top: ${top}px; right: ${right}px; max-height: ${maxH}px;`;
  }

  $effect(() => {
    if (!filtersOpen || typeof window === 'undefined') return;
    const isMobile = window.matchMedia('(max-width: 767px)').matches;
    const unlockScroll = isMobile ? lockBodyScroll() : null;
    updateFiltersAnchor();
    const onResize = () => updateFiltersAnchor();
    window.addEventListener('resize', onResize);
    return () => {
      unlockScroll?.();
      window.removeEventListener('resize', onResize);
    };
  });

  async function toggleFilters(e: MouseEvent) {
    filtersOpen = !filtersOpen;
    if (filtersOpen) {
      updateFiltersAnchor();
      await tick();
      if (e.detail === 0) {
        filtersPanelEl?.querySelector<HTMLElement>('[data-filters-first]')?.focus({ preventScroll: true });
      } else {
        filtersPanelEl?.focus({ preventScroll: true });
      }
    }
  }

  function closeFilters(restoreFocus = false) {
    if (!filtersOpen) return;
    filtersOpen = false;
    if (restoreFocus) {
      void tick().then(() => {
        filtersTriggerEl?.focus({ preventScroll: true });
      });
    }
  }

  function onWindowKeydownCapture(e: KeyboardEvent) {
    if (e.key === 'Escape' && filtersOpen && !e.defaultPrevented && !confirmer.current()) {
      e.preventDefault();
      e.stopPropagation();
      closeFilters(true);
    }
  }

  function loadMoreSentinel(node: HTMLElement) {
    if (typeof IntersectionObserver === 'undefined') return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting) && canLoadMore && !loadingMore && !loadMoreError && !refreshing) {
          void loadWorks(works.length);
        }
      },
      { rootMargin: '400px 0px' }
    );
    observer.observe(node);
    return () => observer.disconnect();
  }

  function loadWorks(offset: number, { preserveExisting = false }: { preserveExisting?: boolean } = {}) {
    const isReset = offset <= 0;
    const inPlace = isReset && preserveExisting;
    if (!isReset && !canStartShelfAppend({ queueMode, loading, loadingMore, refreshing, loadError, loadedCount: works.length, total })) {
      return;
    }
    const filtersSnapshot = {
      q,
      ownership,
      reading_state: isTbr ? 'tbr' : readingState,
      format,
      provider,
      sort: isTbr ? effectiveTbrSort(sort, q) : sort,
      genre,
      authorId,
      tag,
      seriesId,
      ...structuredFilters,
      ...impressionFilters
    };
    const isQueue = canReorderUpNext({ ...filtersSnapshot, query: filtersSnapshot.q });
    const targetCount = shelfRefreshTarget(works.length);
    let pageNotice = '';

    return runLatest(
      worksLatest,
      async (signal) => {
        if (isQueue && isReset) {
          return api<UpNextResponse>('/api/v1/up-next', { signal });
        }
        if (inPlace) {
          return fetchWorksUpTo(
            filtersSnapshot,
            targetCount,
            async (url: string, opts?: RequestInit) => {
              const page = await api<WorksResponse>(url, opts);
              pageNotice ||= degradedSearchNotice(page);
              return page;
            },
            { signal }
          );
        }
        const url = buildWorksUrl({
          ...filtersSnapshot,
          limit: SHELF_PAGE_SIZE,
          offset
        });
        return api<WorksResponse>(url, { signal });
      },
      {
        onStart: () => {
          if (inPlace) {
            refreshing = true;
            loadingMore = false;
            loadError = '';
            loadMoreError = '';
            refreshError = '';
          } else if (isReset) {
            refreshing = false;
            works = [];
            total = 0;
            loading = true;
            loadingMore = false;
            loadError = '';
            loadMoreError = '';
            refreshError = '';
          } else {
            loadingMore = true;
            loadMoreError = '';
          }
        },
        onSuccess: (res) => {
          const restoreDetached = inPlace ? createPendingFocusRestore() : null;
          works = mergeWorksPage(works, res.works, offset);
          if (inPlace) searchNotice = pageNotice;
          else if (isReset) searchNotice = degradedSearchNotice(res);
          total = Number.isFinite(res.total) ? res.total : works.length;
          if (restoreDetached) {
            void tick().then(restoreDetached);
          }
        },
        onError: (err) => {
          const msg = err instanceof Error ? err.message : 'Could not load your shelf';
          if (inPlace && works.length > 0) {
            refreshError = msg;
          } else if (isReset) {
            loadError = msg;
          } else {
            loadMoreError = msg;
          }
        },
        onSettled: () => {
          if (inPlace) {
            refreshing = false;
          }
          if (isReset) {
            loading = false;
          } else {
            loadingMore = false;
          }
        }
      }
    );
  }

  // TBR facets are scoped to the caller's TBR books (and current ownership) so selectors never offer read-only labels.
  function facetScope() {
    return isTbr ? { reading_state: 'tbr', ownership } : {};
  }

  function fetchGenres() {
    return runLatest(
      genresLatest,
      (signal) => api<{ genres: GenreCount[] }>(buildFacetUrl('genres', facetScope()), { signal }),
      {
        onStart: () => {
          genresLoading = true;
        },
        onSuccess: (gr) => {
          genres = gr.genres;
          genresLoaded = true;
          genreError = '';
        },
        onError: (err) => {
          genres = [];
          genresLoaded = false;
          genreError = err instanceof Error ? err.message : 'Could not load genres';
        },
        onSettled: () => {
          genresLoading = false;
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

  function fetchTags() {
    return loadPersonalTags(
      tagsLatest,
      (signal: AbortSignal) => api<{ tags: LabelCount[] }>(buildFacetUrl('tags', facetScope()), { signal, cache: 'no-store' }),
      (next: { tags: LabelCount[]; loading: boolean; loaded: boolean; error: string }) => {
        tagState = next;
      }
    );
  }

  function fetchImpressionFacets() {
    return loadImpressionFacets(
      impressionFacetsLatest,
      (signal: AbortSignal) => api<ImpressionFacetsResponse>('/api/v1/impression-facets', { signal, cache: 'no-store' }),
      (next: { facets: ImpressionFacetsResponse; loading: boolean; loaded: boolean; error: string }) => {
        impressionState = next;
      }
    );
  }

  // Cancel pending live search drafts and sync inputs whenever the route changes (including back/forward).
  $effect(() => {
    const routeKey = JSON.stringify([q, ownership, readingState, format, provider, sort, genre, authorId, tag, seriesId, mood, pace, worked, dragged, dnfReason, keep, title, authorName, length, minPages, maxPages, minDurationMinutes, maxDurationMinutes, minRating, maxRating, rated]);
    if (routeKey !== prevRouteKey) {
      const isFirst = prevRouteKey === '';
      prevRouteKey = routeKey;
      searchDebouncer.cancel();
      if (isFirst) {
        searchDraft = q;
      } else {
        untrack(() => {
          if (searchDraft.trim() !== q) searchDraft = q;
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
      tagsLatest.cancel();
      impressionFacetsLatest.cancel();
    };
  });

  $effect(() => {
    void refreshTick;
    void (isTbr ? ownership : '');
    untrack(() => {
      void fetchGenres();
      void fetchTags();
      if (!isTbr) {
        void fetchAuthors();
        void fetchImpressionFacets();
      }
    });
  });

  let prevQueryKey = '';
  let prevRefreshTick = untrack(() => refreshTick);

  $effect(() => {
    const queryKey = JSON.stringify([q, ownership, readingState, format, provider, sort, genre, authorId, tag, seriesId, mood, pace, worked, dragged, dnfReason, keep, title, authorName, length, minPages, maxPages, minDurationMinutes, maxDurationMinutes, minRating, maxRating, rated, queueMode]);
    const tickChanged = refreshTick !== prevRefreshTick;
    const queryChanged = queryKey !== prevQueryKey;
    prevQueryKey = queryKey;
    prevRefreshTick = refreshTick;
    if (!queryChanged && !tickChanged) return;
    const preserveExisting = !queryChanged && tickChanged;
    untrack(() => {
      void loadWorks(0, { preserveExisting });
    });
  });

  function handleUpNextChange(
    change: { kind: 'added'; queue: WorkSummary[] } | { kind: 'removed'; workId: string; position: number }
  ) {
    works = (
      change.kind === 'added'
        ? applyQueuePositions(works, change.queue)
        : compactAfterRemoval(works, change.workId, change.position)
    ) as WorkSummary[];
  }

  function statusStyle(status: string) {
    switch (status) {
      case 'tbr': return 'background-color: var(--brass-soft); color: var(--brass-ink);';
      case 'reading': return 'background-color: var(--reading-soft); color: var(--reading);';
      case 'read': return 'background-color: var(--read-soft); color: var(--read);';
      case 'dnf': return 'background-color: var(--dnf-soft); color: var(--dnf);';
      default: return 'background-color: var(--panel); color: var(--ink-muted);';
    }
  }

  const ownershipOptions: { value: ShelfOwnership; label: string }[] = [
    { value: 'all', label: shelfOwnershipLabel('all') },
    { value: 'owned', label: shelfOwnershipLabel('owned') },
    { value: 'not_owned', label: shelfOwnershipLabel('not_owned') }
  ];

  const readingStateOptions: { value: ShelfReadingState; label: string }[] = [
    { value: 'all', label: shelfReadingStateLabel('all') },
    { value: 'unread', label: shelfReadingStateLabel('unread') },
    { value: 'tbr', label: shelfReadingStateLabel('tbr') },
    { value: 'up_next', label: shelfReadingStateLabel('up_next') },
    { value: 'reading', label: shelfReadingStateLabel('reading') },
    { value: 'read', label: shelfReadingStateLabel('read') },
    { value: 'dnf', label: shelfReadingStateLabel('dnf') }
  ];

  const tbrOwnershipOptions: { value: ShelfOwnership; label: string }[] = [
    { value: 'all', label: 'All' },
    { value: 'owned', label: 'Owned' },
    { value: 'not_owned', label: 'Wishlist' }
  ];

  const formatOptions: { value: FormatFilterOption; label: string }[] = [
    { value: 'all', label: 'All' },
    { value: 'physical', label: 'Physical' },
    { value: 'ebook', label: 'Ebook' },
    { value: 'audiobook', label: 'Audio' }
  ];

  const providerOptions: { value: ProviderFilterOption; label: string }[] = [
    { value: 'all', label: 'All' },
    { value: 'kindle', label: 'Kindle' }
  ];
</script>

<svelte:window onkeydowncapture={onWindowKeydownCapture} />

<header class="page-header sr-only md:not-sr-only md:mb-4">
  <div>
    <h1 class="page-title">
      {isTbr ? 'TBR' : 'Your Shelf'}
    </h1>
    <p class="page-subtitle tabular-nums md:mt-1" aria-live="polite">
      <span class={loading || loadError ? '' : 'font-mono-meta'}>{countLabel}</span>
    </p>
  </div>
</header>

<div class="space-y-3 md:space-y-4">

  <!-- Single sticky Search & Filters bar (mobile and desktop) -->
  <section
    aria-label={isTbr ? 'TBR search' : 'Shelf search'}
    class="shelf-toolbar sticky -mx-5 border-b px-5 pb-2 sm:-mx-8 sm:px-8"
  >
    <div class="space-y-1.5">
      {#if genreError}
        <div role="alert" class="alert alert-error">
          <span>Could not load genres: {genreError}</span>
          <button type="button" onclick={() => void fetchGenres()} class="btn-quiet">Retry</button>
        </div>
      {/if}
      {#if authorError && authorId}
        <div role="alert" class="alert alert-error">
          <span>Could not resolve author name: {authorError}</span>
          <button type="button" onclick={() => void fetchAuthors()} class="btn-quiet">Retry</button>
        </div>
      {/if}
      {#if tagState.error}
        <div role="alert" class="alert alert-error">
          <span>Could not load tags: {tagState.error}</span>
          <button type="button" onclick={() => void fetchTags()} class="btn-quiet">Retry</button>
        </div>
      {/if}
      {#if impressionState.error && !isTbr}
        <div role="alert" class="alert alert-error">
          <span>Could not load impression filters: {impressionState.error}</span>
          <button type="button" onclick={() => void fetchImpressionFacets()} class="btn-quiet">Retry</button>
        </div>
      {/if}

      <div class="flex items-center gap-2 sm:gap-2.5">
        <CatalogSearchField
          bind:value={searchDraft}
          placeholder={isTbr ? 'Search your TBR…' : 'Search books…'}
          oninput={onSearchInput}
          onclear={clearSearch}
          onsubmit={submitSearch}
        />

        <button
          bind:this={filtersTriggerEl}
          type="button"
          onclick={toggleFilters}
          aria-expanded={filtersOpen}
          aria-controls="shelf-filters-panel"
          aria-haspopup="dialog"
          class="btn-secondary shrink-0 px-3 sm:px-3.5"
        >
          <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M10.5 6h9.75M10.5 6a1.5 1.5 0 1 1-3 0m3 0a1.5 1.5 0 1 0-3 0M3.75 6H7.5m3 12h9.75m-9.75 0a1.5 1.5 0 0 1-3 0m3 0a1.5 1.5 0 0 0-3 0m-3.75 0H7.5m9-6h3.75m-3.75 0a1.5 1.5 0 0 1-3 0m3 0a1.5 1.5 0 0 0-3 0m-9.75 0h9.75" />
          </svg>
          <span>Filters</span>
          {#if filterState.panelActiveCount > 0}
            <span
              class="font-mono-meta rounded-full px-1.5 py-0.5 text-xs font-semibold leading-none tabular-nums"
              style="background-color: var(--pine-soft); color: var(--pine-ink);"
            >
              {filterState.panelActiveCount}<span class="sr-only"> active</span>
            </span>
          {/if}
        </button>
      </div>
    </div>
  </section>

  <!-- Compact mobile count + single-row horizontally scrollable Applied Filters strip -->
  <div class="space-y-2 md:space-y-0 {!filterState.hasChips ? 'md:hidden' : ''}">
    <p class="text-xs tabular-nums md:hidden" style="color: var(--ink-muted);" aria-live="polite">
      <span class={loading || loadError ? '' : 'font-mono-meta'}>{countLabel}</span>
    </p>
    {#if filterState.hasChips}
      <div class="filter-chip-strip -mx-5 px-5 sm:-mx-8 sm:px-8" role="group" aria-label="Active filters">
        {#each filterState.chips as chip (chip.key)}
          <button
            type="button"
            onclick={() => dismissChip(chip)}
            class="filter-chip"
            aria-label={chip.ariaLabel}
          >
            <span>
              {chip.label}: <span class={chip.serif ? 'font-serif-editorial' : ''}>{chip.value}</span>{#if chip.unavailable} <span style="color: var(--ink-muted);">(unavailable)</span>{/if}
            </span>
            <svg class="h-3.5 w-3.5 shrink-0" style="color: var(--ink-muted);" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 18 18 6M6 6l12 12" /></svg>
          </button>
        {/each}
        {#if filterState.showClearAll}
          <button
            type="button"
            onclick={clearAllFilters}
            class="btn-quiet shrink-0 whitespace-nowrap px-2 py-1 text-xs"
          >
            Clear all
          </button>
        {/if}
      </div>
    {/if}
  </div>

  {#if checkLabel && !queueMode && works.length > 0}
    <button type="button" onclick={checkQuery} class="btn-quiet touch-target max-w-full min-h-11 text-sm whitespace-normal [overflow-wrap:anywhere]">{checkLabel}</button>
  {/if}

  {#if isTbr}
    <div role="group" aria-label="TBR ownership" class="segmented flex w-full sm:w-auto sm:inline-flex">
      {#each tbrOwnershipOptions as opt (opt.value)}
        <button
          type="button"
          onclick={() => updateFilters({ ownership: opt.value }, 'push')}
          aria-pressed={ownership === opt.value}
          class="segment-btn flex-1 px-4"
        >
          {opt.label}
        </button>
      {/each}
    </div>
  {/if}

  <!-- Unified Filters & sort overlay: bottom sheet on mobile (z-50), anchored popover on desktop -->
  {#if filtersOpen}
    <div class="fixed inset-0 z-50 flex items-end md:items-start md:justify-end">
      <button
        type="button"
        aria-label="Close filters"
        tabindex="-1"
        onclick={() => closeFilters(true)}
        class="fixed inset-0 md:bg-transparent"
        style="background-color: oklch(0.12 0.01 175 / 0.45);"
      ></button>
      <div
        bind:this={filtersPanelEl}
        id="shelf-filters-panel"
        role="dialog"
        aria-modal="true"
        aria-label="Filters and sort"
        tabindex="-1"
        style={filtersDesktopStyle}
        class="elevated relative z-10 flex max-h-[85dvh] w-full flex-col overflow-hidden rounded-t-2xl focus:outline-none md:fixed md:w-96 md:rounded-xl"
      >
        <div class="flex shrink-0 items-center justify-between gap-2 border-b px-4 py-3" style="border-color: var(--border);">
          <h2 class="subsection-heading">Filters &amp; sort</h2>
          <button
            type="button"
            onclick={() => closeFilters(true)}
            aria-label="Close filters"
            class="btn-quiet min-w-11 px-0"
          >
            <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <path d="M6 18 18 6M6 6l12 12" />
            </svg>
          </button>
        </div>

        <div class="min-h-0 flex-1 space-y-4 overflow-y-auto p-4">
          {#if !isTbr}
          <!-- 1. Reading state: wrapping pill grid (all 7 states visible with zero clipping) -->
          <div>
            <span id="shelf-reading-label" class="field-label mb-1.5 block">Reading state</span>
            <div
              role="group"
              aria-label="Reading state"
              class="flex flex-wrap gap-1.5"
            >
              {#each readingStateOptions as opt, idx (opt.value)}
                <button
                  type="button"
                  data-filters-first={idx === 0 ? '' : undefined}
                  onclick={() => updateFilters({ reading_state: opt.value }, 'push')}
                  aria-pressed={readingState === opt.value}
                  class="filter-pill"
                >
                  {opt.label}
                </button>
              {/each}
            </div>
          </div>

          <!-- 2. Ownership + Wishlist shortcut -->
          <div>
            <span id="shelf-ownership-label" class="field-label mb-1.5 block">Ownership</span>
            <div class="flex flex-wrap items-center gap-2">
              <div
                role="group"
                aria-labelledby="shelf-ownership-label"
                class="segmented flex flex-1"
              >
                {#each ownershipOptions as opt (opt.value)}
                  <button
                    type="button"
                    onclick={() => updateFilters({ ownership: opt.value }, 'push')}
                    aria-pressed={ownership === opt.value}
                    class="segment-btn flex-1 px-2"
                  >
                    {opt.label}
                  </button>
                {/each}
              </div>
              <button
                type="button"
                onclick={toggleWishlist}
                aria-pressed={isWishlist}
                class="shelf-wishlist-btn"
              >
                Wishlist
              </button>
            </div>
          </div>
          {/if}

          <!-- 3. Format (scoped to Owned) -->
          <div>
            <div class="mb-1.5 flex items-baseline justify-between gap-2">
              <span id="shelf-format-label" class="field-label">Format</span>
              <span class="text-xs" style="color: var(--ink-muted);">Owned copies</span>
            </div>
            <div
              role="group"
              aria-labelledby="shelf-format-label"
              class="segmented flex w-full"
            >
              {#each formatOptions as opt (opt.value)}
                <button
                  type="button"
                  data-filters-first={isTbr && opt.value === 'all' ? '' : undefined}
                  onclick={() => updateFilters({ format: opt.value }, 'push')}
                  aria-pressed={format === opt.value}
                  class="segment-btn flex-1 px-2"
                >
                  {opt.label}
                </button>
              {/each}
            </div>
          </div>

          <!-- 3b. Provider (scoped to Owned ebooks) -->
          <div>
            <div class="mb-1.5 flex items-baseline justify-between gap-2">
              <span id="shelf-provider-label" class="field-label">Provider</span>
              <span class="text-xs" style="color: var(--ink-muted);">Owned ebooks</span>
            </div>
            <div
              role="group"
              aria-labelledby="shelf-provider-label"
              class="segmented flex w-full"
            >
              {#each providerOptions as opt (opt.value)}
                <button
                  type="button"
                  onclick={() => updateFilters({ provider: opt.value }, 'push')}
                  aria-pressed={provider === opt.value}
                  class="segment-btn flex-1"
                >
                  {opt.label}
                </button>
              {/each}
            </div>
            {#if ownership === 'not_owned'}
              <p class="mt-1 text-xs" style="color: var(--ink-muted);">
                Choosing Physical, Ebook, Audio, or Kindle switches Ownership to Owned.
              </p>
            {/if}
          </div>

          <!-- 4. Sort -->
          {#if isTbr}
            <div>
              <label for="shelf-sort" class="field-label mb-1">Sort</label>
              <select
                id="shelf-sort"
                name="sort"
                value={sort}
                onchange={(e) => updateFilters({ sort: e.currentTarget.value as ShelfSort }, 'push')}
                class="input-field w-full"
              >
                <option value="">{defaultSortLabel(q, { variant })}</option>
                {#each TBR_SORT_OPTIONS as opt (opt.value)}
                  <option value={opt.value}>{opt.label}</option>
                {/each}
              </select>
            </div>
          {:else if readingState !== 'up_next'}
            <div>
              <label for="shelf-sort" class="field-label mb-1">
                Sort
              </label>
              <select
                id="shelf-sort"
                name="sort"
                value={sort}
                onchange={(e) => updateFilters({ sort: e.currentTarget.value as ShelfSort }, 'push')}
                class="input-field w-full"
              >
                <option value="">{defaultSortLabel(q)}</option>
                {#if q || sort === 'updated'}
                  <option value="updated">Recently updated</option>
                {/if}
                <option value="added">Date added</option>
                <option value="title">Title (A–Z)</option>
                <option value="author">Author (A–Z)</option>
                <option value="rating">Highest rated</option>
                <option value="finished">Recently finished</option>
              </select>
            </div>
          {:else}
            <p class="text-xs" style="color: var(--ink-muted);">
              Queue order applies while viewing Up Next.
            </p>
          {/if}

          <!-- Genre (multi-select, Match any) -->
          {#if showGenreSelect}
            <div>
              <div class="mb-1 flex items-baseline justify-between gap-2">
                <label for="shelf-genre" class="field-label">
                  Genre <span class="font-normal">(any)</span>
                </label>
                {#if genreView.statusMessage}
                  <span
                    id="shelf-genre-status"
                    class="truncate text-xs"
                    style={genreView.status === 'error' ? 'color: var(--danger);' : 'color: var(--ink-muted);'}
                    aria-live="polite"
                  >
                    {genreView.statusMessage}
                  </span>
                {/if}
              </div>
              {#if genreView.selectedItems.length > 0}
                <div class="mb-2 flex flex-wrap gap-1.5" role="group" aria-label="Selected genres">
                  {#each genreView.selectedItems as item (normalizeGenreKey(item.value))}
                    <button
                      type="button"
                      onclick={() => updateFilters({ genre: removeFilterListValue(genre, item.value, normalizeGenreKey) }, 'push')}
                      aria-label={item.unavailable ? `Remove unavailable genre ${item.label}` : `Remove genre ${item.label}`}
                      class="filter-pill min-h-11 gap-1.5 px-2.5 text-xs"
                      aria-pressed="true"
                    >
                      <span>{item.text}</span>
                      <svg class="h-3.5 w-3.5 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 18 18 6M6 6l12 12" /></svg>
                    </button>
                  {/each}
                </div>
              {/if}
              <select
                id="shelf-genre"
                name="genre"
                value=""
                aria-describedby={genreView.statusMessage ? 'shelf-genre-status' : undefined}
                disabled={genreView.availableOptions.length === 0}
                onchange={(e) => {
                  const picked = e.currentTarget.value;
                  e.currentTarget.value = '';
                  if (picked) {
                    updateFilters({ genre: addFilterListValue(genre, picked, normalizeGenreKey) }, 'push');
                  }
                }}
                class="input-field w-full"
              >
                <option value="">
                  {genre.length > 0 ? 'Add another genre…' : genreView.status === 'loading' ? 'Loading genres…' : 'Select genre…'}
                </option>
                {#each genreView.availableOptions as opt (opt.value)}
                  <option value={opt.value}>{opt.text}</option>
                {/each}
              </select>
            </div>
          {/if}

          <!-- Tag (multi-select, Match all; collapsed when empty) -->
          {#if showTagSelect}
            <div>
              <div class="mb-1 flex items-baseline justify-between gap-2">
                <label for="shelf-tag" class="field-label">
                  Tag <span class="font-normal">(all)</span>
                </label>
                {#if tagView.statusMessage}
                  <span
                    id="shelf-tag-status"
                    class="truncate text-xs"
                    style={tagView.status === 'error' ? 'color: var(--danger);' : 'color: var(--ink-muted);'}
                    aria-live="polite"
                  >
                    {tagView.statusMessage}
                  </span>
                {/if}
              </div>
              {#if tagView.selectedItems.length > 0}
                <div class="mb-2 flex flex-wrap gap-1.5" role="group" aria-label="Selected tags">
                  {#each tagView.selectedItems as item (normalizeTagKey(item.value))}
                    <button
                      type="button"
                      onclick={() => updateFilters({ tag: removeFilterListValue(tag, item.value, normalizeTagKey) }, 'push')}
                      aria-label={item.unavailable ? `Remove unavailable tag ${item.label}` : `Remove tag ${item.label}`}
                      class="filter-pill min-h-11 gap-1.5 px-2.5 text-xs"
                      aria-pressed="true"
                    >
                      <span>{item.text}</span>
                      <svg class="h-3.5 w-3.5 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 18 18 6M6 6l12 12" /></svg>
                    </button>
                  {/each}
                </div>
              {/if}
              <select
                id="shelf-tag"
                name="tag"
                value=""
                aria-describedby={tagView.statusMessage ? 'shelf-tag-status' : undefined}
                disabled={tagView.availableOptions.length === 0}
                onchange={(e) => {
                  const picked = e.currentTarget.value;
                  e.currentTarget.value = '';
                  if (picked) {
                    updateFilters({ tag: addFilterListValue(tag, picked, normalizeTagKey) }, 'push');
                  }
                }}
                class="input-field w-full"
              >
                <option value="">
                  {tag.length > 0 ? 'Add another tag…' : tagView.status === 'loading' ? 'Loading tags…' : 'Select tag…'}
                </option>
                {#each tagView.availableOptions as opt (opt.value)}
                  <option value={opt.value}>{opt.text}</option>
                {/each}
              </select>
            </div>
          {:else}
            <div class="flex items-baseline justify-between gap-2 border-t pt-3" style="border-color: var(--border);">
              <span class="field-label">Tags</span>
              <span class="text-xs" style="color: var(--ink-muted);">No tags indexed yet</span>
            </div>
          {/if}

          {#if !isTbr}
          <!-- Structured filters: Title, Author name, Length, Rating -->
          <ShelfStructuredFilters
            {title}
            {authorName}
            {format}
            {length}
            {minPages}
            {maxPages}
            {minDurationMinutes}
            {maxDurationMinutes}
            {minRating}
            {maxRating}
            {rated}
            validationErrors={structuredErrors}
            onPatch={updateFilters}
          />

          <!-- Personal impressions (collapsed to one line when empty) -->
          <div class="border-t pt-3" style="border-color: var(--border);">
            <div class="flex items-baseline justify-between gap-2 {visibleImpressionSelectors.length > 0 || impressionView.status === 'error' ? 'mb-2' : ''}">
              <span class="field-label">Impressions</span>
              {#if impressionView.status === 'loading'}
                <span class="text-xs" style="color: var(--ink-muted);" aria-live="polite">Loading…</span>
              {:else if impressionView.status === 'error'}
                <button
                  type="button"
                  onclick={() => void fetchImpressionFacets()}
                  class="btn-quiet px-2 text-xs"
                  style="color: var(--danger);"
                >
                  Retry
                </button>
              {:else if visibleImpressionSelectors.length === 0}
                <span class="text-xs" style="color: var(--ink-muted);">None recorded yet</span>
              {/if}
            </div>
            {#if impressionView.status === 'error'}
              <p role="alert" class="mb-2 text-xs" style="color: var(--danger);">
                Could not load impression options: {impressionView.error}
              </p>
            {/if}
            {#if visibleImpressionSelectors.length > 0}
              <div class="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                {#each visibleImpressionSelectors as sel (sel.key)}
                  <div>
                    <div class="mb-1 flex items-baseline justify-between gap-2">
                      <label for={sel.selectId} class="field-label">
                        {sel.label}
                      </label>
                      {#if sel.statusMessage}
                        <span
                          id="{sel.selectId}-status"
                          class="truncate text-xs"
                          style={sel.status === 'error' ? 'color: var(--danger);' : 'color: var(--ink-muted);'}
                          aria-live="polite"
                        >
                          {sel.statusMessage}
                        </span>
                      {/if}
                    </div>
                    <select
                      id={sel.selectId}
                      name={sel.key}
                      value={sel.selectValue}
                      aria-describedby={sel.statusMessage ? `${sel.selectId}-status` : undefined}
                      onchange={(e) => {
                        const nextValue = e.currentTarget.value;
                        if (nextValue !== sel.activeValue) {
                          updateFilters({ [sel.key]: nextValue } as Partial<ShelfFilters>, 'push');
                        }
                      }}
                      class="input-field w-full"
                    >
                      <option value={sel.clearOption.value}>{sel.clearOption.text}</option>
                      {#if sel.unavailableOption}
                        <option value={sel.unavailableOption.value} disabled>
                          {sel.unavailableOption.text}
                        </option>
                      {/if}
                      {#each sel.options as opt (opt.value)}
                        <option value={opt.value}>{opt.text}</option>
                      {/each}
                    </select>
                  </div>
                {/each}
              </div>
            {/if}
          </div>
          {/if}
        </div>

        <!-- Sticky bottom action footer (Baymard thumb-zone apply/count) -->
        <div
          class="flex shrink-0 items-center justify-between gap-3 border-t px-4 py-3 pb-[calc(0.75rem+env(safe-area-inset-bottom,0px))] md:pb-3"
          style="border-color: var(--border); background-color: var(--surface);"
        >
          {#if filterState.panelActiveCount > 0}
            <button
              type="button"
              onclick={resetPanelFilters}
              class="btn-quiet px-3 text-sm"
            >
              Reset
            </button>
          {:else}
            <span></span>
          {/if}
          <button
            type="button"
            onclick={() => closeFilters(true)}
            class="btn-primary px-5"
          >
            {loading ? 'Done' : `Show ${total} ${total === 1 ? 'book' : 'books'}`}
          </button>
        </div>
      </div>
    </div>
  {/if}

  {#if queueFiltered}
    <div class="flex flex-wrap items-center justify-between gap-2 border-b pb-3 text-xs" style="border-color: var(--border); color: var(--ink-muted);">
      <p>Showing a read-only filtered Up Next view. Clear the search, ownership, format, provider, author, series, genre, tag, title, length, rating, or impression filter to reorder your full queue.</p>
      <button type="button" onclick={clearQueueFilters} class="btn-quiet">
        Clear filters to reorder
      </button>
    </div>
  {/if}

  {#if searchNotice}
    <p role="status" class="text-xs" style="color: var(--ink-muted);">{searchNotice}</p>
  {/if}

  <CatalogMatches q={q} {refreshTick} {onSelectAuthor} {onOpenSeries} />

  <!-- Cover wall / Up Next queue -->
  {#if refreshError && works.length > 0}
    <div role="alert" class="alert alert-error">
      <span>Could not refresh shelf: {refreshError}</span>
      <button type="button" onclick={() => void loadWorks(0, { preserveExisting: true })} class="btn-secondary touch-target">
        Retry
      </button>
    </div>
  {/if}
  {#if loadError}
    <div role="alert" class="alert alert-error block">
      <p class="text-sm font-semibold">Could not load your {isTbr ? 'TBR' : 'shelf'}</p>
      <p class="mt-1 text-xs">{loadError}</p>
      <button type="button" onclick={() => void loadWorks(0)} class="btn-secondary touch-target mt-3 min-h-11">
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
        <span class="sr-only" role="status">Loading your {isTbr ? 'TBR' : 'shelf'}…</span>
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
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">Browse TBR and use + Up Next on any title, or add one from its details.</p>
      <div class="mt-4 flex flex-wrap justify-center gap-2">
        <button type="button" onclick={() => updateFilters({ ownership: 'all', reading_state: 'tbr' }, 'push')} class="btn-secondary min-h-11">Browse TBR</button>
        <button type="button" onclick={() => updateFilters({ ownership: 'all', reading_state: 'all' }, 'push')} class="btn-secondary min-h-11">Browse all books</button>
      </div>
    </div>
  {:else if queueMode}
    <UpNextQueue {works} {onSelectWork} onChanged={(w) => { works = w; total = w.length; }} />
  {:else if isTbr && works.length === 0}
    <div class="rounded-2xl border border-dashed px-6 py-16 text-center" style="border-color: var(--border-strong);">
      <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">{tbrEmpty.title}</p>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">{tbrEmpty.description}</p>
      {#if tbrEmpty.kind === 'empty_tbr'}
        <button type="button" onclick={onOpenAdd} class="btn-primary touch-target mt-4 min-h-11">{tbrEmpty.ctaLabel}</button>
      {:else if tbrEmpty.kind === 'no_matches'}
        <div class="mt-4 flex flex-wrap justify-center gap-2">
          <button type="button" onclick={() => { searchDebouncer.cancel(); searchDraft = ''; commitFilters(filterState.resetPatch as ShelfFilters, 'push'); }} class="btn-secondary touch-target min-h-11">{tbrEmpty.ctaLabel}</button>
          {#if checkLabel}
            <button type="button" onclick={checkQuery} class="btn-primary touch-target max-w-full min-h-11 whitespace-normal [overflow-wrap:anywhere]">{checkLabel}</button>
          {/if}
        </div>
      {/if}
    </div>
  {:else if works.length === 0 && hasActiveFilters}
    <div class="rounded-2xl border border-dashed px-6 py-16 text-center" style="border-color: var(--border-strong);">
      <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">No books match these filters</p>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">Try adjusting or clearing your search, status, format, provider, genre, author, series, tag, title, length, rating, or impression filters.</p>
      <div class="mt-4 flex flex-wrap justify-center gap-2">
        <button type="button" onclick={clearAllFilters} class="btn-secondary touch-target min-h-11">
          Clear all filters
        </button>
        {#if checkLabel}
          <button type="button" onclick={checkQuery} class="btn-primary touch-target max-w-full min-h-11 whitespace-normal [overflow-wrap:anywhere]">{checkLabel}</button>
        {/if}
      </div>
    </div>
  {:else if works.length === 0}
    <div class="rounded-2xl border border-dashed px-6 py-16 text-center" style="border-color: var(--border-strong);">
      <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">Nothing on this shelf yet</p>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">Add a book manually or import a StoryGraph or Goodreads CSV export to populate your cover wall.</p>
      <button type="button" onclick={onOpenAdd} class="btn-primary touch-target mt-4 min-h-11">+ Add your first book</button>
    </div>
  {:else}
    <div class="grid grid-cols-2 gap-x-5 gap-y-8 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6">
      {#each works as work (work.id)}
        <article class="group relative flex flex-col">
          <button
            type="button"
            data-work-id={work.id}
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
                {#if work.up_next_position && !isTbr}
                  <span class="font-mono-meta rounded-full px-2 py-0.5 text-xs font-semibold tabular-nums" style="background-color: var(--brass-soft); color: var(--brass-ink);">
                    {formatUpNextBadge(work.up_next_position)}
                  </span>
                {/if}
                {#if work.owned}
                  <span class="rounded-full px-2 py-0.5 text-xs font-semibold" style="background-color: var(--pine-soft); color: var(--pine-ink);">Owned</span>
                {/if}
                {#if work.user_status !== 'none'}
                  <span class="rounded-full px-2 py-0.5 text-xs font-semibold" style={statusStyle(work.user_status)}>
                    {statusLabel(work.user_status)}
                  </span>
                {/if}
                {#if work.user_rating}
                  <span
                    class="font-mono-meta inline-flex items-center gap-0.5 text-xs font-semibold tabular-nums"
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
          {#if isTbr}
            <div class="mt-0.5 -ml-3.5">
              <UpNextToggle
                workId={work.id}
                title={work.title}
                position={work.up_next_position}
                onChange={handleUpNextChange}
              />
            </div>
          {/if}
          <AudiobookIndicator ownedFormats={work.owned_formats} />
        </article>
      {/each}
    </div>

    <!-- Pagination: auto-loads on scroll via IntersectionObserver with fallback button and retry -->
    {#if loadingMore}
      <div class="grid grid-cols-2 gap-x-5 gap-y-8 pt-8 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6" aria-busy="true">
        <span class="sr-only" role="status">Loading more books…</span>
        {#each Array(4) as _}
          <div class="space-y-2.5">
            <Skeleton class="aspect-[2/3] w-full" />
            <Skeleton class="h-3.5 w-4/5" />
            <Skeleton class="h-3 w-3/5" />
          </div>
        {/each}
      </div>
    {/if}
    {#if canLoadMore || loadMoreError}
      <div
        class="flex flex-col items-center gap-3 border-t pt-6"
        style="border-color: var(--border);"
        {@attach loadMoreSentinel}
      >
        {#if loadMoreError}
          <div role="alert" class="alert alert-error justify-center">
            <span>Could not load more books: {loadMoreError}</span>
            <button type="button" disabled={refreshing} onclick={() => void loadWorks(works.length)} class="btn-secondary touch-target min-h-11">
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
            disabled={loadingMore || refreshing}
            onclick={() => void loadWorks(works.length)}
            class="btn-secondary touch-target min-h-11"
          >
            {loadingMore ? 'Loading more…' : refreshing ? 'Refreshing…' : `Load more (${remainingCount} remaining)`}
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
