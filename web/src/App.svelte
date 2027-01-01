<script lang="ts">
  import { tick, untrack } from 'svelte';
  import BrandMark from './components/BrandMark.svelte';
  import AuthScreen from './components/AuthScreen.svelte';
  import NavRail from './components/NavRail.svelte';
  import AccountMenu from './components/AccountMenu.svelte';
  import MobileTabBar from './components/MobileTabBar.svelte';
  import ReadingDeskView from './components/ReadingDeskView.svelte';
  import ShelfView from './components/ShelfView.svelte';
  import ScanView from './components/ScanView.svelte';
  import SeriesView from './components/SeriesView.svelte';
  import AuthorsView from './components/AuthorsView.svelte';
  import CatalogModeSwitcher from './components/CatalogModeSwitcher.svelte';
  import StatsView from './components/StatsView.svelte';
  import SettingsView from './components/SettingsView.svelte';
  import BookDetailDrawer from './components/BookDetailDrawer.svelte';
  import MissingVolumeSheet from './components/MissingVolumeSheet.svelte';
  import AddBookModal from './components/AddBookModal.svelte';
  import ToastHost from './components/ToastHost.svelte';
  import ConfirmDialog from './components/ConfirmDialog.svelte';
  import { confirmer, feedback } from './lib/feedback.mjs';
  import { api, onUnauthorized } from './lib/api';
  import {
    BOOTSTRAP_TIMEOUT_MS,
    FOCUS_REFRESH_MS,
    ONLINE_REFRESH_MS,
    bootstrap,
    createSnapshotStore,
    offlineStorageChanged,
    refreshSnapshot,
    settleLogout,
    signOut,
    snapshotStale,
    expiryDelay
  } from './lib/offline.mjs';
  import {
    defaultRoute,
    catalogModeRoute,
    defaultShelfFilters,
    enforceRouteAccess,
    formatRoute,
    isCatalogView,
    isEditableTarget,
    normalizeRoute,
    parseRoute,
    sameRoute,
    viewLabel,
    viewTitle
  } from './lib/route.mjs';
  import { missingVolumeAddPrefill } from './lib/series.mjs';
  import { clearSSOGuards, markSSOAttempt, markSSOLogout, ssoErrorFromSearch, tryStartAutoSSO } from './lib/sso.mjs';
  import type { AddBookPrefill, ImpressionFilters, MissingVolumeSelection, OfflineSnapshot, ShelfFilters, ShellStatus, User } from './lib/types';

  type PrimaryView = 'reading' | 'catalog' | 'tbr' | 'shelf' | 'scan' | 'stats';
  type CatalogView = 'shelf' | 'series' | 'authors';
  type SettingsSection = 'personal' | 'data' | 'household' | 'instance';

  interface Route {
    view: PrimaryView | 'settings';
    settingsSection?: SettingsSection;
    filters: ShelfFilters;
    book: string | null;
    author?: string | null;
  }

  type AuthStatus = { needs_setup: boolean; authenticated: boolean; user: User | null; sso_enabled: boolean; sso_auto_redirect: boolean; sso_label: string };

  interface Props {
    shell: Promise<ShellStatus>;
  }
  let { shell }: Props = $props();

  const PENDING_NOTICE = 'Signed out on this device. The server sign-out is pending and will finish once OnShelf is reachable.';
  const RAIL_STORAGE_KEY = 'onshelf_rail';
  const drawerSession = `${Date.now()}-${Math.random().toString(36).slice(2)}`;
  const store = createSnapshotStore({ storage: localStorage });

  // loading → online (fresh server session) | offline (read-only cached check) | signed_out
  let mode = $state<'loading' | 'online' | 'offline' | 'signed_out'>('loading');
  let authNotice = $state('');
  let retryable = $state(false);
  let initializing = false;
  let needsSetup = $state(false);
  let ssoEnabled = $state(false);
  let ssoLabel = $state('');
  let ssoError = $state('');
  let ssoRedirecting = $state(false);
  let user = $state<User | null>(null);
  let snapshot = $state.raw<OfflineSnapshot | null>(null);
  let syncBusy = $state(false);
  let syncError = $state('');
  let syncAgain = false;
  let shellStatus = $state<ShellStatus>({ state: 'pending', detail: '' });
  let route = $state<Route>(parseRoute(window.location) as Route);
  let selectedSeriesName = $state('');
  let selectedSeriesId = $state('');
  let missingVolume = $state<MissingVolumeSelection | null>(null);
  let missingVolumeTrigger = $state<HTMLElement | null>(null);
  let addOpen = $state(false);
  let addPrefill = $state<AddBookPrefill | null>(null);
  let addReturnFocus = $state<HTMLElement | null>(null);
  let refreshTick = $state(0);
  let confirmOpen = $state(confirmer.current() !== null);

  $effect(() => confirmer.subscribe(() => { confirmOpen = confirmer.current() !== null; }));

  $effect(() => {
    void shell.then((s) => { shellStatus = s; });
  });

  function initialTheme(): 'light' | 'dark' {
    if (typeof localStorage !== 'undefined') {
      const saved = localStorage.getItem('onshelf_theme');
      if (saved === 'light' || saved === 'dark') {
        return saved;
      }
    }
    if (typeof window !== 'undefined' && window.matchMedia?.('(prefers-color-scheme: dark)').matches) {
      return 'dark';
    }
    return 'light';
  }

  function initialRailCollapsed(): boolean {
    if (typeof localStorage !== 'undefined') {
      return localStorage.getItem(RAIL_STORAGE_KEY) === 'compact';
    }
    return false;
  }

  let theme = $state<'light' | 'dark'>(initialTheme());
  let railCollapsed = $state(initialRailCollapsed());

  $effect(() => {
    if (typeof document !== 'undefined') {
      document.documentElement.dataset.theme = theme;
      localStorage.setItem('onshelf_theme', theme);
    }
  });

  $effect(() => {
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(RAIL_STORAGE_KEY, railCollapsed ? 'compact' : 'expanded');
    }
  });

  $effect(() => {
    if (typeof document === 'undefined') return;
    if (mode === 'online' && user) {
      document.title = viewTitle(route);
    } else if (mode === 'offline') {
      document.title = 'Scan & Check · OnShelf';
    } else {
      document.title = 'OnShelf';
    }
  });

  function toggleTheme() {
    theme = theme === 'light' ? 'dark' : 'light';
  }

  function toggleRail() {
    railCollapsed = !railCollapsed;
  }

  function commitRoute(next: Route, historyMode: 'push' | 'replace' = 'push', historyState: unknown = null) {
    const normalized = normalizeRoute(next) as Route;
    const changed = !sameRoute(route, normalized);
    route = normalized;
    if (!changed) return;
    const href = formatRoute(normalized);
    if (historyMode === 'push') {
      window.history.pushState(historyState, '', href);
    } else {
      window.history.replaceState(historyState, '', href);
    }
  }

  function navigateView(target: PrimaryView) {
    const view = target === 'catalog' ? 'shelf' : target;
    commitRoute({ view, filters: defaultShelfFilters() as ShelfFilters, book: null }, 'push');
  }

  function navigateSettings(section: SettingsSection) {
    commitRoute({ view: 'settings', settingsSection: section, filters: defaultShelfFilters() as ShelfFilters, book: null }, 'push');
  }

  function updateShelfFilters(filters: ShelfFilters, historyMode: 'push' | 'replace' = 'push') {
    commitRoute({ view: route.view === 'tbr' ? 'tbr' : 'shelf', filters, book: route.book }, historyMode);
  }

  function selectCatalogMode(view: CatalogView) {
    commitRoute(catalogModeRoute(route, view) as Route, 'push');
  }

  function updateCatalogQuery(q: string) {
    commitRoute({ ...route, filters: { ...(defaultShelfFilters() as ShelfFilters), q } }, 'replace', window.history.state);
  }

  function checkQuery(q: string) {
    const trimmed = q.trim();
    if (!trimmed) return;
    commitRoute(
      {
        view: 'scan',
        filters: { ...(defaultShelfFilters() as ShelfFilters), q: trimmed },
        book: null
      },
      'push'
    );
  }

  function openSeriesMatches(series: { id: string; name: string }) {
    commitRoute(catalogModeRoute({ ...route, filters: { ...(defaultShelfFilters() as ShelfFilters), q: series.name } }, 'series') as Route, 'push');
  }

  function selectAuthor(authorId: string) {
    commitRoute(
      {
        view: 'authors',
        filters: defaultShelfFilters() as ShelfFilters,
        book: null,
        author: authorId
      },
      'push'
    );
  }

  function openAuthorInShelf(authorId: string) {
    commitRoute(
      {
        view: 'shelf',
        filters: { ...(defaultShelfFilters() as ShelfFilters), author: authorId },
        book: null
      },
      'push'
    );
  }

  function backToAuthors() {
    commitRoute(
      {
        view: 'authors',
        filters: defaultShelfFilters() as ShelfFilters,
        book: null
      },
      'push'
    );
  }

  function openBook(workId: string) {
    if (route.book === workId) return;
    const next: Route = { ...route, book: workId };
    if (!route.book) {
      commitRoute(next, 'push', { drawerSession });
    } else {
      commitRoute(next, 'replace', window.history.state);
    }
  }

  function closeBook() {
    if (!route.book) return;
    if (window.history.state?.drawerSession === drawerSession) {
      window.history.back();
    } else {
      commitRoute({ ...route, book: null }, 'replace', null);
    }
  }

  async function focusGlobalSearch() {
    if (mode !== 'online' || !user || document.querySelector('[data-modal-search-lock]')) return;
    if (route.view === 'scan' && !route.book) {
      document.getElementById('scan-manual-input')?.focus();
      return;
    }
    if (route.view !== 'tbr' && !isCatalogView(route.view)) {
      commitRoute({ view: 'shelf', filters: defaultShelfFilters() as ShelfFilters, book: null }, 'push');
    } else if (route.book) {
      commitRoute({ ...route, book: null }, 'push');
    }
    await tick();
    const input = document.getElementById('catalog-search');
    if (input instanceof HTMLInputElement) {
      input.focus();
      input.select();
    }
  }

  // Non-family-admins cannot stay on /settings/household and non-instance-admins
  // cannot stay on /settings/instance (matches AccountMenu).
  $effect(() => {
    if (mode !== 'online' || !user) return;
    const allowed = enforceRouteAccess(route, user.role === 'admin', user.is_instance_admin === true) as Route;
    if (allowed !== route) commitRoute(allowed, 'replace');
  });

  function onPopState() {
    if (mode === 'offline') return;
    route = normalizeRoute(parseRoute(window.location)) as Route;
  }

  function onGlobalKeydown(e: KeyboardEvent) {
    if (mode !== 'online' || !user || addOpen || confirmer.current() || document.querySelector('[data-modal-search-lock]') || e.defaultPrevented) return;
    if ((e.metaKey || e.ctrlKey) && !e.altKey && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      void focusGlobalSearch();
      return;
    }
    if (e.key === '/' && !e.metaKey && !e.ctrlKey && !e.altKey && !isEditableTarget(e.target)) {
      e.preventDefault();
      void focusGlobalSearch();
    }
  }

  function bump() {
    refreshTick += 1;
    void syncSnapshot();
  }

  const timeout = () => AbortSignal.timeout(BOOTSTRAP_TIMEOUT_MS);
  const postLogout = () => api('/api/v1/auth/logout', { method: 'POST', signal: timeout() });

  function signedOut(notice: string, canRetry: boolean) {
    resetTransient();
    ssoRedirecting = false;
    user = null;
    snapshot = null;
    mode = 'signed_out';
    route = defaultRoute() as Route;
    if (window.location.pathname !== '/' && window.location.pathname !== '/shelf' || window.location.search !== '') {
      window.history.replaceState(null, '', formatRoute(route));
    }
    authNotice = notice;
    retryable = canRetry;
  }

  function openMissingVolume(selection: MissingVolumeSelection, trigger?: HTMLElement | null) {
    missingVolumeTrigger = trigger ?? (document.activeElement instanceof HTMLElement ? document.activeElement : null);
    missingVolume = selection;
  }

  function closeMissingVolume() {
    missingVolume = null;
    missingVolumeTrigger = null;
  }

  function addFromMissingVolume(selection: MissingVolumeSelection) {
    addReturnFocus = missingVolumeTrigger;
    addPrefill = missingVolumeAddPrefill(selection);
    missingVolume = null;
    missingVolumeTrigger = null;
    addOpen = true;
  }

  function openAddBook() {
    addPrefill = null;
    addReturnFocus = null;
    addOpen = true;
  }

  // Toasts and pending confirmations never outlive the signed-in identity.
  function resetTransient() {
    feedback.clear();
    confirmer.reset();
    missingVolume = null;
    missingVolumeTrigger = null;
    addOpen = false;
    addPrefill = null;
    addReturnFocus = null;
    syncError = '';
  }

  function handleSignedOut(r: { status: AuthStatus | null; pending?: boolean }) {
    if (mode === 'loading' && !r.pending) {
      const redirected = tryStartAutoSSO({
        status: r.status,
        ssoError,
        online: navigator.onLine,
        sessionStorage,
        localStorage,
        navigate: (url) => {
          ssoRedirecting = true;
          window.location.replace(url);
        }
      });
      if (redirected) return;
    }
    const ended = mode === 'online' || mode === 'offline';
    const notice = r.pending ? PENDING_NOTICE : ended ? 'Your session has ended. Sign in again.' : '';
    signedOut(notice, Boolean(r.pending));
  }

  async function init() {
    if (initializing) return;
    initializing = true;
    const code = ssoErrorFromSearch(window.location.search);
    if (code) {
      markSSOAttempt(sessionStorage);
      const url = new URL(window.location.href);
      url.searchParams.delete('sso_error');
      window.history.replaceState(window.history.state, '', url);
      ssoError = code;
    }
    try {
      const r = await bootstrap({
        store,
        storage: localStorage,
        postLogout,
        fetchStatus: () => api<AuthStatus>('/api/v1/auth/status', { signal: timeout() })
      });
      if (r.status) {
        needsSetup = r.status.needs_setup;
        ssoEnabled = r.status.sso_enabled;
        ssoLabel = r.status.sso_label;
      }
      if (r.mode === 'online') {
        clearSSOGuards(sessionStorage, localStorage);
        ssoError = '';
        ssoRedirecting = false;
        user = r.status.user;
        snapshot = store.current();
        mode = 'online';
        authNotice = '';
        retryable = false;
      } else if (r.mode === 'offline') {
        user = null;
        snapshot = r.snapshot;
        mode = 'offline';
      } else if (r.mode === 'unavailable') {
        signedOut("Can't reach OnShelf, and no offline library is saved on this device. Sign in online first to enable offline checks.", true);
      } else {
        handleSignedOut(r);
      }
    } catch (err) {
      signedOut(err instanceof Error ? err.message : 'Could not check your session.', true);
    } finally {
      initializing = false;
    }
    if (mode === 'online') void syncSnapshot();
  }

  async function syncSnapshot() {
    if (initializing || mode !== 'online' || !user) return;
    if (syncBusy) {
      syncAgain = true;
      return;
    }
    syncBusy = true;
    try {
      const r = await refreshSnapshot(store, () => api<OfflineSnapshot>('/api/v1/offline-snapshot'), user);
      if (r === 'saved') syncError = '';
    } catch (err) {
      syncError = err instanceof Error ? err.message : 'Offline sync failed';
    } finally {
      if (mode === 'online') snapshot = store.current();
      syncBusy = false;
      if (syncAgain) {
        syncAgain = false;
        void syncSnapshot();
      }
    }
  }

  function wake() {
    if (document.visibilityState !== 'visible') return;
    if (mode === 'online' && snapshotStale(snapshot, Date.now(), FOCUS_REFRESH_MS)) void syncSnapshot();
    else if (mode === 'offline' || retryable) void init();
  }

  function onStorage(e: StorageEvent) {
    if (!offlineStorageChanged(e)) return;
    store.forget();
    if (mode !== 'online' && mode !== 'offline') return;
    snapshot = store.current();
    if (!snapshot) void init();
  }

  $effect(() => {
    const prevScrollRestoration = 'scrollRestoration' in window.history ? window.history.scrollRestoration : null;
    if (prevScrollRestoration !== null) {
      window.history.scrollRestoration = 'manual';
    }
    onUnauthorized(() => {
      store.clear();
      if (mode === 'online') signedOut('Your session has ended. Sign in again.', false);
    });
    const tickTimer = setInterval(() => {
      if (document.visibilityState !== 'visible') return;
      if (mode === 'online' && snapshotStale(snapshot, Date.now(), ONLINE_REFRESH_MS)) void syncSnapshot();
      else if (mode === 'offline' || retryable) void init();
    }, 60_000);
    window.addEventListener('online', wake);
    window.addEventListener('focus', wake);
    document.addEventListener('visibilitychange', wake);
    window.addEventListener('storage', onStorage);
    window.addEventListener('popstate', onPopState);
    window.addEventListener('keydown', onGlobalKeydown);
    untrack(() => void init());
    return () => {
      if (prevScrollRestoration !== null) {
        window.history.scrollRestoration = prevScrollRestoration;
      }
      onUnauthorized(null);
      clearInterval(tickTimer);
      window.removeEventListener('online', wake);
      window.removeEventListener('focus', wake);
      document.removeEventListener('visibilitychange', wake);
      window.removeEventListener('storage', onStorage);
      window.removeEventListener('popstate', onPopState);
      window.removeEventListener('keydown', onGlobalKeydown);
    };
  });

  // Purge exactly at session expiry; offline access ends with it.
  $effect(() => {
    if (!snapshot) return;
    const expiresAt = snapshot.session_expires_at;
    let t: ReturnType<typeof setTimeout>;
    const arm = () => {
      t = setTimeout(() => {
        // Delays beyond the setTimeout maximum are clamped, so re-arm until actually expired.
        if (Date.now() < expiresAt) return arm();
        snapshot = store.current();
        if (mode === 'offline' && !snapshot) {
          signedOut('Offline access ended because your saved session expired. Sign in once you are online.', true);
        }
      }, expiryDelay(expiresAt));
    };
    arm();
    return () => clearTimeout(t);
  });

  async function logout() {
    markSSOLogout(localStorage);
    const done = signOut({ store, storage: localStorage, postLogout });
    signedOut('Signing out…', false);
    const r = await done;
    signedOut(r.pending ? PENDING_NOTICE : '', r.pending);
  }

  async function settlePendingLogout() {
    const r = await settleLogout({ storage: localStorage, postLogout });
    if (!r.pending && authNotice === PENDING_NOTICE) signedOut('', false);
    return !r.pending;
  }

  function signedIn(u: User) {
    resetTransient();
    clearSSOGuards(sessionStorage, localStorage);
    ssoError = '';
    ssoRedirecting = false;
    snapshot = store.adoptUser(u);
    user = u;
    needsSetup = false;
    mode = 'online';
    authNotice = '';
    retryable = false;
    bump();
  }

  function markPasswordSet() {
    if (!user || user.has_password) return;
    user = { ...user, has_password: true };
  }
