<script lang="ts">
  import { tick, untrack } from 'svelte';
  import BookCover from './BookCover.svelte';
  import Skeleton from './Skeleton.svelte';
  import { api } from '../lib/api';
  import {
    THRIFTBOOKS_BUYBACK_URL,
    buildBuyBackQueue,
    createStepperGuard,
    executeCopyStep,
    stepBounds
  } from '../lib/buyback.mjs';
  import { restoreFocus, trapTabKey } from '../lib/dialog.mjs';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import { fetchAllWorksPages } from '../lib/shelf.mjs';
  import type { WorkSummary } from '../lib/types';

  interface ShelfSnapshot {
    q: string;
    filter: string;
    format: string;
    sort: string;
    genre: string;
    authorId: string;
    seriesId: string;
    tag: string;
  }

  interface QueueItem {
    work: WorkSummary;
    isbn: string;
    barcode: ReturnType<typeof import('../lib/buyback.mjs').encodeEAN13>;
  }

  interface Props {
    open: boolean;
    filters: ShelfSnapshot | null;
    filterSummary: string;
    triggerEl?: Element | null;
    onClose: () => void;
  }

  let { open, filters, filterSummary, triggerEl = null, onClose }: Props = $props();

  let dialogEl = $state<HTMLElement | null>(null);
  let savedTrigger: Element | null = null;
  let wasOpen = false;

  const guard = createStepperGuard();
  let abortCtrl: AbortController | null = null;

  let loading = $state(false);
  let loadError = $state('');
  let loadedCount = $state(0);
  let expectedTotal = $state<number | null>(null);

  let items = $state<QueueItem[]>([]);
  let matchedCount = $state(0);
  let skippedCount = $state(0);
  let stepIndex = $state(0);

  let copyBusy = $state(false);
  let copyError = $state('');

  let bounds = $derived(stepBounds(stepIndex, items.length));
  let current = $derived(items.length > 0 ? items[bounds.index] : null);
  let currentAuthors = $derived(
    current ? current.work.authors.map((a) => a.name).join(', ') || 'Unknown author' : ''
  );

  function cancelInFlight() {
    abortCtrl?.abort();
    abortCtrl = null;
  }

  async function loadSnapshot(snapshot: ShelfSnapshot | null) {
    cancelInFlight();
    const session = guard.beginSession();
    const ac = new AbortController();
    abortCtrl = ac;

    loading = true;
    loadError = '';
    loadedCount = 0;
    expectedTotal = null;
    items = [];
    matchedCount = 0;
    skippedCount = 0;
    stepIndex = 0;
    copyBusy = false;
    copyError = '';

    try {
      const res = await fetchAllWorksPages(
        snapshot ?? {},
        (url, opts) => api<{ works: WorkSummary[]; total: number }>(url, opts),
        {
          signal: ac.signal,
          onProgress: (p) => {
            if (!session.isCurrent()) return;
            loadedCount = p.loaded;
            expectedTotal = p.expectedTotal;
          }
        }
      );
      if (!session.isCurrent()) return;
      const queue = buildBuyBackQueue(res.works);
      items = queue.items;
      matchedCount = queue.matchedCount;
      skippedCount = queue.skippedCount;
      stepIndex = 0;
    } catch (err) {
      if (!session.isCurrent()) return;
      if (err instanceof Error && err.name === 'AbortError') return;
      loadError = err instanceof Error ? err.message : 'Could not load matching shelf books.';
    } finally {
      if (session.isCurrent()) {
        loading = false;
        abortCtrl = null;
      }
    }
  }

  $effect(() => {
    const isOpen = open;
    const snap = filters;
    untrack(() => {
      if (isOpen && !wasOpen) {
        wasOpen = true;
        savedTrigger = triggerEl ?? document.activeElement;
        void loadSnapshot(snap);
        void tick().then(() => dialogEl?.focus());
      } else if (!isOpen && wasOpen) {
        wasOpen = false;
        cancelInFlight();
        guard.closeSession();
        copyBusy = false;
        copyError = '';
        if (savedTrigger) {
          restoreFocus(savedTrigger);
          savedTrigger = null;
        }
      }
    });
  });

  // Abort any pending load if the component unmounts while open.
  $effect(() => {
    return () => {
      cancelInFlight();
      guard.closeSession();
    };
  });

  function goPrev() {
    if (!bounds.canPrev) return;
    guard.invalidateCopy();
    copyBusy = false;
    copyError = '';
    stepIndex = bounds.index - 1;
  }

  function goNext() {
    if (!bounds.canNext) return;
    guard.invalidateCopy();
    copyBusy = false;
    copyError = '';
    stepIndex = bounds.index + 1;
  }

  function performCopy({ advance = false } = {}) {
    if (!current || copyBusy) return;
    if (advance && !bounds.canNext) return;

    const targetIsbn = current.isbn;
    const targetIndex = bounds.index;
    const targetTotal = items.length;

    copyError = '';
    copyBusy = true;
    void executeCopyStep({
      isbn: targetIsbn,
      index: targetIndex,
      total: targetTotal,
      advance,
      guard
    }).then((outcome) => {
      if (!outcome) return;
      copyBusy = false;
      if (outcome.ok) {
        feedback.success(`Copied ISBN ${outcome.value}`);
        if (outcome.advanced) {
          stepIndex = outcome.nextIndex;
        }
      } else {
        copyError = outcome.error;
      }
    });
  }

  function isEditableTarget(target: EventTarget | null) {
    if (!(target instanceof HTMLElement)) return false;
    const tag = target.tagName;
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable;
  }

  function onKeydown(e: KeyboardEvent) {
    if (!open || confirmer.current()) return;
    trapTabKey(e, dialogEl);
    if (e.defaultPrevented) return;

    if (e.key === 'Escape') {
      e.preventDefault();
      onClose();
      return;
    }

    if (e.ctrlKey || e.metaKey || e.altKey || isEditableTarget(e.target)) return;
    if (loading || loadError || !current) return;

    if (e.key === 'ArrowLeft' || e.key === 'p' || e.key === 'P') {
      e.preventDefault();
      goPrev();
    } else if (e.key === 'ArrowRight' || e.key === 'n' || e.key === 'N') {
      e.preventDefault();
      goNext();
    } else if (e.key === 'c' || e.key === 'C') {
      e.preventDefault();
      performCopy({ advance: false });
    } else if (e.key === 'Enter' && e.shiftKey) {
      e.preventDefault();
      performCopy({ advance: true });
    }
  }
