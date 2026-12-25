<script lang="ts">
  import { tick, untrack } from 'svelte';
  import { api } from '../lib/api';
  import {
    CONTENT_WARNING_SEVERITIES,
    buildContentWarningPayload,
    filterWarningSuggestions,
    formatSuggestionMeta,
    formatWarningTimestamp,
    highestSeverity,
    isDuplicateWarningLabel,
    popoverPlacement,
    severityLabel,
    sortContentWarnings,
    warningSourceLabel,
    warningToneStyle
  } from '../lib/content_warnings.mjs';
  import { trapTabKey } from '../lib/dialog.mjs';
  import { confirmer } from '../lib/feedback.mjs';
  import { safeExternalUrl } from '../lib/format.mjs';
  import type { ContentWarning, LabelCount } from '../lib/types';

  type ContentWarningSeverity = ContentWarning['severity'];
  interface CanonicalContentWarning {
    id: string;
    label: string;
    domain: string;
    domain_id: string;
    parent?: string;
    parent_label?: string;
    aliases?: string[];
    media_types?: string[];
    deprecated?: boolean;
    replaced_by?: string;
  }
  interface ContentWarningsVocabulary {
    canonical: CanonicalContentWarning[];
    household: LabelCount[];
    taxonomy_version?: string;
  }

  interface Props {
    workId: string;
    warnings?: ContentWarning[];
    mutate: (workId: string, action: () => Promise<unknown>, success: string) => Promise<unknown>;
  }

  const WARNING_ICON =
    'M12 9v3.75m-9.303 3.376c-.866 1.5.217 3.374 1.948 3.374h14.71c1.73 0 2.813-1.874 1.948-3.374L13.949 3.378c-.866-1.5-3.032-1.5-3.898 0L2.697 16.126ZM12 15.75h.007v.008H12v-.008Z';

  let { workId, warnings = [], mutate }: Props = $props();

  let sortedWarnings = $derived(sortContentWarnings(warnings));
  let sectionSeverity = $derived(highestSeverity(sortedWarnings));

  let headingEl = $state<HTMLElement | null>(null);
  let addTriggerEl = $state<HTMLButtonElement | null>(null);
  let labelInputEl = $state<HTMLInputElement | null>(null);
  let overlayEl = $state<HTMLDivElement | null>(null);

  let activeId = $state<string | null>(null);
  let activeWarning = $derived(activeId ? sortedWarnings.find((w) => w.id === activeId) ?? null : null);
  let activeSafeUrl = $derived(activeWarning ? safeExternalUrl(activeWarning.source_url) : '');
  let activeSeverity = $derived(activeWarning ? severityLabel(activeWarning.severity) : '');
  let activeCreated = $derived(activeWarning ? formatWarningTimestamp(activeWarning.created_at) : '');
  let activeUpdated = $derived(activeWarning ? formatWarningTimestamp(activeWarning.updated_at) : '');
  let detailTrigger: HTMLElement | null = null;
  let isDesktop = $state(false);
  let popoverStyle = $state('');

  let formOpen = $state(false);
  let editingWarning = $state<ContentWarning | null>(null);
  let formOpener: HTMLElement | null = null;
  let draftLabel = $state('');
  let draftSeverity = $state<ContentWarningSeverity>('');
  let draftNote = $state('');
  let draftSourceUrl = $state('');
  let showSourceUrl = $state(false);
  let formBusy = $state(false);
  let formError = $state('');

  let vocabulary = $state<ContentWarningsVocabulary>({ canonical: [], household: [] });
  let vocabError = $state('');
  let vocabSeq = 0;
  let suggestionsOpen = $state(false);
  let activeSuggestionIdx = $state(-1);

  let otherWarnings = $derived(editingWarning ? sortedWarnings.filter((w) => w.id !== editingWarning!.id) : sortedWarnings);
  let suggestions = $derived(filterWarningSuggestions(vocabulary, draftLabel, otherWarnings, 8));
  let showSuggestions = $derived(suggestionsOpen && suggestions.length > 0);
  let activeOptionId = $derived(
    showSuggestions && activeSuggestionIdx >= 0 && activeSuggestionIdx < suggestions.length
      ? `cw-suggestion-${activeSuggestionIdx}`
      : undefined
  );

  let lastWorkId = '';
  $effect(() => {
    if (workId === lastWorkId) return;
    lastWorkId = workId;
    untrack(() => {
      activeId = null;
      detailTrigger = null;
      formOpen = false;
      editingWarning = null;
      formOpener = null;
      formError = '';
      suggestionsOpen = false;
      activeSuggestionIdx = -1;
    });
  });

  function updatePopoverPosition() {
    const desktop = window.matchMedia('(min-width: 768px)').matches;
    isDesktop = desktop;
    if (!desktop || !detailTrigger) {
      popoverStyle = '';
      return;
    }
    const pos = popoverPlacement(
      detailTrigger.getBoundingClientRect(),
      { width: window.innerWidth, height: window.innerHeight },
      { width: overlayEl?.offsetWidth || 320, height: overlayEl?.offsetHeight || 260 }
    );
    popoverStyle = `top: ${pos.top}px; left: ${pos.left}px;`;
  }

  $effect(() => {
    if (!activeWarning || typeof window === 'undefined') return;
    updatePopoverPosition();
    void tick().then(() => {
      updatePopoverPosition();
      overlayEl?.focus({ preventScroll: true });
    });
    const onScroll = (e: Event) => {
      if (!window.matchMedia('(min-width: 768px)').matches) return;
      if (overlayEl && e.target instanceof Node && overlayEl.contains(e.target)) return;
      closeDetail(false);
    };
    window.addEventListener('resize', updatePopoverPosition);
    window.addEventListener('scroll', onScroll, true);
    return () => {
      window.removeEventListener('resize', updatePopoverPosition);
      window.removeEventListener('scroll', onScroll, true);
    };
  });

  async function loadVocabulary() {
    const seq = ++vocabSeq;
    vocabError = '';
    try {
      const res = await api<ContentWarningsVocabulary>('/api/v1/content-warnings', { cache: 'no-store' });
      if (seq !== vocabSeq) return;
      vocabulary = {
        canonical: Array.isArray(res?.canonical) ? res.canonical : [],
        household: Array.isArray(res?.household) ? res.household : [],
        taxonomy_version: typeof res?.taxonomy_version === 'string' ? res.taxonomy_version : undefined
      };
    } catch {
      if (seq !== vocabSeq) return;
      vocabError = "Couldn't load suggestions — you can still type any warning label.";
    }
  }

  function restoreEl(el: HTMLElement | null) {
    void tick().then(() => {
      if (el && el.isConnected) el.focus({ preventScroll: true });
      else (addTriggerEl ?? headingEl)?.focus({ preventScroll: true });
    });
  }

  function openDetail(warning: ContentWarning, e: MouseEvent) {
    if (activeId === warning.id) {
      closeDetail(true);
      return;
    }
    detailTrigger = e.currentTarget as HTMLElement;
    activeId = warning.id;
  }

  function closeDetail(restore = false) {
    const prev = detailTrigger;
    activeId = null;
    detailTrigger = null;
    popoverStyle = '';
    if (restore) restoreEl(prev);
  }

  function initForm(warning: ContentWarning | null, opener: HTMLElement | null) {
    formOpener = opener;
    editingWarning = warning;
    draftLabel = warning?.label ?? '';
    draftSeverity = warning?.severity ?? '';
    draftNote = warning?.note ?? '';
    draftSourceUrl = warning?.source_url ?? '';
    showSourceUrl = Boolean(draftSourceUrl.trim());
    formError = '';
    suggestionsOpen = false;
    activeSuggestionIdx = -1;
    formOpen = true;
    void loadVocabulary();
    void tick().then(() => labelInputEl?.focus({ preventScroll: true }));
  }

  function openAddForm(opener: HTMLElement | null = null) {
    closeDetail(false);
    initForm(null, opener ?? addTriggerEl);
  }

  function openEditForm(warning: ContentWarning) {
    const opener = detailTrigger ?? addTriggerEl;
    closeDetail(false);
    initForm(warning, opener);
  }

  function closeForm(restore = false) {
    const prev = formOpener;
    formOpen = false;
    editingWarning = null;
    formOpener = null;
    formError = '';
    suggestionsOpen = false;
    activeSuggestionIdx = -1;
    if (restore) restoreEl(prev);
  }

  function selectSuggestion(label: string) {
    draftLabel = label;
    suggestionsOpen = false;
    activeSuggestionIdx = -1;
    formError = '';
    void tick().then(() => labelInputEl?.focus({ preventScroll: true }));
  }

  function onLabelKeydown(e: KeyboardEvent) {
    if (e.key === 'ArrowDown') {
      suggestionsOpen = true;
      if (suggestions.length === 0) return;
      e.preventDefault();
      activeSuggestionIdx = (activeSuggestionIdx + 1) % suggestions.length;
      return;
    }
    if (e.key === 'ArrowUp' && showSuggestions) {
      e.preventDefault();
      activeSuggestionIdx = activeSuggestionIdx <= 0 ? suggestions.length - 1 : activeSuggestionIdx - 1;
      return;
    }
    if (e.key === 'Enter' && showSuggestions && activeSuggestionIdx >= 0) {
      e.preventDefault();
      selectSuggestion(suggestions[activeSuggestionIdx].label);
      return;
    }
    if (e.key === 'Escape' && suggestionsOpen) {
      e.preventDefault();
      e.stopPropagation();
      suggestionsOpen = false;
      activeSuggestionIdx = -1;
    }
  }

  function handleFormEscape(e: KeyboardEvent) {
    if (e.defaultPrevented) return;
    e.preventDefault();
    e.stopPropagation();
    if (suggestionsOpen) {
      suggestionsOpen = false;
      activeSuggestionIdx = -1;
    } else {
      closeForm(true);
    }
  }

  function onWindowKeydownCapture(e: KeyboardEvent) {
    if (confirmer.current()) return;
    if (activeWarning) {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        closeDetail(true);
      } else if (e.key === 'Tab') {
        trapTabKey(e, overlayEl);
        e.stopPropagation();
      }
      return;
    }
    if (formOpen && e.key === 'Escape') handleFormEscape(e);
  }

  async function submitForm(e: SubmitEvent) {
    e.preventDefault();
    if (formBusy) return;
    formError = '';
    const built = buildContentWarningPayload({
      label: draftLabel,
      severity: draftSeverity,
      note: draftNote,
      source_url: draftSourceUrl
    });
    if (built.error) {
      formError = built.error;
      return;
    }
    if (isDuplicateWarningLabel(sortedWarnings, built.payload.label, editingWarning?.id ?? '')) {
      formError = `“${built.payload.label}” is already listed on this book.`;
      return;
    }
    const targetWorkId = workId;
    const targetEdit = editingWarning;
    const path = targetEdit
      ? `/api/v1/content-warnings/${encodeURIComponent(targetEdit.id)}`
      : `/api/v1/works/${encodeURIComponent(targetWorkId)}/content-warnings`;
    formBusy = true;
    try {
      const err = await mutate(
        targetWorkId,
        () => api(path, { method: targetEdit ? 'PATCH' : 'POST', body: JSON.stringify(built.payload) }),
        targetEdit ? 'Content warning updated' : 'Content warning added'
      );
      if (workId !== targetWorkId) return;
      if (err) {
        formError = err instanceof Error && err.message ? err.message : 'Could not save content warning';
        return;
      }
      closeForm(true);
    } finally {
      formBusy = false;
    }
  }

  function requestRemove(warning: ContentWarning) {
    const targetWorkId = workId;
    const warningId = warning.id;
    confirmer.ask({
      title: 'Remove this content warning?',
      message: `“${warning.label}” will be removed from this book’s shared content warnings.`,
      confirmLabel: 'Remove warning',
      run: async () => {
        const err = await mutate(
          targetWorkId,
          () => api(`/api/v1/content-warnings/${encodeURIComponent(warningId)}`, { method: 'DELETE' }),
          'Content warning removed'
        );
        if (err) throw err;
        if (activeId === warningId) {
          closeDetail(false);
          restoreEl(null);
        }
      }
    });
  }

