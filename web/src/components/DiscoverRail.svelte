<script lang="ts">
  import { untrack } from 'svelte';
  import BookCover from './BookCover.svelte';
  import CoverRail from './CoverRail.svelte';
  import Skeleton from './Skeleton.svelte';
  import { api } from '../lib/api';
  import { feedback } from '../lib/feedback.mjs';
  import {
    applyRefreshState,
    createDiscoverPoller,
    discoverStatusCopy,
    formatDiscoverAuthor,
    normalizeDiscoverRail,
    removeCandidate,
    restoreCandidate
  } from '../lib/discover.mjs';
  import type { DiscoverCandidate, DiscoverRailResponse, DiscoverStatus } from '../lib/types';

  interface Props {
    refreshTick: number;
    onWishlisted?: () => void;
  }
  let { refreshTick, onWishlisted }: Props = $props();

  let rail = $state<DiscoverRailResponse | null>(null);
  let loading = $state(true);
  let refreshing = $state(false);
  let actionMessage = $state('');
  let announcement = $state('');

  const poller = createDiscoverPoller({
    fetchRail: (signal: AbortSignal) => api<DiscoverRailResponse>('/api/v1/discover', { signal }),
    onResult: (next: DiscoverRailResponse) => {
      rail = next;
    }
  });

  $effect(() => {
    void refreshTick;
    poller.stop();
    const gen = poller.currentGen();
    const ctrl = new AbortController();
    untrack(() => {
      if (rail === null) loading = true;
    });
    (async () => {
      try {
        const data = await api<DiscoverRailResponse>('/api/v1/discover', { signal: ctrl.signal });
        if (ctrl.signal.aborted || gen !== poller.currentGen()) return;
        const next = normalizeDiscoverRail(data);
        rail = next;
        actionMessage = '';
        if (next.status === 'pending') {
          poller.start();
        }
      } catch {
        if (ctrl.signal.aborted || gen !== poller.currentGen()) return;
        rail = rail
          ? { ...rail, status: 'unavailable' }
          : { status: 'unavailable', generated_at: null, candidates: [] };
      } finally {
        if (!ctrl.signal.aborted) loading = false;
      }
    })();
    return () => {
      ctrl.abort();
      poller.stop();
    };
  });

  let candidates = $derived(rail?.candidates ?? []);
  let statusCopy = $derived(rail ? discoverStatusCopy(rail.status, candidates.length) : '');

  async function handleRefresh() {
    if (refreshing || loading) return;
    poller.stop();
    const gen = poller.currentGen();
    const prevStatus: DiscoverStatus = rail?.status ?? 'unavailable';
    refreshing = true;
    actionMessage = '';
    rail = applyRefreshState(rail);
    try {
      await api<void>('/api/v1/discover/refresh', { method: 'POST' });
      if (gen !== poller.currentGen()) return;
      announcement = 'Refreshing Discover suggestions in the background.';
      poller.start();
    } catch (err) {
      if (gen !== poller.currentGen()) return;
      if (rail) {
        rail = { ...rail, status: prevStatus };
      }
      if (prevStatus === 'pending') {
        poller.start();
      }
      const msg = 'Could not queue a refresh right now.';
      actionMessage = msg;
      feedback.error(err, msg);
    } finally {
      refreshing = false;
    }
  }

  async function handleAction(candidate: DiscoverCandidate, action: 'wishlist' | 'dismiss') {
    if (!rail) return;
    const { next, removed, index } = removeCandidate(rail.candidates, candidate.id);
    if (!removed) return;
    actionMessage = '';
    rail = { ...rail, candidates: next };
    const path = `/api/v1/discover/${encodeURIComponent(candidate.id)}/${action}`;
    try {
      await api<unknown>(path, { method: 'POST' });
      if (action === 'wishlist') {
        announcement = `${candidate.title} added to TBR.`;
        feedback.success('Added to TBR');
        onWishlisted?.();
      } else {
        announcement = `${candidate.title} dismissed from Discover.`;
      }
    } catch (err) {
      if (rail) {
        rail = { ...rail, candidates: restoreCandidate(rail.candidates, removed, index) };
      }
      const msg =
        action === 'wishlist'
          ? `Could not add “${candidate.title}” to your wishlist.`
          : `Could not dismiss “${candidate.title}”.`;
      actionMessage = msg;
      feedback.error(err, msg);
    }
  }
