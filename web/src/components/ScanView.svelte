<script lang="ts">
  import { onDestroy, onMount, untrack } from 'svelte';
  import ScanResultSheet from './ScanResultSheet.svelte';
  import { api } from '../lib/api';
  import { computeWorkVerdict } from '../lib/book_workflows.mjs';
  import { feedback } from '../lib/feedback.mjs';
  import { SHORT_LINK_NOTICE, isKindleProvider, isValidKindleASIN, normalizeKindleASIN, parseLookupInput } from '../lib/kindle.mjs';
  import { CHECK_TIMEOUT_MS, isConnectivityFailure, searchSnapshot } from '../lib/offline.mjs';
  import { stepIncomingScanQuery } from '../lib/route.mjs';
  import {
    canDetect,
    classifyCameraError,
    createScanState,
    executeWriteRequests,
    markStreamStarted,
    pauseDetection,
    planAddToLibrary,
    planAddToTBR,
    refreshAfterWrite,
    resolveSelectedCheckMatch,
    resumeDetection,
    selectCheckCandidate,
    setCameraStatus,
    shouldContinueDetectLoop,
    stopStreamState,
    tryLockBarcode
  } from '../lib/scan.mjs';
  import type { CheckResult, OfflineMatch, OfflineSnapshot, WorkDetail, WorkSummary } from '../lib/types';

  type DetectorInstance = { detect: (el: HTMLVideoElement) => Promise<{ rawValue: string }[]> };
  type DetectorCtor = new (opts: { formats: string[] }) => DetectorInstance;
  type ZxingControls = { stop: () => void };
  type ZxingReader = {
    decodeFromVideoElement: (
      el: HTMLVideoElement,
      cb: (res: { getText: () => string } | undefined) => void
    ) => Promise<ZxingControls>;
  };

  interface Props {
    onSelectWork: (id: string) => void;
    onLibraryChanged: () => void;
    /** The current user's unexpired offline snapshot, or null. */
    snapshot: OfflineSnapshot | null;
    /** Read-only cached mode: never call the server. */
    cachedOnly?: boolean;
    onOpenAdd?: () => void;
    /** External overlay pause (for example, BookDetailDrawer open over ScanView). */
    paused?: boolean;
    /** Incoming URL query (`/scan?q=...`) to pre-fill and auto-check once per distinct value. */
    initialQuery?: string;
  }
  let { onSelectWork, onLibraryChanged, snapshot, cachedOnly = false, paused = false, initialQuery = '', onOpenAdd }: Props = $props();

  let query = $state('');
  let scanState = $state(createScanState());
  let cameraMessage = $state('');

  let sheetOpen = $state(false);
  let checking = $state(false);
  let busy = $state(false);
  let sheetError = $state('');
  let shortLinkNotice = $state('');
  let pendingAsin = $state('');
  let result = $state<CheckResult | null>(null);
  let selectedCandidateIdx = $state(0);
  let local = $state.raw<{ match: OfflineMatch; syncedAt: number; reason: string } | null>(null);

  let videoEl = $state<HTMLVideoElement | null>(null);
  let stream: MediaStream | null = null;
  let barcodeDetector: DetectorInstance | null = null;
  let zxingReader: ZxingReader | null = null;
  let zxingControls: ZxingControls | null = null;
  let rafId = 0;
  let detectLoopToken = 0;
  let zxingLoopToken = 0;
  let requestSeq = 0;
  let startingCamera = false;
  let destroyed = false;
  let permissionStatus: PermissionStatus | null = null;
  let prevExternalPaused = false;
  let incomingState = { filled: '', executed: '' };

  $effect(() => {
    if (!snapshot) local = null;
  });

  // Pre-fill each distinct incoming URL query and run it once when Scan is not paused
  // (including after closing Book Detail on a reloaded `/scan?q=...&book=...`), without
  // repeating on unrelated re-renders, paused toggles after execution, or identical updates.
  $effect(() => {
    const step = stepIncomingScanQuery(incomingState, initialQuery, paused);
    incomingState = step.state;
    if (!step.fill && !step.run) return;
    untrack(() => {
      if (step.fill) query = step.query;
      if (step.run) void runCheck(step.query);
    });
  });

  // Pause actual decoding when an external overlay (BookDetailDrawer) covers ScanView,
  // and resume on the warm stream once no overlay remains open.
  $effect(() => {
    const extPaused = paused;
    if (extPaused === prevExternalPaused) return;
    prevExternalPaused = extPaused;
    untrack(() => {
      if (!scanState.streamActive) return;
      if (extPaused) {
        scanState = pauseDetection(scanState);
        pauseDecoding();
      } else if (!sheetOpen) {
        resumeStreamDetection();
      }
    });
  });

  function snapshotResult(q: string, reason: string) {
    if (!snapshot) return null;
    return { match: searchSnapshot(snapshot, q), syncedAt: snapshot.synced_at, reason };
  }

  function handleBarcodeDetected(rawValue: string): boolean {
    const locked = tryLockBarcode(scanState, rawValue, Date.now());
    if (!locked.accepted) return false;
    scanState = locked.state;
    pauseDecoding();
    void runCheck(locked.code);
    return true;
  }

  function cancelDetectLoop() {
    detectLoopToken++;
    if (rafId) {
      cancelAnimationFrame(rafId);
      rafId = 0;
    }
  }

  function stopZxingLoop() {
    zxingLoopToken++;
    if (zxingControls) {
      try {
        zxingControls.stop();
      } catch {
        // ignore teardown errors
      }
      zxingControls = null;
    }
  }

  // Stops frame decoding on both BarcodeDetector and ZXing without releasing the warm stream.
  function pauseDecoding() {
    cancelDetectLoop();
    stopZxingLoop();
  }

  function scheduleBarcodeDetector() {
    if (!barcodeDetector || !videoEl || !canDetect(scanState) || destroyed) return;
    cancelDetectLoop();
    const token = detectLoopToken;
    const detector = barcodeDetector;
    const tick = async () => {
      if (destroyed || token !== detectLoopToken || !canDetect(scanState) || !videoEl) return;
      let lockAccepted = false;
      try {
        const codes = await detector.detect(videoEl);
        if (destroyed || token !== detectLoopToken || !canDetect(scanState)) return;
        const first = codes[0]?.rawValue;
        if (first) {
          lockAccepted = handleBarcodeDetected(first);
        }
      } catch {
        // ignore transient frame decode errors
      }
      if (
        shouldContinueDetectLoop({
          destroyed,
          tokenMatches: token === detectLoopToken,
          detectEnabled: canDetect(scanState),
          lockAccepted
        })
      ) {
        rafId = requestAnimationFrame(tick);
      }
    };
    rafId = requestAnimationFrame(tick);
  }

  async function startZxingLoop(activeStream: MediaStream) {
    if (destroyed || stream !== activeStream || !videoEl || !canDetect(scanState) || zxingControls) return;
    const token = ++zxingLoopToken;
    try {
      if (!zxingReader) {
        const { BrowserMultiFormatReader } = await import('@zxing/browser');
        if (destroyed || stream !== activeStream || !videoEl || token !== zxingLoopToken || !canDetect(scanState)) {
          return;
        }
        zxingReader = new BrowserMultiFormatReader();
      }
      const controls = await zxingReader.decodeFromVideoElement(videoEl, (res) => {
        if (destroyed || stream !== activeStream || token !== zxingLoopToken) {
          try {
            controls.stop();
          } catch {
            // ignore teardown errors
          }
          return;
        }
        if (!canDetect(scanState)) {
          stopZxingLoop();
          return;
        }
        const txt = res?.getText();
        if (txt) handleBarcodeDetected(txt);
      });
      if (destroyed || stream !== activeStream || token !== zxingLoopToken || !canDetect(scanState)) {
        try {
          controls.stop();
        } catch {
          // ignore teardown errors
        }
        return;
      }
      zxingControls = controls;
    } catch (err) {
      if (destroyed || stream !== activeStream || token !== zxingLoopToken) return;
      cameraMessage = err instanceof Error ? err.message : 'Barcode reader could not start.';
      stopCamera();
      scanState = setCameraStatus(scanState, 'error');
    }
  }

  async function startDecoding(activeStream: MediaStream) {
    if (!videoEl || destroyed || stream !== activeStream || !canDetect(scanState)) return;
    if (barcodeDetector) {
      scheduleBarcodeDetector();
      return;
    }
    const Detector = (window as unknown as { BarcodeDetector?: DetectorCtor }).BarcodeDetector;
    if (Detector && !zxingReader) {
      try {
        barcodeDetector = new Detector({ formats: ['ean_13', 'ean_8', 'upc_a'] });
        scheduleBarcodeDetector();
        return;
      } catch {
        barcodeDetector = null;
      }
    }
    await startZxingLoop(activeStream);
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
      if (sheetOpen || paused) {
        scanState = pauseDetection(scanState);
        return;
      }
      await startDecoding(acquired);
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
    if (!scanState.streamActive || !stream || sheetOpen || paused) return;
    scanState = resumeDetection(scanState, Date.now());
    void startDecoding(stream);
  }

  function stopCamera() {
    pauseDecoding();
    barcodeDetector = null;
    zxingReader = null;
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

  async function runCheck(qOverride?: string, opts?: { pendingAsin?: string }) {
    const q = (qOverride ?? query).trim();
    if (!q) return;

    const parsed = parseLookupInput(q);
    if (parsed.kind === 'short_link') {
      requestSeq++;
      checking = false;
      busy = false;
      sheetOpen = false;
      result = null;
      local = null;
      sheetError = '';
      pendingAsin = '';
      shortLinkNotice = parsed.notice || SHORT_LINK_NOTICE;
      return;
    }
    shortLinkNotice = '';

    const requestedPending = opts?.pendingAsin ? normalizeKindleASIN(opts.pendingAsin) : '';
    if (parsed.asin) {
      pendingAsin = '';
    } else if (requestedPending && isValidKindleASIN(requestedPending) && (parsed.kind === 'text' || parsed.kind === 'kindle_share')) {
      pendingAsin = requestedPending;
    } else {
      pendingAsin = '';
    }

    const seq = ++requestSeq;
    query = q;
    sheetError = '';
    result = null;
    selectedCandidateIdx = 0;
    sheetOpen = true;

    if (scanState.streamActive) {
      scanState = pauseDetection(scanState);
      pauseDecoding();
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
    selectedCandidateIdx = 0;
    checking = true;
    const existingMatches = result?.matches;
    try {
      const q = match.primary_isbn || `${match.title} ${match.authors.map((a) => a.name).join(' ')}`;
      const checked = await api<CheckResult>(`/api/v1/check?q=${encodeURIComponent(q)}`, {
        signal: AbortSignal.timeout(CHECK_TIMEOUT_MS)
      });
      if (seq !== requestSeq) return;
      const resolved = resolveSelectedCheckMatch(checked, match.id, existingMatches);
      if (resolved) {
        result = resolved;
        return;
      }
      const work = await api<WorkDetail>(`/api/v1/works/${encodeURIComponent(match.id)}`);
      if (seq !== requestSeq) return;
      result = { query: q, matched_by: 'selection', work, matches: existingMatches, ...computeWorkVerdict(work) };
    } catch {
      if (seq !== requestSeq) return;
      try {
        const work = await api<WorkDetail>(`/api/v1/works/${encodeURIComponent(match.id)}`);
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

  function selectCandidate(index: number) {
    if (cachedOnly || checking || busy || !result?.candidates?.[index]) return;
    requestSeq++;
    sheetError = '';
    selectedCandidateIdx = index;
    result = selectCheckCandidate(result, index);
  }

  async function executeWritePlan(
    plan: { kind: string; requests: { method: string; path: string; body: unknown }[]; toast: string } | null
  ) {
    if (!plan || !result || cachedOnly || checking || busy) return;
    const seq = ++requestSeq;
    const prevQuery = result.query;
    const existingMatches = result.matches;
    const existingCandidates = result.candidates;
    const candidateIdx = selectedCandidateIdx;
    busy = true;
    sheetError = '';
    try {
      const outcome = await executeWriteRequests(plan, {
        result,
        candidateIndex: candidateIdx,
        callApi: (req: { method: string; path: string; body: unknown }) =>
          api<WorkDetail | void>(req.path, {
            method: req.method,
            body: JSON.stringify(req.body)
          })
      });

      if (outcome.committedCount > 0) {
        onLibraryChanged();
        const savedKindle = plan.requests.some((req) => isKindleProvider((req.body as { provider?: string })?.provider));
        if (savedKindle) pendingAsin = '';
      }

      if (seq !== requestSeq) return;

      // Immediately reflect all committed mutations so partial success or refresh failure
      // cannot leave a stale unowned verdict or allow duplicate Add to library retries.
      result = outcome.result;
      if (outcome.ok) {
        feedback.success(outcome.toast);
      } else {
        sheetError = outcome.error;
      }

      if (outcome.committedCount === 0) return;

      const refreshed = await refreshAfterWrite(outcome, {
        query: prevQuery,
        matches: existingMatches,
        candidates: existingCandidates,
        candidateIndex: candidateIdx,
        fetchCheck: (q: string) =>
          api<CheckResult>(`/api/v1/check?q=${encodeURIComponent(q)}`, {
            signal: AbortSignal.timeout(CHECK_TIMEOUT_MS)
          }),
        fetchWork: (id: string) => api<WorkDetail>(`/api/v1/works/${encodeURIComponent(id)}`)
      });
      if (seq !== requestSeq) return;
      if (refreshed.ok) {
        result = refreshed.result;
      } else if (!sheetError) {
        sheetError = refreshed.error;
      }
    } finally {
      if (seq === requestSeq) busy = false;
    }
  }

  function handleAddToLibrary(opts: { format: 'paperback' | 'hardcover' | 'kindle'; markRead: boolean }) {
    void executeWritePlan(planAddToLibrary(result, { ...opts, pendingAsin }));
  }

  function handleAddToTBR(opts: { format: 'paperback' | 'hardcover' | 'kindle' }) {
    void executeWritePlan(planAddToTBR(result, opts));
  }

  function handleSearchTitleWithAsin(titleQuery: string, asin: string) {
    void runCheck(titleQuery, { pendingAsin: asin });
  }

  function dismissSheet(allowResume = true) {
    requestSeq++;
    sheetOpen = false;
    checking = false;
    busy = false;
    sheetError = '';
    pendingAsin = '';
    if (allowResume && !paused && scanState.streamActive) {
      resumeStreamDetection();
    } else if (scanState.streamActive) {
      scanState = pauseDetection(scanState);
      pauseDecoding();
    }
  }

  function handleOpenRecord(workId: string) {
    if (checking || busy) return;
    dismissSheet(false);
    onSelectWork(workId);
  }
</script>

<div class="mx-auto max-w-3xl space-y-5">
  <header class="page-header">
    <div>
      <h1 class="page-title sr-only md:not-sr-only">
        Scan &amp; Check
      </h1>
      <p class="page-subtitle md:mt-1">
        {cachedOnly
          ? 'Offline — checks the library saved on this device. Read-only.'
          : 'Look up an ISBN, ASIN, link, or title, or scan a barcode below.'}
      </p>
    </div>
  </header>

  <!-- Manual ISBN / ASIN / link / title entry bar (always above the fold; textarea preserves pasted newlines) -->
  <form
    onsubmit={(e) => {
      e.preventDefault();
      void runCheck();
    }}
    class="flex flex-wrap items-end gap-2.5"
  >
    <div class="min-w-[200px] flex-1">
      <label for="scan-manual-input" class="field-label mb-1">
        Title, author, ISBN, ASIN, or Amazon link
      </label>
      <textarea
        id="scan-manual-input"
        name="q"
        rows="1"
        bind:value={query}
        enterkeyhint="search"
        aria-describedby="scan-manual-help"
        oninput={() => { if (shortLinkNotice) shortLinkNotice = ''; }}
        onkeydown={(e) => {
          if (e.key === 'Enter' && !e.shiftKey) {
            e.preventDefault();
            void runCheck();
          }
        }}
        placeholder="e.g. Dune, 9780441172719, B08N5WRWNW, or a Kindle link"
        class="input-field font-mono-meta mt-1 max-h-36 min-h-11 w-full resize-none leading-snug md:min-h-9"
      ></textarea>
      <p id="scan-manual-help" class="font-sans mt-1.5 text-xs" style="color: var(--ink-muted);">
        Kindle share text and full Amazon/Kindle links work. Short a.co and amzn.to links need the title, the full link, or the ASIN instead.
      </p>
    </div>
    <button
      type="submit"
      disabled={checking && !sheetOpen}
      class="btn-primary shrink-0"
    >
      Check
    </button>
  </form>

  {#if shortLinkNotice}
    <p role="status" class="alert alert-info">
      {shortLinkNotice}
    </p>
  {/if}

  <!-- Camera viewfinder (compact inline notice when no camera exists on device) -->
  {#if !scanState.streamActive && scanState.camera === 'no-camera'}
    <div
      class="flex items-center gap-3 rounded-xl border px-4 py-3 text-sm"
      style="background-color: var(--panel); border-color: var(--border); color: var(--ink-muted);"
    >
      <svg class="h-5 w-5 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <path d="M3 3l18 18M15 10.5V8a2 2 0 0 0-2-2H8.5M10.5 18H5a2 2 0 0 1-2-2V9a2 2 0 0 1 1.1-1.8M21 7l-6 4.5v1L21 17V7z" />
      </svg>
      <div class="min-w-0">
        <span class="font-medium" style="color: var(--ink);">No camera available.</span>
        <span> {cameraMessage}</span>
      </div>
    </div>
  {:else}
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
              {scanState.lockedCode ? 'Paused · Barcode locked' : paused ? 'Paused · Viewing record' : 'Paused · Viewing result'}
            </div>
            {#if !sheetOpen && !paused}
              <button
                type="button"
                onclick={resumeStreamDetection}
                class="btn-primary min-h-11"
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
              class="font-mono-meta inline-flex items-center gap-2 rounded-full border px-3 py-1 text-xs font-medium uppercase tracking-wider"
              style="background-color: color-mix(in oklch, var(--surface) 92%, transparent); border-color: var(--border); color: var(--ink);"
            >
              <span class="h-2 w-2 rounded-full" style="background-color: var(--pine);" aria-hidden="true"></span>
              Scanning
            </span>
            <button
              type="button"
              onclick={stopCamera}
              class="btn-secondary min-h-11"
            >
              Stop camera
            </button>
          </div>
        {/if}
      {:else}
        <!-- Calm inline state (checking / prompt / denied / error) -->
        <div class="absolute inset-0 flex flex-col items-center justify-center gap-3 px-6 py-8 text-center">
          <div
            class="flex h-12 w-12 items-center justify-center rounded-full border"
            style="background-color: var(--bg); border-color: var(--border); color: {scanState.camera === 'denied' || scanState.camera === 'error' ? 'var(--danger)' : 'var(--pine-ink)'};"
            aria-hidden="true"
          >
            {#if scanState.camera === 'denied'}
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
              class="btn-secondary min-h-11"
            >
              Try again
            </button>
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
              class="btn-secondary min-h-11"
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
              class="btn-primary min-h-11"
            >
              Start camera
            </button>
          {/if}
        </div>
      {/if}
    </section>
  {/if}

  {#if !cachedOnly}
    <div class="flex flex-wrap items-center justify-between gap-2 border-t pt-4" style="border-color: var(--border);">
      <p class="text-xs" style="color: var(--ink-muted);">No barcode or catalog match?</p>
      <button type="button" class="btn-secondary" onclick={onOpenAdd}>
        Add a book manually
      </button>
    </div>
  {/if}
</div>

<ScanResultSheet
  open={sheetOpen}
  {query}
  loading={checking}
  {busy}
  error={sheetError}
  {result}
  selectedCandidateIndex={selectedCandidateIdx}
  {pendingAsin}
  {local}
  {cachedOnly}
  cameraActive={scanState.streamActive}
  onClose={dismissSheet}
  onSelectWork={handleOpenRecord}
  onSelectMatch={(m) => void selectMatch(m)}
  onSelectCandidate={selectCandidate}
  onSearchTitleWithAsin={handleSearchTitleWithAsin}
  onClearPendingAsin={() => { pendingAsin = ''; }}
  onAddToLibrary={handleAddToLibrary}
  onAddToTBR={handleAddToTBR}
/>
