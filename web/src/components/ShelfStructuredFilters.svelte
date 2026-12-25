<script lang="ts">
  import { untrack } from 'svelte';
  import {
    LENGTH_BUCKET_OPTIONS,
    QUARTER_RATING_OPTIONS,
    RATED_OPTIONS,
    SEARCH_DEBOUNCE_MS,
    createDebouncer,
    lengthBucketHint
  } from '../lib/shelf.mjs';
  import { normalizeNonNegativeInt } from '../lib/route.mjs';
  import type { ShelfFilters, ShelfLengthBucket, ShelfRatedFilter } from '../lib/types';

  type FormatFilterOption = 'all' | 'physical' | 'ebook' | 'audiobook';
  type ShelfFilterPatch = Partial<Omit<ShelfFilters, 'format'>> & {
    format?: FormatFilterOption;
    provider?: 'all' | 'kindle';
  };

  interface Props {
    title: string;
    authorName: string;
    format: FormatFilterOption;
    length: ShelfLengthBucket;
    minPages: string;
    maxPages: string;
    minDurationMinutes: string;
    maxDurationMinutes: string;
    minRating: string;
    maxRating: string;
    rated: ShelfRatedFilter;
    validationErrors: string[];
    onPatch: (patch: ShelfFilterPatch, mode?: 'push' | 'replace') => void;
  }

  let {
    title,
    authorName,
    format,
    length,
    minPages,
    maxPages,
    minDurationMinutes,
    maxDurationMinutes,
    minRating,
    maxRating,
    rated,
    validationErrors,
    onPatch
  }: Props = $props();

  let titleDraft = $state('');
  let authorDraft = $state('');
  let minPagesDraft = $state('');
  let maxPagesDraft = $state('');
  let minDurationDraft = $state('');
  let maxDurationDraft = $state('');
  let rangeError = $state('');
  let exactOpen = $state(untrack(() => Boolean(minPages || maxPages || minDurationMinutes || maxDurationMinutes)));

  let prevRouteKey = '';

  const titleDebouncer = createDebouncer((next: string) => {
    if (next !== title) onPatch({ title: next }, 'replace');
  }, SEARCH_DEBOUNCE_MS);

  const authorDebouncer = createDebouncer((next: string) => {
    if (next !== authorName) onPatch({ author_name: next }, 'replace');
  }, SEARCH_DEBOUNCE_MS);

  $effect(() => {
    const key = JSON.stringify([title, authorName, minPages, maxPages, minDurationMinutes, maxDurationMinutes]);
    if (key !== prevRouteKey) {
      const isFirst = prevRouteKey === '';
      prevRouteKey = key;
      titleDebouncer.cancel();
      authorDebouncer.cancel();
      untrack(() => {
        if (isFirst || titleDraft.trim() !== title) titleDraft = title;
        if (isFirst || authorDraft.trim() !== authorName) authorDraft = authorName;
        if (isFirst || normalizeNonNegativeInt(minPagesDraft) !== minPages) minPagesDraft = minPages;
        if (isFirst || normalizeNonNegativeInt(maxPagesDraft) !== maxPages) maxPagesDraft = maxPages;
        if (isFirst || normalizeNonNegativeInt(minDurationDraft) !== minDurationMinutes) minDurationDraft = minDurationMinutes;
        if (isFirst || normalizeNonNegativeInt(maxDurationDraft) !== maxDurationMinutes) maxDurationDraft = maxDurationMinutes;
        rangeError = '';
        if (minPages || maxPages || minDurationMinutes || maxDurationMinutes) {
          exactOpen = true;
        }
      });
    }
  });

  $effect(() => {
    return () => {
      titleDebouncer.cancel();
      authorDebouncer.cancel();
    };
  });

  function onTextInput(field: 'title' | 'author_name', raw: string, debouncer: typeof titleDebouncer, committed: string) {
    const trimmed = raw.trim();
    if (trimmed === '') {
      debouncer.cancel();
      if (committed !== '') onPatch({ [field]: '' }, 'replace');
      return;
    }
    if (trimmed === committed) {
      debouncer.cancel();
      return;
    }
    debouncer.schedule(trimmed);
  }

  function flushText(field: 'title' | 'author_name', raw: string, debouncer: typeof titleDebouncer, committed: string) {
    debouncer.cancel();
    const trimmed = raw.trim();
    if (trimmed !== committed) onPatch({ [field]: trimmed }, 'push');
  }

  function clearText(field: 'title' | 'author_name', debouncer: typeof titleDebouncer, committed: string) {
    debouncer.cancel();
    if (field === 'title') titleDraft = '';
    else authorDraft = '';
    if (committed !== '') onPatch({ [field]: '' }, 'replace');
  }

  function commitRangeField(
    field: 'min_pages' | 'max_pages' | 'min_duration_minutes' | 'max_duration_minutes',
    raw: string,
    committed: string,
    label: string
  ) {
    const text = String(raw ?? '').trim();
    if (text === '') {
      rangeError = '';
      if (committed !== '') onPatch({ [field]: '' }, 'push');
      return;
    }
    const normalized = normalizeNonNegativeInt(text);
    if (!normalized) {
      rangeError = `${label} must be a whole number of 0 or greater.`;
      return;
    }
    rangeError = '';
    if (normalized !== committed) {
      onPatch({ [field]: normalized }, 'push');
    }
  }

  function handleRangeKeydown(
    e: KeyboardEvent,
    field: 'min_pages' | 'max_pages' | 'min_duration_minutes' | 'max_duration_minutes',
    raw: string,
    committed: string,
    label: string
  ) {
    if (e.key === 'Enter') {
      e.preventDefault();
      commitRangeField(field, raw, committed, label);
    }
  }

  let hasLengthBounds = $derived(Boolean(minPages || maxPages || minDurationMinutes || maxDurationMinutes));
  let bucketHint = $derived(lengthBucketHint(format));
  let hasRatingBounds = $derived(Boolean(minRating || maxRating));
  let lengthErrors = $derived(validationErrors.filter((msg) => /pages|duration/i.test(msg)));
  let ratingErrors = $derived(validationErrors.filter((msg) => /rating|unrated/i.test(msg)));
