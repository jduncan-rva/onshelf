<script lang="ts">
  import { untrack } from 'svelte';
  import BrandMark from './components/BrandMark.svelte';
  import AuthScreen from './components/AuthScreen.svelte';
  import ShelfView from './components/ShelfView.svelte';
  import ScanView from './components/ScanView.svelte';
  import SeriesView from './components/SeriesView.svelte';
  import AuthorsView from './components/AuthorsView.svelte';
  import StatsView from './components/StatsView.svelte';
  import ImportView from './components/ImportView.svelte';
  import SettingsView from './components/SettingsView.svelte';
  import BookDetailDrawer from './components/BookDetailDrawer.svelte';
  import AddBookModal from './components/AddBookModal.svelte';
  import ToastHost from './components/ToastHost.svelte';
  import ConfirmDialog from './components/ConfirmDialog.svelte';
  import { confirmer, feedback } from './lib/feedback.mjs';
  import { api, onUnauthorized } from './lib/api';
  import {
    BOOTSTRAP_TIMEOUT_MS,
    FOCUS_REFRESH_MS,
    ONLINE_REFRESH_MS,
    adoptUser,
    bootstrap,
    createSnapshotStore,
    offlineStorageChanged,
    refreshSnapshot,
    settleLogout,
    signOut,
    snapshotStale
  } from './lib/offline.mjs';
  import { ssoErrorFromSearch } from './lib/sso.mjs';
  import type { OfflineSnapshot, ShellStatus, User } from './lib/types';

  type Tab = 'shelf' | 'scan' | 'series' | 'authors' | 'stats' | 'import' | 'settings';
  type AuthStatus = { needs_setup: boolean; authenticated: boolean; user: User | null; sso_enabled: boolean; sso_label: string };

  interface Props {
    shell: Promise<ShellStatus>;
  }
  let { shell }: Props = $props();

  const PENDING_NOTICE = 'Signed out on this device. The server sign-out is pending and will finish once OnShelf is reachable.';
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
  let user = $state<User | null>(null);
  let snapshot = $state.raw<OfflineSnapshot | null>(null);
  let syncBusy = $state(false);
  let syncError = $state('');
  let syncAgain = false;
  let shellStatus = $state<ShellStatus>({ state: 'pending', detail: '' });
  let tab = $state<Tab>('shelf');
  let selectedWorkId = $state<string | null>(null);
  let filterAuthorId = $state('');
  let filterAuthorName = $state('');
  let filterSeriesId = $state('');
  let filterSeriesName = $state('');
  let filterTag = $state('');
  let addOpen = $state(false);
  let mobileMenuOpen = $state(false);
  let refreshTick = $state(0);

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

  let theme = $state<'light' | 'dark'>(initialTheme());

  $effect(() => {
    if (typeof document !== 'undefined') {
      document.documentElement.dataset.theme = theme;
      localStorage.setItem('onshelf_theme', theme);
    }
  });

  function toggleTheme() {
    theme = theme === 'light' ? 'dark' : 'light';
  }

  function bump() {
    refreshTick += 1;
    void syncSnapshot();
  }

  const timeout = () => AbortSignal.timeout(BOOTSTRAP_TIMEOUT_MS);
  const postLogout = () => api('/api/v1/auth/logout', { method: 'POST', signal: timeout() });

  function signedOut(notice: string, canRetry: boolean) {
    resetTransient();
    user = null;
    snapshot = store.current();
    mode = 'signed_out';
    tab = 'shelf';
    authNotice = notice;
    retryable = canRetry;
  }

  // Toasts and pending confirmations never outlive the signed-in identity.
  function resetTransient() {
    feedback.clear();
    confirmer.reset();
  }

  async function init() {
    if (initializing) return;
    initializing = true;
    const code = ssoErrorFromSearch(window.location.search);
    if (code) {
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
        user = r.status.user;
        snapshot = store.current();
        mode = 'online';
        authNotice = '';
        retryable = false;
        void syncSnapshot();
      } else if (r.mode === 'offline') {
        user = null;
        snapshot = r.snapshot;
        mode = 'offline';
      } else if (r.mode === 'unavailable') {
        signedOut("Can't reach OnShelf, and no offline library is saved on this device. Sign in online first to enable offline checks.", true);
      } else {
        const ended = mode === 'online' || mode === 'offline';
        signedOut(r.pending ? PENDING_NOTICE : ended ? 'Your session has ended. Sign in again.' : '', Boolean(r.pending));
      }
    } catch (err) {
      signedOut(err instanceof Error ? err.message : 'Could not check your session.', true);
    } finally {
      initializing = false;
    }
  }

  async function syncSnapshot() {
    if (mode !== 'online' || !user) return;
    if (syncBusy) {
      syncAgain = true;
      return;
    }
    syncBusy = true;
    try {
      const r = await refreshSnapshot(store, () => api<OfflineSnapshot>('/api/v1/offline-snapshot'), user.id);
      if (r === 'saved') syncError = '';
    } catch (err) {
      syncError = err instanceof Error ? err.message : 'Offline sync failed';
    } finally {
      snapshot = store.current();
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
    const mine = mode === 'online' ? user?.id : mode === 'offline' ? snapshot?.user_id : undefined;
    snapshot = store.current();
    if (mine && snapshot?.user_id !== mine) void init();
  }

  $effect(() => {
    onUnauthorized(() => {
      store.clear();
      if (mode === 'online') signedOut('Your session has ended. Sign in again.', false);
    });
    const tick = setInterval(() => {
      if (document.visibilityState !== 'visible') return;
      if (mode === 'online' && snapshotStale(snapshot, Date.now(), ONLINE_REFRESH_MS)) void syncSnapshot();
      else if (mode === 'offline' || retryable) void init();
    }, 60_000);
    window.addEventListener('online', wake);
    window.addEventListener('focus', wake);
    document.addEventListener('visibilitychange', wake);
    window.addEventListener('storage', onStorage);
    untrack(() => void init());
    return () => {
      onUnauthorized(null);
      clearInterval(tick);
      window.removeEventListener('online', wake);
      window.removeEventListener('focus', wake);
      document.removeEventListener('visibilitychange', wake);
      window.removeEventListener('storage', onStorage);
    };
  });

  // Purge exactly at session expiry; offline access ends with it.
  $effect(() => {
    if (!snapshot) return;
    const t = setTimeout(() => {
      snapshot = store.current();
      if (mode === 'offline' && !snapshot) {
        signedOut('Offline access ended because your saved session expired. Sign in once you are online.', true);
      }
    }, Math.min(Math.max(0, snapshot.session_expires_at - Date.now()), 2 ** 31 - 1));
    return () => clearTimeout(t);
  });

  async function logout() {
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
    adoptUser(store, u.id);
    user = u;
    needsSetup = false;
    mode = 'online';
    authNotice = '';
    retryable = false;
    snapshot = store.current();
    bump();
  }

  function navigate(next: Tab) {
    tab = next;
    mobileMenuOpen = false;
  }

  const navItems: { id: Tab; label: string; icon: string }[] = [
    { id: 'shelf', label: 'Shelf', icon: 'M4 6a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6Zm6 0a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-2a2 2 0 0 1-2-2V6Zm6.5 1.2 1.9-.5a2 2 0 0 1 2.4 1.4l2.1 8a2 2 0 0 1-1.4 2.4l-1.9.5a2 2 0 0 1-2.4-1.4l-2.1-8a2 2 0 0 1 1.4-2.4Z' },
    { id: 'scan', label: 'Scan & Check', icon: 'M3 7V5a2 2 0 0 1 2-2h2m10 0h2a2 2 0 0 1 2 2v2m0 10v2a2 2 0 0 1-2 2h-2M7 21H5a2 2 0 0 1-2-2v-2M7 8v8m4-8v8m3-8v8m3-8v8' },
    { id: 'series', label: 'Series', icon: 'M12 6.042A8.967 8.967 0 0 0 6 3.75c-1.052 0-2.062.18-3 .512v14.25A8.987 8.987 0 0 1 6 18c2.305 0 4.408.867 6 2.292m0-14.25a8.966 8.966 0 0 1 6-2.292c1.052 0 2.062.18 3 .512v14.25A8.987 8.987 0 0 0 18 18a8.967 8.967 0 0 0-6 2.292m0-14.25v14.25' },
    { id: 'authors', label: 'Authors', icon: 'M15.75 6a3.75 3.75 0 1 1-7.5 0 3.75 3.75 0 0 1 7.5 0ZM4.501 20.118a7.5 7.5 0 0 1 14.998 0A17.933 17.933 0 0 1 12 21.75c-2.676 0-5.216-.584-7.499-1.632Z' },
    { id: 'stats', label: 'Stats', icon: 'M3 13.125C3 12.504 3.504 12 4.125 12h2.25c.621 0 1.125.504 1.125 1.125v6.75C7.5 20.496 6.996 21 6.375 21h-2.25A1.125 1.125 0 0 1 3 19.875v-6.75ZM9.75 8.625c0-.621.504-1.125 1.125-1.125h2.25c.621 0 1.125.504 1.125 1.125v11.25c0 .621-.504 1.125-1.125 1.125h-2.25a1.125 1.125 0 0 1-1.125-1.125V8.625ZM16.5 4.125c0-.621.504-1.125 1.125-1.125h2.25C20.496 3 21 3.504 21 4.125v15.75c0 .621-.504 1.125-1.125 1.125h-2.25a1.125 1.125 0 0 1-1.125-1.125V4.125Z' },
    { id: 'import', label: 'Import & export', icon: 'M3 16.5v2.25A2.25 2.25 0 0 0 5.25 21h13.5A2.25 2.25 0 0 0 21 18.75V16.5m-13.5-9L12 3m0 0 4.5 4.5M12 3v13.5' },
    { id: 'settings', label: 'Settings', icon: 'M9.594 3.94c.09-.542.56-.94 1.11-.94h2.593c.55 0 1.02.398 1.11.94l.213 1.281c.063.374.313.686.645.87.074.04.147.083.22.127.325.196.72.257 1.075.124l1.217-.456a1.125 1.125 0 0 1 1.37.49l1.296 2.247a1.125 1.125 0 0 1-.26 1.431l-1.003.827c-.293.241-.438.613-.43.992a7.723 7.723 0 0 1 0 .255c-.008.378.137.75.43.991l1.004.827c.424.35.534.955.26 1.43l-1.298 2.247a1.125 1.125 0 0 1-1.369.491l-1.217-.456c-.355-.133-.75-.072-1.076.124a6.47 6.47 0 0 1-.22.128c-.331.183-.581.495-.644.869l-.213 1.281c-.09.543-.56.94-1.11.94h-2.594c-.55 0-1.019-.398-1.11-.94l-.213-1.281c-.062-.374-.312-.686-.644-.87a6.52 6.52 0 0 1-.22-.127c-.325-.196-.72-.257-1.076-.124l-1.217.456a1.125 1.125 0 0 1-1.369-.49l-1.297-2.247a1.125 1.125 0 0 1 .26-1.431l1.004-.827c.292-.24.437-.613.43-.991a6.932 6.932 0 0 1 0-.255c.007-.38-.138-.751-.43-.992l-1.004-.827a1.125 1.125 0 0 1-.26-1.43l1.297-2.247a1.125 1.125 0 0 1 1.37-.491l1.216.456c.356.133.751.072 1.076-.124.072-.044.146-.086.22-.128.332-.183.582-.495.644-.869l.214-1.28Z M15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z' }
  ];
</script>

{#if mode === 'loading'}
  <div class="canvas-bg flex min-h-screen items-center justify-center">
    <BrandMark size={48} />
  </div>
{:else if mode === 'offline' && snapshot}
  <div class="canvas-bg min-h-screen">
    <header class="chrome sticky top-0 z-20 flex flex-wrap items-center justify-between gap-3 border-b px-4 py-3 sm:px-8">
      <div class="flex items-center gap-2.5">
        <BrandMark size={30} />
        <div role="status">
          <div class="text-sm font-semibold" style="color: var(--ink);">Offline · read-only</div>
          <div class="font-mono-meta text-[11px] tabular-nums" style="color: var(--ink-muted);">
            Library saved {new Date(snapshot.synced_at).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })} · not a live session
          </div>
        </div>
      </div>
      <div class="flex gap-2">
        <button type="button" onclick={() => void init()} class="btn-secondary touch-target min-h-11 rounded-lg px-3.5 text-xs font-semibold">
          Retry connection
        </button>
        <button type="button" onclick={logout} class="btn-secondary touch-target min-h-11 rounded-lg px-3.5 text-xs font-medium" style="color: var(--danger);">
          Sign out
        </button>
      </div>
    </header>
    <main class="mx-auto w-full max-w-7xl p-5 sm:p-8">
      <ScanView {snapshot} cachedOnly onSelectWork={() => {}} onLibraryChanged={() => {}} />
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
  <div class="canvas-bg flex min-h-screen">
    <!-- Desktop Sidebar -->
    <aside
      class="sticky top-0 hidden h-screen w-60 shrink-0 flex-col border-r p-4 md:flex"
      style="background-color: var(--panel); border-color: var(--border);"
    >
      <div class="mb-6 flex items-center gap-2.5 px-2">
        <BrandMark size={34} />
        <div>
          <div class="font-serif-editorial text-lg font-semibold leading-none" style="color: var(--ink);">OnShelf</div>
          <div class="font-mono-meta mt-0.5 text-[10px]" style="color: var(--ink-faint);">home library</div>
        </div>
      </div>

      <nav class="flex-1 space-y-1">
        {#each navItems as item}
          <button
            type="button"
            onclick={() => navigate(item.id)}
            class="flex min-h-11 w-full items-center gap-3 rounded-xl px-3 py-2.5 text-sm font-medium transition-colors duration-150"
            aria-current={tab === item.id ? 'page' : undefined}
            style={tab === item.id
              ? 'background-color: var(--pine-soft); color: var(--pine-ink); font-weight: 600;'
              : 'color: var(--ink-body);'}
          >
            <svg class="h-[18px] w-[18px] shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
              <path d={item.icon} />
            </svg>
            {item.label}
          </button>
        {/each}
      </nav>

      <div class="mt-auto border-t pt-3 flex items-center justify-between px-2" style="border-color: var(--border);">
        <div class="min-w-0">
          <div class="truncate text-xs font-semibold" style="color: var(--ink);">{user.display_name}</div>
          <div class="font-mono-meta text-[10px]" style="color: var(--ink-faint);">{user.role}</div>
        </div>
        <button
          type="button"
          onclick={toggleTheme}
          title={theme === 'light' ? 'Switch to Midnight Cloth (dark)' : 'Switch to Rag Paper (light)'}
          aria-label="Toggle theme"
          class="btn-secondary touch-target rounded-lg p-1.5"
        >
          {#if theme === 'light'}
            <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5"><path stroke-linecap="round" stroke-linejoin="round" d="M21.752 15.002A9.72 9.72 0 0 1 18 15.75c-5.385 0-9.75-4.365-9.75-9.75 0-1.33.266-2.597.748-3.752A9.753 9.753 0 0 0 3 11.25C3 16.635 7.365 21 12.75 21a9.753 9.753 0 0 0 9.002-5.998Z" /></svg>
          {:else}
            <svg class="h-4 w-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5"><path stroke-linecap="round" stroke-linejoin="round" d="M12 3v2.25m6.364.386-1.591 1.591M21 12h-2.25m-.386 6.364-1.591-1.591M12 18.75V21m-4.773-4.227-1.591 1.591M5.25 12H3m4.227-4.773L5.636 5.636M15.75 12a3.75 3.75 0 1 1-7.5 0 3.75 3.75 0 0 1 7.5 0Z" /></svg>
          {/if}
        </button>
      </div>
    </aside>

    <!-- Main Content -->
    <div class="flex min-w-0 flex-1 flex-col">
      <!-- Mobile Header -->
      <header class="chrome sticky top-0 z-20 flex items-center justify-between border-b px-4 py-3 md:hidden">
        <div class="flex items-center gap-2">
          <BrandMark size={28} />
          <span class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">OnShelf</span>
        </div>
        <div class="flex items-center gap-2">
          <button type="button" onclick={toggleTheme} class="btn-secondary touch-target rounded-lg px-3 py-1.5 text-xs font-medium" aria-label="Toggle theme">
            {theme === 'light' ? 'Dark' : 'Light'}
          </button>
          <button type="button" onclick={() => { mobileMenuOpen = !mobileMenuOpen; }} class="btn-secondary touch-target rounded-lg px-3 py-1.5 text-xs font-medium" aria-expanded={mobileMenuOpen}>
            Menu
          </button>
        </div>
      </header>

      {#if mobileMenuOpen}
        <nav class="flex flex-wrap gap-1.5 border-b p-3 md:hidden" style="border-color: var(--border);">
          {#each navItems as item}
            <button
              type="button"
              onclick={() => navigate(item.id)}
              class="touch-target rounded-lg px-3 py-1.5 text-xs font-medium"
              aria-current={tab === item.id ? 'page' : undefined}
              style={tab === item.id ? 'background-color: var(--pine); color: var(--pine-on);' : 'background-color: var(--panel); color: var(--ink);'}
            >
              {item.label}
            </button>
          {/each}
        </nav>
      {/if}

      <main class="mx-auto w-full max-w-7xl flex-1 p-5 sm:p-8" data-focus-fallback>
        {#if tab === 'shelf'}
          <ShelfView
            initialAuthorId={filterAuthorId}
            initialAuthorName={filterAuthorName}
            initialSeriesId={filterSeriesId}
            initialSeriesName={filterSeriesName}
            initialTag={filterTag}
            onClearSeries={() => { filterSeriesId = ''; filterSeriesName = ''; }}
            onClearTag={() => { filterTag = ''; }}
            {refreshTick}
            onSelectWork={(id) => { selectedWorkId = id; }}
            onOpenAdd={() => { addOpen = true; }}
            onClearAuthor={() => { filterAuthorId = ''; filterAuthorName = ''; }}
          />
        {:else if tab === 'scan'}
          <ScanView
            {snapshot}
            onSelectWork={(id) => { selectedWorkId = id; }}
            onLibraryChanged={bump}
          />
        {:else if tab === 'series'}
          <SeriesView
            {refreshTick}
            onSelectWork={(id) => { selectedWorkId = id; }}
          />
        {:else if tab === 'authors'}
          <AuthorsView
            {refreshTick}
            onSelectAuthor={(id) => {
              filterAuthorId = id;
              filterAuthorName = '';
              filterSeriesId = '';
              filterSeriesName = '';
              filterTag = '';
              tab = 'shelf';
            }}
          />
        {:else if tab === 'stats'}
          <StatsView
            {refreshTick}
            onSelectWork={(id) => { selectedWorkId = id; }}
          />
        {:else if tab === 'import'}
          <ImportView onImported={bump} />
        {:else if tab === 'settings'}
          <SettingsView
            {user}
            {theme}
            {shellStatus}
            {snapshot}
            {syncBusy}
            {syncError}
            onSync={() => void syncSnapshot()}
            onToggleTheme={toggleTheme}
            onLogout={logout}
          />
        {/if}
      </main>
    </div>

    <BookDetailDrawer
      workId={selectedWorkId}
      onClose={() => { selectedWorkId = null; }}
      onChanged={bump}
      onFilterAuthor={(author) => { filterAuthorId = author.id; filterAuthorName = author.name; filterSeriesId = ''; filterTag = ''; selectedWorkId = null; tab = 'shelf'; }}
      onFilterSeries={(series) => { filterSeriesId = series.id; filterSeriesName = series.name; filterAuthorId = ''; filterTag = ''; selectedWorkId = null; tab = 'shelf'; }}
      onFilterTag={(tag) => { filterTag = tag; filterAuthorId = ''; filterSeriesId = ''; selectedWorkId = null; tab = 'shelf'; }}
    />
    <AddBookModal
      open={addOpen}
      onClose={() => { addOpen = false; }}
      onCreated={(w) => {
        bump();
        selectedWorkId = w.id;
      }}
    />
  </div>
{/if}

<ToastHost />
<ConfirmDialog />
