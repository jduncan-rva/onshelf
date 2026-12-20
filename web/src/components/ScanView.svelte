<script lang="ts">
  import { onDestroy } from 'svelte';
  import BookCover from './BookCover.svelte';
  import OfflineVerdict from './OfflineVerdict.svelte';
  import { api } from '../lib/api';
  import { formatISBN, formatRating, statusLabel, verdictActionHint, verdictTone } from '../lib/format.mjs';
  import { CHECK_TIMEOUT_MS, isConnectivityFailure, searchSnapshot } from '../lib/offline.mjs';
  import type { CheckResult, OfflineMatch, OfflineSnapshot, WorkDetail } from '../lib/types';

  interface Props {
    onSelectWork: (id: string) => void;
    onLibraryChanged: () => void;
    /** The current user's unexpired offline snapshot, or null. */
    snapshot: OfflineSnapshot | null;
    /** Read-only cached mode: never call the server. */
    cachedOnly?: boolean;
  }
  let { onSelectWork, onLibraryChanged, snapshot, cachedOnly = false }: Props = $props();

  let mode = $state<'check' | 'ingest'>('check');
  let query = $state('');
  let checking = $state(false);
  let result = $state<CheckResult | null>(null);
  let error = $state('');
  let notice = $state('');
  let local = $state.raw<{ match: OfflineMatch; syncedAt: number; reason: string } | null>(null);

  $effect(() => {
    if (!snapshot) local = null;
  });

  function checkLocally(q: string, reason: string) {
    if (!snapshot) return false;
    result = null;
    local = { match: searchSnapshot(snapshot, q), syncedAt: snapshot.synced_at, reason };
    return true;
  }

  let scanning = $state(false);
  let videoEl = $state<HTMLVideoElement | null>(null);
  let stream: MediaStream | null = null;
  let scanStop = false;
  let lastScanned = '';

  async function runCheck(qOverride?: string) {
    const q = (qOverride ?? query).trim();
    if (!q) return;
    query = q;
    checking = true;
    error = '';
    notice = '';
    try {
      if (cachedOnly) {
        if (!checkLocally(q, '')) error = 'No offline library is available on this device.';
        return;
      }
      const res = await api<CheckResult>(`/api/v1/check?q=${encodeURIComponent(q)}`, {
        signal: AbortSignal.timeout(CHECK_TIMEOUT_MS)
      });
      result = res;
      local = null;
      if (mode === 'ingest' && res.verdict === 'not_in_library') {
        await addFromResult(true, 'none');
      }
    } catch (err) {
      if (!(isConnectivityFailure(err) && checkLocally(q, "Couldn't reach OnShelf.")))
        error = err instanceof Error ? err.message : 'Check failed';
    } finally {
      checking = false;
    }
  }

  async function addFromResult(owned: boolean, status: 'tbr' | 'reading' | 'read' | 'none') {
    if (!result) return;
    error = '';
    try {
      if (result.work) {
        if (owned && !result.work.owned) {
          await api(`/api/v1/works/${result.work.id}/copies`, {
            method: 'POST',
            body: JSON.stringify({ format: 'paperback', quantity: 1 })
          });
        }
        if (status !== 'none') {
          await api(`/api/v1/works/${result.work.id}/user-state`, {
            method: 'PUT',
            body: JSON.stringify({ status })
          });
        }
        notice = owned ? 'Marked owned' : `Updated status to ${statusLabel(status)}`;
      } else {
        const c = result.candidate;
        await api<WorkDetail>('/api/v1/works', {
          method: 'POST',
          body: JSON.stringify({
            title: c?.title || result.query,
            authors: c?.authors ?? [],
            description: c?.description ?? '',
            first_published_year: c?.first_published_year,
            openlibrary_work_key: c?.openlibrary_work_key ?? '',
            isbn: c?.isbn13 || c?.isbn10 || result.query,
            format: c?.format || 'paperback',
            page_count: c?.page_count,
            cover_source_url: c?.cover_url ?? '',
            series_name: c?.series_name ?? '',
            series_position: c?.series_position,
            owned,
            status
          })
        });
        notice = owned ? 'Added to shelf' : `Added to ${statusLabel(status)}`;
      }
      onLibraryChanged();
      result = await api<CheckResult>(`/api/v1/check?q=${encodeURIComponent(result.query)}`);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Action failed';
    }
  }

  async function startCamera() {
    error = '';
    try {
      stream = await navigator.mediaDevices.getUserMedia({ video: { facingMode: 'environment' } });
      scanning = true;
      scanStop = false;
      await new Promise((r) => setTimeout(r, 50));
      if (!videoEl) return;
      videoEl.srcObject = stream;
      await videoEl.play();

      const Detector = (window as unknown as { BarcodeDetector?: new (opts: { formats: string[] }) => { detect: (el: HTMLVideoElement) => Promise<{ rawValue: string }[]> } }).BarcodeDetector;
      if (Detector) {
        const detector = new Detector({ formats: ['ean_13', 'ean_8', 'upc_a'] });
        const tick = async () => {
          if (scanStop || !videoEl) return;
          try {
            const codes = await detector.detect(videoEl);
            if (codes[0]?.rawValue && codes[0].rawValue !== lastScanned) {
              lastScanned = codes[0].rawValue;
              await runCheck(codes[0].rawValue);
              if (mode === 'check') stopCamera();
            }
          } catch {
            // ignore transient frame errors
          }
          if (!scanStop) requestAnimationFrame(tick);
        };
        requestAnimationFrame(tick);
      } else {
        const { BrowserMultiFormatReader } = await import('@zxing/browser');
        const reader = new BrowserMultiFormatReader();
        const controls = await reader.decodeFromVideoElement(videoEl, (res) => {
          if (scanStop) {
            controls.stop();
            return;
          }
          const txt = res?.getText();
          if (txt && txt !== lastScanned) {
            lastScanned = txt;
            void runCheck(txt);
            if (mode === 'check') {
              controls.stop();
              stopCamera();
            }
          }
        });
      }
    } catch (err) {
      error = err instanceof Error ? err.message : 'Camera access unavailable — enter an ISBN or title manually.';
      stopCamera();
    }
  }

  function stopCamera() {
    scanStop = true;
    scanning = false;
    lastScanned = '';
    if (stream) {
      for (const t of stream.getTracks()) t.stop();
      stream = null;
    }
  }

  onDestroy(stopCamera);

  function verdictPalette(v: CheckResult['verdict']) {
    const tone = verdictTone(v);
    if (tone === 'pine') return 'background-color: var(--pine-soft); border-color: color-mix(in oklch, var(--pine) 45%, transparent); color: var(--pine-ink);';
    if (tone === 'brass') return 'background-color: var(--brass-soft); border-color: color-mix(in oklch, var(--brass) 45%, transparent); color: var(--brass-ink);';
    if (tone === 'read') return 'background-color: var(--read-soft); border-color: color-mix(in oklch, var(--read) 45%, transparent); color: var(--read);';
    return 'background-color: var(--panel); border-color: var(--border-strong); color: var(--ink);';
  }
