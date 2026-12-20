<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import ScanResultSheet from './ScanResultSheet.svelte';
  import { api } from '../lib/api';
  import { computeWorkVerdict } from '../lib/book_workflows.mjs';
  import { feedback } from '../lib/feedback.mjs';
  import { CHECK_TIMEOUT_MS, isConnectivityFailure, searchSnapshot } from '../lib/offline.mjs';
  import {
    canDetect,
    classifyCameraError,
    createScanState,
    markStreamStarted,
    pauseDetection,
    planAddToLibrary,
    planAddToTBR,
    resumeDetection,
    setCameraStatus,
    stopStreamState,
    tryLockBarcode
  } from '../lib/scan.mjs';
  import type { CheckResult, OfflineMatch, OfflineSnapshot, WorkDetail, WorkSummary } from '../lib/types';

  type DetectorInstance = { detect: (el: HTMLVideoElement) => Promise<{ rawValue: string }[]> };
  type DetectorCtor = new (opts: { formats: string[] }) => DetectorInstance;
  type ZxingControls = { stop: () => void };

  interface Props {
    onSelectWork: (id: string) => void;
    onLibraryChanged: () => void;
    /** The current user's unexpired offline snapshot, or null. */
    snapshot: OfflineSnapshot | null;
    /** Read-only cached mode: never call the server. */
    cachedOnly?: boolean;
  }
  let { onSelectWork, onLibraryChanged, snapshot, cachedOnly = false }: Props = $props();

  let query = $state('');
  let scanState = $state(createScanState());
  let cameraMessage = $state('');

  let sheetOpen = $state(false);
  let checking = $state(false);
  let busy = $state(false);
  let sheetError = $state('');
  let result = $state<CheckResult | null>(null);
  let local = $state.raw<{ match: OfflineMatch; syncedAt: number; reason: string } | null>(null);

  let videoEl = $state<HTMLVideoElement | null>(null);
  let stream: MediaStream | null = null;
  let barcodeDetector: DetectorInstance | null = null;
  let zxingControls: ZxingControls | null = null;
  let rafId = 0;
  let detectLoopToken = 0;
  let requestSeq = 0;
  let startingCamera = false;
  let destroyed = false;
  let permissionStatus: PermissionStatus | null = null;

  $effect(() => {
    if (!snapshot) local = null;
  });

  function snapshotResult(q: string, reason: string) {
    if (!snapshot) return null;
    return { match: searchSnapshot(snapshot, q), syncedAt: snapshot.synced_at, reason };
  }

  function handleBarcodeDetected(rawValue: string) {
    const locked = tryLockBarcode(scanState, rawValue, Date.now());
    if (!locked.accepted) return;
    scanState = locked.state;
    cancelDetectLoop();
    void runCheck(locked.code);
  }

  function cancelDetectLoop() {
    detectLoopToken++;
    if (rafId) {
      cancelAnimationFrame(rafId);
      rafId = 0;
    }
  }

  function scheduleBarcodeDetector() {
    if (!barcodeDetector || !videoEl || !canDetect(scanState) || destroyed) return;
    cancelDetectLoop();
    const token = detectLoopToken;
    const detector = barcodeDetector;
    const tick = async () => {
      if (destroyed || token !== detectLoopToken || !canDetect(scanState) || !videoEl) return;
      try {
        const codes = await detector.detect(videoEl);
        if (destroyed || token !== detectLoopToken || !canDetect(scanState)) return;
        const first = codes[0]?.rawValue;
        if (first) {
          handleBarcodeDetected(first);
          return;
        }
      } catch {
        // ignore transient frame decode errors
      }
      if (!destroyed && token === detectLoopToken && canDetect(scanState)) {
        rafId = requestAnimationFrame(tick);
      }
    };
    rafId = requestAnimationFrame(tick);
  }

  async function initDetector(activeStream: MediaStream) {
    if (!videoEl || destroyed || stream !== activeStream) return;
    const Detector = (window as unknown as { BarcodeDetector?: DetectorCtor }).BarcodeDetector;
    if (Detector) {
      try {
        barcodeDetector = new Detector({ formats: ['ean_13', 'ean_8', 'upc_a'] });
        scheduleBarcodeDetector();
        return;
      } catch {
        barcodeDetector = null;
      }
    }
    try {
      const { BrowserMultiFormatReader } = await import('@zxing/browser');
      if (destroyed || stream !== activeStream || !videoEl) return;
      const reader = new BrowserMultiFormatReader();
      const controls = await reader.decodeFromVideoElement(videoEl, (res) => {
        if (destroyed || stream !== activeStream) {
          try {
            controls.stop();
          } catch {
            // ignore teardown errors
          }
          return;
        }
        if (!canDetect(scanState)) return;
        const txt = res?.getText();
        if (txt) handleBarcodeDetected(txt);
      });
      if (destroyed || stream !== activeStream) {
        try {
          controls.stop();
        } catch {
          // ignore teardown errors
        }
        return;
      }
      zxingControls = controls;
    } catch (err) {
      if (destroyed || stream !== activeStream) return;
      cameraMessage = err instanceof Error ? err.message : 'Barcode reader could not start.';
      stopCamera();
      scanState = setCameraStatus(scanState, 'error');
    }
  }

  async function startCamera() {
    if (startingCamera || destroyed) return;
    if (scanState.streamActive && stream) {
      resumeStreamDetection();
      return;
    }
    if (typeof navigator === 'undefined' || !navigator.mediaDevices?.getUserMedia) {
      cameraMessage = 'Camera access is not available here. Use HTTPS or enter an ISBN or title below.';
      scanState = setCameraStatus(scanState, 'no-camera');
      return;
    }

    startingCamera = true;
    cameraMessage = '';
    try {
      const acquired = await navigator.mediaDevices.getUserMedia({
        video: { facingMode: { ideal: 'environment' } }
      });
      if (destroyed) {
        for (const t of acquired.getTracks()) t.stop();
        return;
      }
      stream = acquired;
      if (videoEl) {
        videoEl.srcObject = acquired;
        await videoEl.play();
      }
      if (destroyed || stream !== acquired) {
        for (const t of acquired.getTracks()) t.stop();
        if (videoEl && videoEl.srcObject === acquired) videoEl.srcObject = null;
        return;
      }
      scanState = markStreamStarted(scanState);
      await initDetector(acquired);
    } catch (err) {
      if (destroyed) return;
      const classified = classifyCameraError(err);
      cameraMessage = classified.message;
      stopCamera();
      scanState = setCameraStatus(scanState, classified.status);
    } finally {
      startingCamera = false;
    }
  }

  function resumeStreamDetection() {
    if (!scanState.streamActive || !stream) return;
    scanState = resumeDetection(scanState, Date.now());
    scheduleBarcodeDetector();
  }

  function stopCamera() {
    cancelDetectLoop();
    barcodeDetector = null;
    if (zxingControls) {
      try {
        zxingControls.stop();
      } catch {
        // ignore teardown errors
      }
      zxingControls = null;
    }
    if (stream) {
      for (const t of stream.getTracks()) t.stop();
      stream = null;
    }
    if (videoEl) {
      videoEl.srcObject = null;
    }
    scanState = stopStreamState(scanState);
  }

  async function detectCameraAvailability() {
    if (typeof navigator === 'undefined' || !navigator.mediaDevices?.getUserMedia) {
      cameraMessage = 'Camera access is not available here. Use HTTPS or enter an ISBN or title below.';
      scanState = setCameraStatus(scanState, 'no-camera');
      return;
    }

    scanState = setCameraStatus(scanState, 'checking');

    if (navigator.permissions?.query) {
      try {
        const perm = await navigator.permissions.query({ name: 'camera' as PermissionName });
        if (destroyed) return;
        permissionStatus = perm;
        perm.onchange = () => {
          if (destroyed) return;
          if (perm.state === 'denied') {
            stopCamera();
            cameraMessage = classifyCameraError({ name: 'NotAllowedError' }).message;
            scanState = setCameraStatus(scanState, 'denied');
          } else if (perm.state === 'granted' && !scanState.streamActive) {
            void startCamera();
          } else if (perm.state === 'prompt' && !scanState.streamActive) {
            cameraMessage = '';
            scanState = setCameraStatus(scanState, 'prompt');
          }
        };

        if (perm.state === 'granted') {
          await startCamera();
          return;
        }
        if (perm.state === 'denied') {
          cameraMessage = classifyCameraError({ name: 'NotAllowedError' }).message;
          scanState = setCameraStatus(scanState, 'denied');
          return;
        }
      } catch {
        // Permissions API doesn't support 'camera' in some browsers; fall through to device check.
      }
    }

    if (navigator.mediaDevices.enumerateDevices) {
      try {
        const devices = await navigator.mediaDevices.enumerateDevices();
        if (destroyed) return;
        const hasVideo = devices.some((d) => d.kind === 'videoinput');
        if (!hasVideo) {
          cameraMessage = classifyCameraError({ name: 'NotFoundError' }).message;
          scanState = setCameraStatus(scanState, 'no-camera');
          return;
        }
      } catch {
        // ignore enumerateDevices failures and show calm 1-tap start state
      }
    }

    if (!destroyed && !scanState.streamActive) {
      cameraMessage = '';
      scanState = setCameraStatus(scanState, 'prompt');
    }
  }

  onMount(() => {
    void detectCameraAvailability();
  });

  onDestroy(() => {
    destroyed = true;
    requestSeq++;
    if (permissionStatus) {
      permissionStatus.onchange = null;
      permissionStatus = null;
    }
    stopCamera();
  });

  async function runCheck(qOverride?: string) {
    const q = (qOverride ?? query).trim();
    if (!q) return;

    const seq = ++requestSeq;
    query = q;
    sheetError = '';
    result = null;
    sheetOpen = true;

    if (scanState.streamActive) {
      scanState = pauseDetection(scanState);
      cancelDetectLoop();
    }

    const snap = snapshotResult(q, '');
    if (cachedOnly) {
      checking = false;
      local = snap;
      if (!snap) sheetError = 'No offline library is available on this device.';
      return;
    }

    // Show local snapshot match immediately while online lookup resolves.
    // When the snapshot has no match, leave local null so skeletons display instead of a premature miss.
    local = snap && snap.match.matches.length > 0 ? snap : null;
    checking = true;

    try {
      const res = await api<CheckResult>(`/api/v1/check?q=${encodeURIComponent(q)}`, {
        signal: AbortSignal.timeout(CHECK_TIMEOUT_MS)
      });
      if (seq !== requestSeq) return;
      result = res;
      local = null;
    } catch (err) {
      if (seq !== requestSeq) return;
      if (isConnectivityFailure(err) && snapshot) {
        local = snapshotResult(q, "Couldn't reach OnShelf.");
      } else {
        sheetError = err instanceof Error ? err.message : 'Check failed';
        local = null;
      }
    } finally {
      if (seq === requestSeq) checking = false;
    }
  }

  async function selectMatch(match: WorkSummary) {
    if (cachedOnly) return;
    const seq = ++requestSeq;
    sheetError = '';
    checking = true;
    const existingMatches = result?.matches;
    try {
      const q = match.primary_isbn || `${match.title} ${match.authors.map((a) => a.name).join(' ')}`;
      const checked = await api<CheckResult>(`/api/v1/check?q=${encodeURIComponent(q)}`, {
        signal: AbortSignal.timeout(CHECK_TIMEOUT_MS)
      });
      if (seq !== requestSeq) return;
      if (checked.work?.id === match.id) {
        result = { ...checked, matches: existingMatches ?? checked.matches };
        return;
      }
      const work = await api<WorkDetail>(`/api/v1/works/${match.id}`);
      if (seq !== requestSeq) return;
      result = { query: q, matched_by: 'selection', work, matches: existingMatches, ...computeWorkVerdict(work) };
    } catch {
      if (seq !== requestSeq) return;
      try {
        const work = await api<WorkDetail>(`/api/v1/works/${match.id}`);
        if (seq !== requestSeq) return;
        result = { query: match.title, matched_by: 'selection', work, matches: existingMatches, ...computeWorkVerdict(work) };
      } catch (fallback) {
        if (seq === requestSeq) {
          sheetError = fallback instanceof Error ? fallback.message : 'Could not load selected match';
        }
      }
    } finally {
      if (seq === requestSeq) checking = false;
    }
  }

  async function executeWritePlan(
    plan: { kind: string; requests: { method: string; path: string; body: unknown }[]; toast: string } | null
  ) {
    if (!plan || !result || cachedOnly) return;
    const seq = ++requestSeq;
    const prevQuery = result.query;
    const existingWorkId = result.work?.id ?? '';
    const existingMatches = result.matches;
    busy = true;
    sheetError = '';
    try {
      let createdWork: WorkDetail | null = null;
      for (const req of plan.requests) {
        const res = await api<WorkDetail | void>(req.path, {
          method: req.method,
          body: JSON.stringify(req.body)
        });
        if (req.method === 'POST' && req.path === '/api/v1/works' && res) {
          createdWork = res;
        }
      }
      feedback.success(plan.toast);
      onLibraryChanged();

      if (seq !== requestSeq) return;
      const targetId = createdWork?.id || existingWorkId;
      try {
        const refreshed = await api<CheckResult>(`/api/v1/check?q=${encodeURIComponent(prevQuery)}`, {
          signal: AbortSignal.timeout(CHECK_TIMEOUT_MS)
        });
        if (seq !== requestSeq) return;
        if (!targetId || refreshed.work?.id === targetId) {
          result = existingMatches?.length ? { ...refreshed, matches: existingMatches } : refreshed;
          return;
        }
      } catch {
        // Fall through to direct work fetch below so the saved record still refreshes.
      }
      if (seq !== requestSeq) return;
      if (targetId) {
        const work = createdWork && createdWork.id === targetId
          ? createdWork
          : await api<WorkDetail>(`/api/v1/works/${targetId}`);
        if (seq !== requestSeq) return;
        result = {
          query: prevQuery,
          matched_by: 'selection',
          work,
          matches: existingMatches,
          ...computeWorkVerdict(work)
        };
      }
    } catch (err) {
      if (seq === requestSeq) {
        sheetError = err instanceof Error ? err.message : 'Could not save changes';
      }
    } finally {
      if (seq === requestSeq) busy = false;
    }
  }

  function handleAddToLibrary(opts: { format: 'paperback' | 'hardcover'; markRead: boolean }) {
    void executeWritePlan(planAddToLibrary(result, opts));
  }

  function handleAddToTBR(opts: { format: 'paperback' | 'hardcover' }) {
    void executeWritePlan(planAddToTBR(result, opts));
  }

  function dismissSheet() {
    requestSeq++;
    sheetOpen = false;
    checking = false;
    busy = false;
    sheetError = '';
    if (scanState.streamActive) {
      resumeStreamDetection();
    }
  }

  function handleOpenRecord(workId: string) {
    dismissSheet();
    onSelectWork(workId);
  }
