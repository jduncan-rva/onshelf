<script lang="ts">
  import { tick } from 'svelte';
  import {
    formatWarningTimestamp,
    isOpenWarningsWarning,
    popoverPlacement,
    severityLabel,
    warningProvenanceLabel,
    warningToneStyle
  } from '../lib/content_warnings.mjs';
  import { trapTabKey } from '../lib/dialog.mjs';
  import { confirmer } from '../lib/feedback.mjs';
  import { safeExternalUrl } from '../lib/format.mjs';
  import type { ContentWarning } from '../lib/types';

  interface Props {
    warning: ContentWarning;
    triggerEl: HTMLElement | null;
    onClose: (restore?: boolean) => void;
    onEdit: (warning: ContentWarning) => void;
    onRemove: (warning: ContentWarning) => void;
  }

  const WARNING_ICON =
    'M12 9v3.75m-9.303 3.376c-.866 1.5.217 3.374 1.948 3.374h14.71c1.73 0 2.813-1.874 1.948-3.374L13.949 3.378c-.866-1.5-3.032-1.5-3.898 0L2.697 16.126ZM12 15.75h.007v.008H12v-.008Z';

  let { warning, triggerEl, onClose, onEdit, onRemove }: Props = $props();

  let overlayEl = $state<HTMLDivElement | null>(null);
  let isDesktop = $state(false);
  let popoverStyle = $state('');

  let isOpenWarnings = $derived(isOpenWarningsWarning(warning));
  let sevText = $derived(severityLabel(warning.severity));
  let safeUrl = $derived(safeExternalUrl(warning.source_url));
  let createdLabel = $derived(formatWarningTimestamp(warning.created_at));
  let updatedLabel = $derived(formatWarningTimestamp(warning.updated_at));
  let assertions = $derived(Array.isArray(warning.assertions) ? warning.assertions : []);
  let hasAssertions = $derived(assertions.length > 0);
  let sourceSummary = $derived(warningProvenanceLabel(warning));

  function updatePopoverPosition() {
    if (typeof window === 'undefined') return;
    const desktop = window.matchMedia('(min-width: 768px)').matches;
    isDesktop = desktop;
    if (!desktop || !triggerEl) {
      popoverStyle = '';
      return;
    }
    const pos = popoverPlacement(
      triggerEl.getBoundingClientRect(),
      { width: window.innerWidth, height: window.innerHeight },
      { width: overlayEl?.offsetWidth || 352, height: overlayEl?.offsetHeight || 280 }
    );
    popoverStyle = `top: ${pos.top}px; left: ${pos.left}px;`;
  }

  $effect(() => {
    void warning.id;
    void triggerEl;
    if (typeof window === 'undefined') return;
    updatePopoverPosition();
    void tick().then(() => {
      updatePopoverPosition();
      overlayEl?.focus({ preventScroll: true });
    });
    const onScroll = (e: Event) => {
      if (!window.matchMedia('(min-width: 768px)').matches) return;
      if (overlayEl && e.target instanceof Node && overlayEl.contains(e.target)) return;
      onClose(false);
    };
    window.addEventListener('resize', updatePopoverPosition);
    window.addEventListener('scroll', onScroll, true);
    return () => {
      window.removeEventListener('resize', updatePopoverPosition);
      window.removeEventListener('scroll', onScroll, true);
    };
  });

  function onWindowKeydownCapture(e: KeyboardEvent) {
    if (confirmer.current()) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      onClose(true);
    } else if (e.key === 'Tab') {
      trapTabKey(e, overlayEl);
      e.stopPropagation();
    }
  }
</script>

<svelte:window onkeydowncapture={onWindowKeydownCapture} />

<div
  class="fixed inset-0 z-50 bg-black/35 md:bg-transparent"
  role="presentation"
  onclick={(e) => { if (e.target === e.currentTarget) onClose(true); }}