</script>

<svelte:window onkeydowncapture={onWindowKeydownCapture} />

{#snippet warningIcon(cls: string, colorStyle = '')}
  <svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" style={colorStyle}>
    <path d={WARNING_ICON} />
  </svg>
{/snippet}

<section class="mt-6 border-t pt-5" style="border-color: var(--border);" aria-labelledby="content-warnings-heading">
  {#if sortedWarnings.length === 0 && !formOpen}
    <div class="flex items-center justify-between gap-2">
      <h3 id="content-warnings-heading" tabindex="-1" bind:this={headingEl} class="subsection-heading">Content warnings</h3>
      <button type="button" bind:this={addTriggerEl} onclick={(e) => openAddForm(e.currentTarget as HTMLElement)} class="btn-quiet px-2.5 text-xs" style="color: var(--pine-ink);">
        + Add content warning
      </button>
    </div>
  {:else}
    <div class="mb-2.5 flex items-center justify-between gap-2">
      <div class="flex min-w-0 items-center gap-1.5">
        {#if sortedWarnings.length > 0}
          {@render warningIcon('h-4 w-4 shrink-0', `color: ${sectionSeverity === 'graphic' ? 'var(--danger)' : 'var(--dnf)'};`)}
        {/if}
        <h3 id="content-warnings-heading" tabindex="-1" bind:this={headingEl} class="subsection-heading">Content warnings</h3>
        {#if sortedWarnings.length > 0}
          <span class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">{sortedWarnings.length}</span>
        {/if}
      </div>
      {#if !formOpen}
        <button type="button" bind:this={addTriggerEl} onclick={(e) => openAddForm(e.currentTarget as HTMLElement)} class="btn-quiet shrink-0 px-2.5 text-xs" style="color: var(--pine-ink);">
          + Add
        </button>
      {/if}
    </div>

    {#if sortedWarnings.length > 0}
      <div class="flex flex-wrap gap-2" role="list" aria-label="Flagged content warnings">
        {#each sortedWarnings as w (w.id)}
          <div role="listitem">
            <button
              type="button"
              onclick={(e) => openDetail(w, e)}
              aria-haspopup="dialog"
              aria-expanded={activeId === w.id}
              aria-label={severityLabel(w.severity) ? `${w.label}, ${severityLabel(w.severity)} severity. View details.` : `${w.label}. View details.`}
              class="cw-badge"
              style={warningToneStyle(w.severity)}
            >
              {@render warningIcon('h-4 w-4 shrink-0')}
              <span class="font-medium" style="color: var(--ink);">{w.label}</span>
              {#if severityLabel(w.severity)}
                <span class="font-mono-meta text-xs font-semibold">· {severityLabel(w.severity)}</span>
              {/if}
            </button>
          </div>
        {/each}
      </div>
    {/if}
  {/if}

  {#if formOpen}
    <form onsubmit={submitForm} class="mt-3 space-y-3 rounded-[0.625rem] border p-3.5" style="background-color: var(--panel); border-color: var(--border);">
      <div class="relative" onfocusout={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node | null)) { suggestionsOpen = false; activeSuggestionIdx = -1; } }}>
        <label for="cw-label-input" class="field-label">{editingWarning ? 'Edit warning label' : 'Warning label'}</label>
        <input
          id="cw-label-input" type="text" bind:this={labelInputEl} bind:value={draftLabel}
          onfocus={() => { suggestionsOpen = true; }}
          oninput={() => { suggestionsOpen = true; activeSuggestionIdx = -1; formError = ''; }}
          onkeydown={onLabelKeydown}
          placeholder="Search or type a custom warning…" autocomplete="off"
          role="combobox" aria-expanded={showSuggestions} aria-controls="cw-suggestions-listbox"
          aria-autocomplete="list" aria-activedescendant={activeOptionId}
          disabled={formBusy} class="input-field mt-1.5 w-full"
        />
        {#if showSuggestions}
          <ul id="cw-suggestions-listbox" role="listbox" aria-label="Warning suggestions" class="elevated mt-1 max-h-60 overflow-y-auto rounded-lg py-1">
            {#each suggestions as item, idx (item.label.toLowerCase())}
              <li
                id="cw-suggestion-{idx}"
                role="option"
                tabindex="-1"
                aria-selected={idx === activeSuggestionIdx}
                onclick={() => selectSuggestion(item.label)}
                onkeydown={(e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); selectSuggestion(item.label); } }}
                onpointerenter={() => { activeSuggestionIdx = idx; }}
                class="flex min-h-11 cursor-pointer items-center justify-between gap-2 px-3 py-2 text-sm"
                style={idx === activeSuggestionIdx ? 'background-color: var(--pine-soft); color: var(--pine-ink);' : 'color: var(--ink);'}
              >
                <span class="min-w-0">
                  <span class="block truncate font-medium">{item.label}</span>
                  {#if item.matched_alias}
                    <span class="block truncate text-xs" style="color: {idx === activeSuggestionIdx ? 'var(--pine-ink)' : 'var(--ink-muted)'};">
                      aka {item.matched_alias}
                    </span>
                  {/if}
                </span>
                <span class="font-mono-meta shrink-0 text-right text-xs" style="color: {idx === activeSuggestionIdx ? 'var(--pine-ink)' : 'var(--ink-muted)'};">
                  {formatSuggestionMeta(item)}
                </span>
              </li>
            {/each}
          </ul>
        {/if}
        {#if vocabError}
          <p class="mt-1 text-xs" style="color: var(--ink-muted);">{vocabError}</p>
        {/if}
      </div>

      <div>
        <span id="cw-severity-label" class="field-label">Severity (optional)</span>
        <div role="group" aria-labelledby="cw-severity-label" class="segmented mt-1.5 flex w-full">
          {#each CONTENT_WARNING_SEVERITIES as opt (opt.value)}
            <button type="button" aria-pressed={draftSeverity === opt.value} disabled={formBusy} onclick={() => { draftSeverity = opt.value as ContentWarningSeverity; }} class="segment-btn flex-1 px-2">
              {opt.label}
            </button>
          {/each}
        </div>
      </div>

      <div>
        <label for="cw-note-input" class="field-label">Note (optional)</label>
        <textarea id="cw-note-input" rows="2" bind:value={draftNote} placeholder="Brief context for readers…" disabled={formBusy} class="input-field font-serif-editorial mt-1.5 w-full"></textarea>
      </div>

      {#if showSourceUrl || editingWarning}
        <div>
          <label for="cw-source-url-input" class="field-label">Source URL (optional)</label>
          <input id="cw-source-url-input" type="url" bind:value={draftSourceUrl} placeholder="https://…" disabled={formBusy} class="input-field mt-1.5 w-full" />
        </div>
      {:else}
        <button type="button" onclick={() => { showSourceUrl = true; }} class="btn-quiet px-0 text-xs" style="color: var(--pine-ink);">
          + Add source URL
        </button>
      {/if}

      {#if formError}
        <div role="alert" class="alert alert-error">{formError}</div>
      {/if}

      <div class="flex flex-wrap items-center gap-2 pt-0.5">
        <button type="submit" disabled={formBusy} class="btn-primary">{formBusy ? 'Saving…' : editingWarning ? 'Save warning' : 'Add warning'}</button>
        <button type="button" disabled={formBusy} onclick={() => closeForm(true)} class="btn-quiet">Cancel</button>
      </div>
    </form>
  {/if}
</section>

{#if activeWarning}
  <div class="fixed inset-0 z-50 bg-black/35 md:bg-transparent" role="presentation" onclick={(e) => { if (e.target === e.currentTarget) closeDetail(true); }}>
    <div
      bind:this={overlayEl}
      role="dialog"
      aria-modal="true"
      aria-labelledby="cw-detail-title"
      tabindex="-1"
      class="elevated fixed inset-x-0 bottom-0 max-h-[82dvh] overflow-y-auto rounded-t-2xl p-5 pb-[max(1rem,env(safe-area-inset-bottom,0px))] md:inset-x-auto md:bottom-auto md:w-80 md:max-w-[calc(100vw-1.5rem)] md:rounded-xl md:p-4 md:pb-4"
      style={isDesktop ? popoverStyle : undefined}
    >
      <div class="flex items-start justify-between gap-3">
        <div class="flex min-w-0 items-start gap-2">
          {@render warningIcon('mt-1 h-5 w-5 shrink-0', `color: ${activeWarning.severity === 'graphic' ? 'var(--danger)' : 'var(--dnf)'};`)}
          <div class="min-w-0">
            <h4 id="cw-detail-title" class="font-serif-editorial text-lg font-semibold leading-snug" style="color: var(--ink);">{activeWarning.label}</h4>
            {#if activeWarning.domain}
              <p class="mt-0.5 text-xs" style="color: var(--ink-muted);">{activeWarning.domain}</p>
            {/if}
          </div>
        </div>
        <button type="button" onclick={() => closeDetail(true)} class="btn-quiet -mr-1.5 -mt-1.5 min-h-11 min-w-11 shrink-0 px-0" aria-label="Close warning details">
          <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 18L18 6M6 6l12 12" /></svg>
        </button>
      </div>

      <dl class="mt-3.5 space-y-2.5 text-sm">
        <div class="flex items-baseline justify-between gap-3">
          <dt class="text-xs font-medium" style="color: var(--ink-muted);">Severity</dt>
          <dd class="text-xs font-semibold">
            {#if activeSeverity}
              <span class="font-mono-meta inline-block rounded-full border px-2 py-0.5" style={warningToneStyle(activeWarning.severity)}>{activeSeverity}</span>
            {:else}
              <span style="color: var(--ink-muted);">Unspecified</span>
            {/if}
          </dd>
        </div>

        {#if activeWarning.note}
          <div>
            <dt class="text-xs font-medium" style="color: var(--ink-muted);">Note</dt>
            <dd class="font-serif-editorial mt-1 whitespace-pre-line text-sm leading-relaxed" style="color: var(--ink-body);">{activeWarning.note}</dd>
          </div>
        {/if}

        <div class="flex items-baseline justify-between gap-3">
          <dt class="text-xs font-medium" style="color: var(--ink-muted);">Source</dt>
          <dd class="min-w-0 text-right text-xs" style="color: var(--ink-body);">
            {#if activeSafeUrl}
              <a href={activeSafeUrl} target="_blank" rel="noopener noreferrer" class="font-medium underline" style="color: var(--pine-ink);">
                {warningSourceLabel(activeWarning.source)}<span class="sr-only"> (opens in new tab)</span>
              </a>
            {:else}
              <span>{warningSourceLabel(activeWarning.source)}</span>
              {#if activeWarning.source_url?.trim()}
                <span class="mt-0.5 block break-all text-xs" style="color: var(--ink-muted);">{activeWarning.source_url.trim()}</span>
              {/if}
            {/if}
          </dd>
        </div>

        {#if activeCreated}
          <div class="flex items-baseline justify-between gap-3">
            <dt class="text-xs font-medium" style="color: var(--ink-muted);">Recorded</dt>
            <dd class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">{activeCreated}</dd>
          </div>
        {/if}

        {#if activeUpdated && activeUpdated !== activeCreated}
          <div class="flex items-baseline justify-between gap-3">
            <dt class="text-xs font-medium" style="color: var(--ink-muted);">Updated</dt>
            <dd class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">{activeUpdated}</dd>
          </div>
        {/if}
      </dl>

      <div class="mt-4 flex items-center justify-between gap-2 border-t pt-3" style="border-color: var(--border);">
        <button type="button" onclick={() => openEditForm(activeWarning)} class="btn-secondary">Edit</button>
        <button type="button" onclick={() => requestRemove(activeWarning)} class="btn-quiet" style="color: var(--danger);">Remove</button>
      </div>
    </div>
  </div>
{/if}

<style>
  .cw-badge {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    min-height: 2.75rem;
    padding: 0.375rem 0.75rem;
    border-radius: 9999px;
    border: 1px solid var(--border);
    font-size: 0.75rem;
    line-height: 1.25;
    text-align: left;
    cursor: pointer;
    transition: opacity 150ms ease, transform 150ms ease;
  }
  @media (hover: hover) {
    .cw-badge:hover {
      opacity: 0.9;
    }
  }
  @media (min-width: 768px) and (pointer: fine) {
    .cw-badge {
      min-height: 2rem;
      padding: 0.25rem 0.625rem;
    }
  }
</style>
