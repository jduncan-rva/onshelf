<script lang="ts">
  import { tick } from 'svelte';
  import { api } from '../lib/api';
  import { CONTENT_WARNING_SEVERITIES } from '../lib/content_warnings.mjs';
  import { trapTabKey } from '../lib/dialog.mjs';
  import { feedback } from '../lib/feedback.mjs';
  import {
    CC0_LICENSE_URL,
    CONTRIBUTION_NOTE_MAX_BYTES,
    CONTRIBUTION_SCOPE_MAX_CHARS,
    buildContributionIntakePayload,
    buildContributionPostBody,
    buildGitHubIssueUrl,
    formatContributionError,
    formatContributionYaml,
    formatExcludedWarningsNotice,
    safeContributionLink,
    slugifyContributionFilename,
    validateContributionNote,
    validateContributionScope
  } from '../lib/openwarnings_contribution.mjs';
  import type { ContentWarning, OpenWarningsIdentifiers } from '../lib/types';
  import Skeleton from './Skeleton.svelte';

  interface OpenWarningsContributionDraft {
    work: {
      media_type: 'book';
      title: string;
      creators: { name: string; role: string }[];
      release_year?: number;
      identifiers: OpenWarningsIdentifiers;
    };
    eligible_warnings: {
      local_id: string;
      label: string;
      canonical_id: string;
      canonical_label: string;
      domain: string;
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
    intake_url?: string;
  }

  interface OpenWarningsContributionResult {
    status: string;
    pr_number?: number;
    pr_url?: string;
    issue_number?: number;
    issue_url?: string;
    work_id?: string;
    file_path?: string;
  }

  interface EditableWarning {
    local_id: string;
    label: string;
    canonical_id: string;
    canonical_label: string;
    domain: string;
    severity: ContentWarning['severity'];
    spoiler: boolean;
    scope: string;
    note: string;
    unmapped: boolean;
    selected: boolean;
  }

  interface Props {
    workId: string;
    bookTitle: string;
    onClose: (restore?: boolean) => void;
  }

  let { workId, bookTitle, onClose }: Props = $props();

  let dialogEl = $state<HTMLDivElement | null>(null);
  let loading = $state(true);
  let loadError = $state('');
  let draft = $state<OpenWarningsContributionDraft | null>(null);
  let items = $state<EditableWarning[]>([]);
  let cc0Confirmed = $state(false);
  let originalObservation = $state(false);
  let submitting = $state(false);
  let submitError = $state('');
  let result = $state<OpenWarningsContributionResult | null>(null);
  let exportError = $state('');
  let copyDone = $state(false);
  let copyTimer: ReturnType<typeof setTimeout> | null = null;

  let loadSeq = 0;

  let canonicalItems = $derived(items.filter((w) => !w.unmapped));
  let unmappedItems = $derived(items.filter((w) => w.unmapped));
  let excludedNotice = $derived(draft ? formatExcludedWarningsNotice(draft) : '');

  let validationResult = $derived(
    buildContributionPostBody(items, { cc0Confirmed, originalObservation })
  );
  let intakePayload = $derived(
    draft ? buildContributionIntakePayload(draft.work, items, { cc0Confirmed, originalObservation }) : null
  );
  let yamlText = $derived(intakePayload ? formatContributionYaml(intakePayload) : '');
  let yamlFilename = $derived(
    draft ? slugifyContributionFilename(draft.work.title, draft.work.release_year) : 'book.yaml'
  );
  let githubIssueUrl = $derived(intakePayload ? buildGitHubIssueUrl(intakePayload) : '');
  let canExportOrSubmit = $derived(Boolean(draft && !validationResult.error));
  let canSubmitToIntake = $derived(
    Boolean(draft?.intake_available && !draft?.enrichment_disabled && canExportOrSubmit && !submitting && !result)
  );
  let resultLink = $derived(result ? safeContributionLink(result) : null);
  let selectionCount = $derived(items.filter((w) => w.selected).length);

  $effect(() => {
    void workId;
    cc0Confirmed = false;
    originalObservation = false;
    submitError = '';
    result = null;
    exportError = '';
    copyDone = false;
    void loadDraft();
    void tick().then(() => dialogEl?.focus({ preventScroll: true }));
    return () => {
      if (copyTimer) {
        clearTimeout(copyTimer);
        copyTimer = null;
      }
    };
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
            canonical_id: w.canonical_id,
            canonical_label: w.canonical_label,
            domain: w.domain,
            severity: w.severity ?? '',
            spoiler: Boolean(w.spoiler),
            scope: w.scope ?? '',
            note: w.note ?? '',
            unmapped: Boolean(w.unmapped),
            selected: true
          }))
        : [];
    } catch (err) {
      if (seq !== loadSeq) return;
      loadError = err instanceof Error && err.message ? err.message : 'Could not load contribution details.';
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

  async function submitContribution(e: SubmitEvent) {
    e.preventDefault();
    if (!draft || submitting || result) return;
    submitError = '';
    exportError = '';

    const built = buildContributionPostBody(items, { cc0Confirmed, originalObservation });
    if (built.error) {
      submitError = built.error;
      return;
    }
    if (draft.enrichment_disabled || !draft.intake_available) {
      submitError = 'Direct submission is not available on this server. Use GitHub Issue or YAML below.';
      return;
    }

    const targetWorkId = workId;
    submitting = true;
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
          data = { error: rawText };
        }
      }
      if (!res.ok) {
        submitError = formatContributionError(res.status, data, res.headers.get('Retry-After') ?? '');
        return;
      }
      result = data as OpenWarningsContributionResult;
      feedback.success('Contribution submitted to OpenWarnings');
    } catch {
      if (workId !== targetWorkId) return;
      submitError = "Couldn't reach OnShelf. Your contribution may or may not have been sent — check before trying again.";
    } finally {
      if (workId === targetWorkId) submitting = false;
    }
  }

  function requireExportGate(): boolean {
    exportError = '';
    if (validationResult.error) {
      exportError = validationResult.error;
      return false;
    }
    return true;
  }

  async function copyYaml() {
    if (!requireExportGate()) return;
    try {
      if (!navigator.clipboard?.writeText) {
        exportError = 'Clipboard is unavailable in this browser. Use Download YAML instead.';
        return;
      }
      await navigator.clipboard.writeText(yamlText);
      copyDone = true;
      feedback.success('YAML copied to clipboard');
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copyDone = false;
        copyTimer = null;
      }, 2000);
    } catch {
      exportError = 'Could not copy YAML to clipboard. Use Download YAML instead.';
    }
  }

  function downloadYaml() {
    if (!requireExportGate()) return;
    try {
      const blob = new Blob([yamlText], { type: 'application/yaml;charset=utf-8' });
      const url = URL.createObjectURL(blob);
      const link = document.createElement('a');
      link.href = url;
      link.download = yamlFilename;
      document.body.appendChild(link);
      link.click();
      link.remove();
      URL.revokeObjectURL(url);
      feedback.success(`Downloaded ${yamlFilename}`);
    } catch {
      exportError = 'Could not download YAML file.';
    }
  }
