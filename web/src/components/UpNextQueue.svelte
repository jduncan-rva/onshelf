<script lang="ts">
  import BookCover from './BookCover.svelte';
  import AudiobookIndicator from './AudiobookIndicator.svelte';
  import { api } from '../lib/api';
  import { formatRating, statusLabel } from '../lib/format.mjs';
  import {
    formatReorderAnnouncement,
    moveItem,
    moveWorkByDelta,
    removeWorkFromQueue,
    reorderWorkIds
  } from '../lib/upNext.mjs';
  import type { UpNextResponse, WorkSummary } from '../lib/types';

  interface Props {
    works: WorkSummary[];
    onSelectWork: (id: string) => void;
    onChanged: (works: WorkSummary[]) => void;
  }
  let { works, onSelectWork, onChanged }: Props = $props();

  let items = $state<WorkSummary[]>([]);
  let error = $state('');
  let announcement = $state('');
  let saving = $state(false);
  let dragId = $state<string | null>(null);
  let dragSnapshot: WorkSummary[] = [];
  let rowEls: Record<string, HTMLElement | undefined> = {};

  $effect(() => {
    items = works;
  });

  async function commitOrder(previous: WorkSummary[], movedId: string) {
    saving = true;
    error = '';
    try {
      const res = await api<UpNextResponse>('/api/v1/up-next/order', {
        method: 'PUT',
        body: JSON.stringify({ work_ids: reorderWorkIds(items) })
      });
      items = res.works;
      onChanged(items);
      const pos = items.findIndex((w) => w.id === movedId) + 1;
      const w = items.find((x) => x.id === movedId);
      if (w) announcement = formatReorderAnnouncement(w.title, pos, items.length);
    } catch (err) {
      items = previous;
      error = `Could not save the new order: ${err instanceof Error ? err.message : 'request failed'}. Order restored.`;
    } finally {
      saving = false;
    }
  }

  function moveBy(id: string, delta: number) {
    if (saving) return;
    const previous = items;
    const next = moveWorkByDelta(items, id, delta);
    if (next.every((w, i) => w.id === previous[i].id)) return;
    items = next;
    void commitOrder(previous, id);
  }

  async function remove(work: WorkSummary) {
    if (saving) return;
    const previous = items;
    saving = true;
    error = '';
    items = removeWorkFromQueue(items, work.id);
    try {
      await api(`/api/v1/up-next/${encodeURIComponent(work.id)}`, { method: 'DELETE' });
      announcement = `${work.title} removed from Up Next`;
      onChanged(items);
    } catch (err) {
      items = previous;
      error = `Could not remove “${work.title}”: ${err instanceof Error ? err.message : 'request failed'}.`;
    } finally {
      saving = false;
    }
  }

  function onHandleKey(e: KeyboardEvent, id: string) {
    if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
      e.preventDefault();
      moveBy(id, e.key === 'ArrowUp' ? -1 : 1);
    }
  }

  function onPointerDown(e: PointerEvent, id: string) {
    if (saving || (e.pointerType === 'mouse' && e.button !== 0)) return;
    (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
    dragId = id;
    dragSnapshot = items;
  }

  function onPointerMove(e: PointerEvent) {
    if (!dragId) return;
    const from = items.findIndex((w) => w.id === dragId);
    let to = from;
    for (let i = 0; i < items.length; i++) {
      const r = rowEls[items[i].id]?.getBoundingClientRect();
      if (r && e.clientY >= r.top && e.clientY <= r.bottom) {
        to = i;
        break;
      }
    }
    if (to !== from) items = moveItem(items, from, to);
  }

  function endDrag(e: PointerEvent, cancelled: boolean) {
    if (!dragId) return;
    const id = dragId;
    const target = e.currentTarget as HTMLElement;
    if (target.hasPointerCapture(e.pointerId)) target.releasePointerCapture(e.pointerId);
    dragId = null;
    const changed = items.some((w, i) => w.id !== dragSnapshot[i].id);
    if (cancelled) {
      items = dragSnapshot;
    } else if (changed) {
      void commitOrder(dragSnapshot, id);
    }
  }

  function statusStyle(status: string) {
    switch (status) {
      case 'tbr': return 'background-color: var(--brass-soft); color: var(--brass-ink);';
      case 'reading': return 'background-color: var(--reading-soft); color: var(--reading);';
      case 'read': return 'background-color: var(--read-soft); color: var(--read);';
      case 'dnf': return 'background-color: var(--dnf-soft); color: var(--dnf);';
      default: return 'background-color: var(--panel); color: var(--ink-muted);';
    }
  }
</script>

<div class="space-y-3">
  {#if error}
    <div role="alert" class="alert alert-error">{error}</div>
  {/if}
  <p class="text-xs" style="color: var(--ink-muted);">
    <span class="sm:hidden">Use the arrows below each book to reorder.</span>
    <span class="hidden sm:inline">Drag the handle, or focus it and press <kbd class="font-mono-meta">↑</kbd> / <kbd class="font-mono-meta">↓</kbd>, to reorder.</span>
  </p>
  <div class="sr-only" aria-live="polite" role="status">{announcement}</div>

  <ol class="divide-y border-y" style="border-color: var(--border);" aria-label="Up Next reading queue">
    {#each items as work, i (work.id)}
      <li
        bind:this={rowEls[work.id]}
        class="flex flex-col gap-2.5 px-1 py-3 transition-colors sm:flex-row sm:items-center sm:gap-3"
        style={`border-color: var(--border); ${dragId === work.id ? 'background-color: var(--panel-hover); outline: 2px solid var(--pine); outline-offset: -2px; border-radius: 0.5rem;' : ''}`}
      >
        <div class="flex min-w-0 flex-1 items-center gap-3">
          <span class="font-mono-meta w-7 shrink-0 text-right text-xs font-semibold tabular-nums" style="color: var(--brass-ink);">#{i + 1}</span>
          <button
            type="button"
            class="hidden min-h-[44px] min-w-[44px] shrink-0 cursor-grab items-center justify-center rounded-lg sm:flex"
            style="touch-action: none; color: var(--ink-muted); background-color: var(--panel);"
            aria-label={`Reorder ${work.title}, position ${i + 1} of ${items.length}. Use arrow up and arrow down.`}
            onpointerdown={(e) => onPointerDown(e, work.id)}
            onpointermove={onPointerMove}
            onpointerup={(e) => endDrag(e, false)}
            onpointercancel={(e) => endDrag(e, true)}
            onkeydown={(e) => onHandleKey(e, work.id)}
          >
            <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3.75 9h16.5m-16.5 6.75h16.5" /></svg>
          </button>
          <div class="relative w-11 shrink-0">
            <BookCover title={work.title} author={work.authors[0]?.name ?? ''} coverUrl={work.cover_url} size="sm" />
            <AudiobookIndicator ownedFormats={work.owned_formats} size="sm" />
          </div>
          <button
            type="button"
            data-work-id={work.id}
            class="min-h-[44px] min-w-0 flex-1 text-left"
            onclick={() => onSelectWork(work.id)}
            aria-label={`Open details for ${work.title}`}
          >
            <div class="font-serif-editorial truncate text-sm font-semibold" style="color: var(--ink);">{work.title}</div>
            <div class="font-serif-editorial truncate text-xs" style="color: var(--ink-muted);">{work.authors.map((a) => a.name).join(', ') || 'Unknown author'}</div>
            <div class="mt-1 flex flex-wrap items-center gap-1.5">
              {#if work.owned}
                <span class="rounded-full px-2 py-0.5 text-xs font-semibold" style="background-color: var(--pine-soft); color: var(--pine-ink);">Owned</span>
              {/if}
              {#if work.user_status !== 'none'}
                <span class="rounded-full px-2 py-0.5 text-xs font-semibold" style={statusStyle(work.user_status)}>{statusLabel(work.user_status)}</span>
              {/if}
              {#if work.user_rating}
                <span class="font-mono-meta inline-flex items-center gap-0.5 text-xs font-semibold tabular-nums" style="color: var(--brass-ink);" aria-label={`Rated ${formatRating(work.user_rating)} out of 5`}>
                  <svg class="h-3 w-3 shrink-0" style="color: var(--brass);" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M11.48 3.499a.562.562 0 0 1 1.04 0l2.125 5.111a.563.563 0 0 0 .475.345l5.518.442c.499.04.701.663.321.988l-4.204 3.602a.563.563 0 0 0-.182.557l1.285 5.385a.562.562 0 0 1-.84.61l-4.725-2.885a.562.562 0 0 0-.586 0L6.982 20.54a.562.562 0 0 1-.84-.61l1.285-5.386a.562.562 0 0 0-.182-.557l-4.204-3.602a.562.562 0 0 1 .321-.988l5.518-.442a.563.563 0 0 0 .475-.345L11.48 3.5Z" /></svg>
                  {formatRating(work.user_rating)}
                </span>
              {/if}
            </div>
          </button>
        </div>
        <div class="flex shrink-0 items-center justify-end gap-2 pl-10 sm:pl-0">
          <button
            type="button"
            class="btn-secondary flex min-h-[44px] min-w-[44px] items-center justify-center px-0 disabled:opacity-40"
            disabled={i === 0 || saving}
            onclick={() => moveBy(work.id, -1)}
            aria-label={`Move ${work.title} up`}
            title="Move up"
          >
            <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m4.5 15.75 7.5-7.5 7.5 7.5" /></svg>
          </button>
          <button
            type="button"
            class="btn-secondary flex min-h-[44px] min-w-[44px] items-center justify-center px-0 disabled:opacity-40"
            disabled={i === items.length - 1 || saving}
            onclick={() => moveBy(work.id, 1)}
            aria-label={`Move ${work.title} down`}
            title="Move down"
          >
            <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m19.5 8.25-7.5 7.5-7.5-7.5" /></svg>
          </button>
          <button
            type="button"
            class="flex min-h-[44px] min-w-[44px] items-center justify-center rounded-lg px-2.5 text-xs font-medium disabled:opacity-40"
            style="color: var(--danger);"
            disabled={saving}
            onclick={() => remove(work)}
            aria-label={`Remove ${work.title} from Up Next`}
          >
            Remove
          </button>
        </div>
      </li>
    {/each}
  </ol>
</div>
