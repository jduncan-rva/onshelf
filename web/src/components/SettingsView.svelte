<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import {
    buildSavePayload,
    canRunAction,
    canSaveCredentials,
    connectorEnabled,
    defaultServerURL,
    lastSyncLabel,
    statusLine,
    tokenPlaceholder
  } from '../lib/audiobookshelf.mjs';
  import { mcpConfigSnippet, mcpEndpointURL } from '../lib/mcp.mjs';
  import type { APIKey, AudiobookshelfStatus, OfflineSnapshot, ShellStatus, User } from '../lib/types';

  interface Props {
    user: User;
    theme: 'light' | 'dark';
    shellStatus: ShellStatus;
    snapshot: OfflineSnapshot | null;
    syncBusy: boolean;
    syncError: string;
    onSync: () => void;
    onToggleTheme: () => void;
    onLogout: () => void;
  }
  let { user, theme, shellStatus, snapshot, syncBusy, syncError, onSync, onToggleTheme, onLogout }: Props = $props();

  const when = (ms: number) => new Date(ms).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
  const shellLine = $derived(
    shellStatus.state === 'pending'
      ? 'Installing the offline app…'
      : shellStatus.state === 'ready'
        ? `Installed — Scan & Check opens without a connection. ${shellStatus.detail}`
        : shellStatus.detail
  );

  let keys = $state<APIKey[] | null>(null);
  let loadError = $state('');
  let users = $state<User[]>([]);
  let keyName = $state('');
  let createdToken = $state('');
  let newEmail = $state('');
  let newName = $state('');
  let newPass = $state('');
  let error = $state('');

  let abStatus = $state<AudiobookshelfStatus | null>(null);
  let abServerURL = $state('');
  let abToken = $state('');
  let abBusy = $state(false);
  let abError = $state('');

  const mcpURL = $derived(mcpEndpointURL(window.location.origin));
  const mcpSnippet = $derived(mcpConfigSnippet(window.location.origin, createdToken));

  async function copy(what: string, text: string) {
    try {
      await navigator.clipboard.writeText(text);
      feedback.success(`Copied ${what}`);
    } catch {
      feedback.error(null, 'Could not copy to the clipboard. Select the text and copy it by hand.');
    }
  }

  async function load() {
    try {
      const kr = await api<{ api_keys: APIKey[] }>('/api/v1/api-keys');
      keys = kr.api_keys;
      if (user.role === 'admin') {
        const ur = await api<{ users: User[] }>('/api/v1/users');
        users = ur.users;
      }
      loadError = '';
    } catch (err) {
      loadError = err instanceof Error ? err.message : 'Could not load settings';
    }
  }

  $effect(() => {
    void load();
  });

  async function loadAudiobookshelf() {
    abError = '';
    try {
      const st = await api<AudiobookshelfStatus>('/api/v1/audiobookshelf');
      abStatus = st;
      if (!abServerURL) abServerURL = defaultServerURL(st);
    } catch (err) {
      abError = err instanceof Error ? err.message : 'Could not load Audiobookshelf status';
    }
  }

  $effect(() => {
    void loadAudiobookshelf();
  });

  async function runAudiobookshelf(action: () => Promise<void>) {
    abBusy = true;
    abError = '';
    try {
      await action();
    } catch (err) {
      abError = err instanceof Error ? err.message : 'Audiobookshelf request failed';
    } finally {
      abBusy = false;
    }
  }

  function saveAudiobookshelf(e: SubmitEvent) {
    e.preventDefault();
    const body = buildSavePayload(abServerURL, abToken);
    return runAudiobookshelf(async () => {
      abStatus = await api<AudiobookshelfStatus>('/api/v1/audiobookshelf', {
        method: 'PUT',
        body: JSON.stringify(body)
      });
      abToken = '';
      feedback.success('Audiobookshelf saved. Your token is stored and will not be shown again.');
    });
  }

  function testAudiobookshelf() {
    return runAudiobookshelf(async () => {
      await api('/api/v1/audiobookshelf/test', { method: 'POST' });
      feedback.success('Audiobookshelf connection works');
    });
  }

  function syncAudiobookshelf() {
    return runAudiobookshelf(async () => {
      try {
        abStatus = await api<AudiobookshelfStatus>('/api/v1/audiobookshelf/sync', { method: 'POST' });
        feedback.success('Audiobookshelf sync finished');
      } catch (err) {
        // A failed sync records last_error server-side; refresh so the section shows it.
        await loadAudiobookshelf();
        throw err;
      }
    });
  }

  function disconnectAudiobookshelf() {
    confirmer.ask({
      title: 'Disconnect Audiobookshelf?',
      message: 'This removes your saved token and stops syncing. Reading history already synced from Audiobookshelf is kept.',
      confirmLabel: 'Disconnect',
      run: async () => {
        await api('/api/v1/audiobookshelf', { method: 'DELETE' });
        abToken = '';
        feedback.success('Audiobookshelf disconnected. Synced reading history is kept.');
        await loadAudiobookshelf();
      }
    });
  }

  async function createKey(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    createdToken = '';
    try {
      const res = await api<{ api_key: APIKey; token: string }>('/api/v1/api-keys', {
        method: 'POST',
        body: JSON.stringify({ name: keyName })
      });
      createdToken = res.token;
      keyName = '';
      feedback.success('API key created');
      await load();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not create API key';
    }
  }

  function revokeKey(key: APIKey) {
    confirmer.ask({
      title: `Revoke “${key.name}”?`,
      message: `Anything using the key starting ${key.prefix}… will stop working immediately. This cannot be undone.`,
      confirmLabel: 'Revoke key',
      run: async () => {
        await api(`/api/v1/api-keys/${key.id}`, { method: 'DELETE' });
        feedback.success(`Revoked “${key.name}”`);
        await load();
      }
    });
  }

  async function createUser(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    try {
      await api('/api/v1/users', {
        method: 'POST',
        body: JSON.stringify({ email: newEmail, display_name: newName, password: newPass, role: 'member' })
      });
      newEmail = '';
      newName = '';
      newPass = '';
      feedback.success('Household member added');
      await load();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not create user';
    }
  }
