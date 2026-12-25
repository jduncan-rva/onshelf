<script lang="ts">
  import { tick, untrack } from 'svelte';
  import ExternalSearchLinks from './ExternalSearchLinks.svelte';
  import { scanSearchLinkInput, showScanSearchLinks } from '../lib/searchLinks.mjs';
  import BookCover from './BookCover.svelte';
  import OfflineVerdict from './OfflineVerdict.svelte';
  import Skeleton from './Skeleton.svelte';
  import { restoreFocus, trapTabKey } from '../lib/dialog.mjs';
  import { confirmer } from '../lib/feedback.mjs';
  import { formatSeriesContext, isDigitalOnlyOwned, ownedFormatsLabel, safeExternalUrl, verdictActionHint, verdictTone } from '../lib/format.mjs';
  import { kindleLinkUrl } from '../lib/kindle.mjs';
  import {
    VERIFIED_NONE_COPY,
    formatWarningSummary,
    highestSeverity,
    resolveCheckContentWarnings,
    shouldShowVerifiedNone,
    warningToneStyle
  } from '../lib/content_warnings.mjs';
  import {
    buildCallerReadSummary,
    buildCandidateSummary,
    buildFamilyOwnershipItems,
    buildResultMetadata,
    canAddToLibraryForResult,
    canAddToTBRForResult,
    canOpenRecordForResult,
    defaultCopyFormat,
    formatCopySummary,
    resolveSheetView,
    resultSelectionKey
  } from '../lib/scan.mjs';
  import type { CheckResult, OfflineMatch, WorkSummary } from '../lib/types';

  interface Props {
    open: boolean;
    query: string;
    loading: boolean;
    busy: boolean;
    error: string;
    result: CheckResult | null;
    selectedCandidateIndex?: number;
    local: { match: OfflineMatch; syncedAt: number; reason: string } | null;
    cachedOnly: boolean;
    cameraActive: boolean;
    onClose: () => void;
    onSelectWork: (id: string) => void;
    onSelectMatch: (match: WorkSummary) => void;
    onSelectCandidate: (index: number) => void;
    onAddToLibrary: (opts: { format: 'paperback' | 'hardcover'; markRead: boolean }) => void;
    onAddToTBR: (opts: { format: 'paperback' | 'hardcover' }) => void;
  }

  let {
    open,
    query,
    loading,
    busy,
    error,
    result,
    selectedCandidateIndex = 0,
    local,
    cachedOnly,
    cameraActive,
    onClose,
    onSelectWork,
    onSelectMatch,
    onSelectCandidate,
    onAddToLibrary,
    onAddToTBR
  }: Props = $props();

  let dialog = $state<HTMLElement | null>(null);
  let selectedFormat = $state<'paperback' | 'hardcover'>('paperback');
  let markRead = $state(false);
  let trigger: Element | null = null;
  let lastResultKey = '';

  let view = $derived(resolveSheetView({ cachedOnly, loading, result, local }));
  let meta = $derived(buildResultMetadata(result));
  let callerSummary = $derived(result?.work ? buildCallerReadSummary(result.work) : []);
  let familyOwners = $derived(buildFamilyOwnershipItems(result?.household_activity));
  let seriesCue = $derived(formatSeriesContext(result?.series_context));
  let linkInput = $derived(scanSearchLinkInput(result));
  let topKindleUrl = $derived(kindleLinkUrl(result?.work));
  let actionsDisabled = $derived(busy || loading);
  let canAddToLibrary = $derived(canAddToLibraryForResult(result, { cachedOnly }));
  let canAddToTBR = $derived(canAddToTBRForResult(result, { cachedOnly }));
  let canOpenRecord = $derived(canOpenRecordForResult(result, { cachedOnly }));
  let warningInfo = $derived(resolveCheckContentWarnings(result));
  let warningSummary = $derived(formatWarningSummary(warningInfo.warnings));
  let warningBannerStyle = $derived(warningSummary ? warningToneStyle(highestSeverity(warningInfo.warnings)) : '');
  let verifiedNone = $derived(shouldShowVerifiedNone(warningInfo.status, warningInfo.warnings));
  let addingPhysicalCopy = $derived(Boolean(result?.work && isDigitalOnlyOwned(result.work)));

  $effect(() => {
    if (!open) {
      lastResultKey = '';
      if (trigger) {
        const prev = trigger;
        trigger = null;
        restoreFocus(prev);
      }
      return;
    }
    trigger = document.activeElement;
    void tick().then(() => dialog?.focus());
    return () => {
      if (trigger) {
        const prev = trigger;
        trigger = null;
        restoreFocus(prev);
      }
    };
  });

  $effect(() => {
    const key = resultSelectionKey(result, selectedCandidateIndex);
    if (key && key !== lastResultKey) {
      lastResultKey = key;
      untrack(() => {
        selectedFormat = defaultCopyFormat(result) as 'paperback' | 'hardcover';
        markRead = false;
      });
    } else if (!key) {
      lastResultKey = '';
    }
  });

  function close() {
    if (!busy) onClose();
  }

  function onKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape' && !busy && !confirmer.current()) {
      e.preventDefault();
      close();
      return;
    }
    trapTabKey(e, dialog);
  }

  function verdictPalette(v: CheckResult['verdict']) {
    const tone = verdictTone(v);
    if (tone === 'pine') return 'background-color: var(--pine-soft); border-color: color-mix(in oklch, var(--pine) 45%, transparent); color: var(--pine-ink);';
    if (tone === 'brass') return 'background-color: var(--brass-soft); border-color: color-mix(in oklch, var(--brass) 45%, transparent); color: var(--brass-ink);';
    if (tone === 'read') return 'background-color: var(--read-soft); border-color: color-mix(in oklch, var(--read) 45%, transparent); color: var(--read);';
    return 'background-color: var(--panel); border-color: var(--border-strong); color: var(--ink);';
  }
