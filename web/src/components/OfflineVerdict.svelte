<script lang="ts">
  import BookCover from './BookCover.svelte';
  import { formatISBN, statusLabel, verdictTone } from '../lib/format.mjs';
  import type { OfflineMatch, OfflineWork } from '../lib/types';

  interface Props {
    match: OfflineMatch;
    syncedAt: number;
    reason?: string;
  }
  let { match, syncedAt, reason = '' }: Props = $props();

  const LIST_LIMIT = 8;
  let single = $derived(match.matches.length === 1 ? match.matches[0] : null);
  let syncedLabel = $derived(new Date(syncedAt).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' }));

  function palette(work: OfflineWork | null) {
    const tone = work ? verdictTone(work.verdict) : 'neutral';
    if (tone === 'pine') return 'background-color: var(--pine-soft); border-color: color-mix(in oklch, var(--pine) 45%, transparent); color: var(--pine-ink);';
    if (tone === 'brass') return 'background-color: var(--brass-soft); border-color: color-mix(in oklch, var(--brass) 45%, transparent); color: var(--brass-ink);';
    if (tone === 'read') return 'background-color: var(--read-soft); border-color: color-mix(in oklch, var(--read) 45%, transparent); color: var(--read);';
    return 'background-color: var(--panel); border-color: var(--border-strong); color: var(--ink);';
  }

  function ownership(w: OfflineWork) {
    if (w.owned_copies === 0) return 'No household copy';
    return w.owned_copies === 1 ? 'Household owns 1 copy' : `Household owns ${w.owned_copies} copies`;
  }

  function seriesLine(w: OfflineWork) {
    return w.series.map((s) => (s.position_label || s.position ? `${s.name} #${s.position_label || s.position}` : s.name)).join(', ');
  }
</script>

<section
  class="overflow-hidden rounded-2xl border"
  style="background-color: var(--surface); border-color: var(--border-strong); box-shadow: var(--shadow-card);"
  aria-live="polite"
>
  <div class="border-b px-6 py-4" style={palette(single)}>
    <div class="font-mono-meta text-[11px] uppercase tracking-wider opacity-80">
      Cached verdict · synced <span class="tabular-nums">{syncedLabel}</span>
    </div>
    <div class="font-serif-editorial mt-1 text-2xl font-semibold">
      {#if single}
        {single.headline}
      {:else if match.matches.length > 1}
        {match.matches.length} cached records match
      {:else}
        No matching cached record
      {/if}
    </div>
    <p class="mt-1 text-sm opacity-90">
      {reason ? `${reason} ` : ''}From your last sync — it may be out of date.
    </p>
  </div>

  <div class="p-6">
    {#if single}
      <div class="flex flex-col gap-5 sm:flex-row">
        <div class="w-28 shrink-0">
          <BookCover title={single.title} author={single.authors[0]?.name ?? ''} />
        </div>
        <div class="min-w-0 flex-1 space-y-1.5">
          <h2 class="font-serif-editorial text-xl font-semibold" style="color: var(--ink);">{single.title}</h2>
          <p class="text-sm" style="color: var(--ink-muted);">{single.authors.map((a) => a.name).join(', ')}</p>
          {#if single.series.length}
            <p class="text-xs" style="color: var(--ink-muted);">{seriesLine(single)}</p>
          {/if}
          <p class="pt-1 text-sm font-semibold" style="color: {single.owned_copies > 0 ? 'var(--pine-ink)' : 'var(--ink)'};">{ownership(single)}</p>
          <p class="text-sm" style="color: var(--ink-body);">Your status: {statusLabel(single.user_status)}</p>
        </div>
      </div>
    {:else if match.matches.length > 1}
      <p class="mb-3 text-sm" style="color: var(--ink-body);">
        More than one cached book matches. Scan the barcode or add words to narrow it down.
      </p>
      <ul>
        {#each match.matches.slice(0, LIST_LIMIT) as w (w.id)}
          <li class="border-t py-2.5 first:border-t-0" style="border-color: var(--border);">
            <div class="font-serif-editorial font-semibold" style="color: var(--ink);">{w.title}</div>
            <div class="text-xs" style="color: var(--ink-muted);">
              {w.authors.map((a) => a.name).join(', ')} · {ownership(w)} · {statusLabel(w.user_status)}
            </div>
          </li>
        {/each}
      </ul>
      {#if match.matches.length > LIST_LIMIT}
        <p class="font-mono-meta mt-2 text-xs tabular-nums" style="color: var(--ink-faint);">
          +{match.matches.length - LIST_LIMIT} more
        </p>
      {/if}
    {:else}
      <p class="text-sm" style="color: var(--ink-body);">
        {#if match.kind === 'isbn'}
          No cached edition has ISBN <span class="font-mono-meta tabular-nums">{formatISBN(match.query)}</span>.
        {:else}
          No cached title or author matches “{match.query}”.
        {/if}
        This can't confirm you don't own it: an edition the server hasn't linked yet, a book added since the last
        sync, or catalog metadata that needs the network may still match. Check again once you're back online.
      </p>
    {/if}
  </div>
</section>
