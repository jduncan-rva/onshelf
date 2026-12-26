<script lang="ts">
  import { tick } from 'svelte';
  import { api } from '../lib/api';
  import { CONTENT_WARNING_SEVERITIES, severityLabel } from '../lib/content_warnings.mjs';
  import { trapTabKey } from '../lib/dialog.mjs';
  import {
    CC0_LICENSE_URL,
    buildContributionPostBody,
    formatContributionError,
    formatExcludedWarningsNotice,
    validateContributionNote,
    validateContributionScope
  } from '../lib/openwarnings_contribution.mjs';
  import type { ContentWarning } from '../lib/types';
  import Skeleton from './Skeleton.svelte';

  interface OpenWarningsContributionDraft {
    work: {
      title: string;
      creators: { name: string; role: string }[];
    };
    eligible_warnings: {
      local_id: string;
      label: string;
      canonical_label: string;
      severity: '' | 'minor' | 'moderate' | 'graphic';
      spoiler: boolean;
      scope: string;
      note: string;
      unmapped: boolean;
    }[];
    excluded_closed_source_count: number;
    excluded_dataset_count: number;
    excluded_identical_count: number;
    intake_available: boolean;
    enrichment_disabled: boolean;
  }

  interface EditableWarning {
    local_id: string;
    label: string;
    canonical_label: string;
    severity: ContentWarning['severity'];
    spoiler: boolean;
    scope: string;
    note: string;
    unmapped: boolean;
    selected: boolean;
    expanded: boolean;
  }

  interface Props {
    workId: string;
    bookTitle: string;
    onClose: (restore?: boolean) => void;
  }

  let { workId, bookTitle, onClose }: Props = $props();

  let dialogEl = $state<HTMLDivElement | null>(null);
  let doneBtnEl = $state<HTMLButtonElement | null>(null);
  let loading = $state(true);
  let loadError = $state('');
  let draft = $state<OpenWarningsContributionDraft | null>(null);
  let items = $state<EditableWarning[]>([]);
  let confirmed = $state(false);
  let submitting = $state(false);
  let submitError = $state('');
  let sent = $state(false);

  let loadSeq = 0;

  let excludedNotice = $derived(draft ? formatExcludedWarningsNotice(draft) : '');
  let authorsText = $derived(
    draft?.work.creators?.map((c) => c.name).filter(Boolean).join(', ') ?? ''
  );
  let validationResult = $derived(
    buildContributionPostBody(items, { cc0Confirmed: confirmed, originalObservation: confirmed })
  );
  let unavailable = $derived(Boolean(draft && (draft.enrichment_disabled || !draft.intake_available)));
  let canSubmit = $derived(Boolean(draft && !unavailable && !validationResult.error && !submitting && !sent));

  $effect(() => {
    void workId;
    confirmed = false;
    submitting = false;
    submitError = '';
    sent = false;
    void loadDraft();
    void tick().then(() => dialogEl?.focus({ preventScroll: true }));
  });

  async function loadDraft() {
    const seq = ++loadSeq;
    loading = true;
    loadError = '';
    try {
      const data = await api<OpenWarningsContributionDraft>(
        `/api/v1/works/${encodeURIComponent(workId)}/content-warnings/contribution`,
        { cache: 'no-store' }
      );
      if (seq !== loadSeq) return;
      draft = data;
      items = Array.isArray(data?.eligible_warnings)
        ? data.eligible_warnings.map((w) => ({
            local_id: w.local_id,
            label: w.label,
            canonical_label: w.canonical_label,
            severity: w.severity ?? '',
            spoiler: Boolean(w.spoiler),
            scope: w.scope ?? '',
            note: w.note ?? '',
            unmapped: Boolean(w.unmapped),
            selected: true,
            expanded:
              !w.unmapped &&
              (!validateContributionScope(w.scope ?? '').valid || !validateContributionNote(w.note ?? '').valid)
          }))
        : [];
    } catch {
      if (seq !== loadSeq) return;
      loadError = "Couldn't load the warnings for this book. Try again in a moment.";
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  function dismiss() {
    if (!submitting) onClose(true);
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
      e.stopPropagation();
    }
  }

  function warningSummaryLine(item: EditableWarning): string {
    const parts: string[] = [];
    const sev = severityLabel(item.severity);
    if (sev) parts.push(sev);
    if (item.spoiler) parts.push('Contains spoiler');
    if (item.scope.trim()) parts.push(item.scope.trim());
    return parts.join(' · ');
  }

  async function submitContribution(e: SubmitEvent) {
    e.preventDefault();
    if (!draft || unavailable || submitting || sent) return;
    submitError = '';

    const built = buildContributionPostBody(items, {
      cc0Confirmed: confirmed,
      originalObservation: confirmed
    });
    if (built.error) {
      submitError = built.error;
      return;
    }

    const targetWorkId = workId;
    submitting = true;
    dialogEl?.focus({ preventScroll: true });
    try {
      const res = await fetch(
        `/api/v1/works/${encodeURIComponent(targetWorkId)}/content-warnings/contribution`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          credentials: 'same-origin',
          body: JSON.stringify(built.body)
        }
      );
      const rawText = await res.text();
      if (workId !== targetWorkId) return;
      let data: unknown = null;
      if (rawText) {
        try {
          data = JSON.parse(rawText);
        } catch {
          data = null;
        }
      }
      if (!res.ok) {
        submitError = formatContributionError(res.status, data, res.headers.get('Retry-After') ?? '');
        return;
      }
      sent = true;
      await tick();
      doneBtnEl?.focus({ preventScroll: true });
    } catch {
      if (workId !== targetWorkId) return;
      submitError = "Couldn't reach OnShelf. Check your connection — your suggestion may not have been sent, so try again in a moment.";
    } finally {
      if (workId === targetWorkId) submitting = false;
    }
  }
