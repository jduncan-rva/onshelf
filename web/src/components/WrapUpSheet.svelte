<script lang="ts">
  import { tick } from 'svelte';
  import QuarterStarPicker from './QuarterStarPicker.svelte';
  import { trapTabKey } from '../lib/dialog.mjs';
  import {
    DNF_REASONS,
    FACETS,
    MOODS,
    PACE,
    impressionSheetSubtitle,
    impressionSheetTitle,
    keepOptionsForStatus,
    label,
    statusCleanedImpression,
    toggleImpression
  } from '../lib/impression.mjs';
  import type { Impression, UserBook } from '../lib/types';

  export interface WrapUpDraft {
    rating: number | null;
    reflection: string;
    moods: string[];
    pace: string | null;
    worked: string[];
    dragged: string[];
    dnf_reason: string | null;
    keep: string | null;
  }

  interface Props {
    status: UserBook['status'];
    mode?: 'auto' | 'manual';
    title: string;
    rating: number | null;
    reflection: string;
    impression: Impression | null;
    onsave: (draft: WrapUpDraft, openingImpression: Impression) => Promise<string> | string | void;
    onskip: () => void;
  }
  let { status, mode = 'auto', title, rating, reflection, impression, onsave, onskip }: Props = $props();

  const initial = statusCleanedImpression(impression, status);
  let dialogEl = $state<HTMLDivElement | null>(null);
  let draftRating = $state<number | null>(rating);
  let draftReflection = $state(reflection);
  let draftMoods = $state<string[]>([...initial.moods]);
  let draftPace = $state<string | null>(initial.pace);
  let draftWorked = $state<string[]>([...initial.worked]);
  let draftDragged = $state<string[]>([...initial.dragged]);
  let draftDNFReason = $state<string | null>(initial.dnf_reason);
  let draftKeep = $state<string | null>(initial.keep);

  let showDragged = $state(initial.dragged.length > 0);
  let showRating = $state(status !== 'dnf' || rating !== null);
  let showNote = $state(reflection.trim().length > 0);
  let moodHint = $state('');
  let facetHint = $state('');
  let saveError = $state('');
  let saving = $state(false);

  const isDNF = $derived(status === 'dnf');
  const isAuto = $derived(mode === 'auto');
  const heading = $derived(impressionSheetTitle(status));
  const subtitle = $derived(impressionSheetSubtitle(status, mode));
  const keepOptions = $derived(keepOptionsForStatus(status));
  const cancelLabel = $derived(isAuto ? 'Skip' : 'Cancel');
  const closeAriaLabel = $derived(isAuto ? 'Skip wrap-up' : 'Close impression sheet');

  $effect(() => {
    void tick().then(() => dialogEl?.focus({ preventScroll: true }));
  });

  function currentDraftImpression(): Impression {
    return {
      summary: initial.summary,
      moods: draftMoods,
      pace: draftPace,
      worked: draftWorked,
      dragged: draftDragged,
      dnf_reason: isDNF ? draftDNFReason : null,
      keep: draftKeep
    };
  }

  function applyToggle(field: 'moods' | 'pace' | 'worked' | 'dragged' | 'dnf_reason' | 'keep', value: string) {
    if (field === 'moods') moodHint = '';
    if (field === 'worked' || field === 'dragged') facetHint = '';
    saveError = '';

    const result = toggleImpression(currentDraftImpression(), field, value, status);
    if (result.error) {
      if (field === 'moods') moodHint = result.error;
      else if (field === 'worked' || field === 'dragged') facetHint = result.error;
      else saveError = result.error;
      return;
    }

    const next = result.value;
    if (field === 'moods') draftMoods = next.moods;
    else if (field === 'pace') draftPace = next.pace;
    else if (field === 'worked') draftWorked = next.worked;
    else if (field === 'dragged') draftDragged = next.dragged;
    else if (field === 'dnf_reason') draftDNFReason = next.dnf_reason;
    else if (field === 'keep') draftKeep = next.keep;
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (saving) return;
    saving = true;
    saveError = '';
    try {
      const err = await onsave({
        rating: draftRating,
        reflection: draftReflection,
        moods: draftMoods,
        pace: draftPace,
        worked: draftWorked,
        dragged: draftDragged,
        dnf_reason: isDNF ? draftDNFReason : null,
        keep: isDNF && draftKeep === 'reread' ? null : draftKeep
      }, initial);
      if (typeof err === 'string' && err) saveError = err;
    } catch (err) {
      saveError = err instanceof Error && err.message ? err.message : 'Could not save impression';
    } finally {
      saving = false;
    }
  }

  function dismiss() {
    if (!saving) onskip();
  }

  function onWindowKeydownCapture(e: KeyboardEvent) {
    if (e.key === 'Escape' && !e.defaultPrevented) {
      e.preventDefault();
      e.stopPropagation();
      dismiss();
    }
  }

  function onDialogKeydown(e: KeyboardEvent) {
    if (e.key === 'Tab' && dialogEl) {
      trapTabKey(e, dialogEl);
    }
  }