</script>

<svelte:window onkeydowncapture={onWindowKeydownCapture} />

<div class="fixed inset-0 z-50 flex items-end md:items-center md:justify-center">
  <button
    type="button"
    aria-label="Close contribution dialog"
    tabindex="-1"
    onclick={dismiss}
    class="fixed inset-0 bg-black/45"
  ></button>

  <div
    bind:this={dialogEl}
    role="dialog"
    aria-modal="true"
    aria-labelledby="ow-contribute-title"
    tabindex="-1"
    onkeydown={onDialogKeydown}
    class="elevated relative z-10 flex max-h-[90dvh] w-full flex-col overflow-hidden rounded-t-2xl focus:outline-none md:max-w-2xl md:rounded-2xl"
  >
    <header class="flex shrink-0 items-start justify-between gap-3 border-b px-4 py-3 sm:px-5" style="border-color: var(--border);">
      <div class="min-w-0">
        <h2 id="ow-contribute-title" class="font-serif-editorial text-lg font-semibold leading-snug" style="color: var(--ink);">
          Contribute to OpenWarnings
        </h2>
        <p class="truncate text-xs" style="color: var(--ink-muted);">
          {draft?.work.title || bookTitle} · Explicit CC0-1.0 review
        </p>
      </div>
      <button
        type="button"
        onclick={dismiss}
        disabled={submitting}
        aria-label="Close contribution dialog"
        class="btn-quiet -mr-1.5 min-h-11 min-w-11 shrink-0 px-0"
      >
        <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M6 18 18 6M6 6l12 12" />
        </svg>
      </button>
    </header>

    <div class="min-h-0 flex-1 space-y-5 overflow-y-auto px-4 py-4 pb-[max(1rem,env(safe-area-inset-bottom,0px))] sm:px-5">
      {#if loading}
        <div class="space-y-3" aria-busy="true">
          <span class="sr-only" role="status">Loading contribution preview…</span>
          <Skeleton class="h-16 w-full" />
          <Skeleton class="h-24 w-full" />
          <Skeleton class="h-20 w-full" />
        </div>
      {:else if loadError}
        <div role="alert" class="alert alert-error">
          <span>{loadError}</span>
          <button type="button" onclick={loadDraft} class="btn-secondary text-xs">Retry</button>
        </div>
      {:else if draft}
        <!-- Public metadata preview -->
        <section class="rounded-[0.625rem] border p-3.5" style="background-color: var(--panel); border-color: var(--border);" aria-labelledby="ow-pub-meta-heading">
          <h3 id="ow-pub-meta-heading" class="subsection-heading">Public book metadata</h3>
          <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
            Only public catalog fields and your selected warnings are shared. Private notes, ratings, impressions, tags, and reading history are never included.
          </p>
          <dl class="mt-3 grid grid-cols-1 gap-x-4 gap-y-2 text-xs sm:grid-cols-2">
            <div>
              <dt class="font-medium" style="color: var(--ink-muted);">Title</dt>
              <dd class="font-serif-editorial mt-0.5 text-sm" style="color: var(--ink);">{draft.work.title}</dd>
            </div>
            <div>
              <dt class="font-medium" style="color: var(--ink-muted);">Creators</dt>
              <dd class="mt-0.5" style="color: var(--ink-body);">
                {draft.work.creators?.length ? draft.work.creators.map((c) => c.name).join(', ') : 'None listed'}
              </dd>
            </div>
            {#if draft.work.release_year}
              <div>
                <dt class="font-medium" style="color: var(--ink-muted);">Release year</dt>
                <dd class="font-mono-meta mt-0.5 tabular-nums" style="color: var(--ink-body);">{draft.work.release_year}</dd>
              </div>
            {/if}
            {#if draft.work.identifiers?.isbn13?.length || draft.work.identifiers?.isbn10?.length || draft.work.identifiers?.openlibrary_work}
              <div>
                <dt class="font-medium" style="color: var(--ink-muted);">Identifiers</dt>
                <dd class="font-mono-meta mt-0.5 space-y-0.5 break-all tabular-nums" style="color: var(--ink-body);">
                  {#if draft.work.identifiers.isbn13?.length}<div>ISBN-13: {draft.work.identifiers.isbn13.join(', ')}</div>{/if}
                  {#if draft.work.identifiers.isbn10?.length}<div>ISBN-10: {draft.work.identifiers.isbn10.join(', ')}</div>{/if}
                  {#if draft.work.identifiers.openlibrary_work}<div>Open Library: {draft.work.identifiers.openlibrary_work}</div>{/if}
                </dd>
              </div>
            {/if}
          </dl>
        </section>

        {#if excludedNotice}
          <div class="alert alert-info text-xs" role="status">
            <span>{excludedNotice}</span>
          </div>
        {/if}

        {#if items.length === 0}
          <div class="alert alert-info text-sm">
            No eligible manual warnings remain to contribute for this book.
          </div>
        {:else}
          <form id="ow-contribute-form" onsubmit={submitContribution} class="space-y-5">
            {#if canonicalItems.length > 0}
              <section aria-labelledby="ow-canonical-heading" class="space-y-3">
                <div class="flex items-baseline justify-between gap-2">
                  <h3 id="ow-canonical-heading" class="subsection-heading">Canonical warnings</h3>
                  <span class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">
                    {canonicalItems.filter((w) => w.selected).length}/{canonicalItems.length} selected
                  </span>
                </div>

                <div class="divide-y rounded-[0.625rem] border" style="border-color: var(--border);">
                  {#each canonicalItems as item (item.local_id)}
                    {@const noteCheck = validateContributionNote(item.note)}
                    {@const scopeCheck = validateContributionScope(item.scope)}
                    <div class="space-y-3 p-3.5">
                      <label class="flex min-h-11 cursor-pointer items-start gap-2.5">
                        <input
                          type="checkbox"
                          bind:checked={item.selected}
                          disabled={submitting || Boolean(result)}
                          class="mt-1 h-4 w-4 shrink-0 accent-[var(--pine)]"
                        />
                        <span class="min-w-0">
                          <span class="block text-sm font-medium" style="color: var(--ink);">
                            {item.canonical_label || item.label}
                          </span>
                          <span class="font-mono-meta block text-xs" style="color: var(--ink-muted);">
                            {item.canonical_id}{#if item.domain} · {item.domain}{/if}
                          </span>
                        </span>
                      </label>

                      {#if item.selected}
                        <div class="space-y-3 pl-6">
                          <div>
                            <span id="ow-sev-{item.local_id}" class="field-label">Severity (optional)</span>
                            <div role="group" aria-labelledby="ow-sev-{item.local_id}" class="segmented mt-1.5 flex w-full">
                              {#each CONTENT_WARNING_SEVERITIES as opt (opt.value)}
                                <button
                                  type="button"
                                  aria-pressed={item.severity === opt.value}
                                  disabled={submitting || Boolean(result)}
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
                              disabled={submitting || Boolean(result)}
                              class="h-4 w-4 shrink-0 accent-[var(--pine)]"
                            />
                            <span>Contains spoiler</span>
                          </label>

                          <div>
                            <div class="flex items-baseline justify-between gap-2">
                              <label for="ow-scope-{item.local_id}" class="field-label">Scope (optional)</label>
                              <span
                                class="font-mono-meta text-xs tabular-nums"
                                style="color: {scopeCheck.valid ? 'var(--ink-muted)' : 'var(--danger)'};"
                              >
                                {scopeCheck.length}/{CONTRIBUTION_SCOPE_MAX_CHARS}
                              </span>
                            </div>
                            <input
                              id="ow-scope-{item.local_id}"
                              type="text"
                              bind:value={item.scope}
                              disabled={submitting || Boolean(result)}
                              placeholder="e.g. chapter 4, brief mention"
                              class="input-field mt-1.5 w-full"
                            />
                            {#if !scopeCheck.valid}
                              <p role="alert" class="mt-1 text-xs" style="color: var(--danger);">{scopeCheck.error}</p>
                            {/if}
                          </div>

                          <div>
                            <div class="flex items-baseline justify-between gap-2">
                              <label for="ow-note-{item.local_id}" class="field-label">Spoiler-free note (optional)</label>
                              <span
                                class="font-mono-meta text-xs tabular-nums"
                                style="color: {noteCheck.valid ? 'var(--ink-muted)' : 'var(--danger)'};"
                              >
                                {noteCheck.bytes}/{CONTRIBUTION_NOTE_MAX_BYTES} bytes
                              </span>
                            </div>
                            <textarea
                              id="ow-note-{item.local_id}"
                              rows="2"
                              bind:value={item.note}
                              disabled={submitting || Boolean(result)}
                              placeholder="Short, spoiler-free context…"
                              class="input-field font-serif-editorial mt-1.5 w-full"
                            ></textarea>
                            {#if !noteCheck.valid}
                              <p role="alert" class="mt-1 text-xs" style="color: var(--danger);">{noteCheck.error}</p>
                            {/if}
                          </div>
                        </div>
                      {/if}
                    </div>
                  {/each}
                </div>
              </section>
            {/if}

            {#if unmappedItems.length > 0}
              <section aria-labelledby="ow-unmapped-heading" class="space-y-2.5">
                <div>
                  <h3 id="ow-unmapped-heading" class="subsection-heading">Taxonomy suggestions (unmapped labels)</h3>
                  <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
                    These custom labels do not match a canonical OpenWarnings ID yet and will be submitted under
                    <span class="font-mono-meta">unmapped_labels</span> for taxonomy review.
                  </p>
                </div>
                <div class="divide-y rounded-[0.625rem] border" style="border-color: var(--border);">
                  {#each unmappedItems as item (item.local_id)}
                    <label class="flex min-h-11 cursor-pointer items-center gap-2.5 px-3.5 py-2.5">
                      <input
                        type="checkbox"
                        bind:checked={item.selected}
                        disabled={submitting || Boolean(result)}
                        class="h-4 w-4 shrink-0 accent-[var(--pine)]"
                      />
                      <span class="min-w-0 text-sm font-medium" style="color: var(--ink);">{item.label}</span>
                    </label>
                  {/each}
                </div>
              </section>
            {/if}

            <!-- Collapsible exact JSON preview -->
            <details class="border-t pt-2" style="border-color: var(--border);">
              <summary class="flex min-h-11 cursor-pointer items-center text-xs font-medium" style="color: var(--ink-muted);">
                Preview exact outgoing JSON payload
              </summary>
              <pre class="font-mono-meta mt-2 max-h-64 overflow-auto rounded-[0.625rem] border p-3 text-xs leading-relaxed" style="background-color: var(--panel); border-color: var(--border); color: var(--ink-body);">{JSON.stringify(intakePayload, null, 2)}</pre>
            </details>

            <!-- Explicit unchecked-by-default confirmations -->
            <fieldset class="space-y-2 border-t pt-4" style="border-color: var(--border);">
              <legend class="subsection-heading mb-1">Required confirmations</legend>
              <label class="flex min-h-11 cursor-pointer items-start gap-2.5 text-sm leading-snug" style="color: var(--ink-body);">
                <input
                  id="ow-confirm-cc0"
                  type="checkbox"
                  bind:checked={cc0Confirmed}
                  disabled={submitting || Boolean(result)}
                  class="mt-0.5 h-4 w-4 shrink-0 accent-[var(--pine)]"
                />
                <span>
                  I dedicate these warnings to the public domain under
                  <a href={CC0_LICENSE_URL} target="_blank" rel="noopener noreferrer" class="font-medium underline" style="color: var(--pine-ink);">
                    CC0-1.0<span class="sr-only"> (opens in new tab)</span>
                  </a>.
                </span>
              </label>
              <label class="flex min-h-11 cursor-pointer items-start gap-2.5 text-sm leading-snug" style="color: var(--ink-body);">
                <input
                  id="ow-confirm-original"
                  type="checkbox"
                  bind:checked={originalObservation}
                  disabled={submitting || Boolean(result)}
                  class="mt-0.5 h-4 w-4 shrink-0 accent-[var(--pine)]"
                />
                <span>
                  These warnings are my first-hand observation and were not copied from closed sites such as StoryGraph, Hardcover, or DoesTheDogDie.
                </span>
              </label>
            </fieldset>

            {#if draft.enrichment_disabled}
              <div role="status" class="alert alert-warning text-xs">
                Remote requests are disabled on this server (<span class="font-mono-meta">ONSHELF_DISABLE_ENRICHMENT=1</span>). Direct submission is off; use GitHub Issue or YAML below.
              </div>
            {:else if !draft.intake_available}
              <div role="status" class="alert alert-info text-xs">
                No direct OpenWarnings intake endpoint is configured on this server. You can contribute via pre-filled GitHub Issue or YAML below.
              </div>
            {/if}

            {#if submitError}
              <div role="alert" class="alert alert-error text-xs">{submitError}</div>
            {/if}

            {#if exportError}
              <div role="alert" class="alert alert-error text-xs">{exportError}</div>
            {/if}

            {#if result}
              <div role="status" class="alert alert-success text-sm">
                <div class="space-y-1">
                  <p class="font-medium">Submitted to OpenWarnings.</p>
                  {#if resultLink}
                    <a
                      href={resultLink.url}
                      target="_blank"
                      rel="noopener noreferrer"
                      class="inline-flex min-h-11 items-center gap-1 font-medium underline"
                      style="color: var(--pine-ink);"
                    >
                      {resultLink.label}
                      <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                        <path d="M13.5 6H5.25A2.25 2.25 0 0 0 3 8.25v10.5A2.25 2.25 0 0 0 5.25 21h10.5A2.25 2.25 0 0 0 18 18.75V10.5m-10.5 6L21 3m0 0h-5.25M21 3v5.25" />
                      </svg>
                      <span class="sr-only">(opens in new tab)</span>
                    </a>
                  {/if}
                  {#if result.file_path}
                    <p class="font-mono-meta text-xs" style="color: var(--ink-muted);">{result.file_path}</p>
                  {/if}
                </div>
              </div>
            {/if}

            <!-- Actions: direct intake submit + always-available manual fallbacks -->
            <div class="space-y-3 border-t pt-4" style="border-color: var(--border);">
              {#if draft.intake_available && !draft.enrichment_disabled && !result}
                <button type="submit" disabled={!canSubmitToIntake} class="btn-primary w-full sm:w-auto">
                  {submitting ? 'Submitting…' : `Submit ${selectionCount} ${selectionCount === 1 ? 'warning' : 'warnings'} to OpenWarnings`}
                </button>
              {/if}

              <div class="flex flex-wrap items-center gap-2">
                {#if canExportOrSubmit}
                  <a
                    href={githubIssueUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                    class="btn-secondary"
                  >
                    Open pre-filled GitHub Issue
                    <span class="sr-only">(opens in new tab)</span>
                  </a>
                {:else}
                  <button type="button" disabled class="btn-secondary">
                    Open pre-filled GitHub Issue
                  </button>
                {/if}
                <button type="button" onclick={copyYaml} disabled={!canExportOrSubmit} class="btn-secondary">
                  {copyDone ? 'Copied YAML' : 'Copy YAML'}
                </button>
                <button type="button" onclick={downloadYaml} disabled={!canExportOrSubmit} class="btn-secondary">
                  Download YAML
                </button>
                <button type="button" onclick={dismiss} disabled={submitting} class="btn-quiet">
                  {result ? 'Done' : 'Cancel'}
                </button>
              </div>
            </div>
          </form>
        {/if}
      {/if}
    </div>
  </div>
</div>