</script>

{#if open}
  <div
    class="fixed inset-0 z-50 flex items-end justify-center bg-black/45 p-0 backdrop-blur-[2px] sm:items-center sm:p-4"
    role="presentation"
    onclick={(e) => {
      if (e.target === e.currentTarget) close();
    }}
  >
    <div
      bind:this={dialog}
      onkeydown={onKeydown}
      role="dialog"
      aria-modal="true"
      aria-labelledby="scan-result-title"
      tabindex="-1"
      class="elevated relative flex max-h-[88dvh] w-full max-w-xl flex-col overflow-hidden rounded-t-2xl sm:rounded-2xl"
    >
      <span id="scan-result-title" class="sr-only">
        {#if result}
          {result.headline} — {meta.title}
        {:else if view === 'loading'}
          Checking {query}
        {:else if local}
          Cached verdict for {local.match.query}
        {:else}
          Scan result
        {/if}
      </span>

      <button
        type="button"
        onclick={close}
        disabled={busy}
        aria-label="Close result"
        class="touch-target absolute right-2.5 top-2.5 z-10 inline-flex h-11 w-11 items-center justify-center rounded-full transition-colors hover:bg-black/10 disabled:opacity-40"
        style="color: var(--ink);"
      >
        <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M6 6l12 12M18 6L6 18" />
        </svg>
      </button>

      <div class="min-h-0 flex-1 overflow-y-auto">
        {#if view === 'loading'}
          <div class="space-y-2 border-b px-6 py-4 pr-14" style="background-color: var(--panel); border-color: var(--border);" aria-busy="true" aria-label="Looking up book">
            <Skeleton class="h-3 w-40" />
            <Skeleton class="h-7 w-56" />
            <Skeleton class="h-4 w-72 max-w-full" />
          </div>
          <div class="flex flex-col gap-5 p-6 sm:flex-row" aria-hidden="true">
            <Skeleton class="aspect-[2/3] w-24 shrink-0 sm:w-28" />
            <div class="min-w-0 flex-1 space-y-3">
              <Skeleton class="h-6 w-3/4" />
              <Skeleton class="h-4 w-1/2" />
              <div class="space-y-2 pt-2">
                <Skeleton class="h-3.5 w-2/3" />
                <Skeleton class="h-3.5 w-1/2" />
                <Skeleton class="h-3.5 w-3/5" />
              </div>
              <div class="flex gap-2 pt-3">
                <Skeleton class="h-11 w-36" />
                <Skeleton class="h-11 w-28" />
              </div>
            </div>
          </div>
        {:else if view === 'local_pending' && local}
          <OfflineVerdict match={local.match} syncedAt={local.syncedAt} reason={local.reason} checkingOnline={true} />
        {:else if view === 'offline'}
          {#if local}
            <OfflineVerdict match={local.match} syncedAt={local.syncedAt} reason={local.reason} />
          {:else}
            <div class="p-6 pr-14">
              <p class="text-sm font-semibold" style="color: var(--ink);">Offline library unavailable</p>
              <p role="alert" class="alert alert-warning mt-1.5">
                {error || 'No offline library is saved on this device.'}
              </p>
            </div>
          {/if}
        {:else if view === 'result' && result}
          <!-- Verdict banner leads -->
          <div class="border-b px-5 py-4 pr-14 sm:px-6" style={verdictPalette(result.verdict)}>
            <div class="font-mono-meta text-xs uppercase tracking-wider">
              Bookstore verdict · matched by {result.matched_by}
              {#if loading}
                <span> · Updating…</span>
              {/if}
            </div>
            <div class="font-serif-editorial mt-1 text-2xl font-semibold">
              {result.headline}
            </div>
            <p class="mt-1 text-sm">{verdictActionHint(result.verdict, result.work?.owned_formats)}</p>
            {#if seriesCue}
              <p class="mt-1.5 text-xs font-medium tabular-nums">
                {seriesCue}
              </p>
            {/if}
          </div>

          <div class="space-y-4 p-5 sm:space-y-5 sm:p-6">
            {#if familyOwners.length > 0}
              <div
                role="note"
                class="alert alert-warning flex-col items-start gap-1.5"
                aria-label={result.work?.owned ? 'Also owned in your family' : 'Owned in your family'}
              >
                <div class="text-xs font-semibold uppercase tracking-wide">
                  {result.work?.owned ? 'Also owned in your family' : 'Owned in your family'}
                </div>
                <ul class="w-full space-y-1 text-sm">
                  {#each familyOwners as member (member.userId || member.name)}
                    <li>
                      <span class="font-semibold">{member.name}</span>{#if member.formats}<span class="font-mono-meta text-xs"> · {member.formats}</span>{/if} · {member.status}
                    </li>
                  {/each}
                </ul>
              </div>
            {/if}

            {#if warningSummary}
              <div
                role="note"
                aria-label="Content warnings"
                class="flex items-start gap-2.5 rounded-[0.625rem] border px-3.5 py-2.5 text-sm"
                style={warningBannerStyle}
              >
                <svg class="mt-0.5 h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <path d="M12 9v3.75m-9.303 3.376c-.866 1.5.217 3.374 1.948 3.374h14.71c1.73 0 2.813-1.874 1.948-3.374L13.949 3.378c-.866-1.5-3.032-1.5-3.898 0L2.697 16.126ZM12 15.75h.007v.008H12v-.008Z" />
                </svg>
                <div class="min-w-0">
                  <div class="text-xs font-semibold uppercase tracking-wide">Content warnings</div>
                  <p class="mt-0.5 text-sm leading-snug" style="color: var(--ink);">{warningSummary}</p>
                </div>
              </div>
            {:else if verifiedNone}
              <p role="note" aria-label="Content warnings" class="text-xs" style="color: var(--ink-muted);">
                {VERIFIED_NONE_COPY}
              </p>
            {/if}

            {#if result.lookup_error}
              <p role="alert" class="alert alert-error">
                Catalog lookup warning: {result.lookup_error}
              </p>
            {/if}

            <!-- Cover + Title / Authors / Caller reading state (horizontal on mobile so primary CTA stays reachable) -->
            <div class="flex flex-row items-start gap-4 sm:gap-5">
              <div class="w-20 shrink-0 sm:w-28">
                <BookCover
                  title={meta.title}
                  author={meta.authors[0] ?? ''}
                  coverUrl={meta.coverUrl}
                />
              </div>

              <div class="min-w-0 flex-1 space-y-2.5">
                <div>
                  <h2 class="font-serif-editorial text-xl font-semibold leading-snug" style="color: var(--ink);">
                    {meta.title}
                  </h2>
                  {#if meta.authors.length}
                    <p class="font-serif-editorial text-sm" style="color: var(--ink-muted);">
                      {meta.authors.join(', ')}
                    </p>
                  {:else if !result.work && !result.candidate}
                    <p class="text-sm" style="color: var(--ink-muted);">
                      {result.lookup_error ? 'Catalog lookup unavailable right now.' : 'No matching catalog metadata found'}
                    </p>
                  {/if}
                </div>

                {#if callerSummary.length}
                  <dl class="flex flex-wrap gap-x-5 gap-y-1.5 text-xs">
                    {#each callerSummary as item (item.label)}
                      <div>
                        <dt class="inline" style="color: var(--ink-faint);">{item.label}: </dt>
                        <dd
                          class="inline font-medium {item.mono ? 'font-mono-meta tabular-nums' : ''}"
                          style="color: {item.label === 'Rating' ? 'var(--brass-ink)' : 'var(--ink)'};"
                        >
                          {item.value}
                        </dd>
                      </div>
                    {/each}
                  </dl>
                {/if}

                {#if result.work?.copies?.length}
                  <div class="border-t pt-2.5" style="border-color: var(--border);">
                    <h3 class="text-xs font-semibold" style="color: var(--ink-muted);">Your copies</h3>
                    <ul class="mt-1 divide-y text-sm" style="border-color: var(--border);">
                      {#each result.work.copies as copy (copy.id)}
                        {@const summary = formatCopySummary(copy)}
                        {@const copyAbsUrl = safeExternalUrl(copy.audiobookshelf_url)}
                        <li class="py-1.5">
                          <div class="flex flex-wrap items-center justify-between gap-2">
                            <div>
                              <span class="font-medium" style="color: var(--ink);">{summary.label}</span>
                              {#if summary.lentTo}
                                <span class="ml-2 text-xs" style="color: var(--ink-muted);">Lent to {summary.lentTo}</span>
                              {/if}
                            </div>
                            {#if copyAbsUrl}
                              <a href={copyAbsUrl} target="_blank" rel="noopener noreferrer" class="btn-quiet">Open in Audiobookshelf</a>
                            {/if}
                          </div>
                          {#if summary.notes}
                            <p class="font-serif-editorial mt-0.5 text-xs" style="color: var(--ink-muted);">{summary.notes}</p>
                          {/if}
                        </li>
                      {/each}
                    </ul>
                  </div>
                {/if}
              </div>
            </div>

            {#if showScanSearchLinks({ cachedOnly, view, result }) || topKindleUrl}
              <div class="flex flex-wrap items-center gap-2">
                {#if showScanSearchLinks({ cachedOnly, view, result })}
                  <ExternalSearchLinks title={linkInput.title} author={linkInput.author} isbn={linkInput.isbn} query={linkInput.query} />
                {/if}
                {#if topKindleUrl}
                  <a href={topKindleUrl} target="_blank" rel="noopener noreferrer" class="link-chip">
                    <span class="link-chip-label">Open in Kindle</span>
                    <svg class="link-chip-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M13.5 6H5.25A2.25 2.25 0 0 0 3 8.25v10.5A2.25 2.25 0 0 0 5.25 21h10.5A2.25 2.25 0 0 0 18 18.75V10.5m-10.5 6L21 3m0 0h-5.25M21 3v5.25" /></svg><span class="sr-only">(opens in new tab)</span>
                  </a>
                {/if}
              </div>
            {/if}

            <!-- Metadata from lookup -->
            {#if meta.details.length}
              <dl class="grid grid-cols-2 gap-x-5 gap-y-2.5 border-t pt-4 text-sm sm:grid-cols-3" style="border-color: var(--border);">
                {#each meta.details as item (item.label)}
                  <div class="min-w-0">
                    <dt class="text-xs font-medium uppercase tracking-wide" style="color: var(--ink-faint);">{item.label}</dt>
                    <dd
                      class="mt-0.5 truncate {item.mono ? 'font-mono-meta tabular-nums text-xs' : 'text-sm'}"
                      style="color: var(--ink);"
                      title={item.value}
                    >
                      {item.value}
                    </dd>
                  </div>
                {/each}
              </dl>
            {/if}

            <!-- Multiple text matches selectable inside the sheet -->
            {#if !cachedOnly && result.matches && result.matches.length > 1}
              <div class="border-t pt-4" style="border-color: var(--border);">
                <h3 class="mb-2 text-xs font-semibold uppercase tracking-wide" style="color: var(--ink-muted);">
                  Other matching works ({result.matches.length})
                </h3>
                <div class="divide-y" style="border-color: var(--border);">
                  {#each result.matches as match (match.id)}
                    {@const active = result.work?.id === match.id}
                    <button
                      type="button"
                      aria-pressed={active}
                      disabled={loading || busy}
                      onclick={() => onSelectMatch(match)}
                      class="flex min-h-11 w-full items-center justify-between gap-3 px-2 py-2 text-left transition-colors hover:bg-[var(--panel-hover)] disabled:opacity-60"
                      style={active ? 'background-color: var(--pine-soft); color: var(--pine-ink);' : 'color: var(--ink);'}
                    >
                      <span class="min-w-0">
                        <span class="font-serif-editorial block truncate text-sm font-semibold">{match.title}</span>
                        {#if match.authors.length}
                          <span class="font-serif-editorial block truncate text-xs" style="color: {active ? 'var(--pine-ink)' : 'var(--ink-muted)'};">
                            {match.authors.map((a) => a.name).join(', ')}
                          </span>
                        {/if}
                      </span>
                      <span class="font-mono-meta shrink-0 text-xs uppercase" style="color: {active ? 'var(--pine-ink)' : 'var(--ink-faint)'};">
                        {match.owned ? ownedFormatsLabel(match.owned_formats) : 'Not owned'}
                      </span>
                    </button>
                  {/each}
                </div>
              </div>
            {/if}

            <!-- Selectable upstream catalog candidates -->
            {#if !cachedOnly && result.candidates && result.candidates.length > 1}
              <div class="border-t pt-4" style="border-color: var(--border);">
                <h3 class="mb-2 text-xs font-semibold uppercase tracking-wide" style="color: var(--ink-muted);">
                  Catalog matches ({result.candidates.length})
                </h3>
                <div class="divide-y" style="border-color: var(--border);">
                  {#each result.candidates as entry, idx (idx)}
                    {@const row = buildCandidateSummary(entry)}
                    {@const active = idx === selectedCandidateIndex}
                    <button
                      type="button"
                      aria-pressed={active}
                      disabled={loading || busy}
                      onclick={() => onSelectCandidate(idx)}
                      class="flex min-h-11 w-full items-center justify-between gap-3 px-2 py-2 text-left transition-colors hover:bg-[var(--panel-hover)] disabled:opacity-60"
                      style={active ? 'background-color: var(--pine-soft); color: var(--pine-ink);' : 'color: var(--ink);'}
                    >
                      <span class="flex min-w-0 items-center gap-3">
                        <span class="w-9 shrink-0">
                          <BookCover
                            title={row.title}
                            author={row.authors[0] ?? ''}
                            coverUrl={row.coverUrl}
                          />
                        </span>
                        <span class="min-w-0">
                          <span class="font-serif-editorial block truncate text-sm font-semibold">{row.title}</span>
                          {#if row.authorText}
                            <span class="font-serif-editorial block truncate text-xs" style="color: {active ? 'var(--pine-ink)' : 'var(--ink-muted)'};">
                              {row.authorText}
                            </span>
                          {/if}
                          {#if row.year || row.isbn}
                            <span class="font-mono-meta block truncate text-xs tabular-nums" style="color: {active ? 'var(--pine-ink)' : 'var(--ink-faint)'};">
                              {#if row.year}{row.year}{/if}{#if row.year && row.isbn} · {/if}{#if row.isbn}{row.isbn}{/if}
                            </span>
                          {/if}
                        </span>
                      </span>
                      <span class="shrink-0 text-right">
                        <span class="font-mono-meta block text-xs uppercase" style="color: {active ? 'var(--pine-ink)' : 'var(--ink-faint)'};">
                          {row.ownershipLabel}
                        </span>
                        {#if row.familyLabel}
                          <span class="block text-xs font-medium" style="color: {active ? 'var(--pine-ink)' : 'var(--brass-ink)'};">
                            {row.familyLabel}
                          </span>
                        {/if}
                      </span>
                    </button>
                  {/each}
                </div>
              </div>
            {/if}

            {#if error}
              <div role="alert" class="alert alert-error">
                {error}
              </div>
            {/if}

            <!-- Add to library + format + optional Read checkbox -->
            {#if canAddToLibrary}
              <div class="space-y-3 border-t pt-4" style="border-color: var(--border);">
                <div class="flex flex-wrap items-end gap-3">
                  <div class="min-w-[140px] flex-1 sm:flex-none">
                    <label for="scan-copy-format" class="field-label mb-1">Copy format</label>
                    <select
                      id="scan-copy-format"
                      bind:value={selectedFormat}
                      disabled={actionsDisabled}
                      class="input-field mt-1 min-h-11 w-full disabled:opacity-55"
                    >
                      <option value="paperback">Paperback</option>
                      <option value="hardcover">Hardcover</option>
                    </select>
                  </div>

                  <label
                    for="scan-mark-read"
                    class="flex min-h-11 items-center gap-2.5 rounded-lg px-3 py-2 text-sm font-medium transition-colors {actionsDisabled ? 'cursor-not-allowed opacity-55' : 'cursor-pointer hover:bg-[var(--panel-hover)]'}"
                    style="color: var(--ink);"
                  >
                    <input
                      id="scan-mark-read"
                      type="checkbox"
                      bind:checked={markRead}
                      disabled={actionsDisabled}
                      class="h-4 w-4 accent-[var(--pine)]"
                    />
                    <span>Read</span>
                  </label>
                </div>

                <button
                  type="button"
                  disabled={actionsDisabled}
                  onclick={() => {
                    if (!actionsDisabled) onAddToLibrary({ format: selectedFormat, markRead });
                  }}
                  class="btn-primary min-h-11 w-full sm:w-auto"
                >
                  {busy ? 'Saving…' : addingPhysicalCopy ? 'Add physical copy' : 'Add to library'}
                </button>
              </div>
            {/if}
          </div>
        {:else}
          <div class="space-y-2 p-6 pr-14">
            <h2 class="text-base font-semibold" style="color: var(--ink);">Couldn't check “{query}”</h2>
            <p role="alert" class="alert alert-error">
              {error || 'Check failed. Try again or enter a different ISBN or title.'}
            </p>
          </div>
        {/if}
      </div>

      <!-- Footer bar -->
      <div
        class="flex flex-wrap items-center justify-between gap-2 border-t px-6 py-3 pb-[max(0.75rem,env(safe-area-inset-bottom,0px))]"
        style="border-color: var(--border); background-color: var(--surface);"
      >
        <div class="flex flex-wrap gap-2">
          {#if canAddToTBR}
            <button
              type="button"
              disabled={actionsDisabled}
              onclick={() => {
                if (!actionsDisabled) onAddToTBR({ format: selectedFormat });
              }}
              class="btn-secondary min-h-11"
            >
              Add to TBR
            </button>
          {/if}
          {#if canOpenRecord}
            <button
              type="button"
              disabled={actionsDisabled}
              onclick={() => {
                if (!actionsDisabled && result?.work) onSelectWork(result.work.id);
              }}
              class="btn-secondary min-h-11"
            >
              Open record
            </button>
          {/if}
        </div>

        <button
          type="button"
          disabled={busy}
          onclick={close}
          class="btn-secondary min-h-11"
        >
          {cameraActive ? 'Scan next' : 'Close'}
        </button>
      </div>
    </div>
  </div>
{/if}