</script>

<svelte:window onkeydown={onKeydown} />

{#if open}
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4"
    role="dialog"
    aria-modal="true"
    aria-labelledby="buyback-stepper-title"
    data-modal-search-lock=""
  >
    <button
      type="button"
      class="absolute inset-0 cursor-default"
      onclick={onClose}
      aria-label="Close BuyBack stepper"
      tabindex="-1"
    ></button>

    <div
      bind:this={dialogEl}
      tabindex="-1"
      class="elevated relative z-10 flex max-h-[92vh] w-full max-w-2xl flex-col overflow-y-auto rounded-2xl p-6"
    >
      <!-- Header -->
      <div class="flex items-start justify-between gap-4 border-b pb-4" style="border-color: var(--border);">
        <div class="min-w-0">
          <h2 id="buyback-stepper-title" class="text-lg font-semibold" style="color: var(--ink);">
            ThriftBooks BuyBack
          </h2>
          {#if filterSummary}
            <p class="mt-0.5 text-xs" style="color: var(--ink-muted);">{filterSummary}</p>
          {/if}
        </div>
        <button
          type="button"
          onclick={onClose}
          aria-label="Close BuyBack stepper"
          class="touch-target flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg"
          style="color: var(--ink-muted);"
        >
          <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M6 18 18 6M6 6l12 12" />
          </svg>
        </button>
      </div>

      <!-- Body -->
      <div class="py-5">
        {#if loading}
          <div class="space-y-4" aria-busy="true">
            <p class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);" role="status">
              {#if expectedTotal !== null && expectedTotal > 0}
                Loading {loadedCount} of {expectedTotal} matching {expectedTotal === 1 ? 'book' : 'books'}…
              {:else}
                Loading all matching books for this filter…
              {/if}
            </p>
            <div class="flex gap-5">
              <Skeleton class="aspect-[2/3] w-24 shrink-0" />
              <div class="flex-1 space-y-2.5">
                <Skeleton class="h-6 w-3/4" />
                <Skeleton class="h-4 w-1/2" />
                <Skeleton class="h-5 w-2/5" />
              </div>
            </div>
            <Skeleton class="h-28 w-full" />
          </div>
        {:else if loadError}
          <div role="alert" class="space-y-3 py-4">
            <p class="text-sm font-semibold" style="color: var(--danger);">
              Could not load the complete filtered shelf
            </p>
            <p class="text-sm" style="color: var(--ink-body);">{loadError}</p>
            <p class="text-xs" style="color: var(--ink-muted);">
              No partial list is shown so you do not miss books.
            </p>
            <div class="flex flex-wrap gap-2 pt-2">
              <button
                type="button"
                onclick={() => void loadSnapshot(filters)}
                class="btn-primary touch-target min-h-11 rounded-lg px-4 text-sm font-semibold"
              >
                Retry
              </button>
              <button
                type="button"
                onclick={onClose}
                class="btn-secondary touch-target min-h-11 rounded-lg px-4 text-sm font-medium"
              >
                Close
              </button>
            </div>
          </div>
        {:else if matchedCount === 0}
          <div class="space-y-2 py-8 text-center">
            <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">
              No books match this shelf filter
            </p>
            <p class="text-sm" style="color: var(--ink-muted);">
              Adjust your shelf filters and launch BuyBack again.
            </p>
          </div>
        {:else if items.length === 0}
          <div class="space-y-2 py-8 text-center">
            <p class="font-serif-editorial text-lg font-medium" style="color: var(--ink);">
              No ISBNs available to check
            </p>
            <p class="text-sm" style="color: var(--ink-muted);">
              {skippedCount} {skippedCount === 1 ? 'matched book was' : 'matched books were'} skipped because {skippedCount === 1 ? 'it has' : 'they have'} no stored ISBN.
            </p>
          </div>
        {:else if current}
          <!-- Progress & skipped summary -->
          <div class="mb-4 flex flex-wrap items-center justify-between gap-2 text-xs" style="color: var(--ink-muted);">
            <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
              <span class="font-mono-meta text-sm font-semibold tabular-nums" style="color: var(--ink);" aria-live="polite">
                {bounds.progressLabel}
              </span>
              {#if skippedCount > 0}
                <span class="font-mono-meta tabular-nums">
                  · {skippedCount} skipped (no ISBN)
                </span>
              {/if}
              {#if bounds.isLast}
                <span>· Last book</span>
              {/if}
            </div>
            <a
              href={THRIFTBOOKS_BUYBACK_URL}
              target="_blank"
              rel="noopener noreferrer"
              class="touch-target inline-flex min-h-11 items-center gap-1.5 px-2 text-xs font-semibold hover:underline"
              style="color: var(--pine-ink);"
            >
              <span>Open ThriftBooks BuyBack</span>
              <svg class="h-3.5 w-3.5 shrink-0 opacity-75" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M13.5 6H5.25A2.25 2.25 0 0 0 3 8.25v10.5A2.25 2.25 0 0 0 5.25 21h10.5A2.25 2.25 0 0 0 18 18.75V10.5m-10.5 6L21 3m0 0h-5.25M21 3v5.25" />
              </svg>
            </a>
          </div>

          <!-- Current book details -->
          <div class="flex flex-col gap-5 sm:flex-row sm:items-start">
            <div class="w-24 shrink-0">
              <BookCover
                title={current.work.title}
                author={currentAuthors}
                coverUrl={current.work.cover_url}
                size="md"
              />
            </div>

            <div class="min-w-0 flex-1 space-y-2">
              <h3 class="font-serif-editorial text-xl font-semibold leading-snug" style="color: var(--ink);">
                {current.work.title}
              </h3>
              <p class="font-serif-editorial text-sm" style="color: var(--ink-muted);">
                {currentAuthors}
              </p>

              <div class="pt-1">
                <span class="block text-xs font-medium" style="color: var(--ink-muted);">Raw ISBN</span>
                <code class="font-mono-meta mt-0.5 block select-all text-lg font-semibold tabular-nums" style="color: var(--ink);">
                  {current.isbn}
                </code>
                {#if current.barcode?.convertedFromISBN10}
                  <p class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink-muted);">
                    Barcode EAN-13: {current.barcode.isbn13} (from ISBN-10)
                  </p>
                {/if}
              </div>
            </div>
          </div>

          <!-- Local camera-scannable EAN-13 barcode (bright quiet zone in both themes) -->
          <div class="mt-6 flex flex-col items-center border-t pt-5" style="border-color: var(--border);">
            {#if current.barcode}
              <div
                class="w-full max-w-sm rounded-lg border p-2"
                style="background-color: oklch(0.988 0.004 84); border-color: var(--border);"
              >
                <svg
                  role="img"
                  aria-label={`EAN-13 barcode for ${current.barcode.isbn13}`}
                  viewBox={`0 0 ${current.barcode.width} ${current.barcode.height}`}
                  shape-rendering="crispEdges"
                  class="block h-auto w-full"
                >
                  <rect
                    x="0"
                    y="0"
                    width={current.barcode.width}
                    height={current.barcode.height}
                    style="fill: oklch(0.988 0.004 84);"
                  />
                  {#each current.barcode.bars as bar}
                    <rect
                      x={bar.x}
                      y="4"
                      width={bar.width}
                      height={bar.guard ? current.barcode.guardHeight : current.barcode.barHeight}
                      style="fill: oklch(0.140 0.010 155);"
                    />
                  {/each}
                  <text
                    x="5.5"
                    y="63"
                    text-anchor="middle"
                    font-size="8.5"
                    font-weight="600"
                    style="fill: oklch(0.140 0.010 155); font-family: var(--font-mono);"
                  >{current.barcode.digits.lead}</text>
                  <text
                    x={current.barcode.quietLeft + 24}
                    y="63"
                    text-anchor="middle"
                    font-size="8.5"
                    font-weight="600"
                    style="fill: oklch(0.140 0.010 155); font-family: var(--font-mono);"
                  >{current.barcode.digits.left}</text>
                  <text
                    x={current.barcode.quietLeft + 71}
                    y="63"
                    text-anchor="middle"
                    font-size="8.5"
                    font-weight="600"
                    style="fill: oklch(0.140 0.010 155); font-family: var(--font-mono);"
                  >{current.barcode.digits.right}</text>
                </svg>
              </div>
              <p class="mt-2 text-xs" style="color: var(--ink-muted);">
                Point the ThriftBooks app scanner at this barcode.
              </p>
            {:else}
              <p role="alert" class="rounded-lg px-3 py-2 text-xs" style="background-color: var(--danger-soft); color: var(--danger);">
                Cannot generate an EAN-13 barcode because this ISBN checksum is invalid. Select and copy the raw ISBN above to check it manually.
              </p>
            {/if}
          </div>

          {#if copyError}
            <div
              role="alert"
              class="mt-4 flex flex-wrap items-center justify-between gap-2 rounded-lg px-3.5 py-2.5 text-xs"
              style="background-color: var(--danger-soft); color: var(--danger);"
            >
              <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
                <span>{copyError}</span>
                <code class="font-mono-meta select-all font-semibold tabular-nums">{current.isbn}</code>
              </div>
              <button
                type="button"
                onclick={() => { copyError = ''; }}
                class="touch-target min-h-11 px-2 text-xs font-semibold underline"
              >
                Dismiss
              </button>
            </div>
          {/if}

          <!-- Controls -->
          <div class="mt-6 flex flex-wrap items-center justify-between gap-2 border-t pt-4" style="border-color: var(--border);">
            <button
              type="button"
              onclick={goPrev}
              disabled={!bounds.canPrev}
              class="btn-secondary touch-target min-h-11 rounded-lg px-4 text-sm font-medium"
            >
              Previous
            </button>

            <div class="flex flex-wrap items-center justify-center gap-2">
              <button
                type="button"
                onclick={() => performCopy({ advance: false })}
                disabled={copyBusy}
                class="btn-secondary touch-target min-h-11 rounded-lg px-4 text-sm font-semibold"
              >
                Copy ISBN
              </button>
              <button
                type="button"
                onclick={() => performCopy({ advance: true })}
                disabled={copyBusy || !bounds.canNext}
                class="btn-primary touch-target min-h-11 rounded-lg px-4 text-sm font-semibold"
              >
                Copy ISBN &amp; Next
              </button>
            </div>

            <button
              type="button"
              onclick={goNext}
              disabled={!bounds.canNext}
              class="btn-secondary touch-target min-h-11 rounded-lg px-4 text-sm font-medium"
            >
              Next
            </button>
          </div>

          <p class="mt-3 text-center text-xs" style="color: var(--ink-muted);">
            Shortcuts: ← / → step · C copy ISBN · Shift+Enter copy &amp; next · Esc close
          </p>
        {/if}
      </div>
    </div>
  </div>
{/if}
