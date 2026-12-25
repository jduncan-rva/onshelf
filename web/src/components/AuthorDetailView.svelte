<script lang="ts">
  import AuthorAvatar from './AuthorAvatar.svelte';
  import AudiobookIndicator from './AudiobookIndicator.svelte';
  import BookCover from './BookCover.svelte';
  import SeriesStrip from './SeriesStrip.svelte';
  import Skeleton from './Skeleton.svelte';
  import { api } from '../lib/api';
  import { formatAuthorLifespan } from '../lib/authors.mjs';
  import { safeExternalUrl, statusLabel } from '../lib/format.mjs';
  import type { AuthorDetail, MissingVolumeSelection } from '../lib/types';

  interface Props {
    authorId: string;
    refreshTick: number;
    onBack: () => void;
    onOpenInShelf: (authorId: string) => void;
    onSelectWork: (workId: string) => void;
    onSelectMissing: (selection: MissingVolumeSelection, trigger?: HTMLElement | null) => void;
  }
  let { authorId, refreshTick, onBack, onOpenInShelf, onSelectWork, onSelectMissing }: Props = $props();

  let detail = $state<AuthorDetail | null>(null);
  let loading = $state(true);
  let loadError = $state('');
  let enriching = $state(false);
  let enrichMessage = $state('');
  let bioExpanded = $state(false);
  let photoVersion = $state(0);
  let pollTimer: ReturnType<typeof setTimeout> | null = null;

  function clearPoll() {
    if (pollTimer !== null) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
  }

  async function load(silent = false) {
    if (!silent) {
      loading = true;
      loadError = '';
    }
    try {
      const res = await api<AuthorDetail>(`/api/v1/authors/${encodeURIComponent(authorId)}`);
      detail = res;
      if (silent && res.has_photo) {
        photoVersion = Date.now();
      }
      if (res.enrichment_status !== 'pending') {
        enriching = false;
      }
    } catch (err) {
      if (!silent) {
        loadError = err instanceof Error ? err.message : 'Could not load author';
      }
    } finally {
      if (!silent) loading = false;
    }
  }

  $effect(() => {
    void authorId;
    void refreshTick;
    bioExpanded = false;
    enrichMessage = '';
    clearPoll();
    void load();
    return () => clearPoll();
  });

  async function refreshBio() {
    if (enriching) return;
    enriching = true;
    enrichMessage = '';
    try {
      await api<{ status: string }>(`/api/v1/authors/${encodeURIComponent(authorId)}/enrich`, { method: 'POST' });
      enrichMessage = 'Refreshing bio & headshot…';
      clearPoll();
      pollTimer = setTimeout(() => {
        void load(true).then(() => {
          enriching = false;
          enrichMessage = '';
        });
      }, 2800);
    } catch (err) {
      enriching = false;
      enrichMessage = err instanceof Error ? err.message : 'Could not refresh bio';
    }
  }

  let lifespan = $derived(detail ? formatAuthorLifespan(detail.birth_date, detail.death_date) : '');
  let websiteUrl = $derived(detail ? safeExternalUrl(detail.website_url) : '');
  let wikipediaUrl = $derived(detail ? safeExternalUrl(detail.wikipedia_url) : '');
  let bioText = $derived((detail?.bio ?? '').trim());
  let bioCollapsible = $derived(bioText.length > 260);
  let avatarUrl = $derived(
    detail?.photo_url ? (photoVersion ? `${detail.photo_url}?v=${photoVersion}` : detail.photo_url) : ''
  );
  let subtitle = $derived.by(() => {
    const desc = (detail?.short_description ?? '').trim();
    if (desc) return desc;
    return lifespan;
  });
</script>

