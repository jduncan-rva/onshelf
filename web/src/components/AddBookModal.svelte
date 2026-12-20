<script lang="ts">
  import { api } from '../lib/api';
  import { feedback } from '../lib/feedback.mjs';
  import type { CandidateBook, WorkDetail } from '../lib/types';

  interface Props {
    open: boolean;
    prefill?: { seriesName: string; seriesPosition: number } | null;
    onClose: () => void;
    onCreated: (work: WorkDetail) => void;
  }
  let { open, prefill = null, onClose, onCreated }: Props = $props();

  let title = $state('');
  let authors = $state('');
  let isbn = $state('');
  let format = $state('hardcover');
  let seriesName = $state('');
  let seriesPos = $state('');
  let owned = $state(true);
  let status = $state<'tbr' | 'reading' | 'read' | 'dnf' | 'none'>('tbr');
  let pageCount = $state('');
  let busy = $state(false);
  let looking = $state(false);
  let error = $state('');

  let wasOpen = false;
  let previousPrefilled = false;
  $effect(() => {
    if (open && !wasOpen) {
      if (prefill) {
        seriesName = prefill.seriesName;
        seriesPos = String(prefill.seriesPosition);
      } else if (previousPrefilled) {
        seriesName = '';
        seriesPos = '';
      }
      previousPrefilled = prefill !== null;
    }
    wasOpen = open;
  });

  async function lookup() {
    const q = isbn.trim() || title.trim();
    if (!q) return;
    looking = true;
    error = '';
    try {
      const res = await api<{ candidates: CandidateBook[] }>(`/api/v1/lookup?q=${encodeURIComponent(q)}`);
      const c = res.candidates?.[0];
      if (!c) {
        error = 'No catalog match found — you can still save manually.';
        return;
      }
      title = c.title || title;
      if (c.authors?.length) authors = c.authors.join(', ');
      if (c.isbn13 || c.isbn10) isbn = c.isbn13 || c.isbn10 || isbn;
      if (c.page_count) pageCount = String(c.page_count);
      if (c.series_name) seriesName = c.series_name;
      if (c.series_position !== undefined) seriesPos = String(c.series_position);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Lookup failed';
    } finally {
      looking = false;
    }
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!title.trim()) return;
    busy = true;
    error = '';
    try {
      const payload = {
        title: title.trim(),
        authors: authors.split(',').map((s) => s.trim()).filter(Boolean),
        isbn: isbn.trim(),
        format,
        series_name: seriesName.trim(),
        series_position: seriesPos.trim() ? Number(seriesPos.trim()) : null,
        owned,
        status,
        page_count: pageCount.trim() ? Number(pageCount.trim()) : null
      };
      const created = await api<WorkDetail>('/api/v1/works', {
        method: 'POST',
        body: JSON.stringify(payload)
      });
      title = '';
      authors = '';
      isbn = '';
      seriesName = '';
      seriesPos = '';
      pageCount = '';
      feedback.success(`Added “${created.title}”`);
      onCreated(created);
      onClose();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not add book';
    } finally {
      busy = false;
    }
  }
</script>

{#if open}
  <div class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-[2px]" role="dialog" aria-modal="true">
    <div
      class="elevated elevated-drawer w-full max-w-lg rounded-2xl p-6"
    >
      <div class="mb-4 flex items-center justify-between">
        <h2 class="font-serif-editorial text-xl font-semibold" style="color: var(--ink);">Add a book</h2>
        <button type="button" onclick={onClose} class="touch-target rounded-lg p-1.5 text-sm hover:opacity-80" style="color: var(--ink-muted);" aria-label="Close">
          <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M6 18L18 6M6 6l12 12" /></svg>
        </button>
      </div>

      {#if error}
        <div role="alert" class="mb-4 rounded-lg border px-3 py-2 text-sm" style="background-color: var(--danger-soft); color: var(--danger); border-color: color-mix(in oklch, var(--danger) 30%, transparent);">
          {error}
        </div>
      {/if}

      <form onsubmit={submit} class="space-y-3.5">
        <div class="flex gap-2">
          <input type="text" bind:value={isbn} placeholder="ISBN-10 or ISBN-13 (optional)" class="input-field font-mono-meta flex-1 px-3 py-2 text-sm" />
          <button type="button" onclick={lookup} disabled={looking} class="btn-secondary touch-target rounded-lg px-3 py-2 text-xs font-medium">
            {looking ? 'Looking up…' : 'Lookup'}
          </button>
        </div>

        <input type="text" required bind:value={title} placeholder="Book title" class="input-field w-full px-3 py-2 text-sm" />
        <input type="text" bind:value={authors} placeholder="Author(s), comma-separated" class="input-field w-full px-3 py-2 text-sm" />

        <div class="grid grid-cols-2 gap-3">
          <input type="text" bind:value={seriesName} placeholder="Series name (optional)" class="input-field px-3 py-2 text-sm" />
          <input type="number" step="0.1" bind:value={seriesPos} placeholder="Book # (e.g. 2.5)" class="input-field font-mono-meta px-3 py-2 text-sm" />
        </div>

        <div class="grid grid-cols-3 gap-3">
          <select bind:value={format} class="input-field px-3 py-2 text-sm">
            <option value="hardcover">Hardcover</option>
            <option value="paperback">Paperback</option>
            <option value="ebook">Ebook</option>
            <option value="audiobook">Audiobook</option>
          </select>
          <select bind:value={status} class="input-field px-3 py-2 text-sm">
            <option value="tbr">TBR</option>
            <option value="reading">Reading</option>
            <option value="read">Read</option>
            <option value="dnf">DNF</option>
            <option value="none">Unlisted</option>
          </select>
          <input type="number" min="1" bind:value={pageCount} placeholder="Pages" class="input-field font-mono-meta px-3 py-2 text-sm" />
        </div>

        <div class="flex items-center gap-4 pt-1">
          <label class="flex cursor-pointer items-center gap-2 text-sm" style="color: var(--ink);">
            <input type="checkbox" bind:checked={owned} class="h-4 w-4 accent-[var(--pine)]" />
            We own a physical copy
          </label>
        </div>

        <div class="flex justify-end gap-2 pt-3">
          <button type="button" onclick={onClose} class="btn-secondary touch-target rounded-lg px-4 py-2 text-sm">Cancel</button>
          <button type="submit" disabled={busy} class="btn-primary touch-target rounded-lg px-4 py-2 text-sm font-semibold">
            {busy ? 'Saving…' : 'Save book'}
          </button>
        </div>
      </form>
    </div>
  </div>
{/if}