</script>

<div class="mx-auto max-w-3xl space-y-6">
  <header>
    <h1 class="font-serif-editorial text-3xl font-semibold tracking-tight" style="color: var(--ink);">Settings</h1>
    <p class="mt-1 text-sm" style="color: var(--ink-muted);">Signed in as <strong style="color: var(--ink);">{user.display_name}</strong> ({user.email}) · {user.role}</p>
  </header>

  {#if error}
    <div role="alert" class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{error}</div>
  {/if}
  {#if loadError}
    <div role="alert" class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{loadError}</div>
  {/if}

  <section class="border-t pt-5 flex items-center justify-between" style="border-color: var(--border);">
    <div>
      <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Appearance</h2>
      <p class="text-xs" style="color: var(--ink-muted);">Switch between Rag Paper (light) and Midnight Cloth (dark).</p>
    </div>
    <div class="flex gap-2">
      <button type="button" onclick={onToggleTheme} class="btn-secondary touch-target rounded-lg px-3.5 py-2 text-xs font-medium">
        {theme === 'light' ? 'Switch to Dark' : 'Switch to Light'}
      </button>
      <button type="button" onclick={onLogout} class="btn-secondary touch-target rounded-lg px-3.5 py-2 text-xs font-medium" style="color: var(--danger);">
        Sign out
      </button>
    </div>
  </section>

  <section class="border-t pt-5 space-y-3" style="border-color: var(--border);">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Offline bookstore check</h2>
        <p class="text-xs" style="color: var(--ink-muted);">
          Keeps a read-only copy of your library on this device for Scan & Check without a connection.
        </p>
      </div>
      <button type="button" onclick={onSync} disabled={syncBusy} class="btn-secondary touch-target min-h-11 rounded-lg px-3.5 text-xs font-semibold">
        {syncBusy ? 'Syncing…' : 'Sync now'}
      </button>
    </div>
    <p class="text-sm" style="color: {shellStatus.state === 'failed' ? 'var(--danger)' : 'var(--ink-body)'};">{shellLine}</p>
    <p class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-body);">
      {#if snapshot}
        {snapshot.works.length} books synced {when(snapshot.synced_at)} · usable offline until {when(snapshot.session_expires_at)}
      {:else}
        Not synced on this device yet.
      {/if}
    </p>
    {#if syncError}
      <div class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">
        Offline sync failed: {syncError}
      </div>
    {/if}
    <p class="text-xs" style="color: var(--ink-muted);">
      Signing out, switching accounts or session expiry clears it. If your session is revoked on the server, this device only notices once it is back online.
    </p>
  </section>

  <!-- API keys -->
  <section class="border-t pt-5 space-y-4" style="border-color: var(--border);">
    <div>
      <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">API Keys</h2>
      <p class="text-xs" style="color: var(--ink-muted);">
        Connect Sadie, scripts, or agents to <span class="font-mono-meta">/api/v1/</span> (<a href="/api/v1/openapi.yaml" target="_blank" class="underline" style="color: var(--pine-ink);">OpenAPI 3.1</a>).
      </p>
    </div>

    <form onsubmit={createKey} class="flex gap-2">
      <input type="text" required bind:value={keyName} placeholder="Key label (e.g. Sadie)" class="input-field flex-1 px-3 py-2 text-sm" />
      <button type="submit" class="btn-primary touch-target rounded-lg px-4 py-2 text-sm font-semibold">Create key</button>
    </form>

    {#if createdToken}
      <div class="rounded-xl border p-3 text-xs" style="background-color: var(--brass-soft); border-color: color-mix(in oklch, var(--brass) 45%, transparent); color: var(--brass-ink);">
        <div class="font-semibold">Copy this key now — it will not be shown again:</div>
        <code class="font-mono-meta mt-1 block break-all rounded bg-black/5 p-2">{createdToken}</code>
      </div>
    {/if}

    {#if keys === null}
      {#if !loadError}
        <div class="space-y-2" aria-busy="true">
          <span class="sr-only" role="status">Loading API keys…</span>
          <Skeleton class="h-5 w-1/2" />
          <Skeleton class="h-5 w-2/5" />
        </div>
      {/if}
    {:else if keys.length === 0}
      <p class="text-xs" style="color: var(--ink-muted);">No active API keys.</p>
    {:else}
      <ul class="divide-y" style="border-color: var(--border);">
        {#each keys as k (k.id)}
          <li class="flex items-center justify-between py-2.5 text-sm">
            <div>
              <span class="font-medium" style="color: var(--ink);">{k.name}</span>
              <span class="font-mono-meta ml-2 text-xs" style="color: var(--ink-faint);">{k.prefix}…</span>
            </div>
            <button type="button" onclick={() => revokeKey(k)} class="touch-target px-2 text-xs font-medium hover:underline" style="color: var(--danger);" aria-label="Revoke {k.name}">Revoke</button>
          </li>
        {/each}
      </ul>
    {/if}

    <div class="space-y-3 border-t pt-4" style="border-color: var(--border);">
      <div>
        <h3 class="text-sm font-semibold" style="color: var(--ink);">MCP connection</h3>
        <p class="text-xs" style="color: var(--ink-muted);">
          MCP uses a Bearer API key, not your session cookie, and acts as your account.
        </p>
      </div>

      <div class="flex items-center justify-between gap-2">
        <code class="font-mono-meta min-w-0 break-all text-xs" style="color: var(--ink);">{mcpURL}</code>
        <button type="button" onclick={() => copy('MCP URL', mcpURL)} class="btn-secondary touch-target shrink-0 rounded-lg px-3 py-1.5 text-xs font-medium">
          Copy URL
        </button>
      </div>

      <div class="space-y-2">
        <pre class="font-mono-meta overflow-x-auto rounded-xl border p-3 text-xs leading-relaxed" style="background-color: var(--panel); border-color: var(--border); color: var(--ink);">{mcpSnippet}</pre>
        <div class="flex items-center justify-between gap-2">
          {#if !createdToken}
            <p class="text-xs" style="color: var(--ink-faint);">
              Replace <span class="font-mono-meta">onshelf_your_key_here</span> with a key you create above.
            </p>
          {/if}
          <button type="button" onclick={() => copy('MCP config snippet', mcpSnippet)} class="btn-secondary touch-target shrink-0 rounded-lg px-3 py-1.5 text-xs font-medium">
            Copy snippet
          </button>
        </div>
      </div>
    </div>
  </section>

  <!-- Audiobookshelf -->
  <section class="border-t pt-5 space-y-4" style="border-color: var(--border);">
    <div>
      <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Audiobookshelf</h2>
      <p class="text-xs" style="color: var(--ink-muted);">Import finished listens from your Audiobookshelf server into your read history.</p>
    </div>

    {#if abError}
      <div role="alert" class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{abError}</div>
    {/if}

    {#if abStatus === null}
      {#if !abError}
        <div class="space-y-2" aria-busy="true">
          <span class="sr-only" role="status">Loading Audiobookshelf status…</span>
          <Skeleton class="h-4 w-2/3" />
          <Skeleton class="h-3 w-1/3" />
          <Skeleton class="h-11 w-full" />
        </div>
      {/if}
    {:else if !connectorEnabled(abStatus)}
      <p class="text-sm" style="color: var(--ink-muted);">
        The operator has not enabled the Audiobookshelf connector on this server. Set <span class="font-mono-meta">ONSHELF_AUDIOBOOKSHELF_URLS</span> to allow a server.
      </p>
    {:else}
      <div class="space-y-1 text-sm">
        <p style="color: var(--ink);">{statusLine(abStatus)}</p>
        {#if abStatus.last_sync_at}
          <p class="text-xs" style="color: var(--ink-muted);">Last synced {lastSyncLabel(abStatus.last_sync_at)}</p>
        {:else}
          <p class="text-xs" style="color: var(--ink-muted);">Never synced</p>
        {/if}
        {#if abStatus.last_error}
          <p class="text-xs" style="color: var(--danger);">Last error: {abStatus.last_error}</p>
        {/if}
      </div>

      <form onsubmit={saveAudiobookshelf} class="grid grid-cols-1 gap-2 sm:grid-cols-3">
        <select bind:value={abServerURL} disabled={abBusy} aria-label="Audiobookshelf server URL" class="input-field px-3 py-2 text-sm">
          {#each abStatus.allowed_server_urls as url (url)}
            <option value={url}>{url}</option>
          {/each}
        </select>
        <div class="flex items-center gap-2">
          <input type="password" autocomplete="new-password" bind:value={abToken} disabled={abBusy} placeholder={tokenPlaceholder(abStatus.linked)} aria-label="Audiobookshelf API token" class="input-field min-w-0 flex-1 px-3 py-2 text-sm" />
          {#if abStatus.linked}
            <span class="shrink-0 text-xs font-medium" style="color: var(--pine-ink);">Token saved</span>
          {/if}
        </div>
        <button type="submit" disabled={!canSaveCredentials(abServerURL, abToken, abBusy)} class="btn-primary touch-target rounded-lg px-3 py-2 text-sm font-semibold">Save</button>
      </form>

      <div class="flex flex-wrap items-center gap-2">
        <button type="button" onclick={testAudiobookshelf} disabled={!canRunAction(abStatus, abBusy)} class="btn-secondary touch-target rounded-lg px-3.5 py-2 text-xs font-medium">Test connection</button>
        <button type="button" onclick={syncAudiobookshelf} disabled={!canRunAction(abStatus, abBusy)} class="btn-primary touch-target rounded-lg px-3.5 py-2 text-xs font-semibold">Sync now</button>
        <button type="button" onclick={disconnectAudiobookshelf} disabled={!canRunAction(abStatus, abBusy)} class="btn-secondary touch-target rounded-lg px-3.5 py-2 text-xs font-medium" style="color: var(--danger);">Disconnect</button>
      </div>
      {#if abStatus.linked}
        <p class="text-xs" style="color: var(--ink-faint);">Disconnecting removes the saved token. Reading history already synced from Audiobookshelf is kept.</p>
      {/if}
    {/if}
  </section>

  <!-- Household users -->
  {#if user.role === 'admin'}
    <section class="border-t pt-5 space-y-4" style="border-color: var(--border);">
      <div>
        <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Household members</h2>
        <p class="text-xs" style="color: var(--ink-muted);">Everyone shares physical copies; each member has their own TBR, ratings, and read history.</p>
      </div>
      <ul class="space-y-1.5 text-sm">
        {#each users as u (u.id)}
          <li class="flex items-center justify-between rounded-lg border px-3 py-2" style="border-color: var(--border);">
            <span style="color: var(--ink);">{u.display_name} <span class="text-xs" style="color: var(--ink-muted);">({u.email})</span></span>
            <span class="font-mono-meta text-xs uppercase" style="color: var(--ink-faint);">{u.role}</span>
          </li>
        {/each}
      </ul>
      <form onsubmit={createUser} class="grid grid-cols-1 gap-2 pt-2 sm:grid-cols-4">
        <input type="text" required bind:value={newName} placeholder="Name" class="input-field px-3 py-2 text-sm" />
        <input type="email" required bind:value={newEmail} placeholder="Email" class="input-field px-3 py-2 text-sm" />
        <input type="password" required minlength="8" bind:value={newPass} placeholder="Password" class="input-field px-3 py-2 text-sm" />
        <button type="submit" class="btn-primary touch-target rounded-lg px-3 py-2 text-sm font-semibold">Add member</button>
      </form>
    </section>
  {/if}
</div>
