<script lang="ts">
  import ExternalSearchLinks from './ExternalSearchLinks.svelte';
  import BookCover from './BookCover.svelte';
  import BuyBackAction from './BuyBackAction.svelte';
  import Skeleton from './Skeleton.svelte';
  import QuarterStarPicker from './QuarterStarPicker.svelte';
  import { pickEditionISBN, pickPreferredISBN } from '../lib/buyback.mjs';
  import { trapTabKey, restoreFocus } from '../lib/dialog.mjs';
  import { buildCopyPayload, buildReadRunPayload, buildUpdateWorkPayload, formatDuration, secondsToDurationParts } from '../lib/book_workflows.mjs';
  import { tick, untrack } from 'svelte';
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import { audiobookLinkUrl, formatISBN, formatRating, ownedFormatsLabel, parseCommaList, safeExternalUrl, statusLabel } from '../lib/format.mjs';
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

  let detail = $state<WorkDetail | null>(null);
  let loading = $state(false);
  let error = $state('');

  // Editable personal state
  let notesDraft = $state('');
  let tagsDraft = $state('');
  let ratingInput = $state<number | null>(null);
  let reviewDraft = $state('');
  let moodsDraft = $state('');
  let paceDraft = $state('');
  let drawer: HTMLElement;
  let trigger: Element | null = null;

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
  let runFinish = $state(new Date().toISOString().slice(0, 10));
  let runFormat = $state('hardcover');
  let runPages = $state('');
  let runStatus = $state('finished');
  let runHours = $state('');
  let runMinutes = $state('');
  let editingRun = $state<WorkDetail['read_runs'][number] | null>(null);

  // Edit metadata form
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

  async function load(id: string) {
    loading = true;
    error = '';
    if (detail?.id !== id) detail = null;
    try {
      const d = await api<WorkDetail>(`/api/v1/works/${id}`);
      detail = d;
      notesDraft = d.user_book.private_notes ?? '';
      tagsDraft = (d.user_book.tags ?? []).join(', ');
      ratingInput = d.user_book.rating ?? null;
      reviewDraft = d.user_book.review ?? '';
      moodsDraft = (d.user_book.moods ?? []).join(', ');
      paceDraft = d.user_book.pace ?? '';
      const authorsDraft = d.authors.map((a) => a.name).join(', ');
      const isbnDraft = d.editions[0]?.isbn13 || d.editions[0]?.isbn10 || '';
      const yearDraft = d.first_published_year ? String(d.first_published_year) : '';
      const seriesNameDraft = d.series[0]?.name ?? '';
      const seriesPosDraft = d.series[0]?.position !== undefined ? String(d.series[0].position) : '';
      const pagesDraft = d.page_count ? String(d.page_count) : '';
      const genresDraft = d.genres.join(', ');
      editTitle = d.title;
      editAuthors = authorsDraft;
      editIsbn = isbnDraft;
      editYear = yearDraft;
      editDesc = d.description;
      editSeriesName = seriesNameDraft;
      editSeriesPos = seriesPosDraft;
      editPages = pagesDraft;
      editGenres = genresDraft;
      initialMeta = {
        title: d.title,
        authors: authorsDraft,
        isbn: isbnDraft,
        first_published_year: yearDraft,
        series_name: seriesNameDraft,
        series_position: seriesPosDraft,
        page_count: pagesDraft,
        genres: genresDraft,
        description: d.description,
        genresList: d.genres
      };
      metaError = '';
      runPages = pagesDraft;
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not load book';
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    if (workId) {
      trigger = document.activeElement;
      void tick().then(() => drawer?.focus());
      editingMeta = false;
      showAddCopy = false;
      showAddRun = false;
      untrack(() => void load(workId));
    } else {
      detail = null;
      if (trigger) { restoreFocus(trigger); trigger = null; }
    }
  });

  // Run a mutation: success toast, reload the record, notify parents; failures stay inline.
  async function mutate(action: () => Promise<void>, success: string) {
    if (!detail) return;
    const id = detail.id;
    error = '';
    try {
      await action();
      feedback.success(success);
      await load(id);
      onChanged();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Request failed';
    }
  }

  let upNextBusy = $state(false);

  async function toggleUpNext() {
    if (!detail || upNextBusy) return;
    const id = detail.id;
    const queued = Boolean(detail.up_next_position);
    upNextBusy = true;
    try {
      await mutate(
        () => queued
          ? api(`/api/v1/up-next/${id}`, { method: 'DELETE' })
          : api('/api/v1/up-next', { method: 'POST', body: JSON.stringify({ work_id: id }) }),
        queued ? 'Removed from Up Next' : 'Added to Up Next'
      );
    } finally {
      upNextBusy = false;
    }
  }

  const setStatus = (status: 'none' | 'tbr' | 'reading' | 'read' | 'dnf') =>
    mutate(
      () => api(`/api/v1/works/${detail!.id}/user-state`, { method: 'PUT', body: JSON.stringify({ status }) }),
      `Marked ${statusLabel(status)}`
    );

  function savePersonalState() {
    const clearRating = ratingInput === null;
    return mutate(
      () =>
        api(`/api/v1/works/${detail!.id}/user-state`, {
          method: 'PUT',
          body: JSON.stringify({
            rating: clearRating ? undefined : ratingInput,
            review: reviewDraft,
            moods: parseCommaList(moodsDraft),
            pace: paceDraft,
            clear_rating: clearRating,
            private_notes: notesDraft,
            tags: parseCommaList(tagsDraft)
          })
        }),
      'Saved notes & rating'
    );
  }

  function editCopy(copy: WorkDetail['copies'][number] | null) {
    editingCopy = copy;
    copyFormat = copy?.format ?? 'hardcover'; copyQuantity = String(copy?.quantity ?? 1);
    copyLentTo = copy?.lent_to ?? ''; copyNotes = copy?.notes ?? ''; showAddCopy = true;
  }
  async function addCopy(e: SubmitEvent) {
    e.preventDefault();
    const result = buildCopyPayload({ format: copyFormat, quantity: copyQuantity, lent_to: copyLentTo, notes: copyNotes }, editingCopy);
    if (result.error) { error = result.error; return; }
    await mutate(async () => {
      await api(editingCopy ? `/api/v1/copies/${editingCopy.id}` : `/api/v1/works/${detail!.id}/copies`, { method: editingCopy ? 'PATCH' : 'POST', body: JSON.stringify(result.payload) });
      showAddCopy = false;
    }, editingCopy ? 'Copy updated' : 'Added copy');
  }
  function editRun(run: WorkDetail['read_runs'][number] | null) {
    editingRun = run; runStatus = run?.status ?? 'finished'; runFormat = run?.format ?? 'hardcover';
    runStart = run?.started_at ?? ''; runFinish = run?.finished_at ?? '';
    runPages = run?.pages_read ? String(run.pages_read) : '';
    const duration = secondsToDurationParts(run?.duration_seconds); runHours = duration.hours; runMinutes = duration.minutes;
    showAddRun = true;
  }
  async function addRun(e: SubmitEvent) {
    e.preventDefault();
    const result = buildReadRunPayload({ status: runStatus, format: runFormat, started_at: runStart, finished_at: runFinish, pages_read: runPages, duration_hours: runHours, duration_minutes: runMinutes }, editingRun);
    if (result.error) { error = result.error; return; }
    await mutate(async () => {
      await api(editingRun ? `/api/v1/read-runs/${editingRun.id}` : `/api/v1/works/${detail!.id}/read-runs`, { method: editingRun ? 'PATCH' : 'POST', body: JSON.stringify(result.payload) });
      showAddRun = false;
    }, editingRun ? 'Read updated' : 'Logged read');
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
    try {
      await api(`/api/v1/works/${id}`, {
        method: 'PATCH',
        body: JSON.stringify(result.payload)
      });
      editingMeta = false;
      feedback.success('Metadata updated');
      await load(id);
      onChanged();
    } catch (err) {
      // Keep the edit form open and preserve all typed edits on error (e.g. 400 invalid ISBN).
      metaError = err instanceof Error ? err.message : 'Could not update metadata';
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
        await api(`/api/v1/copies/${copy.id}`, { method: 'DELETE' });
        feedback.success('Copy removed');
        await load(workId);
        onChanged();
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
        await api(`/api/v1/read-runs/${run.id}`, { method: 'DELETE' });
        feedback.success('Read deleted');
        await load(workId);
        onChanged();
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
            <button type="button" onclick={() => { editingMeta = !editingMeta; metaError = ''; }} class="btn-secondary touch-target rounded-lg px-3 py-1 text-xs">
              {editingMeta ? 'Cancel edit' : 'Edit'}
            </button>
          {/if}
          <button type="button" onclick={onClose} class="touch-target rounded-lg p-1.5" style="color: var(--ink-muted);" aria-label="Close">
            <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M6 18L18 6M6 6l12 12" /></svg>
          </button>
        </div>
      </div>

      {#if error}
        <div role="alert" class="mb-3 rounded-lg px-3 py-2 text-xs" style="background-color: var(--danger-soft); color: var(--danger);">{error}</div>
      {/if}
      {#if loading && !detail}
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
              {#if detail.user_rating}
                <span class="font-mono-meta rounded-full px-2.5 py-0.5 text-xs font-semibold" style="background-color: var(--brass-soft); color: var(--brass-ink);">
                  ★ {formatRating(detail.user_rating)}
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
            <ExternalSearchLinks title={detail.title} author={detail.authors?.[0]?.name ?? ''} isbn={detail.primary_isbn || preferredBuyBackIsbn} />
            {#if topAbsUrl || preferredBuyBackIsbn}
              <div class="mt-3 flex flex-wrap items-start gap-2">
                {#if topAbsUrl}
                  <a
                    href={topAbsUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                    class="btn-secondary inline-flex min-h-11 items-center gap-2 rounded-lg px-3.5 py-2 text-xs font-semibold"
                    style="color: var(--pine-ink);"
                  >
                    <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                      <path d="M4 13.5V12a8 8 0 0 1 16 0v1.5" />
                      <path d="M4 13.5a2 2 0 0 1 2-2h1a1 1 0 0 1 1 1v5a1 1 0 0 1-1 1H6a2 2 0 0 1-2-2v-3Zm16 0a2 2 0 0 0-2-2h-1a1 1 0 0 0-1 1v5a1 1 0 0 0 1 1h1a2 2 0 0 0 2-2v-3Z" />
                    </svg>
                    <span>Open in Audiobookshelf</span>
                    <svg class="h-3.5 w-3.5 shrink-0 opacity-75" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                      <path d="M13.5 6H5.25A2.25 2.25 0 0 0 3 8.25v10.5A2.25 2.25 0 0 0 5.25 21h10.5A2.25 2.25 0 0 0 18 18.75V10.5m-10.5 6L21 3m0 0h-5.25M21 3v5.25" />
                    </svg>
                  </a>
                {/if}
                <BuyBackAction isbn={preferredBuyBackIsbn} label="Check BuyBack" />
              </div>
            {/if}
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

        <!-- Shared catalog genres (household-wide, not personal tags) -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center gap-2">
            <h3 class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Genres</h3>
            <span class="text-[11px]" style="color: var(--ink-faint);">Shared household catalog</span>
          </div>
          {#if detail.genres.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No genres yet. Add them with Edit.</p>
          {:else}
            <div class="flex flex-wrap gap-1.5">
              {#each detail.genres as g}
                <span class="rounded-full px-2.5 py-0.5 text-xs" style="background-color: var(--panel); color: var(--ink-body);">{g}</span>
              {/each}
            </div>
          {/if}
        </section>

        <!-- Personal reading status -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <h3 class="mb-2.5 text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Your reading state</h3>
          <div class="flex flex-wrap gap-1.5">
            {#each (['tbr', 'reading', 'read', 'dnf', 'none'] as const) as st}
              <button
                type="button"
                onclick={() => setStatus(st)}
                class="touch-target rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors duration-150"
                style={detail.user_book.status === st
                  ? 'background-color: var(--pine); color: var(--pine-on); border-color: var(--pine);'
                  : 'background-color: var(--surface); color: var(--ink-body); border-color: var(--border-strong);'}
              >
                {statusLabel(st)}
              </button>
            {/each}
          </div>

          <div class="mt-3 flex flex-wrap items-center gap-3">
            <button
              type="button"
              onclick={toggleUpNext}
              disabled={upNextBusy}
              class="btn-secondary min-h-[44px] rounded-lg px-4 text-sm font-medium disabled:opacity-60"
            >
              {detail.up_next_position ? 'Remove from Up Next' : 'Add to Up Next'}
            </button>
            {#if detail.up_next_position}
              <span class="font-mono-meta text-xs font-semibold" style="color: var(--brass-ink);">{formatUpNextBadge(detail.up_next_position)}</span>
            {/if}
          </div>

          <div class="mt-3 space-y-2">
            <span id="rating-label">Rating</span><QuarterStarPicker bind:value={ratingInput} />
            <label for="tags-in" class="block">Tags</label><input id="tags-in" bind:value={tagsDraft} class="input-field w-full p-2" />
            <div>{#each detail.user_book.tags ?? [] as tag}<button type="button" class="touch-target px-2 hover:underline" onclick={() => onFilterTag?.(tag)}>{tag}</button>{/each}</div>
            <label for="moods-in" class="block">Moods (comma-separated)</label><input id="moods-in" bind:value={moodsDraft} class="input-field w-full p-2" />
            <div>{#each detail.user_book.moods ?? [] as mood}<span class="rounded-full px-2 text-xs" style="background: var(--panel)">{mood}</span>{/each}</div>
            <label for="pace-in" class="block">Pace</label><select id="pace-in" bind:value={paceDraft} class="input-field w-full p-2"><option value="">Unset</option><option value="slow">Slow</option><option value="medium">Medium</option><option value="fast">Fast</option>{#if paceDraft && !['slow','medium','fast'].includes(paceDraft)}<option value={paceDraft}>{paceDraft}</option>{/if}</select>
            <label for="review-in" class="block">Review</label><textarea id="review-in" rows="3" bind:value={reviewDraft} class="input-field font-serif-editorial w-full p-2"></textarea>
            <label for="notes-in" class="block">Personal notes</label><textarea id="notes-in" rows="2" bind:value={notesDraft} class="input-field font-serif-editorial w-full p-2"></textarea>
            <button type="button" onclick={savePersonalState} class="btn-secondary touch-target rounded-lg px-3">Save reading state</button>
          </div>
        </section>

        <!-- Household copies -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between">
            <h3 class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Household copies</h3>
            <button type="button" onclick={() => { if (showAddCopy) showAddCopy = false; else editCopy(null); }} class="touch-target px-2 text-xs font-semibold" style="color: var(--pine-ink);">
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
            <button type="button" onclick={() => { if (showAddRun) showAddRun = false; else editRun(null); }} class="touch-target px-2 text-xs font-semibold" style="color: var(--pine-ink);">
              {showAddRun ? 'Cancel' : '+ Log read'}
            </button>
          </div>
          {#if showAddRun}
            <form onsubmit={addRun} class="mb-3 space-y-2 rounded-lg border p-3" style="background: var(--panel); border-color: var(--border)">
              <label for="run-status" class="block">Status</label><select id="run-status" bind:value={runStatus} class="input-field w-full p-2"><option value="finished">Finished</option><option value="reading">Reading</option><option value="dnf">DNF</option></select>
              <label for="run-start" class="block">Started</label><input id="run-start" type="date" bind:value={runStart} class="input-field font-mono-meta w-full p-2" />
              <label for="run-finish" class="block">Finished</label><input id="run-finish" type="date" bind:value={runFinish} class="input-field font-mono-meta w-full p-2" />
              <label for="run-format" class="block">Format</label><select id="run-format" bind:value={runFormat} class="input-field w-full p-2"><option value="hardcover">Hardcover</option><option value="paperback">Paperback</option><option value="ebook">Ebook</option><option value="audiobook">Audiobook</option></select>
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