>
  <div
    bind:this={overlayEl}
    role="dialog"
    aria-modal="true"
    aria-labelledby="cw-detail-title"
    tabindex="-1"
    class="elevated fixed inset-x-0 bottom-0 max-h-[82dvh] overflow-y-auto rounded-t-2xl p-5 pb-[max(1rem,env(safe-area-inset-bottom,0px))] md:inset-x-auto md:bottom-auto md:w-[22rem] md:max-w-[calc(100vw-1.5rem)] md:rounded-xl md:p-4 md:pb-4"
    style={isDesktop ? popoverStyle : undefined}
  >
    <div class="flex items-start justify-between gap-3">
      <div class="flex min-w-0 items-start gap-2">
        <svg
          class="mt-1 h-5 w-5 shrink-0"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="1.5"
          stroke-linecap="round"
          stroke-linejoin="round"
          aria-hidden="true"
          style="color: {warning.severity === 'graphic' ? 'var(--danger)' : 'var(--dnf)'};"
        >
          <path d={WARNING_ICON} />
        </svg>
        <div class="min-w-0">
          <h4 id="cw-detail-title" class="font-serif-editorial text-lg font-semibold leading-snug" style="color: var(--ink);">
            {warning.label}
          </h4>
          {#if warning.domain}
            <p class="mt-0.5 text-xs" style="color: var(--ink-muted);">{warning.domain}</p>
          {/if}
        </div>
      </div>
      <button
        type="button"
        onclick={() => onClose(true)}
        class="btn-quiet -mr-1.5 -mt-1.5 min-h-11 min-w-11 shrink-0 px-0"
        aria-label="Close warning details"
      >
        <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M6 18L18 6M6 6l12 12" />
        </svg>
      </button>
    </div>

    <dl class="mt-3.5 space-y-2.5 text-sm">
      <div class="flex items-baseline justify-between gap-3">
        <dt class="text-xs font-medium" style="color: var(--ink-muted);">Severity</dt>
        <dd class="text-xs font-semibold">
          {#if sevText}
            <span class="font-mono-meta inline-block rounded-full border px-2 py-0.5" style={warningToneStyle(warning.severity)}>
              {sevText}
            </span>
          {:else}
            <span style="color: var(--ink-muted);">Unspecified</span>
          {/if}
        </dd>
      </div>

      {#if warning.spoiler === true}
        <div class="flex items-baseline justify-between gap-3">
          <dt class="text-xs font-medium" style="color: var(--ink-muted);">Spoiler</dt>
          <dd class="font-mono-meta text-xs font-medium" style="color: var(--dnf);">Contains spoiler</dd>
        </div>
      {/if}

      <div class="flex items-baseline justify-between gap-3">
        <dt class="text-xs font-medium" style="color: var(--ink-muted);">Origin</dt>
        <dd class="text-right text-xs" style="color: var(--ink-body);">
          {isOpenWarnings ? 'OpenWarnings' : 'Local household'}
        </dd>
      </div>

      {#if warning.note}
        <div>
          <dt class="text-xs font-medium" style="color: var(--ink-muted);">Note</dt>
          <dd class="font-serif-editorial mt-1 whitespace-pre-line text-sm leading-relaxed" style="color: var(--ink-body);">
            {warning.note}
          </dd>
        </div>
      {/if}

      {#if !hasAssertions}
        <div class="flex items-baseline justify-between gap-3">
          <dt class="text-xs font-medium" style="color: var(--ink-muted);">Source</dt>
          <dd class="min-w-0 text-right text-xs" style="color: var(--ink-body);">
            {#if safeUrl}
              <a href={safeUrl} target="_blank" rel="noopener noreferrer" class="font-medium underline" style="color: var(--pine-ink);">
                {sourceSummary}<span class="sr-only"> (opens in new tab)</span>
              </a>
            {:else}
              <span>{sourceSummary}</span>
            {/if}
          </dd>
        </div>

        {#if createdLabel}
          <div class="flex items-baseline justify-between gap-3">
            <dt class="text-xs font-medium" style="color: var(--ink-muted);">Recorded</dt>
            <dd class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">{createdLabel}</dd>
          </div>
        {/if}

        {#if updatedLabel && updatedLabel !== createdLabel}
          <div class="flex items-baseline justify-between gap-3">
            <dt class="text-xs font-medium" style="color: var(--ink-muted);">Updated</dt>
            <dd class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">{updatedLabel}</dd>
          </div>
        {/if}
      {/if}
    </dl>

    {#if hasAssertions}
      <div class="mt-3.5 border-t pt-3" style="border-color: var(--border);">
        <h5 class="text-xs font-medium" style="color: var(--ink-muted);">Sources</h5>
        <ul class="mt-1.5 divide-y text-xs" style="border-color: var(--border);">
          {#each assertions as assertion, idx (`${assertion.source_id}-${idx}`)}
            {@const assertionUrl = safeExternalUrl(assertion.source_url)}
            {@const assertionSev = severityLabel(assertion.severity)}
            {@const sourceUpdated = formatWarningTimestamp(assertion.source_updated_at)}
            {@const ingested = formatWarningTimestamp(assertion.ingested_at)}
            {@const showAssertionNote = Boolean(assertion.note?.trim() && (assertions.length > 1 || assertion.note.trim() !== warning.note?.trim()))}
            <li class="space-y-1 py-2 first:pt-1 last:pb-0">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="min-w-0 font-medium" style="color: var(--ink-body);">
                  {#if assertionUrl}
                    <a href={assertionUrl} target="_blank" rel="noopener noreferrer" class="underline" style="color: var(--pine-ink);">
                      {assertion.source_label || assertion.source_id}<span class="sr-only"> (opens in new tab)</span>
                    </a>
                  {:else}
                    <span>{assertion.source_label || assertion.source_id}</span>
                  {/if}
                </div>
                <div class="flex flex-wrap items-center gap-1.5">
                  {#if assertionSev}
                    <span class="font-mono-meta rounded-full border px-1.5 py-0.5 text-xs" style={warningToneStyle(assertion.severity)}>
                      {assertionSev}
                    </span>
                  {/if}
                  {#if assertion.spoiler}
                    <span class="font-mono-meta text-xs" style="color: var(--dnf);">Spoiler</span>
                  {/if}
                </div>
              </div>

              {#if assertion.scope}
                <p style="color: var(--ink-muted);">Scope: {assertion.scope}</p>
              {/if}

              {#if showAssertionNote}
                <p class="font-serif-editorial whitespace-pre-line text-xs leading-relaxed" style="color: var(--ink-body);">
                  {assertion.note}
                </p>
              {/if}

              {#if sourceUpdated || ingested || assertion.source_rev}
                <p class="font-mono-meta flex flex-wrap gap-x-3 gap-y-0.5 text-xs tabular-nums" style="color: var(--ink-faint);">
                  {#if sourceUpdated}
                    <span>Updated {sourceUpdated}</span>
                  {/if}
                  {#if ingested}
                    <span>Ingested {ingested}</span>
                  {/if}
                  {#if assertion.source_rev}
                    <span>rev {assertion.source_rev}</span>
                  {/if}
                </p>
              {/if}
            </li>
          {/each}
        </ul>
      </div>
    {/if}

    <div class="mt-4 flex items-center justify-between gap-2 border-t pt-3" style="border-color: var(--border);">
      <button type="button" onclick={() => onEdit(warning)} class="btn-secondary">Edit</button>
      <button type="button" onclick={() => onRemove(warning)} class="btn-quiet" style="color: var(--danger);">
        {isOpenWarnings ? 'Dismiss' : 'Remove'}
      </button>
    </div>
  </div>
</div>
