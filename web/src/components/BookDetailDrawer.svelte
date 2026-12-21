<script lang="ts">
  import ExternalSearchLinks from './ExternalSearchLinks.svelte';
  import BookCover from './BookCover.svelte';
  import BuyBackAction from './BuyBackAction.svelte';
  import Skeleton from './Skeleton.svelte';
  import QuarterStarPicker from './QuarterStarPicker.svelte';
  import { pickEditionISBN, pickPreferredISBN } from '../lib/buyback.mjs';
  import { trapTabKey, restoreFocus } from '../lib/dialog.mjs';
  import { buildCopyPayload, buildReadRunPayload, buildUpdateWorkPayload, formatDuration, secondsToDurationParts } from '../lib/book_workflows.mjs';
  import { createDetailSession, hasPersonalDetails, isDraftDirty, readRunFormValues } from '../lib/book_detail.mjs';
  import { tick, untrack } from 'svelte';
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import { audiobookLinkUrl, formatISBN, ownedFormatsLabel, safeExternalUrl, statusLabel } from '../lib/format.mjs';
  import { formatUpNextBadge } from '../lib/upNext.mjs';
  import type { WorkDetail } from '../lib/types';

  interface Props {
    workId: string | null;
    onClose: () => void;
    onChanged: () => void;
    onFilterAuthor?: (author: {id: string; name: string}) => void;
    onFilterSeries?: (series: {id: string; name: string}) => void;
    onFilterTag?: (tag: string) => void;
  }
  let { workId, onClose, onChanged, onFilterAuthor, onFilterSeries, onFilterTag }: Props = $props();

  type DraftField = 'tags' | 'moods' | 'pace' | 'review' | 'notes';
  type Status = WorkDetail['user_book']['status'];
  type SessionState = {
    workId: string | null;
    detail: WorkDetail | null;
    loading: boolean;
    error: string;
    savingNotes: boolean;
    draft: Record<DraftField, string>;
    baseline: Record<DraftField, string>;
    rating: number | null;
    status: Status;
  };

  let s = $state<SessionState>({
    workId: null, detail: null, loading: false, error: '', savingNotes: false,
    draft: { tags: '', moods: '', pace: '', review: '', notes: '' },
    baseline: { tags: '', moods: '', pace: '', review: '', notes: '' },
    rating: null, status: 'none'
  });
  // Request ordering, draft preservation and immediate rating/status saves live in book_detail.mjs.
  const session = createDetailSession({
    request: (path: string, init?: RequestInit) => api(path, init),
    onUpdate: (next: SessionState) => { s = next; },
    onChanged: () => onChanged(),
    notify: feedback
  });
  let detail = $derived(s.detail);
  let draftDirty = $derived(isDraftDirty(s.draft, s.baseline));
  let hasDetails = $derived(detail ? hasPersonalDetails(detail.user_book) : false);
  const setDraft = (field: DraftField) => (e: Event) => session.setDraftField(field, (e.currentTarget as HTMLInputElement).value);

  let drawer: HTMLElement;
  let trigger: Element | null = null;
  let showDetails = $state(false);

  // Add copy form
  let showAddCopy = $state(false);
  let copyFormat = $state('hardcover');
  let copyLentTo = $state('');
  let copyQuantity = $state('1');
  let copyNotes = $state('');
  let editingCopy = $state<WorkDetail['copies'][number] | null>(null);

  // Add read run form
  let showAddRun = $state(false);
  let runStart = $state('');
  let runFinish = $state('');
  let runFormat = $state('hardcover');
  let runPages = $state('');
  let runStatus = $state('finished');
  let runHours = $state('');
  let runMinutes = $state('');
  let editingRun = $state<WorkDetail['read_runs'][number] | null>(null);

  // Edit metadata form (populated when Edit opens so refreshes never reset it)
  let editingMeta = $state(false);
  let editTitle = $state('');
  let editAuthors = $state('');
  let editIsbn = $state('');
  let editYear = $state('');
  let editDesc = $state('');
  let editSeriesName = $state('');
  let editSeriesPos = $state('');
  let editPages = $state('');
  let editGenres = $state('');
  let metaError = $state('');
  let initialMeta = {
    title: '',
    authors: '',
    isbn: '',
    first_published_year: '',
    series_name: '',
    series_position: '',
    page_count: '',
    genres: '',
    description: '',
    genresList: [] as string[]
  };

  let topAbsUrl = $derived(detail ? audiobookLinkUrl(detail) : '');
  let preferredBuyBackIsbn = $derived(detail ? pickPreferredISBN(detail) : '');

  $effect(() => {
    if (workId) {
      trigger = document.activeElement;
      void tick().then(() => drawer?.focus());
      editingMeta = false;
      showAddCopy = false;
      showAddRun = false;
      showDetails = false;
      untrack(() => void session.open(workId));
    } else {
      untrack(() => session.close());
      if (trigger) { restoreFocus(trigger); trigger = null; }
    }
  });

  function toggleMeta() {
    metaError = '';
    if (!editingMeta && detail) {
      editTitle = detail.title;
      editAuthors = detail.authors.map((a) => a.name).join(', ');
      editIsbn = detail.editions[0]?.isbn13 || detail.editions[0]?.isbn10 || '';
      editYear = detail.first_published_year ? String(detail.first_published_year) : '';
      editDesc = detail.description;
      editSeriesName = detail.series[0]?.name ?? '';
      editSeriesPos = detail.series[0]?.position !== undefined ? String(detail.series[0].position) : '';
      editPages = detail.page_count ? String(detail.page_count) : '';
      editGenres = detail.genres.join(', ');
      initialMeta = {
        title: editTitle,
        authors: editAuthors,
        isbn: editIsbn,
        first_published_year: editYear,
        series_name: editSeriesName,
        series_position: editSeriesPos,
        page_count: editPages,
        genres: editGenres,
        description: editDesc,
        genresList: detail.genres
      };
    }
    editingMeta = !editingMeta;
  }

  // Async form closes apply only while the same book is still displayed.
  const stillShowing = (id: string | undefined) => Boolean(id) && s.detail?.id === id;

  let upNextBusy = $state(false);

  async function toggleUpNext() {
    if (!detail || upNextBusy) return;
    const id = detail.id;
    const queued = Boolean(detail.up_next_position);
    upNextBusy = true;
    await session.mutate(
      id,
      () => queued
        ? api(`/api/v1/up-next/${id}`, { method: 'DELETE' })
        : api('/api/v1/up-next', { method: 'POST', body: JSON.stringify({ work_id: id }) }),
      queued ? 'Removed from Up Next' : 'Added to Up Next'
    );
    upNextBusy = false;
  }

  async function saveNotes(e: SubmitEvent) {
    e.preventDefault();
    const id = detail?.id;
    // Collapse only if this book is still shown and nothing new was typed while saving.
    if (await session.saveNotes() && stillShowing(id) && !isDraftDirty(s.draft, s.baseline)) showDetails = false;
  }

  function editCopy(copy: WorkDetail['copies'][number] | null) {
    editingCopy = copy;
    copyFormat = copy?.format ?? 'hardcover'; copyQuantity = String(copy?.quantity ?? 1);
    copyLentTo = copy?.lent_to ?? ''; copyNotes = copy?.notes ?? ''; showAddCopy = true;
  }
  async function addCopy(e: SubmitEvent) {
    e.preventDefault();
    if (!detail) return;
    const result = buildCopyPayload({ format: copyFormat, quantity: copyQuantity, lent_to: copyLentTo, notes: copyNotes }, editingCopy);
    if (result.error) { session.setError(result.error); return; }
    const id = detail.id;
    const path = editingCopy ? `/api/v1/copies/${editingCopy.id}` : `/api/v1/works/${id}/copies`;
    const method = editingCopy ? 'PATCH' : 'POST';
    const err = await session.mutate(id, () => api(path, { method, body: JSON.stringify(result.payload) }), editingCopy ? 'Copy updated' : 'Added copy');
    if (!err && stillShowing(id)) showAddCopy = false;
  }
  function editRun(run: WorkDetail['read_runs'][number] | null) {
    editingRun = run;
    const v = readRunFormValues(run, detail?.page_count);
    runStatus = v.status; runFormat = v.format; runStart = v.started_at; runFinish = v.finished_at; runPages = v.pages_read;
    const duration = secondsToDurationParts(run?.duration_seconds); runHours = duration.hours; runMinutes = duration.minutes;
    showAddRun = true;
  }
  async function addRun(e: SubmitEvent) {
    e.preventDefault();
    if (!detail) return;
    const result = buildReadRunPayload({ status: runStatus, format: runFormat, started_at: runStart, finished_at: runFinish, pages_read: runPages, duration_hours: runHours, duration_minutes: runMinutes }, editingRun);
    if (result.error) { session.setError(result.error); return; }
    const id = detail.id;
    const path = editingRun ? `/api/v1/read-runs/${editingRun.id}` : `/api/v1/works/${id}/read-runs`;
    const method = editingRun ? 'PATCH' : 'POST';
    const err = await session.mutate(id, () => api(path, { method, body: JSON.stringify(result.payload) }), editingRun ? 'Read updated' : 'Logged read');
    if (!err && stillShowing(id)) showAddRun = false;
  }

  async function saveMeta(e: SubmitEvent) {
    e.preventDefault();
    if (!detail) return;
    metaError = '';
    const result = buildUpdateWorkPayload({
      title: editTitle,
      authors: editAuthors,
      isbn: editIsbn,
      first_published_year: editYear,
      series_name: editSeriesName,
      series_position: editSeriesPos,
      page_count: editPages,
      genres: editGenres,
      description: editDesc
    }, initialMeta);
    if (result.error) {
      metaError = result.error;
      return;
    }
    if (!result.changed) {
      editingMeta = false;
      return;
    }
    const id = detail.id;
    const err = await session.mutate(id, () => api(`/api/v1/works/${id}`, {
      method: 'PATCH',
      body: JSON.stringify(result.payload)
    }), 'Metadata updated', { report: false });
    if (stillShowing(id)) {
      if (!err) editingMeta = false;
      else metaError = err instanceof Error ? err.message : 'Could not update metadata';
    } else if (err) {
      feedback.error(err);
    }
  }

  // Destructive actions confirm first. Record identity is captured before the dialog opens.
  function deleteCopy(copy: WorkDetail['copies'][number]) {
    const workId = detail!.id;
    const label = `${copy.format}${copy.quantity > 1 ? ` ×${copy.quantity}` : ''}`;
    confirmer.ask({
      title: 'Remove this copy?',
      message: `The ${label} copy of “${detail!.title}” will be removed from the household library.`,
      confirmLabel: 'Remove copy',
      run: async () => {
        const err = await session.mutate(workId, () => api(`/api/v1/copies/${copy.id}`, { method: 'DELETE' }), 'Copy removed', { report: false });
        if (err) throw err;
      }
    });
  }

  function deleteRun(run: WorkDetail['read_runs'][number]) {
    const workId = detail!.id;
    const when = run.finished_at || run.started_at || 'undated';
    confirmer.ask({
      title: 'Delete this read?',
      message: `The ${run.status} read (${when}) of “${detail!.title}” will be removed from your read history.`,
      confirmLabel: 'Delete read',
      run: async () => {
        const err = await session.mutate(workId, () => api(`/api/v1/read-runs/${run.id}`, { method: 'DELETE' }), 'Read deleted', { report: false });
        if (err) throw err;
      }
    });
  }

  function deleteWork() {
    const { id, title } = detail!;
    confirmer.ask({
      title: 'Delete this book?',
      message: `“${title}” will be removed from the household library, including its copies and your notes and reads.`,
      confirmLabel: 'Delete book',
      run: async () => {
        await api(`/api/v1/works/${id}`, { method: 'DELETE' });
        feedback.success(`Deleted “${title}”`);
        onChanged();
        onClose();
      }
    });
  }

  // Escape closes the drawer, but not while the confirm dialog owns the key.
  function onKeydown(e: KeyboardEvent) {
    if (workId && !confirmer.current()) trapTabKey(e, drawer);
    if (e.key === 'Escape' && workId && !e.defaultPrevented && !confirmer.current()) onClose();
  }