</script>

<section class="mt-2 border-t pt-6 md:pt-7" style="border-color: var(--border);" aria-labelledby="desk-discover">
  <div class="mb-3 flex flex-wrap items-start justify-between gap-3">
    <div>
      <h2 id="desk-discover" class="section-heading">Discover</h2>
      <p class="section-subtitle">Suggestions from outside your library</p>
    </div>
    <button
      type="button"
      class="btn-quiet touch-target min-h-11 shrink-0"
      disabled={refreshing || loading}
      onclick={handleRefresh}
      aria-label="Refresh Discover suggestions"
    >
      <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <path d="M16.023 9.348h4.992v-.001M2.985 19.644v-4.992m0 0h4.992m-4.993 0 3.181 3.183a8.25 8.25 0 0 0 13.803-3.7M4.031 9.865a8.25 8.25 0 0 1 13.803-3.7l3.181 3.182m0-4.991v4.99" />
      </svg>
      <span>{refreshing ? 'Refreshing…' : 'Refresh'}</span>
    </button>
  </div>

  {#if statusCopy}
    <p role="status" class="mb-3 text-sm" style="color: var(--ink-muted);">{statusCopy}</p>
  {/if}
  {#if actionMessage}
    <p role="status" class="mb-3 text-sm" style="color: var(--ink-muted);">{actionMessage}</p>
  {/if}
  <div class="sr-only" aria-live="polite" role="status">{announcement}</div>

  {#if loading && !rail}
    <div class="flex gap-3 overflow-hidden px-1 py-1 sm:gap-4" aria-hidden="true">
      {#each [0, 1, 2, 3] as i (i)}
        <div class="w-36 shrink-0 sm:w-40">
          <Skeleton class="block aspect-[2/3] w-full rounded-[6px]" />
          <Skeleton class="mt-2 block h-3 w-4/5" />
          <Skeleton class="mt-1.5 block h-3 w-3/5" />
        </div>
      {/each}
    </div>
  {:else if candidates.length > 0}
    <CoverRail label="Discover suggestions">
      {#each candidates as item (item.id)}
        {@const author = formatDiscoverAuthor(item)}
        <article class="flex w-36 shrink-0 snap-start flex-col sm:w-40" role="listitem">
          <BookCover title={item.title} {author} coverUrl={item.cover_url} />
          <h3 class="font-serif-editorial mt-2 text-xs font-semibold leading-snug line-clamp-2" style="color: var(--ink);">
            {item.title}
          </h3>
          {#if author}
            <p class="font-serif-editorial mt-0.5 text-xs leading-snug line-clamp-1" style="color: var(--ink-muted);">
              {author}
            </p>
          {/if}
          {#if item.reason}
            <p class="mt-1 text-xs leading-snug line-clamp-2" style="color: var(--ink-body);" title={item.reason}>
              {item.reason}
            </p>
          {/if}
          <div class="mt-auto flex flex-col gap-0.5 pt-2">
            <button
              type="button"
              class="btn-quiet touch-target min-h-11 w-full justify-start px-2 text-xs font-semibold"
              style="color: var(--pine-ink);"
              onclick={() => handleAction(item, 'wishlist')}
              aria-label={`Add ${item.title} to wishlist`}
            >+ Wishlist</button>
            <button
              type="button"
              class="btn-quiet touch-target min-h-11 w-full justify-start px-2 text-xs"
              onclick={() => handleAction(item, 'dismiss')}
              aria-label={`Dismiss ${item.title} from Discover`}
            >Dismiss</button>
          </div>
        </article>
      {/each}
    </CoverRail>
  {/if}
</section>
