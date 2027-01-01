<script lang="ts">
  import { api } from '../lib/api';
  import BookCover from './BookCover.svelte';
  import { trapTabKey, restoreFocus } from '../lib/dialog.mjs';
  import { buildCreateWorkPayload, defaultManualStatus, defaultOwnedForStatus, resolveManualCreateStatus } from '../lib/book_workflows.mjs';
  import { isValidKindleASIN, normalizeKindleASIN, validateKindleASIN } from '../lib/kindle.mjs';
  import { planAddBookLookup } from '../lib/scan.mjs';
  import { tick, untrack } from 'svelte';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import type { AddBookPrefill, CandidateBook, WorkDetail } from '../lib/types';

  interface Props {
    open: boolean;
    prefill?: AddBookPrefill | null;
    returnFocusEl?: HTMLElement | null;
    onClose: () => void;
    onCreated: (work: WorkDetail) => void;
  }
  let { open, prefill = null, returnFocusEl = null, onClose, onCreated }: Props = $props();

  let title = $state('');
  let authors = $state('');
  let isbn = $state('');
  let format = $state('hardcover');
  let isKindle = $state(false);
  let kindleAsin = $state('');
  let kindleAsinError = $state('');
  let seriesName = $state('');
  let seriesPos = $state('');
  let status = $state<'tbr' | 'reading' | 'read' | 'dnf'>('tbr');
  let owned = $state(defaultOwnedForStatus('tbr', false, false));
  let pageCount = $state('');
  let busy = $state(false);
  let looking = $state(false);
  let error = $state('');
  let shortLinkNotice = $state('');
  let pendingLookupKindle = $state(false);

  let candidates = $state<CandidateBook[]>([]);
  let selected = $state<CandidateBook | null>(null);
  let ownedTouched = $state(false);
  let statusTouched = $state(false);
  let dialog = $state<HTMLElement | null>(null);
  let trigger: HTMLElement | null = null;
  let lookupVersion = 0;
  $effect(() => {
    if (open) {
      untrack(() => {
        if (prefill) {
          seriesName = prefill.seriesName;
          seriesPos = String(prefill.seriesPosition);
          title = prefill.title ?? '';
          authors = prefill.author ?? '';
          isbn = prefill.isbn ?? '';
        }
        trigger = returnFocusEl ?? (document.activeElement as HTMLElement | null);
      });
      void tick().then(() => dialog?.querySelector<HTMLElement>('input')?.focus());
      return () => { reset(); restoreFocus(trigger); };
    }
  });
  function reset() {
    lookupVersion++; looking = false;
    title = ''; authors = ''; isbn = ''; format = 'hardcover'; isKindle = false; kindleAsin = ''; kindleAsinError = ''; seriesName = ''; seriesPos = '';
    status = 'tbr'; ownedTouched = false; statusTouched = false; owned = defaultOwnedForStatus(status, false, false); pageCount = ''; error = ''; shortLinkNotice = ''; pendingLookupKindle = false; candidates = []; selected = null;
  }
  function close() { if (!busy) onClose(); }
  function selectCandidate(c: CandidateBook) {
    selected = c; title = c.title || title; authors = c.authors?.join(', ') || '';
    isbn = c.isbn13 || c.isbn10 || ''; pageCount = c.page_count ? String(c.page_count) : '';
    seriesName = c.series_name || prefill?.seriesName || '';
    seriesPos = c.series_position !== undefined ? String(c.series_position) : prefill ? String(prefill.seriesPosition) : '';
    const candAsin = isValidKindleASIN(c.asin) ? normalizeKindleASIN(c.asin) : '';
    if (pendingLookupKindle) {
      format = 'ebook';
      owned = true;
      ownedTouched = true;
      isKindle = true;
      if (!kindleAsin && candAsin) {
        kindleAsin = candAsin;
        kindleAsinError = '';
      }
    } else if (c.format && ['hardcover', 'paperback', 'ebook', 'audiobook'].includes(c.format)) {
      format = c.format;
      if (format !== 'ebook') { isKindle = false; kindleAsinError = ''; }
      if (!statusTouched) status = defaultManualStatus();
    }
  }
  function keydown(e: KeyboardEvent) {
    if (e.key === 'Escape' && !busy && !confirmer.current()) { e.preventDefault(); close(); }
    else trapTabKey(e, dialog);
  }
  async function lookup() {
    const q = isbn.trim() || title.trim();
    if (!q) return;
    const plan = planAddBookLookup(q);
    if (plan.action === 'short_link') {
      lookupVersion++;
      looking = false;
      error = '';
      shortLinkNotice = plan.notice;
      return;
    }
    shortLinkNotice = '';
    if (plan.kindle) {
      pendingLookupKindle = true;
      format = 'ebook';
      owned = true;
      ownedTouched = true;
      isKindle = true;
      if (plan.asin) {
        kindleAsin = plan.asin;
        kindleAsinError = '';
      }
      isbn = '';
    } else {
      pendingLookupKindle = false;
      if (plan.isbn) isbn = plan.isbn;
    }
    const version = ++lookupVersion;
    looking = true;
    error = '';
    try {
      const res = await api<{ candidates: CandidateBook[]; enrichment_enabled?: boolean; error?: string }>(`/api/v1/lookup?q=${encodeURIComponent(plan.query)}`);
      if (version !== lookupVersion) return;
      candidates = res.candidates || []; selected = null;
      if (res.error) error = res.error;
      else if (res.enrichment_enabled === false) error = 'Catalog lookup is disabled — you can still save manually.';
      else if (!candidates.length) error = 'No catalog match found — you can still save manually.';
      if (candidates.length === 1) selectCandidate(candidates[0]);
    } catch (err) {
      if (version === lookupVersion) error = err instanceof Error ? err.message : 'Lookup failed';
    } finally {
      if (version === lookupVersion) looking = false;
    }
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!title.trim()) return;
    lookupVersion++; looking = false;
    kindleAsinError = '';
    let submitIsbn = isbn.trim();
    if (submitIsbn) {
      const plan = planAddBookLookup(submitIsbn);
      if (plan.action === 'short_link') {
        shortLinkNotice = plan.notice;
        error = '';
        return;
      }
      if (plan.kindle) {
        format = 'ebook';
        owned = true;
        ownedTouched = true;
        isKindle = true;
        if (!kindleAsin && plan.asin) kindleAsin = plan.asin;
        submitIsbn = '';
        isbn = '';
      } else if (plan.isbn) {
        submitIsbn = plan.isbn;
      }
    }
    shortLinkNotice = '';
    const kindleActive = owned && format === 'ebook' && isKindle;
    if (kindleActive) {
      kindleAsin = normalizeKindleASIN(kindleAsin);
      const asinErr = validateKindleASIN(kindleAsin);
      if (asinErr) { kindleAsinError = asinErr; return; }
    }
    busy = true;
    error = '';
    try {
      const resolvedStatus = resolveManualCreateStatus({ owned, status, statusTouched });
      const payload = buildCreateWorkPayload({ title, authors, isbn: submitIsbn, format, provider: kindleActive ? 'kindle' : '', asin: kindleActive ? kindleAsin : '', series_name: seriesName, series_position: seriesPos, owned, status: resolvedStatus.status, status_if_unset: resolvedStatus.status_if_unset, page_count: pageCount }, selected);
      const created = await api<WorkDetail>('/api/v1/works', {
        method: 'POST',
        body: JSON.stringify(payload)
      });
      title = '';
      authors = '';
      isbn = '';
      isKindle = false;
      kindleAsin = '';
      kindleAsinError = '';
      pendingLookupKindle = false;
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
  <div class="fixed inset-0 z-50 flex items-end justify-center bg-black/45 p-0 backdrop-blur-[2px] sm:items-center sm:p-4" role="presentation" onclick={(e) => { if (e.target === e.currentTarget) close(); }}>
    <span class="sr-only" id="add-book-heading">Add a book</span>
    <div bind:this={dialog} onkeydown={keydown} role="dialog" aria-modal="true" aria-labelledby="add-book-heading" tabindex="-1"
      class="elevated elevated-drawer flex max-h-[90dvh] w-full max-w-lg flex-col overflow-hidden rounded-t-2xl sm:rounded-2xl"
    >
      <div class="flex shrink-0 items-center justify-between gap-2 border-b px-5 py-3 sm:px-6" style="border-color: var(--border);">
        <h2 class="section-heading text-xl">Add a book</h2>
        <button type="button" onclick={close} class="btn-quiet min-w-11 shrink-0 px-0" aria-label="Close">
          <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M6 18L18 6M6 6l12 12" /></svg>
        </button>
      </div>

      <form onsubmit={submit} class="flex min-h-0 flex-1 flex-col overflow-hidden">
        <div class="min-h-0 flex-1 space-y-4 overflow-y-auto px-5 py-4 sm:px-6">
        {#if error}
          <div role="alert" class="alert alert-error">
            {error}
          </div>
        {/if}

        <div>
          <label for="add-isbn" class="field-label">Look up by ISBN, ASIN, or Amazon link</label>
          <div class="mt-1.5 flex gap-2">
            <input
              id="add-isbn"
              type="text"
              bind:value={isbn}
              aria-describedby="add-isbn-help"
              oninput={() => { if (shortLinkNotice) shortLinkNotice = ''; }}
              placeholder="ISBN, ASIN, or Amazon/Kindle link"
              class="input-field font-mono-meta min-w-0 flex-1"
            />
            <button type="button" onclick={lookup} disabled={looking} class="btn-secondary shrink-0">
              {looking ? 'Looking up…' : 'Lookup'}
            </button>
          </div>
          <p id="add-isbn-help" class="font-sans mt-1.5 text-xs" style="color: var(--ink-muted);">
            If this field is empty, Lookup searches by the Title field.
          </p>
          {#if shortLinkNotice}
            <p role="status" class="alert alert-info mt-2">
              {shortLinkNotice}
            </p>
          {/if}
        </div>

        {#if candidates.length > 1}
          <div class="divide-y" style="border-color: var(--border);" aria-label="Catalog candidates">
            {#each candidates as c}
              <button
                type="button"
                onclick={() => selectCandidate(c)}
                class="flex w-full items-center gap-3 rounded-lg px-2 py-2 text-left transition-colors"
                style={selected === c ? 'background-color: var(--pine-soft);' : undefined}
                aria-pressed={selected === c}
              >
                <div class="w-12 shrink-0"><BookCover title={c.title} author={c.authors?.[0] || ''} coverUrl={c.cover_url || ''} size="sm" /></div>
                <span class="min-w-0">
                  <span class="font-serif-editorial block truncate" style="color: var(--ink);">{c.title} · {c.authors?.join(', ')}</span>
                  <span class="font-mono-meta block truncate text-xs" style="color: var(--ink-muted);">{[c.first_published_year, c.isbn13 || c.isbn10 || c.asin, c.publisher, c.source].filter(Boolean).join(' · ')}</span>
                </span>
              </button>
            {/each}
          </div>
        {/if}
        {#if selected}
          <p class="flex flex-wrap items-center gap-x-2 text-xs" style="color: var(--ink-muted);">
            <span>Details filled in from the selected match.</span>
            <button type="button" onclick={() => selected = null} class="btn-quiet text-xs underline" style="color: var(--pine-ink);">Clear selection</button>
          </p>
        {/if}
        <div>
          <label for="add-title" class="field-label">Title</label>
          <input id="add-title" type="text" required bind:value={title} placeholder="Book title" class="input-field mt-1.5 w-full" />
        </div>
        <div>
          <label for="add-authors" class="field-label">Authors</label>
          <input id="add-authors" type="text" bind:value={authors} placeholder="Author(s), comma-separated" class="input-field mt-1.5 w-full" />
        </div>

        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div>
            <label for="add-series" class="field-label">Series</label>
            <input id="add-series" type="text" bind:value={seriesName} placeholder="Series name (optional)" class="input-field mt-1.5 w-full" />
          </div>
          <div>
            <label for="add-position" class="field-label">Series position</label>
            <input id="add-position" type="number" step="0.1" bind:value={seriesPos} placeholder="Book # (e.g. 2.5)" class="input-field font-mono-meta mt-1.5 w-full" />
          </div>
        </div>

        <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
          <div>
            <label for="add-format" class="field-label">Format</label>
            <select id="add-format" bind:value={format} onchange={() => { if (format !== 'ebook') { isKindle = false; kindleAsinError = ''; } if (!statusTouched) status = defaultManualStatus(); }} class="input-field mt-1.5 w-full">
              <option value="hardcover">Hardcover</option>
              <option value="paperback">Paperback</option>
              <option value="ebook">Ebook</option>
              <option value="audiobook">Audiobook</option>
            </select>
          </div>
          <div>
            <label for="add-status" class="field-label">Status</label>
            <select id="add-status" bind:value={status} onchange={(e) => { statusTouched = true; owned = defaultOwnedForStatus(e.currentTarget.value, owned, ownedTouched); }} class="input-field mt-1.5 w-full">
              <option value="tbr">TBR</option>
              <option value="reading">Reading</option>
              <option value="read">Read</option>
              <option value="dnf">DNF</option>
            </select>
          </div>
          <div>
            <label for="add-pages" class="field-label">Pages</label>
            <input id="add-pages" type="number" min="1" bind:value={pageCount} placeholder="Pages" class="input-field font-mono-meta mt-1.5 w-full" />
          </div>
        </div>

        <div class="space-y-2.5 pt-1">
          <label class="flex min-h-11 cursor-pointer items-center gap-2 text-sm" style="color: var(--ink);">
            <input type="checkbox" checked={owned} onchange={(e) => {
              owned = e.currentTarget.checked;
              ownedTouched = true;
              if (!owned) { isKindle = false; kindleAsinError = ''; }
              if (!statusTouched) status = defaultManualStatus();
            }} class="h-4 w-4 accent-[var(--pine)]" />
            We own a copy ({format})
          </label>
          {#if owned && format === 'ebook'}
            <div class="space-y-2.5 pl-6">
              <label class="flex min-h-11 cursor-pointer items-center gap-2 text-sm" style="color: var(--ink);">
                <input type="checkbox" bind:checked={isKindle} onchange={() => { if (!isKindle) kindleAsinError = ''; }} class="h-4 w-4 accent-[var(--pine)]" />
                <span>Kindle copy</span>
              </label>
              {#if isKindle}
                <div>
                  <label for="add-kindle-asin" class="field-label">Kindle ASIN (optional)</label>
                  <input
                    id="add-kindle-asin"
                    type="text"
                    bind:value={kindleAsin}
                    oninput={() => { if (kindleAsinError) kindleAsinError = ''; }}
                    onblur={() => {
                      kindleAsin = normalizeKindleASIN(kindleAsin);
                      kindleAsinError = validateKindleASIN(kindleAsin);
                    }}
                    placeholder="B08N5WRWNW"
                    autocomplete="off"
                    spellcheck="false"
                    aria-invalid={kindleAsinError ? 'true' : undefined}
                    aria-describedby={kindleAsinError ? 'add-kindle-asin-error' : undefined}
                    class="input-field font-mono-meta mt-1.5 w-full"
                  />
                  {#if kindleAsinError}
                    <p id="add-kindle-asin-error" role="alert" class="mt-1.5 text-xs" style="color: var(--danger);">{kindleAsinError}</p>
                  {/if}
                </div>
              {/if}
            </div>
          {/if}
        </div>
        </div>

        <div class="flex shrink-0 justify-end gap-2 border-t px-5 py-3 pb-[calc(0.75rem+env(safe-area-inset-bottom,0px))] sm:px-6 sm:pb-3" style="border-color: var(--border); background-color: var(--surface);">
          <button type="button" onclick={close} class="btn-secondary">Cancel</button>
          <button type="submit" disabled={busy} class="btn-primary">
            {busy ? 'Saving…' : 'Save book'}
          </button>
        </div>
      </form>
    </div>
  </div>
{/if}