</script>

<svelte:window onkeydowncapture={onWindowKeydownCapture} />

<div class="fixed inset-0 z-50 flex items-end md:items-center md:justify-center">
  <button
    type="button"
    aria-label={closeAriaLabel}
    tabindex="-1"
    onclick={dismiss}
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
            {heading}
          </h2>
          <p class="truncate text-xs" style="color: var(--ink-muted);">{title}{#if subtitle} · {subtitle}{/if}</p>
        </div>
        <button
          type="button"
          onclick={dismiss}
          disabled={saving}
          aria-label={closeAriaLabel}
          class="btn-quiet -mr-1.5 min-w-11 shrink-0 px-0"
        >
          <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M6 18 18 6M6 6l12 12" />
          </svg>
        </button>
      </header>

      <!-- Scrollable Body -->
      <div class="min-h-0 flex-1 space-y-5 overflow-y-auto p-4">
        {#if !isDNF}
          {#if isAuto}
            <div>
              <span id="wrapup-rating" class="field-label mb-1 block">Rating</span>
              <QuarterStarPicker value={draftRating} labelledby="wrapup-rating" onchange={(v) => { if (!saving) draftRating = v; }} />
            </div>
          {/if}
        {:else}
          <fieldset>
            <legend class="field-label mb-1.5">Why did you stop?</legend>
            <div class="flex flex-wrap gap-1.5">
              {#each DNF_REASONS as reason}
                <button
                  type="button"
                  class="filter-pill capitalize"
                  aria-pressed={draftDNFReason === reason}
                  disabled={saving}
                  onclick={() => applyToggle('dnf_reason', reason)}
                >
                  {label(reason)}
                </button>
              {/each}
            </div>
          </fieldset>
        {/if}

        <!-- Visible canonical moods -->
        <div class="space-y-1.5">
          <fieldset>
            <div class="mb-1.5 flex items-baseline justify-between gap-2">
              <legend class="field-label">Moods</legend>
              <span class="font-mono-meta text-xs" style="color: var(--ink-muted);">
                {draftMoods.length > 0 ? `${draftMoods.length}/3` : 'up to 3'}
              </span>
            </div>
            <div class="flex flex-wrap gap-1.5">
              {#each MOODS as mood}
                <button
                  type="button"
                  class="filter-pill capitalize"
                  aria-pressed={draftMoods.includes(mood)}
                  disabled={saving}
                  onclick={() => applyToggle('moods', mood)}
                >
                  {label(mood)}
                </button>
              {/each}
            </div>
          </fieldset>
          {#if moodHint}
            <p class="text-xs" role="status" style="color: var(--brass-ink);">{moodHint}</p>
          {/if}
        </div>

        <!-- What worked? (+ optional Anything drag?) -->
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
                  disabled={saving}
                  onclick={() => applyToggle('worked', facet)}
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
                    disabled={saving}
                    onclick={() => applyToggle('dragged', facet)}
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
              disabled={saving}
              onclick={() => { showDragged = true; }}
            >
              + Anything drag?
            </button>
          {/if}

          {#if facetHint}
            <p class="text-xs" role="status" style="color: var(--brass-ink);">{facetHint}</p>
          {/if}
        </div>

        <!-- Pace -->
        <div>
          <span id="wrapup-pace-label" class="field-label mb-1.5 block">Pace</span>
          <div role="group" aria-labelledby="wrapup-pace-label" class="segmented flex w-full">
            {#each PACE as p}
              <button
                type="button"
                class="segment-btn flex-1 capitalize"
                aria-pressed={draftPace === p}
                disabled={saving}
                onclick={() => applyToggle('pace', p)}
              >
                {label(p)}
              </button>
            {/each}
          </div>
        </div>

        <!-- Shelf decision (no reread on DNF) -->
        <div>
          <span id="wrapup-keep-label" class="field-label mb-1.5 block">Shelf decision</span>
          <div role="group" aria-labelledby="wrapup-keep-label" class="segmented flex w-full">
            {#each keepOptions as opt}
              <button
                type="button"
                class="segment-btn flex-1 px-2"
                aria-pressed={draftKeep === opt.value}
                disabled={saving}
                onclick={() => applyToggle('keep', opt.value)}
              >
                {opt.label}
              </button>
            {/each}
          </div>
        </div>

        <!-- Optional rating (collapsed on DNF) & optional note -->
        {#if !isDNF}
          <div>
            {#if showNote}
              <label for="wrapup-reflection" class="field-label mb-1.5 block">Note</label>
              <textarea
                id="wrapup-reflection"
                rows="3"
                bind:value={draftReflection}
                disabled={saving}
                placeholder="What stayed with you?"
                class="input-field font-serif-editorial w-full"
              ></textarea>
            {:else}
              <button
                type="button"
                class="btn-quiet px-0 text-xs font-medium"
                style="color: var(--pine-ink);"
                disabled={saving}
                onclick={() => { showNote = true; }}
              >
                + Add a note
              </button>
            {/if}
          </div>
        {:else}
          <div class="space-y-3 border-t pt-3" style="border-color: var(--border);">
            {#if isAuto && showRating}
              <div>
                <span id="wrapup-rating" class="field-label mb-1 block">Rating</span>
                <QuarterStarPicker value={draftRating} labelledby="wrapup-rating" onchange={(v) => { if (!saving) draftRating = v; }} />
              </div>
            {/if}

            {#if showNote}
              <div>
                <label for="wrapup-reflection" class="field-label mb-1.5 block">Note</label>
                <textarea
                  id="wrapup-reflection"
                  rows="3"
                  bind:value={draftReflection}
                  disabled={saving}
                  placeholder="What made you stop reading?"
                  class="input-field font-serif-editorial w-full"
                ></textarea>
              </div>
            {/if}

            {#if (isAuto && !showRating) || !showNote}
              <div class="flex flex-wrap items-center gap-4">
                {#if isAuto && !showRating}
                  <button
                    type="button"
                    class="btn-quiet px-0 text-xs font-medium"
                    style="color: var(--pine-ink);"
                    disabled={saving}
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
                    disabled={saving}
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

      {#if saveError}
        <div class="shrink-0 border-t px-4 pt-3" style="border-color: var(--border); background-color: var(--surface);">
          <div role="alert" class="alert alert-error">{saveError}</div>
        </div>
      {/if}

      <!-- Sticky Footer -->
      <footer
        class="flex shrink-0 items-center justify-between gap-3 border-t px-4 py-3 pb-[calc(0.75rem+env(safe-area-inset-bottom,0px))] md:pb-3"
        style="border-color: var(--border); background-color: var(--surface);"
      >
        <button type="button" class="btn-quiet px-3" disabled={saving} onclick={dismiss}>{cancelLabel}</button>
        <button type="submit" class="btn-primary px-5" disabled={saving}>{saving ? 'Saving…' : 'Save'}</button>
      </footer>
    </form>
  </div>
</div>
