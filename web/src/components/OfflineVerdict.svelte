<script lang="ts">
  import BookCover from './BookCover.svelte';
  import {
    VERIFIED_NONE_COPY,
    formatWarningSummary,
    highestSeverity,
    shouldShowVerifiedNone,
    warningToneStyle
  } from '../lib/content_warnings.mjs';
  import { audiobookLinkUrl, formatISBN, formatOfflineOwnership, statusLabel, verdictActionHint, verdictTone } from '../lib/format.mjs';
  import { SHORT_LINK_NOTICE } from '../lib/kindle.mjs';
  import type { OfflineMatch, OfflineWork } from '../lib/types';

  interface Props {
    match: OfflineMatch;
    syncedAt: number;
    reason?: string;
    checkingOnline?: boolean;
  }
  let { match, syncedAt, reason = '', checkingOnline = false }: Props = $props();

  const LIST_LIMIT = 8;
  let single = $derived(match.matches.length === 1 ? match.matches[0] : null);
  let singleAbsUrl = $derived(single ? audiobookLinkUrl(single) : '');
  let singleStatus = $derived(single ? statusLabel(single.user_status) : '');
  let singleWarningSummary = $derived(single ? formatWarningSummary(single.content_warnings) : '');
  let singleWarningStyle = $derived(singleWarningSummary ? warningToneStyle(highestSeverity(single?.content_warnings)) : '');
  let singleVerifiedNone = $derived(single ? shouldShowVerifiedNone(single.content_warning_status, single.content_warnings) : false);
  let syncedLabel = $derived(new Date(syncedAt).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' }));

  function palette(work: OfflineWork | null) {
    const tone = work ? verdictTone(work.verdict) : 'neutral';
    if (tone === 'pine') return 'background-color: var(--pine-soft); border-color: color-mix(in oklch, var(--pine) 45%, transparent); color: var(--pine-ink);';
    if (tone === 'brass') return 'background-color: var(--brass-soft); border-color: color-mix(in oklch, var(--brass) 45%, transparent); color: var(--brass-ink);';
    if (tone === 'read') return 'background-color: var(--read-soft); border-color: color-mix(in oklch, var(--read) 45%, transparent); color: var(--read);';
    return 'background-color: var(--panel); border-color: var(--border-strong); color: var(--ink);';
  }

  function ownership(w: OfflineWork) {
    return formatOfflineOwnership(w);
  }

  function seriesLine(w: OfflineWork) {
    return w.series.map((s) => (s.position_label || s.position ? `${s.name} #${s.position_label || s.position}` : s.name)).join(', ');
  }
</script>

<div aria-live="polite">
  <div class="border-b px-5 py-4 pr-14 sm:px-6" style={palette(single)}>
    <div class="font-mono-meta flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs uppercase tracking-wider">
      <span>Cached verdict · synced <span class="tabular-nums">{syncedLabel}</span></span>
      {#if checkingOnline}
        <span aria-live="polite">· Checking online…</span>
      {/if}
    </div>
    <div class="font-serif-editorial mt-1 text-2xl font-semibold">
      {#if single}
        {single.headline}
      {:else if match.matches.length > 1}
        {match.matches.length} cached records match
      {:else if match.kind === 'short_link'}
        Short link not expanded
      {:else}
        No matching cached record
      {/if}
    </div>
    <p class="mt-1 text-sm">
      {#if checkingOnline}
        Showing your last sync while checking OnShelf for live details.
      {:else if match.kind === 'short_link'}
        {reason ? `${reason} ` : ''}OnShelf checks links locally without opening short links.
      {:else}
        {reason ? `${reason} ` : ''}From your last sync — read-only and may be out of date.
      {/if}
    </p>
  </div>

  <div class="p-5 sm:p-6">
    {#if single}
      <div class="flex flex-row items-start gap-4 sm:gap-5">
        <div class="w-20 shrink-0 sm:w-28">
          <BookCover title={single.title} author={single.authors[0]?.name ?? ''} />
        </div>
        <div class="min-w-0 flex-1 space-y-1.5">
          <h3 class="font-serif-editorial text-xl font-semibold" style="color: var(--ink);">{single.title}</h3>
          <p class="font-serif-editorial text-sm" style="color: var(--ink-muted);">{single.authors.map((a) => a.name).join(', ')}</p>
          {#if single.series.length}
            <p class="text-xs" style="color: var(--ink-muted);">{seriesLine(single)}</p>
          {/if}
          <p class="pt-1 text-sm font-semibold" style="color: {single.owned_copies > 0 ? 'var(--pine-ink)' : 'var(--ink)'};">{ownership(single)}</p>
          <p class="text-sm" style="color: var(--ink-body);">{verdictActionHint(single.verdict, single.owned_formats)}</p>
          {#if singleStatus}
            <p class="text-sm" style="color: var(--ink-body);">Your status: {singleStatus}</p>
          {/if}
          {#if singleAbsUrl}
            <p class="pt-1">
              <a
                href={singleAbsUrl}
                target="_blank"
                rel="noopener noreferrer"
                class="btn-quiet"
              >
                Open in Audiobookshelf
              </a>
            </p>
          {/if}
        </div>
      </div>
      {#if singleWarningSummary}
        <div
          role="note"
          aria-label="Content warnings"
          class="mt-4 flex items-start gap-2.5 rounded-[0.625rem] border px-3.5 py-2.5 text-sm"
          style={singleWarningStyle}
        >
          <svg class="mt-0.5 h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M12 9v3.75m-9.303 3.376c-.866 1.5.217 3.374 1.948 3.374h14.71c1.73 0 2.813-1.874 1.948-3.374L13.949 3.378c-.866-1.5-3.032-1.5-3.898 0L2.697 16.126ZM12 15.75h.007v.008H12v-.008Z" />
          </svg>
          <div class="min-w-0">
            <div class="text-xs font-semibold uppercase tracking-wide">Content warnings</div>
            <p class="mt-0.5 text-sm leading-snug" style="color: var(--ink);">{singleWarningSummary}</p>
          </div>
        </div>
      {:else if singleVerifiedNone}
        <p role="note" aria-label="Content warnings" class="mt-4 text-xs" style="color: var(--ink-muted);">
          {VERIFIED_NONE_COPY}
        </p>
      {/if}
    {:else if match.matches.length > 1}
      <p class="mb-3 text-sm" style="color: var(--ink-body);">
        More than one cached book matches. Scan the barcode or add words to narrow it down.
      </p>
      <ul>
        {#each match.matches.slice(0, LIST_LIMIT) as w (w.id)}
          <li class="border-t py-2.5 first:border-t-0" style="border-color: var(--border);">
            <div class="font-serif-editorial font-semibold" style="color: var(--ink);">{w.title}</div>
            <div class="text-xs" style="color: var(--ink-muted);">
              {[w.authors.map((a) => a.name).join(', '), ownership(w), statusLabel(w.user_status)].filter(Boolean).join(' · ')}
            </div>
          </li>
        {/each}
      </ul>
      {#if match.matches.length > LIST_LIMIT}
        <p class="font-mono-meta mt-2 text-xs tabular-nums" style="color: var(--ink-faint);">
          +{match.matches.length - LIST_LIMIT} more
        </p>
      {/if}
    {:else if match.kind === 'short_link'}
      <p class="text-sm" style="color: var(--ink-body);">
        {match.notice || SHORT_LINK_NOTICE}
      </p>
    {:else}
      <p class="text-sm" style="color: var(--ink-body);">
        {#if match.kind === 'isbn'}
          No cached edition has ISBN <span class="font-mono-meta tabular-nums">{formatISBN(match.query)}</span>.
        {:else if match.kind === 'asin'}
          No cached edition has ASIN <span class="font-mono-meta tabular-nums">{match.asin || match.query}</span>.
        {:else}
          No cached title or author matches “{match.query}”.
        {/if}
        This can't confirm you don't own it: an edition the server hasn't linked yet, a book added since the last
        sync, or catalog metadata that needs the network may still match. Check again once you're back online.
      </p>
    {/if}
  </div>
</div>
