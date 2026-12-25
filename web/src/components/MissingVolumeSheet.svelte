<script lang="ts">
  import { tick, untrack } from 'svelte';
  import ExternalSearchLinks from './ExternalSearchLinks.svelte';
  import { lockBodyScroll, restoreFocus, trapTabKey } from '../lib/dialog.mjs';
  import { confirmer } from '../lib/feedback.mjs';
  import type { MissingVolumeSelection } from '../lib/types';

  interface Props {
    selection: MissingVolumeSelection | null;
    triggerEl?: HTMLElement | null;
    onClose: () => void;
    onAdd: (selection: MissingVolumeSelection) => void;
  }
  let { selection, triggerEl = null, onClose, onAdd }: Props = $props();

  let dialogEl = $state<HTMLDivElement | null>(null);
  let handingOff = false;

  $effect(() => {
    if (!selection) return;
    handingOff = false;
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
    onClose();
  }

  function handleAdd() {
    if (!selection) return;
    handingOff = true;
    onAdd(selection);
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
          <p class="font-mono-meta text-xs font-semibold tabular-nums" style="color: var(--brass-ink);">
            Missing · #{selection.position}
          </p>
          <h2 id="missing-volume-heading" class="font-serif-editorial mt-0.5 text-lg font-semibold leading-snug" style="color: var(--ink);">
            {selection.seriesName}
          </h2>
        </div>
        <button
          type="button"
          onclick={close}
          class="btn-quiet -mr-1.5 -mt-1 min-h-11 min-w-11 shrink-0 px-0"
          aria-label="Close"
        >
          <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M6 18 18 6M6 6l12 12" />
          </svg>
        </button>
      </header>

      <div class="min-h-0 flex-1 space-y-4 overflow-y-auto px-5 py-4 pb-[calc(1.25rem+env(safe-area-inset-bottom,0px))] sm:px-6 sm:pb-5">
        {#if selection.title || selection.author || selection.isbn}
          <div class="space-y-0.5">
            {#if selection.title}
              <p class="font-serif-editorial text-base font-semibold leading-snug" style="color: var(--ink);">{selection.title}</p>
            {/if}
            {#if selection.author}
              <p class="font-serif-editorial text-sm leading-snug" style="color: var(--ink-muted);">{selection.author}</p>
            {/if}
            {#if selection.isbn}
              <p class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">ISBN {selection.isbn}</p>
            {/if}
          </div>
        {/if}

        <button type="button" onclick={handleAdd} class="btn-primary min-h-11 w-full">
          Add to library
        </button>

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