</script>

<div class="mx-auto max-w-3xl space-y-5">
  <header>
    <h1 class="text-2xl font-semibold tracking-tight sm:text-3xl" style="color: var(--ink);">
      Scan & Check
    </h1>
    <p class="mt-1 text-sm" style="color: var(--ink-muted);">
      {cachedOnly
        ? 'Offline — checks the library saved on this device. Read-only.'
        : 'Scan a barcode or search by ISBN or title to check your shelf.'}
    </p>
  </header>

  <!-- Camera-first viewfinder (Tier 1 recessed container) -->
  <section
    aria-label="Barcode scanner viewfinder"
    class="relative aspect-[4/3] w-full max-h-[420px] overflow-hidden rounded-2xl border sm:aspect-[16/9]"
    style="background-color: var(--panel); border-color: {scanState.paused ? 'var(--brass)' : 'var(--border-strong)'};"
  >
    <!-- svelte-ignore a11y_media_has_caption -->
    <video
      bind:this={videoEl}
      playsinline
      muted
      autoplay
      class="h-full w-full object-cover transition-opacity duration-150 {scanState.streamActive ? 'opacity-100' : 'pointer-events-none opacity-0'}"
    ></video>

    {#if scanState.streamActive}
      {#if scanState.paused}
        <!-- Paused feedback while sheet is open -->
        <div class="absolute inset-0 flex flex-col items-center justify-center gap-3 bg-black/45 p-4 text-center">
          <div
            class="font-mono-meta inline-flex items-center gap-2 rounded-full border px-4 py-1.5 text-xs font-medium uppercase tracking-wider"
            style="background-color: var(--surface); border-color: var(--brass); color: var(--ink);"
          >
            <span class="h-2 w-2 rounded-full" style="background-color: var(--brass);" aria-hidden="true"></span>
            {scanState.lockedCode ? 'Paused · Barcode locked' : 'Paused · Viewing result'}
          </div>
          {#if !sheetOpen}
            <button
              type="button"
              onclick={resumeStreamDetection}
              class="btn-primary min-h-11 rounded-xl px-5 py-2.5 text-sm font-semibold"
            >
              Resume scanning
            </button>
          {/if}
        </div>
      {:else}
        <!-- Active scan reticle -->
        <div class="pointer-events-none absolute inset-0 flex items-center justify-center p-8" aria-hidden="true">
          <div class="relative h-32 w-full max-w-sm rounded-xl border border-dashed" style="border-color: color-mix(in oklch, var(--pine-on) 55%, transparent);">
            <div class="absolute inset-x-4 top-1/2 h-0.5 -translate-y-1/2" style="background-color: var(--brass);"></div>
          </div>
        </div>

        <div class="absolute inset-x-3 top-3 flex items-center justify-between gap-2">
          <span
            class="font-mono-meta inline-flex items-center gap-2 rounded-full border px-3 py-1 text-[11px] font-medium uppercase tracking-wider"
            style="background-color: color-mix(in oklch, var(--surface) 88%, transparent); border-color: var(--border); color: var(--ink);"
          >
            <span class="h-2 w-2 rounded-full" style="background-color: var(--pine);" aria-hidden="true"></span>
            Scanning
          </span>
          <button
            type="button"
            onclick={stopCamera}
            class="btn-secondary min-h-11 rounded-xl px-3.5 py-2 text-xs font-semibold"
          >
            Stop camera
          </button>
        </div>
      {/if}
    {:else}
      <!-- Calm inline state (checking / prompt / denied / no-camera / error) -->
      <div class="absolute inset-0 flex flex-col items-center justify-center gap-3 px-6 py-8 text-center">
        <div
          class="flex h-12 w-12 items-center justify-center rounded-full border"
          style="background-color: var(--bg); border-color: var(--border); color: {scanState.camera === 'denied' || scanState.camera === 'error' ? 'var(--danger)' : 'var(--pine-ink)'};"
          aria-hidden="true"
        >
          {#if scanState.camera === 'no-camera'}
            <svg class="h-6 w-6" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
              <path d="M3 3l18 18M15 10.5V8a2 2 0 0 0-2-2H8.5M10.5 18H5a2 2 0 0 1-2-2V9a2 2 0 0 1 1.1-1.8M21 7l-6 4.5v1L21 17V7z" />
            </svg>
          {:else if scanState.camera === 'denied'}
            <svg class="h-6 w-6" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
              <path d="M12 9v4m0 4h.01M10.3 3.9L1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0z" />
            </svg>
          {:else}
            <svg class="h-6 w-6" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
              <path d="M3 7V5a2 2 0 0 1 2-2h2m10 0h2a2 2 0 0 1 2 2v2m0 10v2a2 2 0 0 1-2 2h-2M7 21H5a2 2 0 0 1-2-2v-2M7 8v8m4-8v8m3-8v8m3-8v8" />
            </svg>
          {/if}
        </div>

        {#if scanState.camera === 'checking'}
          <p class="text-sm font-medium" style="color: var(--ink);">Checking camera…</p>
        {:else if scanState.camera === 'denied'}
          <div class="space-y-1">
            <p class="text-sm font-semibold" style="color: var(--ink);">Camera access is blocked</p>
            <p class="mx-auto max-w-sm text-xs leading-relaxed" style="color: var(--ink-muted);">
              {cameraMessage}
            </p>
          </div>
          <button
            type="button"
            onclick={() => void startCamera()}
            class="btn-secondary min-h-11 rounded-xl px-4 py-2 text-sm font-semibold"
          >
            Try again
          </button>
        {:else if scanState.camera === 'no-camera'}
          <div class="space-y-1">
            <p class="text-sm font-semibold" style="color: var(--ink);">No camera available</p>
            <p class="mx-auto max-w-sm text-xs leading-relaxed" style="color: var(--ink-muted);">
              {cameraMessage}
            </p>
          </div>
        {:else if scanState.camera === 'error'}
          <div class="space-y-1">
            <p class="text-sm font-semibold" style="color: var(--ink);">Camera couldn't start</p>
            <p class="mx-auto max-w-sm text-xs leading-relaxed" style="color: var(--ink-muted);">
              {cameraMessage}
            </p>
          </div>
          <button
            type="button"
            onclick={() => void startCamera()}
            class="btn-secondary min-h-11 rounded-xl px-4 py-2 text-sm font-semibold"
          >
            Try again
          </button>
        {:else}
          <div class="space-y-1">
            <p class="text-sm font-semibold" style="color: var(--ink);">Ready to scan barcodes</p>
            <p class="mx-auto max-w-sm text-xs leading-relaxed" style="color: var(--ink-muted);">
              Point at an ISBN barcode. The camera stays on between books.
            </p>
          </div>
          <button
            type="button"
            onclick={() => void startCamera()}
            class="btn-primary min-h-11 rounded-xl px-5 py-2.5 text-sm font-semibold"
          >
            Start camera
          </button>
        {/if}
      </div>
    {/if}
  </section>

  <!-- Manual ISBN / title entry bar -->
  <form
    onsubmit={(e) => {
      e.preventDefault();
      void runCheck();
    }}
    class="flex flex-wrap items-end gap-2.5 border-t pt-5"
    style="border-color: var(--border);"
  >
    <div class="min-w-[220px] flex-1">
      <label for="scan-manual-input" class="block text-sm font-medium" style="color: var(--ink);">
        ISBN or title
      </label>
      <input
        id="scan-manual-input"
        name="q"
        type="text"
        bind:value={query}
        placeholder="e.g. 9780441172719 or Dune"
        class="input-field font-mono-meta mt-1.5 min-h-11 w-full px-4 py-2.5 text-sm"
      />
    </div>
    <button
      type="submit"
      disabled={checking && !sheetOpen}
      class="btn-primary min-h-11 rounded-xl px-5 py-2.5 text-sm font-semibold"
    >
      Check
    </button>
  </form>
</div>

<ScanResultSheet
  open={sheetOpen}
  {query}
  loading={checking}
  {busy}
  error={sheetError}
  {result}
  {local}
  {cachedOnly}
  cameraActive={scanState.streamActive}
  onClose={dismissSheet}
  onSelectWork={handleOpenRecord}
  onSelectMatch={(m) => void selectMatch(m)}
  onAddToLibrary={handleAddToLibrary}
  onAddToTBR={handleAddToTBR}
/>
