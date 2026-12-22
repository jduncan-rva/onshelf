<script lang="ts">
  import { tick } from 'svelte';
  import QuarterStarPicker from './QuarterStarPicker.svelte';
  import { trapTabKey } from '../lib/dialog.mjs';
  import { DNF_REASONS, FACETS, PACE, label } from '../lib/impression.mjs';
  import type { Impression } from '../lib/types';

  export interface WrapUpDraft {
    rating: number | null;
    reflection: string;
    pace: string | null;
    worked: string[];
    dragged: string[];
    dnf_reason: string | null;
    keep: string | null;
  }

  interface Props {
    status: 'read' | 'dnf';
    title: string;
    owned: boolean;
    rating: number | null;
    reflection: string;
    impression: Impression | null;
    onsave: (draft: WrapUpDraft) => void;
    onskip: () => void;
  }
  let { status, title, owned, rating, reflection, impression, onsave, onskip }: Props = $props();

  let dialogEl = $state<HTMLDivElement | null>(null);
  let draftRating = $state<number | null>(rating);
  let draftReflection = $state(reflection);
  let draftPace = $state<string | null>(impression?.pace ?? null);
  let draftWorked = $state<string[]>([...(impression?.worked ?? [])]);
  let draftDragged = $state<string[]>([...(impression?.dragged ?? [])]);
  let draftDNFReason = $state<string | null>(impression?.dnf_reason ?? null);
  let draftKeep = $state<string | null>(status === 'dnf' && impression?.keep === 'reread' ? null : (impression?.keep ?? null));

  let showDragged = $state((impression?.dragged?.length ?? 0) > 0);
  let showRating = $state(status === 'read' || rating !== null);
  let showNote = $state(reflection.trim().length > 0);
  let facetHint = $state('');

  const keepOptions = [
    { value: 'reread', label: 'Reread' },
    { value: 'one_and_done', label: 'One & done' },
    { value: 'unhaul', label: 'Unhaul' }
  ];

  $effect(() => {
    void tick().then(() => dialogEl?.focus({ preventScroll: true }));
  });

  function toggleFacet(kind: 'worked' | 'dragged', value: string) {
    facetHint = '';
    const isWorked = kind === 'worked';
    const current = isWorked ? draftWorked : draftDragged;
    const other = isWorked ? draftDragged : draftWorked;

    if (current.includes(value)) {
      const next = current.filter((v) => v !== value);
      if (isWorked) draftWorked = next;
      else draftDragged = next;
      return;
    }
    if (current.length >= 3) {
      facetHint = `Choose up to 3 for ${isWorked ? 'what worked' : 'what dragged'}.`;
      return;
    }
    const next = [...current, value];
    const nextOther = other.filter((v) => v !== value);
    if (isWorked) {
      draftWorked = next;
      draftDragged = nextOther;
    } else {
      draftDragged = next;
      draftWorked = nextOther;
    }
  }

  function submit(e: SubmitEvent) {
    e.preventDefault();
    onsave({
      rating: draftRating,
      reflection: draftReflection,
      pace: draftPace,
      worked: draftWorked,
      dragged: draftDragged,
      dnf_reason: status === 'dnf' ? draftDNFReason : null,
      keep: draftKeep
    });
  }

  function onWindowKeydownCapture(e: KeyboardEvent) {
    if (e.key === 'Escape' && !e.defaultPrevented) {
      e.preventDefault();
      e.stopPropagation();
      onskip();
    }
  }

  function onDialogKeydown(e: KeyboardEvent) {
    if (e.key === 'Tab' && dialogEl) {
      trapTabKey(dialogEl, e);
    }
  }
</script>

<svelte:window onkeydowncapture={onWindowKeydownCapture} />

