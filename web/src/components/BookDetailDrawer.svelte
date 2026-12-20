<script lang="ts">
  import BookCover from './BookCover.svelte';
  import Skeleton from './Skeleton.svelte';
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import { changedGenres, formatISBN, formatRating, parseCommaList, statusLabel } from '../lib/format.mjs';
  import { formatUpNextBadge } from '../lib/upNext.mjs';
  import type { WorkDetail } from '../lib/types';

  interface Props {
    workId: string | null;
    onClose: () => void;
    onChanged: () => void;
  }
  let { workId, onClose, onChanged }: Props = $props();

  let detail = $state<WorkDetail | null>(null);
  let loading = $state(false);
  let error = $state('');

  // Editable personal state
  let notesDraft = $state('');
  let tagsDraft = $state('');
  let ratingInput = $state('');

  // Add copy form
  let showAddCopy = $state(false);
  let copyFormat = $state('hardcover');
  let copyLentTo = $state('');

  // Add read run form
  let showAddRun = $state(false);
  let runStart = $state('');
  let runFinish = $state(new Date().toISOString().slice(0, 10));
  let runFormat = $state('hardcover');
  let runPages = $state('');

  // Edit metadata form
  let editingMeta = $state(false);
  let editTitle = $state('');
  let editDesc = $state('');
  let editSeriesName = $state('');
  let editSeriesPos = $state('');
  let editPages = $state('');
  let editGenres = $state('');
  let initialGenresDraft = '';

  async function load(id: string) {
    loading = true;
    error = '';
    if (detail?.id !== id) detail = null;
    try {
      const d = await api<WorkDetail>(`/api/v1/works/${id}`);
      detail = d;
      notesDraft = d.user_book.private_notes ?? '';
      tagsDraft = (d.user_book.tags ?? []).join(', ');
      ratingInput = d.user_book.rating ? String(d.user_book.rating) : '';
      editTitle = d.title;
      editDesc = d.description;
      editSeriesName = d.series[0]?.name ?? '';
      editSeriesPos = d.series[0]?.position !== undefined ? String(d.series[0].position) : '';
      editPages = d.page_count ? String(d.page_count) : '';
      initialGenresDraft = d.genres.join(', ');
      editGenres = initialGenresDraft;
      runPages = d.page_count ? String(d.page_count) : '';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not load book';
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    if (workId) {
      editingMeta = false;
      showAddCopy = false;
      showAddRun = false;
      void load(workId);
    } else {
      detail = null;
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
    const trimmed = ratingInput.trim();
    const clearRating = trimmed === '';
    return mutate(
      () =>
        api(`/api/v1/works/${detail!.id}/user-state`, {
          method: 'PUT',
          body: JSON.stringify({
            rating: clearRating ? undefined : Number(trimmed),
            clear_rating: clearRating,
            private_notes: notesDraft,
            tags: parseCommaList(tagsDraft)
          })
        }),
      'Saved notes & rating'
    );
  }

  async function addCopy(e: SubmitEvent) {
    e.preventDefault();
    await mutate(async () => {
      await api(`/api/v1/works/${detail!.id}/copies`, {
        method: 'POST',
        body: JSON.stringify({ format: copyFormat, quantity: 1, lent_to: copyLentTo })
      });
      copyLentTo = '';
      showAddCopy = false;
    }, 'Added copy');
  }

  async function addRun(e: SubmitEvent) {
    e.preventDefault();
    await mutate(async () => {
      await api(`/api/v1/works/${detail!.id}/read-runs`, {
        method: 'POST',
        body: JSON.stringify({
          status: runFinish ? 'finished' : 'reading',
          format: runFormat,
          started_at: runStart,
          finished_at: runFinish,
          pages_read: runPages ? Number(runPages) : null
        })
      });
      runStart = '';
      showAddRun = false;
    }, 'Logged read');
  }

  async function saveMeta(e: SubmitEvent) {
    e.preventDefault();
    await mutate(async () => {
      const genres = changedGenres(editGenres, initialGenresDraft, detail!.genres);
      await api(`/api/v1/works/${detail!.id}`, {
        method: 'PATCH',
        body: JSON.stringify({
          title: editTitle,
          description: editDesc,
          series_name: editSeriesName,
          series_position: editSeriesPos.trim() ? Number(editSeriesPos.trim()) : null,
          clear_series: !editSeriesName.trim(),
          page_count: editPages.trim() ? Number(editPages.trim()) : null,
          // Sending genres locks them against enrichment, so only send when the user changed them.
          ...(genres ? { genres } : {})
        })
      });
      editingMeta = false;
    }, 'Metadata updated (locked against overwrite)');
  }

  const triggerEnrich = () =>
    mutate(() => api(`/api/v1/works/${detail!.id}/enrich`, { method: 'POST' }), 'Queued for metadata enrichment');

  // Destructive actions confirm first. Record identity is captured before the dialog opens.
  function deleteCopy(copy: WorkDetail['copies'][number]) {
    const workId = detail!.id;
    const label = `${copy.format}${copy.quantity > 1 ? ` ×${copy.quantity}` : ''}`;
    confirmer.ask({
      title: 'Remove this copy?',
      message: `The ${label} copy of “${detail!.title}” will be removed from the household shelf.`,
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
      data-focus-fallback
    >
      <div class="mb-4 flex items-center justify-between">
        <span class="font-mono-meta text-[11px] uppercase tracking-wider" style="color: var(--ink-muted);">Book record</span>
        <div class="flex items-center gap-2">
          {#if detail}
            <button type="button" onclick={() => { editingMeta = !editingMeta; }} class="btn-secondary touch-target rounded-lg px-3 py-1 text-xs">
              {editingMeta ? 'Cancel edit' : 'Edit'}
            </button>
            <button type="button" onclick={triggerEnrich} class="btn-secondary touch-target rounded-lg px-3 py-1 text-xs">Enrich</button>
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
                {detail.series[0].name}{#if detail.series[0].position_label} · #{detail.series[0].position_label}{/if}
              </div>
            {/if}
            <h2 class="font-serif-editorial text-2xl font-semibold leading-tight" style="color: var(--ink);">
              {detail.title}
            </h2>
            <p class="mt-1 text-sm" style="color: var(--ink-muted);">
              {detail.authors.map((a) => a.name).join(', ') || 'Unknown author'}
            </p>
            <div class="mt-3 flex flex-wrap gap-1.5">
              {#if detail.owned}
                <span class="rounded-full px-2.5 py-0.5 text-xs font-semibold" style="background-color: var(--pine-soft); color: var(--pine-ink);">
                  Owned · {detail.owned_copies} {detail.owned_copies === 1 ? 'copy' : 'copies'}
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
          </div>
        </div>

        {#if editingMeta}
          <form onsubmit={saveMeta} class="mt-5 space-y-2.5 border-t pt-4" style="border-color: var(--border);">
            <input type="text" bind:value={editTitle} placeholder="Title" class="input-field w-full px-3 py-1.5 text-sm" />
            <div class="grid grid-cols-3 gap-2">
              <input type="text" bind:value={editSeriesName} placeholder="Series" class="input-field col-span-2 px-3 py-1.5 text-sm" />
              <input type="number" step="0.1" bind:value={editSeriesPos} placeholder="#" class="input-field font-mono-meta px-3 py-1.5 text-sm" />
            </div>
            <input type="number" bind:value={editPages} placeholder="Pages" class="input-field font-mono-meta w-32 px-3 py-1.5 text-sm" />
            <input type="text" bind:value={editGenres} aria-label="Genres" placeholder="Genres: fantasy, cozy mystery" class="input-field w-full px-3 py-1.5 text-sm" />
            <textarea rows="3" bind:value={editDesc} placeholder="Synopsis" class="input-field w-full px-3 py-1.5 text-sm"></textarea>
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
            {#if detail.metadata_overrides.includes('genres')}
              <span
                class="rounded-full px-2 py-0.5 text-[10px] font-semibold"
                style="background-color: var(--brass-soft); color: var(--brass-ink);"
                title="Set by hand. Enrichment will not overwrite genres."
              >
                Locked
              </span>
            {/if}
          </div>
          {#if detail.genres.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No genres yet. Add them with Edit, or refresh metadata.</p>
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

          <div class="mt-3 grid grid-cols-3 gap-2">
            <div>
              <label for="rating-in" class="mb-1 block text-[11px]" style="color: var(--ink-muted);">Rating (0.25–5.0)</label>
              <input id="rating-in" type="number" min="0.25" max="5" step="0.25" bind:value={ratingInput} placeholder="4.75" class="input-field font-mono-meta w-full px-2.5 py-1.5 text-sm" />
            </div>
            <div class="col-span-2">
              <label for="tags-in" class="mb-1 block text-[11px]" style="color: var(--ink-muted);">Tags</label>
              <input id="tags-in" type="text" bind:value={tagsDraft} placeholder="sci-fi, favorites" class="input-field w-full px-2.5 py-1.5 text-sm" />
            </div>
          </div>
          <textarea rows="2" bind:value={notesDraft} placeholder="Personal notes…" class="input-field mt-2 w-full px-2.5 py-1.5 text-sm"></textarea>
          <button type="button" onclick={savePersonalState} class="btn-secondary touch-target mt-2 rounded-lg px-3 py-1.5 text-xs font-medium">
            Save rating & notes
          </button>
        </section>

        <!-- Household physical copies -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between">
            <h3 class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Household physical copies</h3>
            <button type="button" onclick={() => { showAddCopy = !showAddCopy; }} class="touch-target px-2 text-xs font-semibold" style="color: var(--pine-ink);">
              {showAddCopy ? 'Cancel' : '+ Add copy'}
            </button>
          </div>

          {#if showAddCopy}
            <form onsubmit={addCopy} class="mb-3 space-y-2 border-t pt-3" style="border-color: var(--border);">
              <select bind:value={copyFormat} class="input-field w-full px-2.5 py-1.5 text-xs">
                <option value="hardcover">Hardcover</option>
                <option value="paperback">Paperback</option>
              </select>
              <div class="flex gap-2">
                <input type="text" bind:value={copyLentTo} placeholder="Lent to (optional)" class="input-field flex-1 px-2.5 py-1.5 text-xs" />
                <button type="submit" class="btn-primary touch-target rounded-lg px-3 py-1.5 text-xs font-semibold">Add</button>
              </div>
            </form>
          {/if}

          {#if detail.copies.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No physical copies on the household shelf yet.</p>
          {:else}
            <ul class="space-y-2">
              {#each detail.copies as copy}
                <li class="flex items-center justify-between gap-2 border-b py-2 text-xs" style="border-color: var(--border);">
                  <div>
                    <span class="font-semibold capitalize" style="color: var(--ink);">{copy.format}</span>
                    {#if copy.quantity > 1}<span class="font-mono-meta ml-1">×{copy.quantity}</span>{/if}
                    {#if copy.lent_to}<span class="ml-1 rounded px-1.5 py-0.5" style="background-color: var(--brass-soft); color: var(--brass-ink);">Lent to {copy.lent_to}</span>{/if}
                  </div>
                  <button type="button" onclick={() => deleteCopy(copy)} class="touch-target px-2 text-xs hover:underline" style="color: var(--danger);" aria-label="Remove {copy.format} copy">Remove</button>
                </li>
              {/each}
            </ul>
          {/if}
        </section>

        <!-- Read runs -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between">
            <h3 class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Read history</h3>
            <button type="button" onclick={() => { showAddRun = !showAddRun; }} class="touch-target px-2 text-xs font-semibold" style="color: var(--pine-ink);">
              {showAddRun ? 'Cancel' : '+ Log read'}
            </button>
          </div>
          {#if showAddRun}
            <form onsubmit={addRun} class="mb-3 grid grid-cols-2 gap-2 border-t pt-3" style="border-color: var(--border);">
              <input type="date" bind:value={runStart} class="input-field font-mono-meta px-2.5 py-1.5 text-xs" />
              <input type="date" bind:value={runFinish} class="input-field font-mono-meta px-2.5 py-1.5 text-xs" />
              <select bind:value={runFormat} class="input-field px-2.5 py-1.5 text-xs">
                <option value="hardcover">Hardcover</option>
                <option value="paperback">Paperback</option>
                <option value="ebook">Ebook</option>
                <option value="audiobook">Audiobook</option>
              </select>
              <input type="number" bind:value={runPages} placeholder="Pages read" class="input-field font-mono-meta px-2.5 py-1.5 text-xs" />
              <button type="submit" class="btn-primary touch-target col-span-2 rounded-lg px-3 py-1.5 text-xs font-semibold">Save read run</button>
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
                  </div>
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
            <ul class="space-y-1 text-xs font-mono-meta" style="color: var(--ink-muted);">
              {#each detail.editions as ed}
                <li>
                  {ed.isbn13 ? formatISBN(ed.isbn13) : ed.isbn10 ? formatISBN(ed.isbn10) : ed.asin || 'No ISBN'}
                  {#if ed.format && ed.format !== 'unknown'} · {ed.format}{/if}
                  {#if ed.publisher} · {ed.publisher}{/if}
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