</script>

{#if mode === 'loading'}
  <div class="canvas-bg flex min-h-[100dvh] flex-col items-center justify-center gap-3 p-6 text-center">
    <BrandMark size={48} />
    {#if ssoRedirecting}
      <p role="status" aria-live="polite" class="text-sm" style="color: var(--ink-muted);">
        Redirecting to {ssoLabel || 'SSO'}…
      </p>
    {/if}
  </div>
{:else if mode === 'offline' && snapshot}
  <div class="canvas-bg min-h-[100dvh]">
    <header class="chrome sticky top-0 z-20 flex flex-wrap items-center justify-between gap-3 border-b px-4 pb-3 pt-[calc(0.75rem+env(safe-area-inset-top,0px))] sm:px-8">
      <div class="flex items-center gap-2.5">
        <BrandMark size={30} />
        <div role="status">
          <div class="text-sm font-semibold" style="color: var(--ink);">Offline · read-only</div>
          <div class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">
            Library saved {new Date(snapshot.synced_at).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })} · not a live session
          </div>
        </div>
      </div>
      <div class="flex gap-2">
        <button type="button" onclick={() => void init()} class="btn-secondary">
          Retry connection
        </button>
        <button type="button" onclick={logout} class="btn-destructive">
          Sign out
        </button>
      </div>
    </header>
    <main class="mx-auto w-full max-w-7xl p-5 sm:p-8">
      <ScanView {snapshot} cachedOnly initialQuery={route.view === 'scan' ? route.filters.q : ''} onSelectWork={() => {}} onLibraryChanged={() => {}} />
    </main>
  </div>
{:else if !user}
  <AuthScreen
    {needsSetup}
    {ssoEnabled}
    {ssoLabel}
    {ssoError}
    notice={authNotice}
    onRetry={retryable ? () => void init() : null}
    beforeSignIn={settlePendingLogout}
    onSuccess={signedIn}
  />
{:else}
  <div class="canvas-bg flex min-h-[100dvh]">
    <!-- Desktop Collapsible Left Rail -->
    <NavRail
      {user}
      {theme}
      activeView={route.view}
      activeSettingsSection={route.settingsSection}
      collapsed={railCollapsed}
      onToggleCollapse={toggleRail}
      onNavigate={navigateView}
      onNavigateSettings={navigateSettings}
      onQuickSearch={() => void focusGlobalSearch()}
      onToggleTheme={toggleTheme}
      onLogout={logout}
    />

    <!-- Main Content -->
    <div class="flex min-w-0 flex-1 flex-col">
      <!-- Mobile Scrolling Root Header (suppressed on nested sub-views like Author Detail) -->
      {#if !(route.view === 'authors' && route.author)}
        <header class="flex items-center justify-between gap-3 px-5 pb-1 pt-[calc(0.625rem+env(safe-area-inset-top,0px))] sm:px-8 md:hidden">
          <div class="page-title truncate" aria-hidden="true">
            {viewLabel(route)}
          </div>
          <div class="flex shrink-0 items-center gap-2">
            {#if mode === 'online' && !addOpen && !missingVolume && !confirmOpen}
              <button
                type="button"
                onclick={() => void focusGlobalSearch()}
                aria-label="Search books"
                class="touch-target flex h-11 w-11 items-center justify-center rounded-full border p-0"
                style="border-color: var(--border); color: var(--ink);"
              >
                <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <path d="m21 21-4.35-4.35m0 0A7.5 7.5 0 1 0 6.05 6.05a7.5 7.5 0 0 0 10.6 10.6Z" />
                </svg>
              </button>
            {/if}
            <AccountMenu
              {user}
              {theme}
              activeView={route.view}
              activeSettingsSection={route.settingsSection}
              variant="header"
              onNavigateSettings={navigateSettings}
              onToggleTheme={toggleTheme}
              onLogout={logout}
            />
          </div>
        </header>
      {/if}

      <main
        class="mx-auto w-full max-w-7xl flex-1 px-5 pb-[calc(5.25rem+env(safe-area-inset-bottom,0px))] sm:px-8 md:pt-8 md:pb-8 {route.view === 'authors' && route.author ? 'pt-[calc(0.5rem+env(safe-area-inset-top,0px))]' : 'pt-2 sm:pt-3'}"
        data-focus-fallback
      >
        {#if isCatalogView(route.view) && !(route.view === 'authors' && route.author)}
          <div class="mb-4 md:mb-6">
            <CatalogModeSwitcher activeView={route.view as CatalogView} q={route.filters.q} onSelect={selectCatalogMode} />
          </div>
        {/if}
        {#if route.view === 'reading'}
          <ReadingDeskView
            {refreshTick}
            onSelectWork={openBook}
            onOpenAdd={openAddBook}
            onSelectMissing={openMissingVolume}
            onOpenTbr={() => navigateView('tbr')}
            onOpenStats={() => navigateView('stats')}
            onOpenScan={() => navigateView('scan')}
            onOpenImport={() => navigateSettings('data')}
          />
        {:else if route.view === 'shelf' || route.view === 'tbr'}
          <ShelfView
            variant={route.view === 'tbr' ? 'tbr' : 'shelf'}
            q={route.filters.q}
            title={route.filters.title}
            authorName={route.filters.author_name}
            ownership={route.filters.ownership}
            readingState={route.filters.reading_state}
            format={route.filters.format}
            provider={route.filters.provider}
            sort={route.filters.sort}
            genre={route.filters.genre}
            authorId={route.filters.author}
            tag={route.filters.tag}
            seriesId={route.filters.series}
            seriesName={route.filters.series === selectedSeriesId ? selectedSeriesName : ''}
            length={route.filters.length}
            minPages={route.filters.min_pages}
            maxPages={route.filters.max_pages}
            minDurationMinutes={route.filters.min_duration_minutes}
            maxDurationMinutes={route.filters.max_duration_minutes}
            minRating={route.filters.min_rating}
            maxRating={route.filters.max_rating}
            rated={route.filters.rated}
            mood={route.filters.mood}
            pace={route.filters.pace}
            worked={route.filters.worked}
            dragged={route.filters.dragged}
            dnfReason={route.filters.dnf_reason}
            keep={route.filters.keep}
            {refreshTick}
            onFiltersChange={updateShelfFilters}
            onSelectWork={openBook}
            onOpenAdd={openAddBook}
            onSelectAuthor={selectAuthor}
            onOpenSeries={openSeriesMatches}
            onCheckQuery={checkQuery}
          />
        {:else if route.view === 'scan'}
          <ScanView
            {snapshot}
            initialQuery={route.filters.q}
            paused={Boolean(route.book)}
            onSelectWork={openBook}
            onLibraryChanged={bump}
            onOpenAdd={openAddBook}
          />
        {:else if route.view === 'series'}
          <SeriesView
            {refreshTick}
            q={route.filters.q}
            onQueryChange={updateCatalogQuery}
            onSelectWork={openBook}
            onSelectMissing={openMissingVolume}
          />
        {:else if route.view === 'authors'}
          <AuthorsView
            {refreshTick}
            q={route.filters.q}
            onQueryChange={updateCatalogQuery}
            selectedAuthorId={route.author ?? null}
            onSelectAuthor={selectAuthor}
            onBackToAuthors={backToAuthors}
            onOpenInShelf={openAuthorInShelf}
            onSelectWork={openBook}
            onSelectMissing={openMissingVolume}
          />
        {:else if route.view === 'stats'}
          <StatsView
            {refreshTick}
            onSelectWork={openBook}
            onOpenShelf={(next) => commitRoute(next as Route, 'push')}
          />
        {:else if route.view === 'settings'}
          <SettingsView
            {user}
            section={route.settingsSection ?? 'personal'}
            {shellStatus}
            {snapshot}
            {syncBusy}
            {syncError}
            onSync={() => void syncSnapshot()}
            onImported={bump}
            onSelectSection={navigateSettings}
            onPasswordSet={markPasswordSet}
          />
        {/if}
      </main>

      <!-- Mobile Fixed Bottom Tab Bar -->
      <MobileTabBar activeView={route.view} onNavigate={navigateView} />
    </div>

    <BookDetailDrawer
      workId={route.book}
      onClose={closeBook}
      onChanged={bump}
      onFilterAuthor={(author) => selectAuthor(author.id)}
      onFilterSeries={(series) => { selectedSeriesId = series.id; selectedSeriesName = series.name; commitRoute({ view: 'shelf', filters: { ...(defaultShelfFilters() as ShelfFilters), series: series.id }, book: null }, 'push'); }}
      onFilterTag={(tag) => commitRoute({ view: 'shelf', filters: { ...(defaultShelfFilters() as ShelfFilters), tag: [tag] }, book: null }, 'push')}
    />
    <MissingVolumeSheet
      selection={missingVolume}
      triggerEl={missingVolumeTrigger}
      onClose={closeMissingVolume}
      onAdd={addFromMissingVolume}
      onWishlisted={() => bump()}
    />
    <AddBookModal
      open={addOpen}
      prefill={addPrefill}
      returnFocusEl={addReturnFocus}
      onClose={() => { addOpen = false; addPrefill = null; addReturnFocus = null; }}
      onCreated={(w) => {
        addPrefill = null;
        addReturnFocus = null;
        bump();
        openBook(w.id);
      }}
    />
  </div>
{/if}

<ToastHost />
<ConfirmDialog />