</script>

<svelte:window onkeydown={onKeydown} />

{#if workId}
  <div class="fixed inset-0 z-40 flex justify-end bg-black/35" role="dialog" aria-modal="true" aria-label="Book record">
    <button type="button" class="flex-1 cursor-default" onclick={onClose} aria-label="Close drawer"></button>
    <aside
      class="elevated elevated-drawer relative flex h-full w-full max-w-xl flex-col overflow-y-auto border-y-0 border-r-0 p-6"
      tabindex="-1"
      bind:this={drawer}
    >
      <div class="mb-4 flex items-center justify-between">
        <span class="font-mono-meta text-[11px] uppercase tracking-wider" style="color: var(--ink-muted);">Book record</span>
        <div class="flex items-center gap-2">
          {#if detail}
            <button type="button" onclick={toggleMeta} aria-expanded={editingMeta} class="btn-secondary touch-target rounded-lg px-3 py-1 text-xs">
              {editingMeta ? 'Cancel edit' : 'Edit'}
            </button>
          {/if}
          <button type="button" onclick={onClose} class="touch-target rounded-lg p-1.5" style="color: var(--ink-muted);" aria-label="Close">
            <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M6 18L18 6M6 6l12 12" /></svg>
          </button>
        </div>
      </div>

      {#if s.error}
        <div role="alert" class="mb-3 rounded-lg px-3 py-2 text-xs" style="background-color: var(--danger-soft); color: var(--danger);">{s.error}</div>
      {/if}
      {#if s.loading && !detail}
        <div class="flex gap-5" aria-busy="true">
          <span class="sr-only" role="status">Loading book record…</span>
          <Skeleton class="aspect-[2/3] w-28 shrink-0" />
          <div class="flex-1 space-y-3">
            <Skeleton class="h-7 w-3/4" />
            <Skeleton class="h-4 w-1/2" />
            <Skeleton class="h-5 w-2/3" />
          </div>
        </div>
        <div class="mt-6 space-y-2.5">
          <Skeleton class="h-4 w-full" />
          <Skeleton class="h-4 w-full" />
          <Skeleton class="h-4 w-4/5" />
        </div>
      {:else if detail}

        <!-- Header -->
        <div class="flex gap-5">
          <div class="w-28 shrink-0">
            <BookCover title={detail.title} author={detail.authors.map((a) => a.name).join(', ')} coverUrl={detail.cover_url} size="md" />
          </div>
          <div class="min-w-0 flex-1">
            {#if detail.series.length > 0}
              <div class="font-mono-meta mb-1 text-xs font-medium" style="color: var(--pine-ink);">
                <button type="button" onclick={() => onFilterSeries?.(detail!.series[0])} class="touch-target hover:underline">{detail.series[0].name}</button>{#if detail.series[0].position_label} · #{detail.series[0].position_label}{/if}
              </div>
            {/if}
            <h2 class="font-serif-editorial text-2xl font-semibold leading-tight" style="color: var(--ink);">
              {detail.title}
            </h2>
            <p class="font-serif-editorial mt-1 text-sm" style="color: var(--ink-muted);">
              {#each detail.authors as author}<button type="button" class="touch-target hover:underline" onclick={() => onFilterAuthor?.(author)}>{author.name}</button>{:else}Unknown author{/each}
            </p>
            <div class="mt-3 flex flex-wrap gap-1.5">
              {#if detail.owned}
                <span class="rounded-full px-2.5 py-0.5 text-xs font-semibold" style="background-color: var(--pine-soft); color: var(--pine-ink);">
                  {ownedFormatsLabel(detail.owned_formats)} · {detail.owned_copies} {detail.owned_copies === 1 ? 'copy' : 'copies'}
                </span>
              {:else}
                <span class="rounded-full px-2.5 py-0.5 text-xs font-medium" style="background-color: var(--panel); color: var(--ink-muted);">
                  Not owned
                </span>
              {/if}
              {#if detail.up_next_position}
                <span class="font-mono-meta rounded-full px-2.5 py-0.5 text-xs font-semibold" style="background-color: var(--brass-soft); color: var(--brass-ink);">
                  {formatUpNextBadge(detail.up_next_position)}
                </span>
              {/if}
              {#if detail.page_count}
                <span class="font-mono-meta rounded-full px-2.5 py-0.5 text-xs" style="background-color: var(--panel); color: var(--ink-muted);">
                  {detail.page_count} pp.
                </span>
              {/if}
              {#if detail.first_published_year}
                <span class="font-mono-meta rounded-full px-2.5 py-0.5 text-xs" style="background-color: var(--panel); color: var(--ink-muted);">
                  {detail.first_published_year}
                </span>
              {/if}
            </div>
            <div class="mt-2 flex flex-wrap items-center gap-x-4">
              <ExternalSearchLinks title={detail.title} author={detail.authors?.[0]?.name ?? ''} isbn={detail.primary_isbn || preferredBuyBackIsbn} />
              {#if topAbsUrl}
                <a href={topAbsUrl} target="_blank" rel="noopener noreferrer" class="inline-flex min-h-11 items-center gap-1 text-sm font-medium hover:underline" style="color: var(--ink-muted);">
                  Open in Audiobookshelf <span aria-hidden="true">↗</span><span class="sr-only">(opens in new tab)</span>
                </a>
              {/if}
              <BuyBackAction isbn={preferredBuyBackIsbn} label="Check BuyBack" />
            </div>
          </div>
        </div>

        {#if editingMeta}
          <form onsubmit={saveMeta} class="mt-5 space-y-2.5 rounded-lg border p-4" style="border-color: var(--border); background: var(--panel);">
            {#if metaError}
              <div role="alert" class="rounded-lg px-3 py-2 text-xs" style="background-color: var(--danger-soft); color: var(--danger);">{metaError}</div>
            {/if}
            <div>
              <label for="meta-title" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Title</label>
              <input id="meta-title" type="text" bind:value={editTitle} placeholder="Title" class="input-field w-full px-3 py-1.5 text-sm" />
            </div>
            <div>
              <label for="meta-authors" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Authors</label>
              <input id="meta-authors" type="text" bind:value={editAuthors} placeholder="Author(s), comma-separated" class="input-field w-full px-3 py-1.5 text-sm" />
            </div>
            <div>
              <label for="meta-isbn" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">ISBN</label>
              <input id="meta-isbn" type="text" bind:value={editIsbn} placeholder="ISBN-10 or ISBN-13 (leave blank to clear)" class="input-field font-mono-meta w-full px-3 py-1.5 text-sm" />
            </div>
            <div class="grid grid-cols-3 gap-2">
              <div class="col-span-2">
                <label for="meta-series" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Series</label>
                <input id="meta-series" type="text" bind:value={editSeriesName} placeholder="Series" class="input-field w-full px-3 py-1.5 text-sm" />
              </div>
              <div>
                <label for="meta-position" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Series position</label>
                <input id="meta-position" type="number" step="0.1" bind:value={editSeriesPos} placeholder="#" class="input-field font-mono-meta w-full px-3 py-1.5 text-sm" />
              </div>
            </div>
            <div class="grid grid-cols-2 gap-2">
              <div>
                <label for="meta-year" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">First published year</label>
                <input id="meta-year" type="number" min="1" step="1" bind:value={editYear} placeholder="Year" class="input-field font-mono-meta w-full px-3 py-1.5 text-sm" />
              </div>
              <div>
                <label for="meta-pages" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Page count</label>
                <input id="meta-pages" type="number" min="1" step="1" bind:value={editPages} placeholder="Pages" class="input-field font-mono-meta w-full px-3 py-1.5 text-sm" />
              </div>
            </div>
            <div>
              <label for="meta-genres" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Genres</label>
              <input id="meta-genres" type="text" bind:value={editGenres} placeholder="Genres: fantasy, cozy mystery" class="input-field w-full px-3 py-1.5 text-sm" />
            </div>
            <div>
              <label for="meta-desc" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Synopsis</label>
              <textarea id="meta-desc" rows="3" bind:value={editDesc} placeholder="Synopsis" class="input-field w-full px-3 py-1.5 text-sm"></textarea>
            </div>
            <button type="submit" class="btn-primary touch-target rounded-lg px-3 py-1.5 text-xs font-semibold">Save metadata</button>
          </form>
        {:else if detail.description}
          <p class="font-serif-editorial mt-5 text-sm leading-relaxed" style="color: var(--ink-body);">
            {detail.description}
          </p>
        {/if}

        <!-- Shared catalog genres (household-wide, not personal tags); edited via Edit -->
        {#if detail.genres.length > 0}
          <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
            <div class="mb-2.5 flex items-center gap-2">
              <h3 class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Genres</h3>
              <span class="text-[11px]" style="color: var(--ink-muted);">Shared household catalog</span>
            </div>
            <p class="text-sm" style="color: var(--ink-body);">{detail.genres.join(' · ')}</p>
          </section>
        {/if}

        <!-- Personal reading state: one hairline strip, inline Up Next, immediate rating, collapsed notes -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <h3 id="reading-state-label" class="mb-2 text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Your reading state</h3>
          <div class="flex flex-wrap items-center justify-between gap-x-4">
            <div role="group" aria-labelledby="reading-state-label" class="flex flex-wrap border-b" style="border-color: var(--border);">
              {#each (['tbr', 'reading', 'read', 'dnf', 'none'] as const) as st}
                {@const selected = s.status === st}
                <button
                  type="button"
                  aria-pressed={selected}
                  onclick={() => session.setStatus(st)}
                  class="-mb-px min-h-11 border-b-2 px-3 text-sm transition-colors duration-150 {selected ? 'font-semibold' : 'font-medium hover:underline'}"
                  style={selected ? 'border-color: var(--pine); color: var(--pine-ink);' : 'border-color: transparent; color: var(--ink-muted);'}
                >
                  {statusLabel(st)}
                </button>
              {/each}
            </div>
            <button
              type="button"
              onclick={toggleUpNext}
              disabled={upNextBusy}
              aria-pressed={Boolean(detail.up_next_position)}
              class="min-h-11 text-sm font-medium hover:underline disabled:opacity-60"
              style="color: {detail.up_next_position ? 'var(--brass-ink)' : 'var(--pine-ink)'};"
            >
              {detail.up_next_position ? `${formatUpNextBadge(detail.up_next_position)} · Remove` : '+ Up Next'}
            </button>
          </div>

          <div class="mt-3">
            <span id="rating-label" class="sr-only">Your rating</span>
            <QuarterStarPicker value={s.rating} labelledby="rating-label" onchange={(v) => session.setRating(v)} />
          </div>

          {#if !showDetails && hasDetails}
            <dl class="mt-3 space-y-2 text-sm">
              {#if detail.user_book.tags?.length}
                <div class="flex flex-wrap items-baseline gap-x-1"><dt class="mr-1 text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Tags</dt>
                  <dd class="contents">{#each detail.user_book.tags as tag}<button type="button" class="touch-target min-h-11 px-1 hover:underline" style="color: var(--pine-ink);" onclick={() => onFilterTag?.(tag)} aria-label="Filter shelf by tag {tag}">{tag}</button>{/each}</dd>
                </div>
              {/if}
              {#if detail.user_book.moods?.length}
                <div class="flex gap-2"><dt class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Moods</dt><dd style="color: var(--ink-body);">{detail.user_book.moods.join(' · ')}</dd></div>
              {/if}
              {#if detail.user_book.pace}
                <div class="flex gap-2"><dt class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Pace</dt><dd class="capitalize" style="color: var(--ink-body);">{detail.user_book.pace}</dd></div>
              {/if}
              {#if detail.user_book.review}
                <div><dt class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Review</dt><dd class="font-serif-editorial mt-1 whitespace-pre-line leading-relaxed" style="color: var(--ink-body);">{detail.user_book.review}</dd></div>
              {/if}
              {#if detail.user_book.private_notes}
                <div><dt class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Private notes</dt><dd class="font-serif-editorial mt-1 whitespace-pre-line leading-relaxed" style="color: var(--ink-body);">{detail.user_book.private_notes}</dd></div>
              {/if}
            </dl>
          {/if}

          <div class="mt-2 flex flex-wrap items-center gap-3">
            <button
              type="button"
              aria-expanded={showDetails}
              aria-controls="personal-details-form"
              onclick={() => { showDetails = !showDetails; }}
              class="min-h-11 text-sm font-medium hover:underline"
              style="color: var(--pine-ink);"
            >
              {showDetails ? 'Hide notes & details' : hasDetails ? 'Edit notes' : 'Add notes & details'}
            </button>
            {#if draftDirty && !showDetails}
              <span class="text-xs" style="color: var(--brass-ink);">Unsaved changes</span>
            {/if}
          </div>

          {#if showDetails}
            <form id="personal-details-form" onsubmit={saveNotes} class="mt-2 space-y-3">
              <div><label for="tags-in" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Tags (comma-separated)</label><input id="tags-in" value={s.draft.tags} oninput={setDraft('tags')} class="input-field w-full px-3 py-2 text-sm" /></div>
              <div><label for="moods-in" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Moods (comma-separated)</label><input id="moods-in" value={s.draft.moods} oninput={setDraft('moods')} class="input-field w-full px-3 py-2 text-sm" /></div>
              <div><label for="pace-in" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Pace</label><select id="pace-in" value={s.draft.pace} onchange={setDraft('pace')} class="input-field w-full px-3 py-2 text-sm"><option value="">Unset</option><option value="slow">Slow</option><option value="medium">Medium</option><option value="fast">Fast</option>{#if s.draft.pace && !['slow','medium','fast'].includes(s.draft.pace)}<option value={s.draft.pace}>{s.draft.pace}</option>{/if}</select></div>
              <div><label for="review-in" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Review</label><textarea id="review-in" rows="3" value={s.draft.review} oninput={setDraft('review')} class="input-field font-serif-editorial w-full px-3 py-2 text-sm"></textarea></div>
              <div><label for="notes-in" class="mb-1 block text-xs font-medium" style="color: var(--ink-muted);">Private notes</label><textarea id="notes-in" rows="3" value={s.draft.notes} oninput={setDraft('notes')} class="input-field font-serif-editorial w-full px-3 py-2 text-sm"></textarea></div>
              {#if draftDirty}
                <div class="flex items-center gap-3">
                  <button type="submit" disabled={s.savingNotes} class="btn-primary touch-target rounded-lg px-4 py-2 text-sm font-semibold">{s.savingNotes ? 'Saving…' : 'Save notes & details'}</button>
                  <span class="text-xs" style="color: var(--ink-muted);" role="status">Unsaved changes</span>
                </div>
              {/if}
            </form>
          {/if}
        </section>

        <!-- Household copies -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between">
            <h3 class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Household copies</h3>
            <button type="button" aria-expanded={showAddCopy} onclick={() => { if (showAddCopy) showAddCopy = false; else editCopy(null); }} class="touch-target px-2 text-xs font-semibold" style="color: var(--pine-ink);">
              {showAddCopy ? 'Cancel' : '+ Add copy'}
            </button>
          </div>

          {#if showAddCopy}
            <form onsubmit={addCopy} class="mb-3 space-y-2 rounded-lg border p-3" style="background: var(--panel); border-color: var(--border)">
              <label for="copy-format" class="block">Format</label><select id="copy-format" bind:value={copyFormat} class="input-field w-full p-2"><option value="hardcover">Hardcover</option><option value="paperback">Paperback</option><option value="ebook">Ebook</option><option value="audiobook">Audiobook</option>{#if copyFormat && !['hardcover', 'paperback', 'ebook', 'audiobook'].includes(copyFormat)}<option value={copyFormat}>{copyFormat}</option>{/if}</select>
              <label for="copy-quantity" class="block">Quantity</label><input id="copy-quantity" type="number" min="1" bind:value={copyQuantity} class="input-field w-full p-2" />
              <label for="copy-lent" class="block">Lent to</label><input id="copy-lent" bind:value={copyLentTo} class="input-field w-full p-2" />
              <label for="copy-notes" class="block">Notes</label><textarea id="copy-notes" bind:value={copyNotes} class="input-field font-serif-editorial w-full p-2"></textarea>
              <button type="submit" class="btn-primary touch-target px-3">{editingCopy ? 'Save copy' : 'Add copy'}</button>
            </form>
          {/if}

          {#if detail.copies.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No copies recorded in the household library yet.</p>
          {:else}
            <ul class="space-y-2">
              {#each detail.copies as copy}
                {@const copyAbsUrl = safeExternalUrl(copy.audiobookshelf_url)}
                <li class="flex items-center justify-between gap-2 border-b py-2 text-xs" style="border-color: var(--border);">
                  <div>
                    <span class="font-semibold capitalize" style="color: var(--ink);">{copy.format}</span>
                    {#if copy.quantity > 1}<span class="font-mono-meta ml-1">×{copy.quantity}</span>{/if}
                    {#if copy.lent_to}<span class="ml-1 rounded px-1.5 py-0.5" style="background-color: var(--brass-soft); color: var(--brass-ink);">Lent to {copy.lent_to}</span>{/if}
                    {#if copy.notes}<p class="font-serif-editorial">{copy.notes}</p>{/if}
                    {#if copy.acquired_at}<p class="font-mono-meta tabular-nums">Acquired {copy.acquired_at}</p>{/if}
                    {#if copyAbsUrl}<p class="text-xs" style="color: var(--ink-faint);">Managed by Audiobookshelf</p>{/if}
                  </div>
                  {#if copyAbsUrl}
                    <a href={copyAbsUrl} target="_blank" rel="noopener noreferrer" class="touch-target px-2 text-xs font-semibold hover:underline" style="color: var(--pine-ink);">Open in Audiobookshelf</a>
                  {:else}
                    <button type="button" class="touch-target px-2" onclick={() => editCopy(copy)}>Edit</button>
                    <button type="button" onclick={() => deleteCopy(copy)} class="touch-target px-2 text-xs hover:underline" style="color: var(--danger);" aria-label="Remove {copy.format} copy">Remove</button>
                  {/if}
                </li>
              {/each}
            </ul>
          {/if}
        </section>

        <!-- Read runs -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between">
            <h3 class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Read history</h3>
            <button type="button" aria-expanded={showAddRun} onclick={() => { if (showAddRun) showAddRun = false; else editRun(null); }} class="touch-target px-2 text-xs font-semibold" style="color: var(--pine-ink);">
              {showAddRun ? 'Cancel' : detail.read_runs.length ? '+ Log another read' : '+ Log a dated read'}
            </button>
          </div>
          {#if showAddRun}
            <form onsubmit={addRun} class="mb-3 space-y-2 rounded-lg border p-3" style="background: var(--panel); border-color: var(--border)">
              <label for="run-status" class="block">Status</label><select id="run-status" bind:value={runStatus} class="input-field w-full p-2"><option value="finished">Finished</option><option value="reading">Reading</option><option value="dnf">DNF</option></select>
              <label for="run-start" class="block">Started</label><input id="run-start" type="date" bind:value={runStart} class="input-field font-mono-meta w-full p-2" />
              <label for="run-finish" class="block">Finished</label><input id="run-finish" type="date" bind:value={runFinish} class="input-field font-mono-meta w-full p-2" />
              <label for="run-format" class="block">Format</label><select id="run-format" bind:value={runFormat} class="input-field w-full p-2"><option value="">Unspecified</option><option value="hardcover">Hardcover</option><option value="paperback">Paperback</option><option value="ebook">Ebook</option><option value="audiobook">Audiobook</option>{#if runFormat && !['hardcover', 'paperback', 'ebook', 'audiobook'].includes(runFormat)}<option value={runFormat}>{runFormat}</option>{/if}</select>
              <label for="run-pages" class="block">Pages read</label><input id="run-pages" type="number" min="1" bind:value={runPages} class="input-field font-mono-meta w-full p-2" />
              <label for="run-hours" class="block">Listening hours</label><input id="run-hours" type="number" min="0" bind:value={runHours} class="input-field font-mono-meta w-full p-2" />
              <label for="run-minutes" class="block">Listening minutes</label><input id="run-minutes" type="number" min="0" bind:value={runMinutes} class="input-field font-mono-meta w-full p-2" />
              <button type="submit" class="btn-primary touch-target px-3">Save read run</button>
            </form>
          {/if}
          {#if detail.read_runs.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No reading sessions logged yet.</p>
          {:else}
            <ul class="space-y-1.5">
              {#each detail.read_runs as run}
                <li class="flex items-center justify-between gap-2 border-b py-2 text-xs" style="border-color: var(--border);">
                  <div class="font-mono-meta">
                    <span class="capitalize font-sans font-medium" style="color: var(--ink);">{run.status}</span>
                    {#if run.started_at || run.finished_at}
                      <span style="color: var(--ink-muted);"> · {run.started_at || '…'} → {run.finished_at || 'present'}</span>
                    {/if}
                    {#if run.format}<span style="color: var(--ink-faint);"> ({run.format})</span>{/if}
                    {#if run.pages_read} · {run.pages_read} pages{/if}{#if run.duration_seconds} · {formatDuration(run.duration_seconds)}{/if}
                  </div>
                  <button type="button" class="touch-target px-2" onclick={() => editRun(run)}>Edit</button>
                  <button type="button" onclick={() => deleteRun(run)} style="color: var(--ink-muted);" class="touch-target px-2 hover:underline" aria-label="Delete {run.status} read">Delete</button>
                </li>
              {/each}
            </ul>
          {/if}
        </section>

        <!-- Editions / ISBNs -->
        {#if detail.editions.length > 0}
          <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
            <h3 class="mb-2 text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Editions</h3>
            <ul class="divide-y text-xs font-mono-meta" style="border-color: var(--border); color: var(--ink-muted);">
              {#each detail.editions as ed}
                {@const edIsbn = pickEditionISBN(ed)}
                <li class="flex flex-wrap items-start justify-between gap-2 py-2" style="border-color: var(--border);">
                  <div class="min-w-0 pt-2">
                    <span class="select-all tabular-nums" style={edIsbn ? 'color: var(--ink-body);' : ''}>
                      {ed.isbn13 ? formatISBN(ed.isbn13) : ed.isbn10 ? formatISBN(ed.isbn10) : ed.asin || 'No ISBN'}
                    </span>
                    {#if ed.format && ed.format !== 'unknown'} · {ed.format}{/if}
                    {#if ed.publisher} · {ed.publisher}{/if}
                  </div>
                  {#if edIsbn}
                    <BuyBackAction isbn={edIsbn} compact />
                  {/if}
                </li>
              {/each}
            </ul>
          </section>
        {/if}

        <div class="mt-8 border-t pt-4" style="border-color: var(--border);">
          <button type="button" onclick={deleteWork} class="touch-target text-xs font-medium hover:underline" style="color: var(--danger);">
            Delete book from library
          </button>
        </div>
      {/if}
    </aside>
  </div>
{/if}
