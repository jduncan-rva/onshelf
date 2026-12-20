<script lang="ts">
  import BookCover from './BookCover.svelte';
  import { api } from '../lib/api';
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
  let msg = $state('');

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
    msg = '';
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

  async function setStatus(status: 'none' | 'tbr' | 'reading' | 'read' | 'dnf') {
    if (!detail) return;
    await api(`/api/v1/works/${detail.id}/user-state`, {
      method: 'PUT',
      body: JSON.stringify({ status })
    });
    await load(detail.id);
    onChanged();
  }

  let upNextBusy = $state(false);

  async function toggleUpNext() {
    if (!detail || upNextBusy) return;
    upNextBusy = true;
    error = '';
    try {
      if (detail.up_next_position) {
        await api(`/api/v1/up-next/${detail.id}`, { method: 'DELETE' });
      } else {
        await api('/api/v1/up-next', { method: 'POST', body: JSON.stringify({ work_id: detail.id }) });
      }
      await load(detail.id);
      onChanged();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not update Up Next';
    } finally {
      upNextBusy = false;
    }
  }

  async function savePersonalState() {
    if (!detail) return;
    const trimmed = ratingInput.trim();
    const clearRating = trimmed === '';
    const ratingVal = clearRating ? undefined : Number(trimmed);
    try {
      await api(`/api/v1/works/${detail.id}/user-state`, {
        method: 'PUT',
        body: JSON.stringify({
          rating: ratingVal,
          clear_rating: clearRating,
          private_notes: notesDraft,
          tags: parseCommaList(tagsDraft)
        })
      });
      msg = 'Saved notes & rating';
      await load(detail.id);
      onChanged();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not save state';
    }
  }

  async function addCopy(e: SubmitEvent) {
    e.preventDefault();
    if (!detail) return;
    await api(`/api/v1/works/${detail.id}/copies`, {
      method: 'POST',
      body: JSON.stringify({ format: copyFormat, quantity: 1, lent_to: copyLentTo })
    });
    copyLentTo = '';
    showAddCopy = false;
    await load(detail.id);
    onChanged();
  }

  async function deleteCopy(copyId: string) {
    if (!detail) return;
    await api(`/api/v1/copies/${copyId}`, { method: 'DELETE' });
    await load(detail.id);
    onChanged();
  }

  async function addRun(e: SubmitEvent) {
    e.preventDefault();
    if (!detail) return;
    await api(`/api/v1/works/${detail.id}/read-runs`, {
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
    await load(detail.id);
    onChanged();
  }

  async function deleteRun(runId: string) {
    if (!detail) return;
    await api(`/api/v1/read-runs/${runId}`, { method: 'DELETE' });
    await load(detail.id);
    onChanged();
  }

  async function saveMeta(e: SubmitEvent) {
    e.preventDefault();
    if (!detail) return;
    const genres = changedGenres(editGenres, initialGenresDraft, detail.genres);
    await api(`/api/v1/works/${detail.id}`, {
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
    msg = 'Metadata updated (locked against overwrite)';
    await load(detail.id);
    onChanged();
  }

  async function triggerEnrich() {
    if (!detail) return;
    await api(`/api/v1/works/${detail.id}/enrich`, { method: 'POST' });
    msg = 'Queued for metadata enrichment';
    await load(detail.id);
  }

  async function deleteWork() {
    if (!detail) return;
    if (!confirm(`Remove "${detail.title}" from the library?`)) return;
    try {
      await api(`/api/v1/works/${detail.id}`, { method: 'DELETE' });
      onChanged();
      onClose();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not delete book';
    }
  }
</script>

{#if workId}
  <div class="fixed inset-0 z-40 flex justify-end bg-black/35 backdrop-blur-[1px]" role="dialog" aria-modal="true">
    <button type="button" class="flex-1 cursor-default" onclick={onClose} aria-label="Close drawer"></button>
    <aside
      class="relative flex h-full w-full max-w-xl flex-col overflow-y-auto border-l p-6"
      style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-drawer);"
    >
      <div class="mb-4 flex items-center justify-between">
        <span class="font-mono-meta text-[11px] uppercase tracking-wider" style="color: var(--ink-muted);">Book record</span>
        <div class="flex items-center gap-2">
          {#if detail}
            <button type="button" onclick={() => { editingMeta = !editingMeta; }} class="btn-secondary rounded-lg px-2.5 py-1 text-xs">
              {editingMeta ? 'Cancel edit' : 'Edit'}
            </button>
            <button type="button" onclick={triggerEnrich} class="btn-secondary rounded-lg px-2.5 py-1 text-xs">Enrich</button>
          {/if}
          <button type="button" onclick={onClose} class="rounded-lg p-1.5" style="color: var(--ink-muted);" aria-label="Close">
            <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M6 18L18 6M6 6l12 12" /></svg>
          </button>
        </div>
      </div>

      {#if loading && !detail}
        <p class="py-12 text-center text-sm" style="color: var(--ink-muted);">Loading…</p>
      {:else if detail}
        {#if error}
          <div class="mb-3 rounded-lg px-3 py-2 text-xs" style="background-color: var(--danger-soft); color: var(--danger);">{error}</div>
        {/if}
        {#if msg}
          <div class="mb-3 rounded-lg px-3 py-2 text-xs" style="background-color: var(--pine-soft); color: var(--pine-ink);">{msg}</div>
        {/if}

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
          <form onsubmit={saveMeta} class="mt-5 space-y-2.5 rounded-xl border p-4" style="background-color: var(--panel); border-color: var(--border);">
            <input type="text" bind:value={editTitle} placeholder="Title" class="input-field w-full px-3 py-1.5 text-sm" />
            <div class="grid grid-cols-3 gap-2">
              <input type="text" bind:value={editSeriesName} placeholder="Series" class="input-field col-span-2 px-3 py-1.5 text-sm" />
              <input type="number" step="0.1" bind:value={editSeriesPos} placeholder="#" class="input-field font-mono-meta px-3 py-1.5 text-sm" />
            </div>
            <input type="number" bind:value={editPages} placeholder="Pages" class="input-field font-mono-meta w-32 px-3 py-1.5 text-sm" />
            <input type="text" bind:value={editGenres} aria-label="Genres" placeholder="Genres: fantasy, cozy mystery" class="input-field w-full px-3 py-1.5 text-sm" />
            <textarea rows="3" bind:value={editDesc} placeholder="Synopsis" class="input-field w-full px-3 py-1.5 text-sm"></textarea>
            <button type="submit" class="btn-primary rounded-lg px-3 py-1.5 text-xs font-semibold">Save metadata</button>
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
                class="rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors"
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
          <button type="button" onclick={savePersonalState} class="btn-secondary mt-2 rounded-lg px-3 py-1.5 text-xs font-medium">
            Save rating & notes
          </button>
        </section>

        <!-- Household physical copies -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between">
            <h3 class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Household physical copies</h3>
            <button type="button" onclick={() => { showAddCopy = !showAddCopy; }} class="text-xs font-semibold" style="color: var(--pine-ink);">
              {showAddCopy ? 'Cancel' : '+ Add copy'}
            </button>
          </div>

          {#if showAddCopy}
            <form onsubmit={addCopy} class="mb-3 space-y-2 rounded-xl border p-3" style="background-color: var(--panel); border-color: var(--border);">
              <select bind:value={copyFormat} class="input-field w-full px-2.5 py-1.5 text-xs">
                <option value="hardcover">Hardcover</option>
                <option value="paperback">Paperback</option>
              </select>
              <div class="flex gap-2">
                <input type="text" bind:value={copyLentTo} placeholder="Lent to (optional)" class="input-field flex-1 px-2.5 py-1.5 text-xs" />
                <button type="submit" class="btn-primary rounded-lg px-3 py-1.5 text-xs font-semibold">Add</button>
              </div>
            </form>
          {/if}

          {#if detail.copies.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No physical copies on the household shelf yet.</p>
          {:else}
            <ul class="space-y-2">
              {#each detail.copies as copy}
                <li class="flex items-center justify-between rounded-xl border px-3 py-2 text-xs" style="background-color: var(--panel); border-color: var(--border);">
                  <div>
                    <span class="font-semibold capitalize" style="color: var(--ink);">{copy.format}</span>
                    {#if copy.quantity > 1}<span class="font-mono-meta ml-1">×{copy.quantity}</span>{/if}
                    {#if copy.lent_to}<span class="ml-1 rounded px-1.5 py-0.5" style="background-color: var(--brass-soft); color: var(--brass-ink);">Lent to {copy.lent_to}</span>{/if}
                  </div>
                  <button type="button" onclick={() => deleteCopy(copy.id)} class="text-xs hover:underline" style="color: var(--danger);">Remove</button>
                </li>
              {/each}
            </ul>
          {/if}
        </section>

        <!-- Read runs -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between">
            <h3 class="text-xs font-semibold uppercase tracking-wider" style="color: var(--ink-muted);">Read history</h3>
            <button type="button" onclick={() => { showAddRun = !showAddRun; }} class="text-xs font-semibold" style="color: var(--pine-ink);">
              {showAddRun ? 'Cancel' : '+ Log read'}
            </button>
          </div>
          {#if showAddRun}
            <form onsubmit={addRun} class="mb-3 grid grid-cols-2 gap-2 rounded-xl border p-3" style="background-color: var(--panel); border-color: var(--border);">
              <input type="date" bind:value={runStart} class="input-field font-mono-meta px-2.5 py-1.5 text-xs" />
              <input type="date" bind:value={runFinish} class="input-field font-mono-meta px-2.5 py-1.5 text-xs" />
              <select bind:value={runFormat} class="input-field px-2.5 py-1.5 text-xs">
                <option value="hardcover">Hardcover</option>
                <option value="paperback">Paperback</option>
                <option value="ebook">Ebook</option>
                <option value="audiobook">Audiobook</option>
              </select>
              <input type="number" bind:value={runPages} placeholder="Pages read" class="input-field font-mono-meta px-2.5 py-1.5 text-xs" />
              <button type="submit" class="btn-primary col-span-2 rounded-lg px-3 py-1.5 text-xs font-semibold">Save read run</button>
            </form>
          {/if}
          {#if detail.read_runs.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No reading sessions logged yet.</p>
          {:else}
            <ul class="space-y-1.5">
              {#each detail.read_runs as run}
                <li class="flex items-center justify-between rounded-lg border px-3 py-2 text-xs" style="border-color: var(--border);">
                  <div class="font-mono-meta">
                    <span class="capitalize font-sans font-medium" style="color: var(--ink);">{run.status}</span>
                    {#if run.started_at || run.finished_at}
                      <span style="color: var(--ink-muted);"> · {run.started_at || '…'} → {run.finished_at || 'present'}</span>
                    {/if}
                    {#if run.format}<span style="color: var(--ink-faint);"> ({run.format})</span>{/if}
                  </div>
                  <button type="button" onclick={() => deleteRun(run.id)} style="color: var(--ink-faint);" class="hover:underline">Delete</button>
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
          <button type="button" onclick={deleteWork} class="text-xs font-medium hover:underline" style="color: var(--danger);">
            Delete book from library
          </button>
        </div>
      {/if}
    </aside>
  </div>
{/if}