</script>

<!-- Title & Author name -->
<div class="grid grid-cols-1 gap-2.5 border-t pt-3 sm:grid-cols-2" style="border-color: var(--border);">
  <div>
    <label for="shelf-title-filter" class="field-label mb-1">Title</label>
    <div class="relative flex items-center">
      <input
        id="shelf-title-filter"
        name="title"
        type="text"
        bind:value={titleDraft}
        oninput={() => onTextInput('title', titleDraft, titleDebouncer, title)}
        onblur={() => flushText('title', titleDraft, titleDebouncer, title)}
        onkeydown={(e) => {
          if (e.key === 'Enter') {
            e.preventDefault();
            flushText('title', titleDraft, titleDebouncer, title);
          }
        }}
        placeholder="Contains…"
        class="input-field w-full {titleDraft ? 'pr-11' : ''}"
      />
      {#if titleDraft}
        <button
          type="button"
          onclick={() => clearText('title', titleDebouncer, title)}
          aria-label="Clear title filter"
          class="absolute right-0 flex h-full min-w-11 items-center justify-center rounded-r-[10px]"
          style="color: var(--ink-muted);"
        >
          <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M6 18 18 6M6 6l12 12" />
          </svg>
        </button>
      {/if}
    </div>
  </div>

  <div>
    <label for="shelf-author-name-filter" class="field-label mb-1">Author</label>
    <div class="relative flex items-center">
      <input
        id="shelf-author-name-filter"
        name="author_name"
        type="text"
        bind:value={authorDraft}
        oninput={() => onTextInput('author_name', authorDraft, authorDebouncer, authorName)}
        onblur={() => flushText('author_name', authorDraft, authorDebouncer, authorName)}
        onkeydown={(e) => {
          if (e.key === 'Enter') {
            e.preventDefault();
            flushText('author_name', authorDraft, authorDebouncer, authorName);
          }
        }}
        placeholder="Name…"
        class="input-field w-full {authorDraft ? 'pr-11' : ''}"
      />
      {#if authorDraft}
        <button
          type="button"
          onclick={() => clearText('author_name', authorDebouncer, authorName)}
          aria-label="Clear author name filter"
          class="absolute right-0 flex h-full min-w-11 items-center justify-center rounded-r-[10px]"
          style="color: var(--ink-muted);"
        >
          <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M6 18 18 6M6 6l12 12" />
          </svg>
        </button>
      {/if}
    </div>
  </div>
</div>

<!-- Length bucket & optional exact ranges -->
<div class="border-t pt-3" style="border-color: var(--border);">
  <span id="shelf-length-label" class="field-label mb-1.5 block">Length</span>
  <div role="group" aria-labelledby="shelf-length-label" class="segmented flex w-full">
    {#each LENGTH_BUCKET_OPTIONS as opt (opt.value)}
      <button
        type="button"
        onclick={() => onPatch({ length: opt.value as ShelfLengthBucket }, 'push')}
        aria-pressed={length === opt.value}
        class="segment-btn flex-1 px-2"
      >
        {opt.label}
      </button>
    {/each}
  </div>
  <p class="mt-1.5 text-xs" style="color: var(--ink-muted);">
    {bucketHint}. Books with unknown length are excluded.
  </p>

  <details class="mt-2.5" bind:open={exactOpen}>
    <summary
      class="flex min-h-11 cursor-pointer list-none items-center justify-between text-xs font-medium"
      style="color: var(--ink-muted);"
    >
      <span>Exact page or audio range{hasLengthBounds ? ' (active)' : ''}</span>
      <svg
        class="h-4 w-4 shrink-0 transition-transform {exactOpen ? 'rotate-180' : ''}"
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        stroke-width="1.5"
        stroke-linecap="round"
        stroke-linejoin="round"
        aria-hidden="true"
      >
        <path d="m19.5 8.25-7.5 7.5-7.5-7.5" />
      </svg>
    </summary>
    <div class="mt-1.5 grid grid-cols-2 gap-2.5">
      <div>
        <label for="shelf-min-pages" class="field-label mb-1">Min pages</label>
        <input
          id="shelf-min-pages"
          name="min_pages"
          type="text"
          inputmode="numeric"
          bind:value={minPagesDraft}
          onblur={() => commitRangeField('min_pages', minPagesDraft, minPages, 'Min pages')}
          onkeydown={(e) => handleRangeKeydown(e, 'min_pages', minPagesDraft, minPages, 'Min pages')}
          placeholder="0"
          class="input-field font-mono-meta w-full tabular-nums"
        />
      </div>
      <div>
        <label for="shelf-max-pages" class="field-label mb-1">Max pages</label>
        <input
          id="shelf-max-pages"
          name="max_pages"
          type="text"
          inputmode="numeric"
          bind:value={maxPagesDraft}
          onblur={() => commitRangeField('max_pages', maxPagesDraft, maxPages, 'Max pages')}
          onkeydown={(e) => handleRangeKeydown(e, 'max_pages', maxPagesDraft, maxPages, 'Max pages')}
          placeholder="Any"
          class="input-field font-mono-meta w-full tabular-nums"
        />
      </div>
      <div>
        <label for="shelf-min-duration" class="field-label mb-1">Min audio (min)</label>
        <input
          id="shelf-min-duration"
          name="min_duration_minutes"
          type="text"
          inputmode="numeric"
          bind:value={minDurationDraft}
          onblur={() => commitRangeField('min_duration_minutes', minDurationDraft, minDurationMinutes, 'Min audio')}
          onkeydown={(e) => handleRangeKeydown(e, 'min_duration_minutes', minDurationDraft, minDurationMinutes, 'Min audio')}
          placeholder="0"
          class="input-field font-mono-meta w-full tabular-nums"
        />
      </div>
      <div>
        <label for="shelf-max-duration" class="field-label mb-1">Max audio (min)</label>
        <input
          id="shelf-max-duration"
          name="max_duration_minutes"
          type="text"
          inputmode="numeric"
          bind:value={maxDurationDraft}
          onblur={() => commitRangeField('max_duration_minutes', maxDurationDraft, maxDurationMinutes, 'Max audio')}
          onkeydown={(e) => handleRangeKeydown(e, 'max_duration_minutes', maxDurationDraft, maxDurationMinutes, 'Max audio')}
          placeholder="Any"
          class="input-field font-mono-meta w-full tabular-nums"
        />
      </div>
    </div>
  </details>

  {#if rangeError}
    <p role="alert" class="mt-2 text-xs" style="color: var(--danger);">{rangeError}</p>
  {/if}
  {#each lengthErrors as msg (msg)}
    <p role="alert" class="mt-2 text-xs" style="color: var(--danger);">{msg}</p>
  {/each}
</div>

<!-- Caller-scoped star rating -->
<div class="border-t pt-3" style="border-color: var(--border);">
  <span id="shelf-rating-label" class="field-label mb-1.5 block">Your rating</span>
  <div role="group" aria-labelledby="shelf-rating-label" class="segmented flex w-full">
    {#each RATED_OPTIONS as opt (opt.value)}
      <button
        type="button"
        onclick={() => onPatch({ rated: opt.value as ShelfRatedFilter }, 'push')}
        aria-pressed={rated === opt.value}
        class="segment-btn flex-1 px-2"
      >
        {opt.label}
      </button>
    {/each}
  </div>

  {#if rated !== 'false' || hasRatingBounds}
    <div class="mt-2.5 grid grid-cols-2 gap-2.5">
      <div>
        <label for="shelf-min-rating" class="field-label mb-1">Min rating</label>
        <select
          id="shelf-min-rating"
          name="min_rating"
          value={minRating}
          onchange={(e) => onPatch({ min_rating: e.currentTarget.value }, 'push')}
          class="input-field font-mono-meta w-full tabular-nums"
        >
          <option value="">Any</option>
          {#each QUARTER_RATING_OPTIONS as opt (opt.value)}
            <option value={opt.value}>{opt.label}</option>
          {/each}
        </select>
      </div>
      <div>
        <label for="shelf-max-rating" class="field-label mb-1">Max rating</label>
        <select
          id="shelf-max-rating"
          name="max_rating"
          value={maxRating}
          onchange={(e) => onPatch({ max_rating: e.currentTarget.value }, 'push')}
          class="input-field font-mono-meta w-full tabular-nums"
        >
          <option value="">Any</option>
          {#each QUARTER_RATING_OPTIONS as opt (opt.value)}
            <option value={opt.value}>{opt.label}</option>
          {/each}
        </select>
      </div>
    </div>
  {/if}

  {#each ratingErrors as msg (msg)}
    <p role="alert" class="mt-2 text-xs" style="color: var(--danger);">{msg}</p>
  {/each}
</div>
