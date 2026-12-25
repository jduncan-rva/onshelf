<script lang="ts">
  import { tick, untrack } from 'svelte';
  import BookCover from './BookCover.svelte';
  import ExternalSearchLinks from './ExternalSearchLinks.svelte';
  import { api } from '../lib/api';
  import { isSafeCoverUrl } from '../lib/cover.mjs';
  import { lockBodyScroll, restoreFocus, trapTabKey } from '../lib/dialog.mjs';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import type { MissingVolumeSelection, WorkDetail } from '../lib/types';

  interface Props {
    selection: MissingVolumeSelection | null;
    triggerEl?: HTMLElement | null;
    onClose: () => void;
    onAdd: (selection: MissingVolumeSelection) => void;
    onWishlisted?: (work: WorkDetail) => void;
  }
  let { selection, triggerEl = null, onClose, onAdd, onWishlisted }: Props = $props();

  let dialogEl = $state<HTMLDivElement | null>(null);
  let wishlisting = $state(false);
  let wishlistError = $state('');
  let handingOff = false;

  let canWishlist = $derived(
    Boolean(selection?.seriesId && (selection.title || selection.trailing !== undefined))
  );

  $effect(() => {
    if (!selection) return;
    handingOff = false;
    wishlisting = false;
    wishlistError = '';
    return lockBodyScroll();
  });

  $effect(() => {
    if (!selection) return;
    const returnFocus = untrack(() => triggerEl ?? (document.activeElement instanceof HTMLElement ? document.activeElement : null));
    void tick().then(() => dialogEl?.focus({ preventScroll: true }));
    return () => {
      if (!handingOff) restoreFocus(returnFocus);
    };
  });

  function close() {
    if (wishlisting) return;
    onClose();
  }

  function handleAdd() {
    if (!selection || wishlisting) return;
    handingOff = true;
    onAdd(selection);
  }

  async function handleWishlist() {
    if (!selection?.seriesId || wishlisting) return;
    wishlisting = true;
    wishlistError = '';
    try {
      const work = await api<WorkDetail>(
        `/api/v1/series/${encodeURIComponent(selection.seriesId)}/volumes/${encodeURIComponent(String(selection.position))}/wishlist`,
        { method: 'POST' }
      );
      feedback.success('Added to TBR');
      onWishlisted?.(work);
      onClose();
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'Could not add to wishlist';
      wishlistError = msg;
      feedback.error(err, msg);
    } finally {
      wishlisting = false;
    }
  }

  function onWindowKeydownCapture(e: KeyboardEvent) {
    if (!selection || confirmer.current()) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      close();
    } else if (e.key === 'Tab') {
      trapTabKey(e, dialogEl);
      e.stopPropagation();
    }
  }
</script>

<svelte:window onkeydowncapture={onWindowKeydownCapture} />

{#if selection}
  <div
    class="fixed inset-0 z-50 flex items-end justify-center bg-black/45 p-0 backdrop-blur-[2px] sm:items-center sm:p-4"
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) close(); }}
  >
    <div
      bind:this={dialogEl}
      role="dialog"
      aria-modal="true"
      aria-labelledby="missing-volume-heading"
      data-modal-search-lock
      tabindex="-1"
      class="elevated flex max-h-[88dvh] w-full max-w-md flex-col overflow-hidden rounded-t-2xl focus:outline-none sm:rounded-2xl"
    >
      <header class="flex shrink-0 items-start justify-between gap-3 border-b px-5 py-3.5 sm:px-6" style="border-color: var(--border);">
        <div class="min-w-0">
          <p class="font-mono-meta text-xs font-semibold tabular-nums" style="color: {selection.trailing ? 'var(--ink-muted)' : 'var(--brass-ink)'};">
            {selection.trailing ? `Not in library · #${selection.position}` : `Missing · #${selection.position}`}
          </p>
          <h2 id="missing-volume-heading" class="font-serif-editorial mt-0.5 text-lg font-semibold leading-snug" style="color: var(--ink);">
            {selection.seriesName}
          </h2>
        </div>
        <button
          type="button"
          onclick={close}
          disabled={wishlisting}
          class="btn-quiet -mr-1.5 -mt-1 min-h-11 min-w-11 shrink-0 px-0"
          aria-label="Close"
        >
          <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M6 18 18 6M6 6l12 12" />
          </svg>
        </button>
      </header>

      <div class="min-h-0 flex-1 space-y-4 overflow-y-auto px-5 py-4 pb-[calc(1.25rem+env(safe-area-inset-bottom,0px))] sm:px-6 sm:pb-5">
        {#if selection.title || selection.author || selection.isbn || selection.firstPublishedYear}
          <div class="flex items-start gap-3">
            {#if isSafeCoverUrl(selection.coverUrl)}
              <div class="w-14 shrink-0">
                <BookCover title={selection.title} author={selection.author} coverUrl={selection.coverUrl} size="sm" />
              </div>
            {/if}
            <div class="min-w-0 flex-1 space-y-0.5">
              {#if selection.title}
                <p class="font-serif-editorial text-base font-semibold leading-snug" style="color: var(--ink);">{selection.title}</p>
              {/if}
              {#if selection.author}
                <p class="font-serif-editorial text-sm leading-snug" style="color: var(--ink-muted);">{selection.author}</p>
              {/if}
              {#if selection.firstPublishedYear}
                <p class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">{selection.firstPublishedYear}</p>
              {/if}
              {#if selection.isbn}
                <p class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">ISBN {selection.isbn}</p>
              {/if}
            </div>
          </div>
        {/if}

        {#if wishlistError}
          <div role="alert" class="alert alert-error text-xs">{wishlistError}</div>
        {/if}

        {#if canWishlist}
          <div class="space-y-2">
            <button type="button" onclick={handleWishlist} disabled={wishlisting} class="btn-primary min-h-11 w-full">
              {wishlisting ? 'Adding to TBR…' : '+ Wishlist'}
            </button>
            <button type="button" onclick={handleAdd} disabled={wishlisting} class="btn-secondary min-h-11 w-full">
              + Add to library
            </button>
          </div>
        {:else}
          <button type="button" onclick={handleAdd} class="btn-primary min-h-11 w-full">
            + Add to library
          </button>
        {/if}

        <ExternalSearchLinks
          heading="Find this volume"
          title={selection.title}
          author={selection.author}
          isbn={selection.isbn}
          query={selection.query}
          owned={false}
        />
      </div>
    </div>
  </div>
{/if}
