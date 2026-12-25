<script lang="ts">
  import { extractionLabel } from '../lib/llm.mjs';
  import ExternalSearchLinks from './ExternalSearchLinks.svelte';
  import BookCover from './BookCover.svelte';
  import Skeleton from './Skeleton.svelte';
  import QuarterStarPicker from './QuarterStarPicker.svelte';
  import WrapUpSheet, { type WrapUpDraft } from './WrapUpSheet.svelte';
  import ImpressionDisplay from './ImpressionDisplay.svelte';
  import ContentWarnings from './ContentWarnings.svelte';
  import { pickPreferredISBN } from '../lib/searchLinks.mjs';
  import {
    captureFocusNeighbors,
    findWorkTrigger,
    hasExternalFocus,
    lockBodyScroll,
    restoreFocus,
    trapTabKey
  } from '../lib/dialog.mjs';
  import { addIndexTags, buildCopyPayload, buildReadRunPayload, buildUpdateWorkPayload, formatDuration, removeIndexTag, secondsToDurationParts } from '../lib/book_workflows.mjs';
  import { buildLeaveTBRConfirm, chooseStatus, createDetailSession, localDateString, readRunFormValues } from '../lib/book_detail.mjs';
  import { hasSavedImpression } from '../lib/impression.mjs';
  import { tick, untrack } from 'svelte';
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import { audiobookLinkUrl, formatISBN, ownedFormatsLabel, safeExternalUrl, statusLabel } from '../lib/format.mjs';
  import { copyFormatLabel, isKindleCopy, kindleLinkUrl, normalizeKindleASIN, validateKindleASIN } from '../lib/kindle.mjs';
  import { formatUpNextBadge } from '../lib/upNext.mjs';
  import type { Impression, WorkDetail } from '../lib/types';

  interface Props {
    workId: string | null;
    onClose: () => void;
    onChanged: () => void;
    onFilterAuthor?: (author: {id: string; name: string}) => void;
    onFilterSeries?: (series: {id: string; name: string}) => void;
    onFilterTag?: (tag: string) => void;
  }
  let { workId, onClose, onChanged, onFilterAuthor, onFilterSeries, onFilterTag }: Props = $props();

  type Status = WorkDetail['user_book']['status'];
  type SessionState = {
    workId: string | null;
    detail: WorkDetail | null;
    loading: boolean;
    error: string;
    rating: number | null;
    status: Status;
  };

  let s = $state<SessionState>({
    workId: null, detail: null, loading: false, error: '',
    rating: null, status: 'none'
  });
  // Request ordering and immediate rating/status saves live in book_detail.mjs.
  const session = createDetailSession({
    request: (path: string, init?: RequestInit) => api(path, init),
    onUpdate: (next: SessionState) => { s = next; },
    onChanged: () => onChanged(),
    onDisappeared: (id: string) => {
      if (workId !== id) return;
      deletedWorkId = id;
      onClose();
    },
    notify: feedback
  });
  let detail = $derived(s.detail);
  let hasImpression = $derived(detail ? hasSavedImpression(detail.user_book) : false);
  let hasNote = $derived(Boolean(detail?.user_book?.reflection?.trim()));
  let combinedTags = $derived.by(() => {
    if (!detail) return [] as string[];
    const seen = new Set<string>();
    const out: string[] = [];
    for (const raw of [...(detail.index_tags ?? []), ...(detail.user_book?.tags ?? [])]) {
      const t = raw.trim();
      const key = t.toLowerCase();
      if (!t || seen.has(key)) continue;
      seen.add(key);
      out.push(t);
    }
    return out;
  });

  let drawer: HTMLElement;
  let trigger: Element | null = null;
  let triggerNeighbors: Element[] = [];
  let openedWorkId: string | null = null;
  let deletedWorkId: string | null = null;
  let drawerOpen = $derived(Boolean(workId));
  let prompt = $state<Status | null>(null);
  let promptMode = $state<'auto' | 'manual'>('auto');
  let promptOpener: HTMLElement | null = null;
  let statusSeq = 0;
  function openImpressionSheet(e: MouseEvent) {
    if (!detail) return;
    promptOpener = e.currentTarget as HTMLElement;
    promptMode = 'manual';
    prompt = s.status;
  }
  function requestLeaveTBR(current: WorkDetail) {
    const id = current.id;
    const confirmSpec = buildLeaveTBRConfirm(current);
    confirmer.ask({
      title: confirmSpec.title,
      message: confirmSpec.message,
      confirmLabel: confirmSpec.confirmLabel,
      run: async () => {
        const err = await session.leaveTBR(confirmSpec.copies, { workId: id });
        if (err) throw err;
      }
    });
  }
  async function onStatusClick(st: Status, e: MouseEvent) {
    const current = detail;
    if (!current?.id) return;
    if (st === 'tbr' && s.status === 'tbr') {
      requestLeaveTBR(current);
      return;
    }
    const id = current.id;
    const opener = e.currentTarget as HTMLElement;
    const seq = ++statusSeq;
    const next = await chooseStatus(session, st);
    if (next && stillShowing(id) && seq === statusSeq && !prompt) {
      promptOpener = opener;
      promptMode = 'auto';
      prompt = next;
    }
  }
  function closePrompt() {
    const opener = promptOpener;
    prompt = null;
    promptOpener = null;
    void tick().then(() => {
      if (opener && opener.isConnected) opener.focus({ preventScroll: true });
      else drawer?.focus({ preventScroll: true });
    });
  }
  async function finishPrompt(draft: WrapUpDraft, openingImpression: Impression): Promise<string> {
    if (!prompt || !detail) return '';
    const id = detail.id;
    const err = await session.saveWrapUp(prompt, draft, openingImpression);
    if (err) {
      const message = err instanceof Error && err.message ? err.message : 'Could not save impression';
      if (!stillShowing(id)) feedback.error(err);
      return message;
    }
    if (stillShowing(id)) closePrompt();
    return '';
  }

  let extractBusy = $state(false);
  let extractError = $state('');
  async function extractImpression() {
    if (!detail) return;
    extractBusy = true; extractError = '';
    const id = detail.id;
    try {
      const err = await session.mutate(id, () => api(`/api/v1/works/${encodeURIComponent(id)}/impression/extract`, { method: 'POST' }), 'Impression extraction queued', { report: false });
      if (err) extractError = err instanceof Error ? err.message : 'Could not queue extraction';
    } finally { extractBusy = false; }
  }

  let indexTagsBusy = $state(false);
  let indexTagsError = $state('');
  let editingTags = $state(false);
  let newTagInput = $state('');
  let tagBusy = $state(false);
  let tagError = $state('');
  async function indexWorkTags() {
    if (!detail) return;
    indexTagsBusy = true; indexTagsError = '';
    const id = detail.id;
    try {
      const err = await session.mutate(id, () => api(`/api/v1/works/${encodeURIComponent(id)}/tags/index`, { method: 'POST' }), 'Tag indexing queued', { report: false });
      if (err) indexTagsError = err instanceof Error ? err.message : 'Could not queue tag indexing';
    } finally { indexTagsBusy = false; }
  }
  async function addTag(e: SubmitEvent) {
    e.preventDefault();
    if (!detail || tagBusy) return;
    tagError = '';
    const res = addIndexTags(detail.index_tags ?? [], newTagInput);
    if (res.error) {
      tagError = res.error;
      return;
    }
    if (!res.changed) {
      newTagInput = '';
      return;
    }
    const id = detail.id;
    tagBusy = true;
    try {
      const err = await session.mutate(id, () => api(`/api/v1/works/${encodeURIComponent(id)}`, {
        method: 'PATCH',
        body: JSON.stringify({ index_tags: res.tags })
      }), 'Tag added', { report: false });
      if (stillShowing(id)) {
        if (!err) newTagInput = '';
        else tagError = err instanceof Error ? err.message : 'Could not add tag';
      } else if (err) {
        feedback.error(err);
      }
    } finally { tagBusy = false; }
  }
  async function removeTag(tag: string) {
    if (!detail || tagBusy) return;
    tagError = '';
    const id = detail.id;
    const nextIndex = removeIndexTag(detail.index_tags ?? [], tag);
    const nextLegacy = removeIndexTag(detail.user_book?.tags ?? [], tag);
    if (!nextIndex.changed && !nextLegacy.changed) return;
    tagBusy = true;
    try {
      const err = await session.mutate(id, async () => {
        if (nextIndex.changed) {
          await api(`/api/v1/works/${encodeURIComponent(id)}`, {
            method: 'PATCH',
            body: JSON.stringify({ index_tags: nextIndex.tags })
          });
        }
        if (nextLegacy.changed) {
          await api(`/api/v1/works/${encodeURIComponent(id)}/user-state`, {
            method: 'PUT',
            body: JSON.stringify({ tags: nextLegacy.tags })
          });
        }
      }, 'Tag removed', { report: false });
      if (stillShowing(id) && err) {
        tagError = err instanceof Error ? err.message : 'Could not remove tag';
      } else if (err) {
        feedback.error(err);
      }
    } finally { tagBusy = false; }
  }

  // Add copy form
  let showAddCopy = $state(false);
  let copyFormat = $state('hardcover');
  let copyLentTo = $state('');
  let copyQuantity = $state('1');
  let copyNotes = $state('');
  let copyIsKindle = $state(false);
  let copyKindleAsin = $state('');
  let copyAsinError = $state('');
  let editingCopy = $state<WorkDetail['copies'][number] | null>(null);

  // Add read run form
  let showAddRun = $state(false);
  let runStart = $state('');
  let runFinish = $state('');
  let runFormat = $state('hardcover');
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
  let editIndexTags = $state('');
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
    index_tags: '',
    description: '',
    genresList: [] as string[],
    indexTagsList: [] as string[]
  };

  let topAbsUrl = $derived(detail ? audiobookLinkUrl(detail) : '');
  let topKindleUrl = $derived(detail ? kindleLinkUrl(detail) : '');
  let preferredIsbn = $derived(detail ? pickPreferredISBN(detail) : '');

  // Lock background scroll on mobile while the full-height sheet is open.
  // Declared before focus restoration so unlocking and scroll restore run first on close.
  $effect(() => {
    if (!drawerOpen || typeof window === 'undefined') return;
    if (!window.matchMedia('(max-width: 767px)').matches) return;
    return lockBodyScroll();
  });

  $effect(() => {
    if (workId) {
      if (!openedWorkId) {
        openedWorkId = workId;
        trigger = findWorkTrigger(workId) ?? document.activeElement;
        triggerNeighbors = captureFocusNeighbors(trigger);
      }
      void tick().then(() => {
        if (workId) drawer?.focus({ preventScroll: true });
      });
      editingMeta = false;
      showAddCopy = false;
      showAddRun = false;
      indexTagsError = '';
      extractError = '';
      editingTags = false;
      newTagInput = '';
      tagError = '';
      statusSeq += 1;
      prompt = null;
      promptOpener = null;
      untrack(() => void session.open(workId));
    } else {
      statusSeq += 1;
      prompt = null;
      promptOpener = null;
      untrack(() => session.close());
      if (openedWorkId || trigger || triggerNeighbors.length > 0) {
        const lastWorkId = openedWorkId;
        const wasDeleted = Boolean(deletedWorkId);
        const rawTrigger = wasDeleted
          ? null
          : (trigger && trigger !== document.body && trigger !== document.documentElement
            ? trigger
            : findWorkTrigger(lastWorkId) ?? trigger);
        const neighbors = triggerNeighbors;
        openedWorkId = null;
        trigger = null;
        triggerNeighbors = [];
        deletedWorkId = null;
        if (wasDeleted) {
          void tick().then(() => {
            const current = document.activeElement;
            const onFallback = Boolean(current?.hasAttribute?.('data-focus-fallback'));
            if (!workId && (onFallback || !hasExternalFocus(document, drawer))) {
              restoreFocus(null, undefined, neighbors);
            }
          });
        } else {
          restoreFocus(rawTrigger, undefined, neighbors);
        }
      }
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
      editIndexTags = (detail.index_tags ?? []).join(', ');
      initialMeta = {
        title: editTitle,
        authors: editAuthors,
        isbn: editIsbn,
        first_published_year: editYear,
        series_name: editSeriesName,
        series_position: editSeriesPos,
        page_count: editPages,
        genres: editGenres,
        index_tags: editIndexTags,
        description: editDesc,
        genresList: detail.genres,
        indexTagsList: detail.index_tags ?? []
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
        ? api(`/api/v1/up-next/${encodeURIComponent(id)}`, { method: 'DELETE' })
        : api('/api/v1/up-next', { method: 'POST', body: JSON.stringify({ work_id: id }) }),
      queued ? 'Removed from Up Next' : 'Added to Up Next'
    );
    upNextBusy = false;
  }

  function editCopy(copy: WorkDetail['copies'][number] | null) {
    editingCopy = copy;
    copyFormat = copy?.format ?? 'hardcover'; copyQuantity = String(copy?.quantity ?? 1);
    copyLentTo = copy?.lent_to ?? ''; copyNotes = copy?.notes ?? '';
    copyIsKindle = isKindleCopy(copy); copyKindleAsin = copy?.kindle_asin ?? ''; copyAsinError = '';
    showAddCopy = true;
  }
  async function addCopy(e: SubmitEvent) {
    e.preventDefault();
    if (!detail) return;
    copyAsinError = '';
    const isKindle = copyFormat === 'ebook' && copyIsKindle;
    const result = buildCopyPayload({
      format: copyFormat,
      quantity: copyQuantity,
      lent_to: copyLentTo,
      notes: copyNotes,
      provider: isKindle ? 'kindle' : '',
      kindle_asin: isKindle ? copyKindleAsin : ''
    }, editingCopy);
    if (result.error) {
      if (result.field === 'kindle_asin') copyAsinError = result.error;
      else session.setError(result.error);
      return;
    }
    if (isKindle) copyKindleAsin = normalizeKindleASIN(copyKindleAsin);
    const id = detail.id;
    const path = editingCopy ? `/api/v1/copies/${encodeURIComponent(editingCopy.id)}` : `/api/v1/works/${encodeURIComponent(id)}/copies`;
    const method = editingCopy ? 'PATCH' : 'POST';
    const err = await session.mutate(id, () => api(path, { method, body: JSON.stringify(result.payload) }), editingCopy ? 'Copy updated' : 'Added copy');
    if (!err && stillShowing(id)) showAddCopy = false;
  }
  function editRun(run: WorkDetail['read_runs'][number] | null) {
    editingRun = run;
    const v = readRunFormValues(run);
    runStatus = v.status; runFormat = v.format; runStart = v.started_at; runFinish = v.finished_at;
    const duration = secondsToDurationParts(run?.duration_seconds); runHours = duration.hours; runMinutes = duration.minutes;
    showAddRun = true;
  }
  async function addRun(e: SubmitEvent) {
    e.preventDefault();
    if (!detail) return;
    const result = buildReadRunPayload({ status: runStatus, format: runFormat, started_at: runStart, finished_at: runFinish, duration_hours: runHours, duration_minutes: runMinutes }, editingRun);
    if (result.error) { session.setError(result.error); return; }
    const id = detail.id;
    const path = editingRun ? `/api/v1/read-runs/${encodeURIComponent(editingRun.id)}` : `/api/v1/works/${encodeURIComponent(id)}/read-runs`;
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
      index_tags: editIndexTags,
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
    const err = await session.mutate(id, () => api(`/api/v1/works/${encodeURIComponent(id)}`, {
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
    const label = `${copyFormatLabel(copy) || copy.format}${copy.quantity > 1 ? ` ×${copy.quantity}` : ''}`;
    confirmer.ask({
      title: 'Remove this copy?',
      message: `The ${label} copy of “${detail!.title}” will be removed from your library.`,
      confirmLabel: 'Remove copy',
      run: async () => {
        const err = await session.mutate(workId, () => api(`/api/v1/copies/${encodeURIComponent(copy.id)}`, { method: 'DELETE' }), 'Copy removed', { report: false });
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
        const err = await session.mutate(workId, () => api(`/api/v1/read-runs/${encodeURIComponent(run.id)}`, { method: 'DELETE' }), 'Read deleted', { report: false });
        if (err) throw err;
      }
    });
  }

  function deleteWork() {
    const { id, title } = detail!;
    confirmer.ask({
      title: 'Delete this book?',
      message: `“${title}” will be removed from your library, including your copies, notes, reads, and Up Next entry. Other users’ copies and personal data are kept.`,
      confirmLabel: 'Delete book',
      run: async () => {
        await api(`/api/v1/works/${encodeURIComponent(id)}`, { method: 'DELETE' });
        feedback.success(`Deleted “${title}”`);
        deletedWorkId = id;
        onChanged();
        onClose();
      }
    });
  }

  // Escape closes the drawer, but not while the confirm dialog or wrap-up sheet owns the key.
  function onKeydown(e: KeyboardEvent) {
    if (workId && !prompt && !confirmer.current()) trapTabKey(e, drawer);
    if (e.key === 'Escape' && workId && !prompt && !e.defaultPrevented && !confirmer.current()) onClose();
  }
</script>

<svelte:window onkeydown={onKeydown} />

{#if workId}
  <div class="fixed inset-0 z-40 flex justify-end bg-black/35" role="dialog" aria-modal="true" aria-label="Book record">
    <button type="button" class="hidden flex-1 cursor-default md:block" onclick={onClose} aria-label="Close drawer"></button>
    <aside
      class="elevated elevated-drawer relative flex h-[100dvh] w-full max-w-xl flex-col overflow-hidden border-y-0 border-r-0"
      tabindex="-1"
      bind:this={drawer}
    >
      <div class="flex shrink-0 items-center justify-between gap-2 border-b px-5 pb-3 pt-[max(0.75rem,env(safe-area-inset-top,0px))] sm:px-6" style="border-color: var(--border); background-color: var(--surface);">
        <span class="min-w-0 truncate {detail ? 'font-serif-editorial text-base font-semibold' : 'font-mono-meta text-xs uppercase tracking-wider'}" style="color: {detail ? 'var(--ink)' : 'var(--ink-muted)'};">
          {detail ? detail.title : 'Book record'}
        </span>
        <div class="flex shrink-0 items-center gap-2">
          {#if detail}
            <button type="button" onclick={toggleMeta} aria-expanded={editingMeta} class="btn-secondary text-xs">
              {editingMeta ? 'Cancel edit' : 'Edit'}
            </button>
          {/if}
          <button type="button" onclick={onClose} class="btn-quiet min-w-11 shrink-0 px-0" aria-label="Close">
            <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M6 18L18 6M6 6l12 12" /></svg>
          </button>
        </div>
      </div>

      <div class="min-h-0 flex-1 overflow-y-auto px-5 py-5 pb-[calc(2rem+env(safe-area-inset-bottom,0px))] sm:px-6">
      {#if s.error}
        <div role="alert" class="alert alert-error mb-3">{s.error}</div>
      {/if}
      {#if s.loading && !detail}
        <div class="flex gap-5" aria-busy="true">
          <span class="sr-only" role="status">Loading book record…</span>
          <Skeleton class="aspect-[2/3] w-24 shrink-0 sm:w-28" />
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
        <div class="flex gap-4 sm:gap-5">
          <div class="w-24 shrink-0 sm:w-28">
            <BookCover title={detail.title} author={detail.authors.map((a) => a.name).join(', ')} coverUrl={detail.cover_url} size="md" />
          </div>
          <div class="min-w-0 flex-1">
            {#if detail.series.length > 0}
              <div class="font-mono-meta mb-1 text-xs font-medium" style="color: var(--pine-ink);">
                <button type="button" onclick={() => onFilterSeries?.(detail!.series[0])} class="hover:underline">{detail.series[0].name}</button>{#if detail.series[0].position_label} · #{detail.series[0].position_label}{/if}
              </div>
            {/if}
            <h2 class="font-serif-editorial text-xl font-semibold leading-tight sm:text-2xl" style="color: var(--ink);">
              {detail.title}
            </h2>
            <p class="font-serif-editorial mt-1 text-sm" style="color: var(--ink-muted);">
              {#each detail.authors as author, i}{#if i > 0}<span aria-hidden="true">, </span>{/if}<button type="button" class="text-left hover:underline" onclick={() => onFilterAuthor?.(author)}>{author.name}</button>{:else}Unknown author{/each}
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
            <div class="mt-2 flex flex-wrap items-center gap-2">
              <ExternalSearchLinks title={detail.title} author={detail.authors?.[0]?.name ?? ''} isbn={preferredIsbn} owned={detail.owned} />
              {#if topAbsUrl}
                <a href={topAbsUrl} target="_blank" rel="noopener noreferrer" class="link-chip">
                  <span class="link-chip-label">Open in Audiobookshelf</span>
                  <svg class="link-chip-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M13.5 6H5.25A2.25 2.25 0 0 0 3 8.25v10.5A2.25 2.25 0 0 0 5.25 21h10.5A2.25 2.25 0 0 0 18 18.75V10.5m-10.5 6L21 3m0 0h-5.25M21 3v5.25" /></svg><span class="sr-only">(opens in new tab)</span>
                </a>
              {/if}
              {#if topKindleUrl}
                <a href={topKindleUrl} target="_blank" rel="noopener noreferrer" class="link-chip">
                  <span class="link-chip-label">Open in Kindle</span>
                  <svg class="link-chip-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M13.5 6H5.25A2.25 2.25 0 0 0 3 8.25v10.5A2.25 2.25 0 0 0 5.25 21h10.5A2.25 2.25 0 0 0 18 18.75V10.5m-10.5 6L21 3m0 0h-5.25M21 3v5.25" /></svg><span class="sr-only">(opens in new tab)</span>
                </a>
              {/if}
            </div>
          </div>
        </div>

        {#if editingMeta}
          <form onsubmit={saveMeta} class="mt-5 space-y-3.5 border-y py-4" style="border-color: var(--border);">
            {#if metaError}
              <div role="alert" class="alert alert-error">{metaError}</div>
            {/if}
            <div>
              <label for="meta-title" class="field-label">Title</label>
              <input id="meta-title" type="text" bind:value={editTitle} placeholder="Title" class="input-field mt-1.5 w-full" />
            </div>
            <div>
              <label for="meta-authors" class="field-label">Authors</label>
              <input id="meta-authors" type="text" bind:value={editAuthors} placeholder="Author(s), comma-separated" class="input-field mt-1.5 w-full" />
            </div>
            <div>
              <label for="meta-isbn" class="field-label">ISBN</label>
              <input id="meta-isbn" type="text" bind:value={editIsbn} placeholder="ISBN-10 or ISBN-13 (leave blank to clear)" class="input-field font-mono-meta mt-1.5 w-full" />
            </div>
            <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
              <div class="sm:col-span-2">
                <label for="meta-series" class="field-label">Series</label>
                <input id="meta-series" type="text" bind:value={editSeriesName} placeholder="Series" class="input-field mt-1.5 w-full" />
              </div>
              <div>
                <label for="meta-position" class="field-label">Series position</label>
                <input id="meta-position" type="number" step="0.1" bind:value={editSeriesPos} placeholder="#" class="input-field font-mono-meta mt-1.5 w-full" />
              </div>
            </div>
            <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div>
                <label for="meta-year" class="field-label">First published year</label>
                <input id="meta-year" type="number" min="1" step="1" bind:value={editYear} placeholder="Year" class="input-field font-mono-meta mt-1.5 w-full" />
              </div>
              <div>
                <label for="meta-pages" class="field-label">Page count</label>
                <input id="meta-pages" type="number" min="1" step="1" bind:value={editPages} placeholder="Pages" class="input-field font-mono-meta mt-1.5 w-full" />
              </div>
            </div>
            <div>
              <label for="meta-genres" class="field-label">Genres</label>
              <input id="meta-genres" type="text" bind:value={editGenres} placeholder="Genres: fantasy, cozy mystery" class="input-field mt-1.5 w-full" />
            </div>
            <div>
              <label for="meta-index-tags" class="field-label">Index tags</label>
              <input id="meta-index-tags" type="text" bind:value={editIndexTags} placeholder="haunted house, cold war, found family" class="input-field mt-1.5 w-full" />
            </div>
            <div>
              <label for="meta-desc" class="field-label">Synopsis</label>
              <textarea id="meta-desc" rows="3" bind:value={editDesc} placeholder="Synopsis" class="input-field font-serif-editorial mt-1.5 w-full"></textarea>
            </div>
            <div class="pt-1">
              <button type="submit" class="btn-primary">Save metadata</button>
            </div>
          </form>
        {/if}

        <!-- Personal reading state: immediately above synopsis/genres on mobile & desktop -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between gap-2">
            <h3 id="reading-state-label" class="subsection-heading">Your reading state</h3>
            <button
              type="button"
              onclick={toggleUpNext}
              disabled={upNextBusy}
              aria-pressed={Boolean(detail.up_next_position)}
              class="btn-secondary min-h-11 px-3 text-sm"
            >
              {detail.up_next_position ? `${formatUpNextBadge(detail.up_next_position)} · Remove` : 'Add to Up Next'}
            </button>
          </div>
          <div role="group" aria-labelledby="reading-state-label" class="segmented flex w-full">
            {#each (['tbr', 'reading', 'read', 'dnf'] as const) as st}
              {@const selected = s.status === st}
              <button
                type="button"
                aria-pressed={selected}
                onclick={(e) => { void onStatusClick(st, e); }}
                class="segment-btn flex-1 px-1.5 sm:px-3"
              >
                {statusLabel(st)}
              </button>
            {/each}
          </div>

          <div class="mt-3">
            <span id="rating-label" class="sr-only">Your rating</span>
            <QuarterStarPicker value={s.rating} labelledby="rating-label" onchange={(v) => session.setRating(v)} />
          </div>
        </section>

        <!-- Single unified Impression section matching Book Detail's heading + action rhythm -->
        {@const hasExtraction = Boolean((detail.user_book.impression_extraction?.status && detail.user_book.impression_extraction.status !== 'none') || detail.user_book.impression_extraction?.error || extractError)}
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="flex items-center justify-between gap-2 {hasImpression || hasNote || hasExtraction ? 'mb-2.5' : ''}">
            <h3 class="subsection-heading">Impression</h3>
            <button
              type="button"
              aria-haspopup="dialog"
              onclick={openImpressionSheet}
              class="btn-quiet px-2.5 text-xs"
              style="color: var(--pine-ink);"
            >
              {hasImpression || hasNote ? 'Edit' : '+ Add'}
            </button>
          </div>
          {#if hasImpression || hasNote || hasExtraction}
            <div class="space-y-3">
              <ImpressionDisplay userBook={detail.user_book} />
              {#if hasNote}
                <div>
                  <h4 class="field-label">Note</h4>
                  <p class="font-serif-editorial mt-1 whitespace-pre-line text-sm leading-relaxed" style="color: var(--ink-body);">{detail.user_book.reflection}</p>
                </div>
              {/if}
              {#if hasExtraction || hasNote}
                <div class="space-y-2 text-sm">
                  <p class="text-xs" style="color: var(--ink-muted);">Extraction: {extractionLabel(detail.user_book.impression_extraction)}</p>
                  {#if detail.user_book.impression_extraction?.error}<p role="alert" class="text-xs" style="color: var(--danger);">{detail.user_book.impression_extraction.error}</p>{/if}
                  {#if extractError}<div role="alert" class="alert alert-error">{extractError}</div>{/if}
                  <button type="button" class="btn-secondary text-xs" disabled={extractBusy || !hasNote} onclick={extractImpression}>{extractBusy ? 'Queueing…' : 'Re-extract impression'}</button>
                  <p class="text-xs" style="color: var(--ink-muted);">Re-extracting unlocks the impression and may replace it.</p>
                </div>
              {/if}
            </div>
          {/if}
        </section>

        <ContentWarnings
          workId={detail.id}
          bookTitle={detail.title}
          warnings={detail.content_warnings ?? []}
          status={detail.content_warning_status}
          dismissedWarnings={detail.dismissed_content_warnings ?? []}
          contributionEligible={Boolean(detail.openwarnings_contribution_eligible)}
          mutate={(id, action, success) => session.mutate(id, action, success, { report: false })}
        />

        {#if !editingMeta && detail.description}
          <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
            <h3 class="subsection-heading mb-2.5">Synopsis</h3>
            <p class="font-serif-editorial text-sm leading-relaxed" style="color: var(--ink-body);">
              {detail.description}
            </p>
          </section>
        {/if}

        <!-- Shared catalog genres and findability index tags -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between gap-2">
            <h3 class="subsection-heading">Genres &amp; tags</h3>
            <div class="flex shrink-0 items-center gap-1">
              {#if editingTags}
                <button
                  type="button"
                  onclick={() => { editingTags = false; tagError = ''; }}
                  class="btn-quiet px-2.5 text-xs"
                  style="color: var(--pine-ink);"
                >
                  Done
                </button>
              {:else if combinedTags.length === 0}
                <button
                  type="button"
                  onclick={indexWorkTags}
                  disabled={indexTagsBusy || detail.index_tags_status === 'pending'}
                  class="btn-quiet px-2.5 text-xs"
                  style="color: var(--pine-ink);"
                >
                  {indexTagsBusy || detail.index_tags_status === 'pending' ? 'Indexing…' : 'Index tags'}
                </button>
                <button
                  type="button"
                  onclick={() => { editingTags = true; tagError = ''; }}
                  class="btn-quiet px-2.5 text-xs"
                  style="color: var(--pine-ink);"
                >
                  + Add
                </button>
              {:else}
                <button
                  type="button"
                  onclick={() => { editingTags = true; tagError = ''; }}
                  class="btn-quiet px-2.5 text-xs"
                  style="color: var(--pine-ink);"
                >
                  Edit
                </button>
              {/if}
            </div>
          </div>
          {#if detail.genres.length > 0}
            <p class="text-sm" style="color: var(--ink-body);">{detail.genres.join(' · ')}</p>
          {/if}
          {#if !editingTags}
            {#if combinedTags.length > 0}
              <div class="{detail.genres.length > 0 ? 'mt-2.5' : ''} flex flex-wrap gap-1.5">
                {#each combinedTags as tag (tag.toLowerCase())}
                  <button
                    type="button"
                    onclick={() => onFilterTag?.(tag)}
                    aria-label="Filter shelf by tag {tag}"
                    class="rounded-full border px-2.5 py-1 text-xs transition-colors hover:border-[var(--pine)]"
                    style="border-color: var(--border); background-color: var(--panel); color: var(--pine-ink);"
                  >
                    {tag}
                  </button>
                {/each}
              </div>
            {:else if detail.index_tags_status !== 'pending' && detail.genres.length === 0}
              <p class="text-xs" style="color: var(--ink-faint);">No genres or index tags yet.</p>
            {/if}
          {:else}
            {#if combinedTags.length > 0}
              <div class="{detail.genres.length > 0 ? 'mt-2.5' : ''} flex flex-wrap gap-1.5">
                {#each combinedTags as tag (tag.toLowerCase())}
                  <button
                    type="button"
                    onclick={() => void removeTag(tag)}
                    disabled={tagBusy}
                    aria-label="Remove tag {tag}"
                    class="inline-flex min-h-11 items-center gap-1.5 rounded-full border px-3 py-1 text-xs transition-colors hover:border-[var(--danger)] hover:text-[var(--danger)] disabled:opacity-50"
                    style="border-color: var(--border); background-color: var(--panel); color: var(--ink);"
                  >
                    <span>{tag}</span>
                    <span aria-hidden="true">×</span>
                  </button>
                {/each}
              </div>
            {/if}
            <form onsubmit={addTag} class="mt-3 flex items-center gap-2">
              <label for="add-index-tag" class="sr-only">Add tag</label>
              <input
                id="add-index-tag"
                type="text"
                bind:value={newTagInput}
                placeholder="Add a tag…"
                disabled={tagBusy}
                class="input-field min-w-0 flex-1"
              />
              <button
                type="submit"
                disabled={tagBusy || !newTagInput.trim()}
                class="btn-secondary shrink-0"
              >
                Add
              </button>
            </form>
            <div class="mt-2 flex flex-wrap items-center gap-2">
              <button
                type="button"
                onclick={indexWorkTags}
                disabled={indexTagsBusy || tagBusy || detail.index_tags_status === 'pending'}
                class="btn-quiet px-0 text-xs"
                style="color: var(--pine-ink);"
              >
                {#if indexTagsBusy || detail.index_tags_status === 'pending'}
                  Indexing…
                {:else if (detail.index_tags?.length ?? 0) > 0}
                  Re-index tags
                {:else}
                  Index tags
                {/if}
              </button>
              <span class="text-xs" style="color: var(--ink-muted);">Refreshes tags from the LLM.</span>
            </div>
          {/if}
          {#if tagError}
            <div role="alert" class="alert alert-error mt-2">{tagError}</div>
          {/if}
          {#if detail.index_tags_status === 'pending'}
            <p class="mt-2 text-xs" role="status" style="color: var(--ink-muted);">Indexing tags in the background…</p>
          {:else if detail.index_tags_status === 'failed' && detail.index_tags_error}
            <p class="mt-2 text-xs" role="alert" style="color: var(--danger);">Tag indexing failed: {detail.index_tags_error}</p>
          {/if}
          {#if indexTagsError}
            <div role="alert" class="alert alert-error mt-2">{indexTagsError}</div>
          {/if}
        </section>

        <!-- Your copies -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between">
            <h3 class="subsection-heading">Your copies</h3>
            <button type="button" aria-expanded={showAddCopy} onclick={() => { if (showAddCopy) showAddCopy = false; else editCopy(null); }} class="btn-quiet text-xs" style="color: {showAddCopy ? 'var(--ink-muted)' : 'var(--pine-ink)'};">
              {showAddCopy ? 'Cancel' : '+ Add copy'}
            </button>
          </div>

          {#if showAddCopy}
            <form onsubmit={addCopy} class="mb-4 space-y-3 border-b pb-4" style="border-color: var(--border);">
              <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div>
                  <label for="copy-format" class="field-label">Format</label>
                  <select id="copy-format" bind:value={copyFormat} onchange={() => { if (copyFormat !== 'ebook') { copyIsKindle = false; copyAsinError = ''; } }} class="input-field mt-1.5 w-full"><option value="hardcover">Hardcover</option><option value="paperback">Paperback</option><option value="ebook">Ebook</option><option value="audiobook">Audiobook</option>{#if copyFormat && !['hardcover', 'paperback', 'ebook', 'audiobook'].includes(copyFormat)}<option value={copyFormat}>{copyFormat}</option>{/if}</select>
                </div>
                <div>
                  <label for="copy-quantity" class="field-label">Quantity</label>
                  <input id="copy-quantity" type="number" min="1" bind:value={copyQuantity} class="input-field font-mono-meta mt-1.5 w-full" />
                </div>
              </div>
              {#if copyFormat === 'ebook'}
                <div class="space-y-2.5">
                  <label class="flex min-h-11 cursor-pointer items-center gap-2 text-sm" style="color: var(--ink);">
                    <input type="checkbox" bind:checked={copyIsKindle} onchange={() => { if (!copyIsKindle) copyAsinError = ''; }} class="h-4 w-4 accent-[var(--pine)]" />
                    <span>Kindle copy</span>
                  </label>
                  {#if copyIsKindle}
                    <div>
                      <label for="copy-kindle-asin" class="field-label">Kindle ASIN (optional)</label>
                      <input
                        id="copy-kindle-asin"
                        type="text"
                        bind:value={copyKindleAsin}
                        oninput={() => { if (copyAsinError) copyAsinError = ''; }}
                        onblur={() => {
                          copyKindleAsin = normalizeKindleASIN(copyKindleAsin);
                          copyAsinError = validateKindleASIN(copyKindleAsin);
                        }}
                        placeholder="B08N5WRWNW"
                        autocomplete="off"
                        spellcheck="false"
                        aria-invalid={copyAsinError ? 'true' : undefined}
                        aria-describedby={copyAsinError ? 'copy-kindle-asin-error' : undefined}
                        class="input-field font-mono-meta mt-1.5 w-full"
                      />
                      {#if copyAsinError}
                        <p id="copy-kindle-asin-error" role="alert" class="mt-1.5 text-xs" style="color: var(--danger);">{copyAsinError}</p>
                      {/if}
                    </div>
                  {/if}
                </div>
              {/if}
              <div>
                <label for="copy-lent" class="field-label">Lent to</label>
                <input id="copy-lent" bind:value={copyLentTo} class="input-field mt-1.5 w-full" />
              </div>
              <div>
                <label for="copy-notes" class="field-label">Notes</label>
                <textarea id="copy-notes" bind:value={copyNotes} class="input-field font-serif-editorial mt-1.5 w-full"></textarea>
              </div>
              <div class="pt-1">
                <button type="submit" class="btn-primary">{editingCopy ? 'Save copy' : 'Add copy'}</button>
              </div>
            </form>
          {/if}

          {#if detail.copies.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No copies recorded in your library yet.</p>
          {:else}
            <ul class="divide-y" style="border-color: var(--border);">
              {#each detail.copies as copy}
                {@const copyAbsUrl = safeExternalUrl(copy.audiobookshelf_url)}
                <li class="flex items-center justify-between gap-2 py-2 text-xs">
                  <div>
                    <span class="font-semibold" style="color: var(--ink);">{copyFormatLabel(copy) || copy.format}</span>
                    {#if copy.quantity > 1}<span class="font-mono-meta ml-1">×{copy.quantity}</span>{/if}
                    {#if copy.lent_to}<span class="ml-1 rounded px-1.5 py-0.5" style="background-color: var(--brass-soft); color: var(--brass-ink);">Lent to {copy.lent_to}</span>{/if}
                    {#if isKindleCopy(copy) && copy.kindle_asin}<p class="font-mono-meta tabular-nums" style="color: var(--ink-muted);">ASIN {copy.kindle_asin}</p>{/if}
                    {#if copy.notes}<p class="font-serif-editorial">{copy.notes}</p>{/if}
                    {#if copy.acquired_at}<p class="font-mono-meta tabular-nums">Acquired {copy.acquired_at}</p>{/if}
                    {#if copyAbsUrl}<p class="text-xs" style="color: var(--ink-faint);">Managed by Audiobookshelf</p>{/if}
                  </div>
                  {#if copyAbsUrl}
                    <a href={copyAbsUrl} target="_blank" rel="noopener noreferrer" class="btn-quiet shrink-0 text-xs" style="color: var(--pine-ink);">Open in Audiobookshelf</a>
                  {:else}
                    <div class="flex shrink-0 items-center gap-2">
                      <button type="button" class="btn-quiet text-xs" onclick={() => editCopy(copy)}>Edit</button>
                      <button type="button" onclick={() => deleteCopy(copy)} class="btn-quiet text-xs" style="color: var(--danger);" aria-label="Remove {copyFormatLabel(copy) || copy.format} copy">Remove</button>
                    </div>
                  {/if}
                </li>
              {/each}
            </ul>
          {/if}
        </section>

        <!-- Read runs -->
        <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
          <div class="mb-2.5 flex items-center justify-between">
            <h3 class="subsection-heading">Read history</h3>
            <button type="button" aria-expanded={showAddRun} onclick={() => { if (showAddRun) showAddRun = false; else editRun(null); }} class="btn-quiet text-xs" style="color: {showAddRun ? 'var(--ink-muted)' : 'var(--pine-ink)'};">
              {showAddRun ? 'Cancel' : detail.read_runs.length ? '+ Log another read' : '+ Log a read'}
            </button>
          </div>
          {#if showAddRun}
            <form onsubmit={addRun} class="mb-4 space-y-3 border-b pb-4" style="border-color: var(--border);">
              <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div>
                  <label for="run-status" class="field-label">Status</label>
                  <select id="run-status" bind:value={runStatus} class="input-field mt-1.5 w-full"><option value="finished">Finished</option><option value="reading">Reading</option><option value="dnf">DNF</option></select>
                </div>
                <div>
                  <label for="run-format" class="field-label">Format</label>
                  <select id="run-format" bind:value={runFormat} class="input-field mt-1.5 w-full"><option value="">Unspecified</option><option value="hardcover">Hardcover</option><option value="paperback">Paperback</option><option value="ebook">Ebook</option><option value="audiobook">Audiobook</option>{#if runFormat && !['hardcover', 'paperback', 'ebook', 'audiobook'].includes(runFormat)}<option value={runFormat}>{runFormat}</option>{/if}</select>
                </div>
              </div>
              <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div>
                  <label for="run-start" class="field-label">Started</label>
                  <div class="mt-1.5 flex items-center gap-2">
                    <input id="run-start" type="date" bind:value={runStart} class="input-field font-mono-meta min-w-0 flex-1" />
                    <button type="button" onclick={() => (runStart = localDateString())} aria-label="Set Started to today" class="btn-quiet min-h-11 min-w-11 shrink-0 text-xs" style="color: var(--pine-ink);">Today</button>
                  </div>
                </div>
                <div>
                  <label for="run-finish" class="field-label">Finished</label>
                  <div class="mt-1.5 flex items-center gap-2">
                    <input id="run-finish" type="date" bind:value={runFinish} class="input-field font-mono-meta min-w-0 flex-1" />
                    <button type="button" onclick={() => (runFinish = localDateString())} aria-label="Set Finished to today" class="btn-quiet min-h-11 min-w-11 shrink-0 text-xs" style="color: var(--pine-ink);">Today</button>
                  </div>
                </div>
              </div>
              <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div>
                  <label for="run-hours" class="field-label">Listening hours</label>
                  <input id="run-hours" type="number" min="0" bind:value={runHours} class="input-field font-mono-meta mt-1.5 w-full" />
                </div>
                <div>
                  <label for="run-minutes" class="field-label">Listening minutes</label>
                  <input id="run-minutes" type="number" min="0" bind:value={runMinutes} class="input-field font-mono-meta mt-1.5 w-full" />
                </div>
              </div>
              <div class="pt-1">
                <button type="submit" class="btn-primary">Save read run</button>
              </div>
            </form>
          {/if}
          {#if detail.read_runs.length === 0}
            <p class="text-xs" style="color: var(--ink-faint);">No reading sessions logged yet.</p>
          {:else}
            <ul class="divide-y" style="border-color: var(--border);">
              {#each detail.read_runs as run}
                <li class="flex items-center justify-between gap-2 py-2 text-xs">
                  <div class="font-mono-meta">
                    <span class="capitalize font-sans font-medium" style="color: var(--ink);">{run.status}</span>
                    {#if !run.started_at && !run.finished_at}
                      <span class="font-sans" style="color: var(--ink-muted);"> · Undated</span>
                    {:else}
                      <span style="color: var(--ink-muted);"> · {run.started_at || '…'} → {run.finished_at || 'present'}</span>
                    {/if}
                    {#if run.format}<span style="color: var(--ink-faint);"> ({run.format})</span>{/if}{#if run.duration_seconds} · {formatDuration(run.duration_seconds)}{/if}
                  </div>
                  <div class="flex shrink-0 items-center gap-2">
                    <button type="button" class="btn-quiet text-xs" onclick={() => editRun(run)}>Edit</button>
                    <button type="button" onclick={() => deleteRun(run)} class="btn-quiet text-xs" style="color: var(--danger);" aria-label="Delete {run.status} read">Delete</button>
                  </div>
                </li>
              {/each}
            </ul>
          {/if}
        </section>

        <!-- Editions / ISBNs -->
        {#if detail.editions.length > 0}
          <section class="mt-6 border-t pt-5" style="border-color: var(--border);">
            <h3 class="subsection-heading mb-2.5">Editions</h3>
            <ul class="divide-y text-xs font-mono-meta" style="border-color: var(--border); color: var(--ink-muted);">
              {#each detail.editions as ed}
                <li class="flex flex-wrap items-start justify-between gap-2 py-2" style="border-color: var(--border);">
                  <div class="min-w-0 pt-1.5">
                    <span class="select-all tabular-nums" style={ed.isbn13 || ed.isbn10 ? 'color: var(--ink-body);' : ''}>
                      {ed.isbn13 ? formatISBN(ed.isbn13) : ed.isbn10 ? formatISBN(ed.isbn10) : ed.asin || 'No ISBN'}
                    </span>
                    {#if ed.format && ed.format !== 'unknown'} · {ed.format}{/if}
                    {#if ed.publisher} · {ed.publisher}{/if}
                  </div>
                </li>
              {/each}
            </ul>
          </section>
        {/if}

        <div class="mt-8 border-t pt-4" style="border-color: var(--border);">
          <button type="button" onclick={deleteWork} class="btn-quiet" style="color: var(--danger);">
            Delete book from library
          </button>
        </div>
      {/if}
      </div>
    </aside>
  </div>
{/if}

{#if detail && prompt}
  {#key `${detail.id}:${prompt}:${promptMode}`}
    <WrapUpSheet
      status={prompt}
      mode={promptMode}
      title={detail.title}
      rating={s.rating}
      reflection={detail.user_book.reflection ?? ''}
      impression={detail.user_book.impression}
      onsave={finishPrompt}
      onskip={closePrompt}
    />
  {/key}
{/if}