</script>

<div class="mx-auto max-w-3xl space-y-6">
  <header class="flex flex-wrap items-end justify-between gap-4">
    <div>
      <h1 class="font-serif-editorial text-3xl font-semibold tracking-tight" style="color: var(--ink);">
        Scan & Check
      </h1>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">
        {cachedOnly
          ? 'Offline — checks the library saved on this device at your last sync. Read-only.'
          : 'Instant bookstore verdict — matches ISBNs and different editions of the same work.'}
      </p>
    </div>
    {#if !cachedOnly}
    <div class="flex rounded-xl border p-1" style="background-color: var(--panel); border-color: var(--border);">
      <button
        type="button"
        onclick={() => { mode = 'check'; }}
        class="rounded-lg px-3 py-1.5 text-xs font-semibold"
        style={mode === 'check' ? 'background-color: var(--surface); color: var(--ink); box-shadow: var(--shadow-card);' : 'color: var(--ink-muted);'}
      >
        Bookstore check
      </button>
      <button
        type="button"
        onclick={() => { mode = 'ingest'; }}
        class="rounded-lg px-3 py-1.5 text-xs font-semibold"
        style={mode === 'ingest' ? 'background-color: var(--surface); color: var(--ink); box-shadow: var(--shadow-card);' : 'color: var(--ink-muted);'}
      >
        Shelf ingest
      </button>
    </div>
    {/if}
  </header>

  <div class="rounded-2xl border p-5 space-y-4" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
    <form onsubmit={(e) => { e.preventDefault(); void runCheck(); }} class="flex flex-wrap gap-2.5">
      <input
        id="scan-query"
        name="q"
        type="text"
        aria-label="ISBN or title to check"
        bind:value={query}
        placeholder="Scan or enter ISBN (e.g. 9780441172719) or title…"
        class="input-field font-mono-meta min-w-[220px] flex-1 px-4 py-3 text-sm"
      />
      <button type="submit" disabled={checking} class="btn-primary rounded-xl px-5 py-3 text-sm font-semibold">
        {checking ? 'Checking…' : 'Check'}
      </button>
      <button
        type="button"
        onclick={() => { scanning ? stopCamera() : void startCamera(); }}
        class="btn-secondary flex items-center gap-2 rounded-xl px-4 py-3 text-sm font-medium"
      >
        <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7V5a2 2 0 0 1 2-2h2m10 0h2a2 2 0 0 1 2 2v2m0 10v2a2 2 0 0 1-2 2h-2M7 21H5a2 2 0 0 1-2-2v-2M7 8v8m4-8v8m3-8v8m3-8v8" /></svg>
        {scanning ? 'Stop camera' : 'Scan barcode'}
      </button>
    </form>

    {#if scanning}
      <div class="relative overflow-hidden rounded-xl border bg-black" style="border-color: var(--border-strong);">
        <!-- svelte-ignore a11y_media_has_caption -->
        <video bind:this={videoEl} playsinline class="max-h-72 w-full object-cover"></video>
        <div class="pointer-events-none absolute inset-x-10 top-1/2 h-0.5 -translate-y-1/2" style="background-color: var(--brass);"></div>
      </div>
    {/if}

    {#if error}
      <div class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{error}</div>
    {/if}
    {#if notice}
      <div class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--pine-soft); color: var(--pine-ink);">{notice}</div>
    {/if}
  </div>

  {#if local}
    <OfflineVerdict match={local.match} syncedAt={local.syncedAt} reason={local.reason} />
  {/if}

  <!-- Verdict Card -->
  {#if result}
    <section
      class="overflow-hidden rounded-2xl border"
      style="background-color: var(--surface); border-color: var(--border-strong); box-shadow: var(--shadow-card);"
    >
      <div class="border-b px-6 py-4" style={verdictPalette(result.verdict)}>
        <div class="font-mono-meta text-[11px] uppercase tracking-wider opacity-80">
          Bookstore verdict · matched by {result.matched_by}
        </div>
        <div class="font-serif-editorial mt-1 text-2xl font-semibold">
          {result.headline}
        </div>
        <p class="mt-1 text-sm opacity-90">{verdictActionHint(result.verdict)}</p>
      </div>

      <div class="flex flex-col gap-5 p-6 sm:flex-row">
        <div class="w-28 shrink-0">
          {#if result.work}
            <BookCover title={result.work.title} author={result.work.authors[0]?.name ?? ''} coverUrl={result.work.cover_url} />
          {:else if result.candidate}
            <BookCover title={result.candidate.title} author={result.candidate.authors?.[0] ?? ''} coverUrl={result.candidate.cover_url ?? ''} />
          {:else}
            <BookCover title={result.query} />
          {/if}
        </div>

        <div class="min-w-0 flex-1 space-y-3">
          {#if result.work}
            <div>
              <h2 class="font-serif-editorial text-xl font-semibold" style="color: var(--ink);">{result.work.title}</h2>
              <p class="text-sm" style="color: var(--ink-muted);">{result.work.authors.map((a) => a.name).join(', ')}</p>
              {#if result.work.primary_isbn}
                <p class="font-mono-meta mt-1 text-xs" style="color: var(--ink-faint);">ISBN {formatISBN(result.work.primary_isbn)}</p>
              {/if}
              {#if result.work.user_rating}
                <p class="font-mono-meta mt-1 text-xs font-semibold" style="color: var(--brass-ink);">Your rating: ★ {formatRating(result.work.user_rating)}</p>
              {/if}
            </div>
            <div class="flex flex-wrap gap-2 pt-1">
              <button type="button" onclick={() => onSelectWork(result!.work!.id)} class="btn-secondary rounded-lg px-3.5 py-2 text-xs font-semibold">
                Open record
              </button>
              {#if !result.work.owned}
                <button type="button" onclick={() => addFromResult(true, result!.work!.user_status === 'none' ? 'tbr' : result!.work!.user_status as 'tbr' | 'reading' | 'read')} class="btn-primary rounded-lg px-3.5 py-2 text-xs font-semibold">
                  Mark owned
                </button>
              {/if}
              {#if result.work.user_status !== 'tbr'}
                <button type="button" onclick={() => addFromResult(false, 'tbr')} class="btn-secondary rounded-lg px-3.5 py-2 text-xs font-medium">
                  Add to TBR
                </button>
              {/if}
              {#if result.work.user_status !== 'reading'}
                <button type="button" onclick={() => addFromResult(false, 'reading')} class="btn-secondary rounded-lg px-3.5 py-2 text-xs font-medium">
                  Start reading
                </button>
              {/if}
            </div>
          {:else}
            <div>
              <h2 class="font-serif-editorial text-xl font-semibold" style="color: var(--ink);">
                {result.candidate?.title ?? result.query}
              </h2>
              <p class="text-sm" style="color: var(--ink-muted);">
                {result.candidate?.authors?.join(', ') || 'No matching catalog metadata found'}
              </p>
            </div>
            <div class="flex flex-wrap gap-2 pt-1">
              <button type="button" onclick={() => addFromResult(true, 'tbr')} class="btn-primary rounded-lg px-3.5 py-2 text-xs font-semibold">
                Buy & mark owned
              </button>
              <button type="button" onclick={() => addFromResult(false, 'tbr')} class="btn-secondary rounded-lg px-3.5 py-2 text-xs font-medium">
                Add to TBR
              </button>
            </div>
          {/if}
        </div>
      </div>
    </section>
  {/if}
</div>