</script>

<svelte:window onkeydowncapture={onWindowKeydownCapture} />

<div class="fixed inset-0 z-50 flex items-end md:items-center md:justify-center">
  <button
    type="button"
    aria-label="Close suggestion dialog"
    tabindex="-1"
    disabled={submitting}
    onclick={dismiss}
    class="fixed inset-0 bg-black/45"
  ></button>

  <div
    bind:this={dialogEl}
    role="dialog"
    aria-modal="true"
    aria-labelledby="ow-contribute-title"
    aria-busy={loading || submitting ? 'true' : undefined}
    tabindex="-1"
    onkeydown={onDialogKeydown}
    class="elevated relative z-10 flex max-h-[90dvh] w-full flex-col overflow-hidden rounded-t-2xl focus:outline-none md:max-w-lg md:rounded-2xl"
  >
    <header class="flex shrink-0 items-center justify-between gap-3 border-b px-4 py-3 sm:px-5" style="border-color: var(--border);">
      <h2 id="ow-contribute-title" class="font-serif-editorial text-lg font-semibold leading-snug" style="color: var(--ink);">
        Suggest for OpenWarnings
      </h2>
      <button
        type="button"
        onclick={dismiss}
        disabled={submitting}
        aria-label="Close suggestion dialog"
        class="btn-quiet -mr-1.5 min-h-11 min-w-11 shrink-0 px-0"
      >
        <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M6 18 18 6M6 6l12 12" />
        </svg>
      </button>
    </header>

    <div class="min-h-0 flex-1 space-y-4 overflow-y-auto px-4 py-4 pb-[max(1rem,env(safe-area-inset-bottom,0px))] sm:px-5">
      {#if loading}
        <div class="space-y-3" aria-busy="true">
          <span class="sr-only" role="status">Loading warnings…</span>
          <Skeleton class="h-12 w-full" />
          <Skeleton class="h-16 w-full" />
          <Skeleton class="h-16 w-full" />
        </div>
      {:else if loadError}
        <div role="alert" class="alert alert-error">
          <span>{loadError}</span>
          <button type="button" onclick={loadDraft} class="btn-secondary text-xs">Retry</button>
        </div>
      {:else if submitting}
        <!-- State 2: Sending (locked) -->
        <div class="flex flex-col items-center justify-center gap-3 py-10 text-center" role="status" aria-live="polite">
          <span class="ow-spinner" aria-hidden="true"></span>
          <p class="text-sm font-medium" style="color: var(--ink);">Sending suggestion…</p>
        </div>
      {:else if sent}
        <!-- State 3: Confirmed -->
        <div class="flex flex-col items-center justify-center gap-4 py-8 text-center" role="status" aria-live="polite">
          <svg
            class="h-10 w-10"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="1.5"
            stroke-linecap="round"
            stroke-linejoin="round"
            aria-hidden="true"
            style="color: var(--read);"
          >
            <path d="M9 12.75 11.25 15 15 9.75M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0Z" />
          </svg>
          <p class="font-serif-editorial max-w-sm text-base leading-relaxed" style="color: var(--ink);">
            Suggestion sent — thanks for helping improve OpenWarnings for other readers
          </p>
          <button type="button" bind:this={doneBtnEl} onclick={dismiss} class="btn-primary min-w-28">
            Done
          </button>
        </div>
      {:else if draft}
        <!-- State 1: Review & send -->
        <div class="space-y-1">
          <p class="font-serif-editorial text-base font-semibold leading-snug" style="color: var(--ink);">
            {draft.work.title || bookTitle}
          </p>
          {#if authorsText}
            <p class="font-serif-editorial text-sm" style="color: var(--ink-muted);">{authorsText}</p>
          {/if}
          <p class="pt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
            Only the title, author, and warnings you select are shared — never your notes, ratings, or reading history.
          </p>
        </div>

        {#if unavailable}
          <div role="status" class="alert alert-info text-sm">
            Suggestions aren't available right now. Try again later.
          </div>
          <div class="flex justify-end border-t pt-4" style="border-color: var(--border);">
            <button type="button" onclick={dismiss} class="btn-secondary">Close</button>
          </div>
        {:else if items.length === 0}
          <div role="status" class="alert alert-info text-sm">
            No eligible warnings remain to suggest for this book.
          </div>
          <div class="flex justify-end border-t pt-4" style="border-color: var(--border);">
            <button type="button" onclick={dismiss} class="btn-secondary">Close</button>
          </div>
        {:else}
          {#if excludedNotice}
            <p class="text-xs leading-relaxed" style="color: var(--ink-muted);">{excludedNotice}</p>
          {/if}

          <form id="ow-contribute-form" onsubmit={submitContribution} class="space-y-5">
            <ul class="divide-y border-y" style="border-color: var(--border);" aria-label="Warnings to suggest">
              {#each items as item (item.local_id)}
                {@const summary = warningSummaryLine(item)}
                {@const scopeCheck = validateContributionScope(item.scope)}
                {@const noteCheck = validateContributionNote(item.note)}
                <li class="py-1.5">
                  <label class="flex min-h-11 cursor-pointer items-start gap-2.5 py-1.5">
                    <input
                      type="checkbox"
                      bind:checked={item.selected}
                      class="mt-1 h-4 w-4 shrink-0 accent-[var(--pine)]"
                    />
                    <span class="min-w-0 flex-1 space-y-0.5">
                      <span class="block text-sm font-medium leading-snug" style="color: var(--ink);">
                        {item.canonical_label || item.label}
                      </span>
                      {#if item.unmapped}
                        <span class="block text-xs leading-relaxed" style="color: var(--ink-muted);">
                          Custom label — sent for review as a possible new warning.
                        </span>
                      {:else}
                        {#if summary}
                          <span class="block text-xs" style="color: var(--ink-muted);">{summary}</span>
                        {/if}
                        {#if item.note.trim()}
                          <span class="font-serif-editorial block text-xs leading-relaxed" style="color: var(--ink-body);">
                            {item.note.trim()}
                          </span>
                        {/if}
                      {/if}
                    </span>
                  </label>

                  {#if !item.unmapped && item.selected}
                    <details class="pl-6" bind:open={item.expanded}>
                      <summary class="flex min-h-11 cursor-pointer items-center text-xs font-medium" style="color: var(--pine-ink);">
                        Edit details
                      </summary>
                      <div class="space-y-3 pb-3">
                        <div>
                          <span id="ow-sev-{item.local_id}" class="field-label">Severity (optional)</span>
                          <div role="group" aria-labelledby="ow-sev-{item.local_id}" class="segmented mt-1.5 flex w-full">
                            {#each CONTENT_WARNING_SEVERITIES as opt (opt.value)}
                              <button
                                type="button"
                                aria-pressed={item.severity === opt.value}
                                onclick={() => { item.severity = opt.value as ContentWarning['severity']; }}
                                class="segment-btn flex-1 px-2"
                              >
                                {opt.label}
                              </button>
                            {/each}
                          </div>
                        </div>

                        <label class="flex min-h-11 cursor-pointer items-center gap-2.5 text-sm" style="color: var(--ink-body);">
                          <input
                            type="checkbox"
                            bind:checked={item.spoiler}
                            class="h-4 w-4 shrink-0 accent-[var(--pine)]"
                          />
                          <span>Contains spoiler</span>
                        </label>

                        <div>
                          <label for="ow-scope-{item.local_id}" class="field-label">Where it appears (optional)</label>
                          <input
                            id="ow-scope-{item.local_id}"
                            type="text"
                            bind:value={item.scope}
                            placeholder="e.g. chapter 4, brief mention"
                            class="input-field mt-1.5 w-full"
                          />
                          {#if !scopeCheck.valid}
                            <p role="alert" class="mt-1 text-xs" style="color: var(--danger);">{scopeCheck.error}</p>
                          {/if}
                        </div>

                        <div>
                          <label for="ow-note-{item.local_id}" class="field-label">Spoiler-free note (optional)</label>
                          <textarea
                            id="ow-note-{item.local_id}"
                            rows="2"
                            bind:value={item.note}
                            placeholder="Short context without spoilers…"
                            class="input-field font-serif-editorial mt-1.5 w-full"
                          ></textarea>
                          {#if !noteCheck.valid}
                            <p role="alert" class="mt-1 text-xs" style="color: var(--danger);">{noteCheck.error}</p>
                          {/if}
                        </div>
                      </div>
                    </details>
                  {/if}
                </li>
              {/each}
            </ul>

            <label class="flex min-h-11 cursor-pointer items-start gap-2.5 text-sm leading-snug" style="color: var(--ink-body);">
              <input
                id="ow-confirm"
                type="checkbox"
                bind:checked={confirmed}
                class="mt-0.5 h-4 w-4 shrink-0 accent-[var(--pine)]"
              />
              <span>
                I read this book myself (not copied from StoryGraph, Hardcover, or DoesTheDogDie) and release these warnings under
                <a href={CC0_LICENSE_URL} target="_blank" rel="noopener noreferrer" class="font-medium underline" style="color: var(--pine-ink);">
                  CC0-1.0<span class="sr-only"> (opens in new tab)</span>
                </a>.
              </span>
            </label>

            {#if submitError}
              <div role="alert" class="alert alert-error text-xs">{submitError}</div>
            {/if}

            <div class="flex flex-wrap items-center gap-2 border-t pt-4" style="border-color: var(--border);">
              <button type="submit" disabled={!canSubmit} class="btn-primary flex-1 sm:flex-none">
                Send suggestion
              </button>
              <button type="button" onclick={dismiss} class="btn-quiet">
                Cancel
              </button>
            </div>
          </form>
        {/if}
      {/if}
    </div>
  </div>
</div>

<style>
  .ow-spinner {
    width: 1.75rem;
    height: 1.75rem;
    border-radius: 9999px;
    border: 2px solid var(--border);
    border-top-color: var(--pine);
    animation: ow-spin 0.8s linear infinite;
  }
  @keyframes ow-spin {
    to {
      transform: rotate(360deg);
    }
  }
  @media (prefers-reduced-motion: reduce) {
    .ow-spinner {
      animation: none;
    }
  }
</style>