<div class="space-y-5 md:space-y-6">
  <!-- Top bar: back + quiet refresh action -->
  <div class="flex items-center justify-between gap-2">
    <button
      type="button"
      onclick={onBack}
      class="inline-flex min-h-11 items-center gap-1.5 rounded-md pr-2 text-sm font-medium transition-colors duration-150 hover:text-[var(--ink)]"
      style="color: var(--ink-muted);"
    >
      <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <path d="M15 18l-6-6 6-6" />
      </svg>
      <span>Authors</span>
    </button>

    <button
      type="button"
      onclick={refreshBio}
      disabled={enriching || loading}
      class="btn-quiet min-h-11 px-2 text-xs font-medium disabled:opacity-60"
    >
      {enriching ? 'Refreshing…' : 'Refresh bio'}
    </button>
  </div>

  {#if enrichMessage}
    <p class="text-xs" role="status" style="color: var(--ink-muted);">{enrichMessage}</p>
  {/if}

  {#if loadError}
    <div role="alert" class="alert alert-error">
      <span>{loadError}</span>
      <button type="button" onclick={() => load()} class="btn-quiet">Retry</button>
    </div>
  {:else if loading && !detail}
    <div class="space-y-5" aria-busy="true">
      <span class="sr-only" role="status">Loading author…</span>
      <div class="flex items-center gap-4">
        <Skeleton class="h-[4.5rem] w-[4.5rem] shrink-0 rounded-full" />
        <div class="min-w-0 flex-1 space-y-2">
          <Skeleton class="h-6 w-48 max-w-full" />
          <Skeleton class="h-4 w-64 max-w-full" />
        </div>
      </div>
      <Skeleton class="h-14 w-full" />
      <Skeleton class="h-20 w-full" />
    </div>
  {:else if detail}
    <!-- Hero -->
    <header class="flex items-start gap-4 sm:items-center sm:gap-5">
      <AuthorAvatar name={detail.name} photoUrl={avatarUrl} size="lg" />
      <div class="min-w-0 flex-1 space-y-1">
        <h1 class="font-serif-editorial text-2xl font-semibold leading-tight tracking-tight sm:text-3xl" style="color: var(--ink);">
          {detail.name}
        </h1>
        {#if subtitle}
          <p class="text-sm leading-snug" style="color: var(--ink-muted);">
            {subtitle}
          </p>
        {/if}
        {#if websiteUrl || wikipediaUrl}
          <div class="flex flex-wrap items-center gap-x-4 gap-y-1 pt-0.5 text-xs font-medium">
            {#if websiteUrl}
              <a
                href={websiteUrl}
                target="_blank"
                rel="noopener noreferrer"
                class="inline-flex min-h-8 items-center gap-0.5 underline decoration-dotted underline-offset-4 hover:decoration-solid"
                style="color: var(--pine-ink);"
              >
                Website <span aria-hidden="true">↗</span>
              </a>
            {/if}
            {#if wikipediaUrl}
              <a
                href={wikipediaUrl}
                target="_blank"
                rel="noopener noreferrer"
                class="inline-flex min-h-8 items-center gap-0.5 underline decoration-dotted underline-offset-4 hover:decoration-solid"
                style="color: var(--pine-ink);"
              >
                Wikipedia <span aria-hidden="true">↗</span>
              </a>
            {/if}
          </div>
        {/if}
      </div>
    </header>

    <!-- Hairline snapshot strip -->
    <dl class="grid grid-cols-4 divide-x border-y py-3 text-center" style="border-color: var(--border);">
      <div class="px-1.5" style="border-color: var(--border);">
        <dt class="text-xs" style="color: var(--ink-muted);">Books</dt>
        <dd class="font-mono-meta mt-0.5 text-base font-semibold tabular-nums sm:text-lg" style="color: var(--ink);">{detail.total_works}</dd>
      </div>
      <div class="px-1.5" style="border-color: var(--border);">
        <dt class="text-xs" style="color: var(--ink-muted);">Owned</dt>
        <dd class="font-mono-meta mt-0.5 text-base font-semibold tabular-nums sm:text-lg" style="color: var(--ink);">{detail.owned_works}</dd>
      </div>
      <div class="px-1.5" style="border-color: var(--border);">
        <dt class="text-xs" style="color: var(--ink-muted);">Read</dt>
        <dd class="font-mono-meta mt-0.5 text-base font-semibold tabular-nums sm:text-lg" style="color: var(--ink);">{detail.read_works}</dd>
      </div>
      <div class="px-1.5" style="border-color: var(--border);">
        <dt class="text-xs" style="color: var(--ink-muted);">Avg</dt>
        <dd class="font-mono-meta mt-0.5 text-base font-semibold tabular-nums sm:text-lg" style="color: var(--ink);">
          {detail.average_rating != null ? detail.average_rating.toFixed(1) : '—'}
        </dd>
      </div>
    </dl>

    <!-- Bio -->
    {#if bioText}
      <section class="space-y-1.5" aria-label="Biography">
        <p
          class="font-serif-editorial text-sm leading-relaxed sm:text-[15px] {bioCollapsible && !bioExpanded ? 'line-clamp-4' : ''}"
          style="color: var(--ink-body);"
        >
          {bioText}
        </p>
        {#if bioCollapsible}
          <button
            type="button"
            onclick={() => { bioExpanded = !bioExpanded; }}
            class="btn-quiet min-h-9 px-0 text-xs font-medium"
          >
            {bioExpanded ? 'Show less' : 'Read more'}
          </button>
        {/if}
      </section>
    {/if}

    <!-- Series strips -->
    {#if detail.series.length > 0}
      <div class="space-y-5">
        {#each detail.series as s (s.id)}
          <SeriesStrip series={s} fallbackAuthor={detail.name} {onSelectWork} {onSelectMissing} onRefreshed={() => load(true)} />
        {/each}
      </div>
    {/if}

    <!-- Integrated books wall -->
    <section class="border-t pt-4" style="border-color: var(--border);" aria-labelledby="author-books-heading">
      <div class="mb-3 flex flex-wrap items-baseline justify-between gap-2">
        <h2 id="author-books-heading" class="section-heading">Books in your library</h2>
        <button
          type="button"
          onclick={() => onOpenInShelf(detail!.id)}
          class="btn-quiet min-h-9 px-0 text-xs font-medium"
        >
          Filter on Shelf →
        </button>
      </div>

      <div class="grid grid-cols-2 gap-4 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5">
        {#each detail.works as w (w.id)}
          {@const meta = [
            w.first_published_year ? String(w.first_published_year) : '',
            w.owned ? 'Owned' : '',
            statusLabel(w.user_status)
          ].filter(Boolean).join(' · ')}
          <div class="relative flex flex-col">
            <button
              type="button"
              onclick={() => onSelectWork(w.id)}
              class="flex w-full flex-col rounded-[6px] text-left"
            >
              <BookCover
                title={w.title}
                author={w.authors[0]?.name ?? detail.name}
                coverUrl={w.cover_url}
              />
              <span class="font-serif-editorial mt-2 text-sm font-semibold leading-snug line-clamp-2" style="color: var(--ink);">
                {w.title}
              </span>
              {#if meta}
                <span class="mt-0.5 text-xs" style="color: var(--ink-muted);">{meta}</span>
              {/if}
            </button>
            <AudiobookIndicator ownedFormats={w.owned_formats} />
          </div>
        {/each}
      </div>
    </section>
  {/if}
</div>