<div class="fixed inset-0 z-50 flex items-end md:items-center md:justify-center">
  <button
    type="button"
    aria-label="Skip wrap-up"
    tabindex="-1"
    onclick={onskip}
    class="fixed inset-0 bg-black/45"
  ></button>

  <div
    bind:this={dialogEl}
    role="dialog"
    aria-modal="true"
    aria-labelledby="wrapup-title"
    tabindex="-1"
    onkeydown={onDialogKeydown}
    class="elevated relative z-10 flex max-h-[88dvh] w-full flex-col overflow-hidden rounded-t-2xl focus:outline-none md:max-w-md md:rounded-2xl"
  >
    <form onsubmit={submit} class="flex min-h-0 flex-1 flex-col">
      <!-- Sticky Header -->
      <header class="flex shrink-0 items-start justify-between gap-3 border-b px-4 py-3" style="border-color: var(--border);">
        <div class="min-w-0">
          <h2 id="wrapup-title" class="font-serif-editorial text-lg font-semibold leading-snug" style="color: var(--ink);">
            {status === 'read' ? 'Finished reading' : 'Did not finish'}
          </h2>
          <p class="truncate text-xs" style="color: var(--ink-muted);">{title}</p>
        </div>
        <button
          type="button"
          onclick={onskip}
          aria-label="Close wrap-up"
          class="btn-quiet -mr-1.5 min-w-11 shrink-0 px-0"
        >
          <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M6 18 18 6M6 6l12 12" />
          </svg>
        </button>
      </header>

      <!-- Scrollable Body -->
      <div class="min-h-0 flex-1 space-y-5 overflow-y-auto p-4">
        {#if status === 'read'}
          <!-- 1. Rating (top, first-class) -->
          <div>
            <span id="wrapup-rating" class="field-label mb-1 block">Rating</span>
            <QuarterStarPicker value={draftRating} labelledby="wrapup-rating" onchange={(v) => { draftRating = v; }} />
          </div>

          <!-- 2. What worked? (+ optional Anything drag?) -->
          <div class="space-y-2.5">
            <fieldset>
              <div class="mb-1.5 flex items-baseline justify-between gap-2">
                <legend class="field-label">What worked?</legend>
                <span class="font-mono-meta text-xs" style="color: var(--ink-muted);">
                  {draftWorked.length > 0 ? `${draftWorked.length}/3` : 'up to 3'}
                </span>
              </div>
              <div class="flex flex-wrap gap-1.5">
                {#each FACETS as facet}
                  <button
                    type="button"
                    class="filter-pill capitalize"
                    aria-pressed={draftWorked.includes(facet)}
                    onclick={() => toggleFacet('worked', facet)}
                  >
                    {label(facet)}
                  </button>
                {/each}
              </div>
            </fieldset>

            {#if showDragged}
              <fieldset class="pt-1">
                <div class="mb-1.5 flex items-baseline justify-between gap-2">
                  <legend class="field-label">What dragged?</legend>
                  <span class="font-mono-meta text-xs" style="color: var(--ink-muted);">
                    {draftDragged.length > 0 ? `${draftDragged.length}/3` : 'up to 3'}
                  </span>
                </div>
                <div class="flex flex-wrap gap-1.5">
                  {#each FACETS as facet}
                    <button
                      type="button"
                      class="filter-pill capitalize"
                      aria-pressed={draftDragged.includes(facet)}
                      onclick={() => toggleFacet('dragged', facet)}
                    >
                      {label(facet)}
                    </button>
                  {/each}
                </div>
              </fieldset>
            {:else}
              <button
                type="button"
                class="btn-quiet px-0 text-xs font-medium"
                style="color: var(--pine-ink);"
                onclick={() => { showDragged = true; }}
              >
                + Anything drag?
              </button>
            {/if}

            {#if facetHint}
              <p class="text-xs" role="status" style="color: var(--brass-ink);">{facetHint}</p>
            {/if}
          </div>

          <!-- 3. Pace -->
          <div>
            <span id="wrapup-pace-label" class="field-label mb-1.5 block">Pace</span>
            <div role="group" aria-labelledby="wrapup-pace-label" class="segmented flex w-full">
              {#each PACE as p}
                <button
                  type="button"
                  class="segment-btn flex-1 capitalize"
                  aria-pressed={draftPace === p}
                  onclick={() => { draftPace = draftPace === p ? null : p; }}
                >
                  {p}
                </button>
              {/each}
            </div>
          </div>

          <!-- 4. Shelf decision -->
          <div>
            <span id="wrapup-keep-label" class="field-label mb-1.5 block">Shelf decision</span>
            <div role="group" aria-labelledby="wrapup-keep-label" class="segmented flex w-full">
              {#each keepOptions as opt}
                <button
                  type="button"
                  class="segment-btn flex-1 px-2"
                  aria-pressed={draftKeep === opt.value}
                  onclick={() => { draftKeep = draftKeep === opt.value ? null : opt.value; }}
                >
                  {opt.label}
                </button>
              {/each}
            </div>
          </div>

          <!-- 5. Optional collapsed note -->
          <div>
            {#if showNote}
              <label for="wrapup-reflection" class="field-label mb-1.5 block">Note</label>
              <textarea
                id="wrapup-reflection"
                rows="3"
                bind:value={draftReflection}
                placeholder="What stayed with you?"
                class="input-field font-serif-editorial w-full"
              ></textarea>
            {:else}
              <button
                type="button"
                class="btn-quiet px-0 text-xs font-medium"
                style="color: var(--pine-ink);"
                onclick={() => { showNote = true; }}
              >
                + Add a note
              </button>
            {/if}
          </div>
        {:else}
          <!-- DNF: 1. Why did you stop? -->
          <fieldset>
            <legend class="field-label mb-1.5">Why did you stop?</legend>
            <div class="flex flex-wrap gap-1.5">
              {#each DNF_REASONS as reason}
                <button
                  type="button"
                  class="filter-pill capitalize"
                  aria-pressed={draftDNFReason === reason}
                  onclick={() => { draftDNFReason = draftDNFReason === reason ? null : reason; }}
                >
                  {label(reason)}
                </button>
              {/each}
            </div>
          </fieldset>

          <!-- DNF: 2. Shelf decision (owned copies only) -->
          {#if owned}
            <div>
              <span class="field-label mb-1.5 block">Shelf decision</span>
              <button
                type="button"
                class="filter-pill"
                aria-pressed={draftKeep === 'unhaul'}
                onclick={() => { draftKeep = draftKeep === 'unhaul' ? null : 'unhaul'; }}
              >
                Unhaul
              </button>
            </div>
          {/if}

          <!-- DNF: 3. Optional collapsed rating & note -->
          <div class="space-y-3 border-t pt-3" style="border-color: var(--border);">
            {#if showRating}
              <div>
                <span id="wrapup-rating" class="field-label mb-1 block">Rating</span>
                <QuarterStarPicker value={draftRating} labelledby="wrapup-rating" onchange={(v) => { draftRating = v; }} />
              </div>
            {/if}

            {#if showNote}
              <div>
                <label for="wrapup-reflection" class="field-label mb-1.5 block">Note</label>
                <textarea
                  id="wrapup-reflection"
                  rows="3"
                  bind:value={draftReflection}
                  placeholder="What made you stop reading?"
                  class="input-field font-serif-editorial w-full"
                ></textarea>
              </div>
            {/if}

            {#if !showRating || !showNote}
              <div class="flex flex-wrap items-center gap-4">
                {#if !showRating}
                  <button
                    type="button"
                    class="btn-quiet px-0 text-xs font-medium"
                    style="color: var(--pine-ink);"
                    onclick={() => { showRating = true; }}
                  >
                    + Add rating
                  </button>
                {/if}
                {#if !showNote}
                  <button
                    type="button"
                    class="btn-quiet px-0 text-xs font-medium"
                    style="color: var(--pine-ink);"
                    onclick={() => { showNote = true; }}
                  >
                    + Add a note
                  </button>
                {/if}
              </div>
            {/if}
          </div>
        {/if}
      </div>

      <!-- Sticky Footer -->
      <footer
        class="flex shrink-0 items-center justify-between gap-3 border-t px-4 py-3 pb-[calc(0.75rem+env(safe-area-inset-bottom,0px))] md:pb-3"
        style="border-color: var(--border); background-color: var(--surface);"
      >
        <button type="button" class="btn-quiet px-3" onclick={onskip}>Skip</button>
        <button type="submit" class="btn-primary px-5">Save</button>
      </footer>
    </form>
  </div>
</div>
