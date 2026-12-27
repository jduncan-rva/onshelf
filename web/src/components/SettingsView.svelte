<script lang="ts">
  import LlmSettings from './LlmSettings.svelte';
  import EmbeddingSettings from './EmbeddingSettings.svelte';
  import RerankerSettings from './RerankerSettings.svelte';
  import BulkIsbnImport from './BulkIsbnImport.svelte';
  import OpenWarningsSettings from './OpenWarningsSettings.svelte';
  import HouseholdSearchLinks from './HouseholdSearchLinks.svelte';
  import ImportView from './ImportView.svelte';
  import PasswordSettings from './PasswordSettings.svelte';
  import VersionSettings from './VersionSettings.svelte';
  import FamiliesSettings from './FamiliesSettings.svelte';
  import InstanceAdminsSettings from './InstanceAdminsSettings.svelte';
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
  import { canManageInstanceAdmins } from '../lib/instanceAdmins.mjs';
  import { mcpConfigSnippet, mcpEndpointURL } from '../lib/mcp.mjs';
  import { canResetMemberPassword, createResetPasswordSpec } from '../lib/passwords.mjs';
  import {
    apiKeyCreatedLabel,
    apiKeyUsageLabel,
    buildCreateUserPayload,
    DEFAULT_HOUSEHOLD_ROLE,
    familyNameLabel,
    HOUSEHOLD_ROLE_OPTIONS,
    settingsPermissions
  } from '../lib/settings.mjs';
  import type { APIKey, AudiobookshelfStatus, OfflineSnapshot, ShellStatus, User } from '../lib/types';

  type SettingsSection = 'personal' | 'data' | 'household' | 'instance';

  interface Props {
    user: User;
    section: SettingsSection;
    shellStatus: ShellStatus;
    snapshot: OfflineSnapshot | null;
    syncBusy: boolean;
    syncError: string;
    onSync: () => void;
    onImported: () => void;
    onSelectSection: (section: SettingsSection) => void;
    onPasswordSet: () => void;
  }
  let { user, section, shellStatus, snapshot, syncBusy, syncError, onSync, onImported, onSelectSection, onPasswordSet }: Props = $props();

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
  let users = $state<User[] | null>(null);
  let usersError = $state('');
  let keyName = $state('');
  let createdToken = $state('');
  let newEmail = $state('');
  let newName = $state('');
  let newPass = $state('');
  let newRole = $state<'member' | 'admin'>(DEFAULT_HOUSEHOLD_ROLE);
  let error = $state('');
  let backfillBusy = $state(false);
  let backfillError = $state('');
  let backfillResult = $state('');
  async function backfill() {
    backfillBusy = true; backfillError = ''; backfillResult = '';
    try {
      const result = await api<{ queued: number }>('/api/v1/impression-extractions/backfill', { method: 'POST' });
      backfillResult = `Queued ${result.queued} reflections for extraction.`;
    } catch (err) { backfillError = err instanceof Error ? err.message : 'Could not queue extraction'; }
    finally { backfillBusy = false; }
  }

  let tagBackfillBusy = $state(false);
  let tagBackfillError = $state('');
  let tagBackfillResult = $state('');
  async function backfillTags() {
    tagBackfillBusy = true; tagBackfillError = ''; tagBackfillResult = '';
    try {
      const result = await api<{ queued: number }>('/api/v1/works/tags/backfill', { method: 'POST' });
      tagBackfillResult = `Queued ${result.queued} books for tag indexing.`;
    } catch (err) { tagBackfillError = err instanceof Error ? err.message : 'Could not queue tag indexing'; }
    finally { tagBackfillBusy = false; }
  }

  let abStatus = $state<AudiobookshelfStatus | null>(null);
  let abServerURL = $state('');
  let abToken = $state('');
  let abBusy = $state(false);
  let abError = $state('');

  const familyName = $derived(familyNameLabel(user.family_name));
  const mcpURL = $derived(mcpEndpointURL(window.location.origin));
  const mcpSnippet = $derived(mcpConfigSnippet(window.location.origin, createdToken));

  const permissions = $derived(settingsPermissions(user));
  let grantsRevision = $state(0);

  // Family writes bump the grants revision; caller-family or self-revoke changes reload so the session re-bootstraps.
  function handleFamilyChanged(refreshSession: boolean) {
    grantsRevision += 1;
    if (refreshSession) window.location.reload();
  }

  function handleSelfRevoke() {
    window.location.reload();
  }
  const sections = $derived<{ id: SettingsSection; label: string; href: string }[]>([
    { id: 'personal', label: 'Personal', href: '/settings' },
    { id: 'data', label: 'Data / Import & Export', href: '/settings/data' },
    ...(permissions.household ? [{ id: 'household' as const, label: 'Admin / Household', href: '/settings/household' }] : []),
    ...(permissions.instance ? [{ id: 'instance' as const, label: 'Instance', href: '/settings/instance' }] : [])
  ]);

  function handleSectionClick(e: MouseEvent, next: SettingsSection) {
    if (!e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey && e.button === 0) {
      e.preventDefault();
      onSelectSection(next);
    }
  }

  async function copy(what: string, text: string) {
    try {
      await navigator.clipboard.writeText(text);
      feedback.success(`Copied ${what}`);
    } catch {
      feedback.error(null, 'Could not copy to the clipboard. Select the text and copy it by hand.');
    }
  }

  async function loadKeys() {
    try {
      const kr = await api<{ api_keys: APIKey[] }>('/api/v1/api-keys');
      keys = kr.api_keys;
      loadError = '';
    } catch (err) {
      loadError = err instanceof Error ? err.message : 'Could not load API keys';
    }
  }

  async function loadUsers() {
    if (user.role !== 'admin') return;
    try {
      const ur = await api<{ users: User[] }>('/api/v1/users');
      users = ur.users;
      usersError = '';
    } catch (err) {
      usersError = err instanceof Error ? err.message : 'Could not load household members';
    }
  }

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
    if (section === 'personal') {
      void loadKeys();
      void loadAudiobookshelf();
    } else if (section === 'household' && permissions.household) {
      void loadUsers();
    }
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
      message: 'This removes your saved token and stops syncing. Audiobook copies synced only through your account will be removed from your library. Your manual copies and reading history are kept.',
      confirmLabel: 'Disconnect',
      run: async () => {
        await api('/api/v1/audiobookshelf', { method: 'DELETE' });
        abToken = '';
        feedback.success('Audiobookshelf disconnected. Manual copies and reading history are kept.');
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
      await loadKeys();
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
        await api(`/api/v1/api-keys/${encodeURIComponent(key.id)}`, { method: 'DELETE' });
        feedback.success(`Revoked “${key.name}”`);
        await loadKeys();
      }
    });
  }

  async function createUser(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    try {
      await api('/api/v1/users', {
        method: 'POST',
        body: JSON.stringify(
          buildCreateUserPayload({ email: newEmail, displayName: newName, password: newPass, role: newRole })
        )
      });
      newEmail = '';
      newName = '';
      newPass = '';
      newRole = DEFAULT_HOUSEHOLD_ROLE;
      feedback.success('Household member added');
      await loadUsers();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not create user';
    }
  }

  function resetMemberPassword(target: User) {
    if (!canResetMemberPassword(target, user.id)) return;
    confirmer.ask(
      createResetPasswordSpec({
        target,
        request: api,
        onSuccess: (member) => {
          feedback.success(`Password reset for ${member.display_name}. Their active browser sessions were signed out.`);
        }
      })
    );
  }
</script>

<div class="mx-auto max-w-4xl space-y-6">
  <header class="space-y-4">
    <div>
      <h1 class="page-title sr-only md:not-sr-only">Settings</h1>
      <p class="text-sm md:mt-1" style="color: var(--ink-muted);">
        Signed in as <strong style="color: var(--ink);">{user.display_name}</strong> ({user.email}){#if familyName} · {familyName}{/if} · <span class="font-mono-meta text-xs">{user.role}</span>
      </p>
    </div>

    <nav aria-label="Settings sections" class="flex flex-nowrap gap-1 overflow-x-auto border-b" style="border-color: var(--border); scrollbar-width: none;">
      {#each sections as item (item.id)}
        <a
          href={item.href}
          onclick={(e) => handleSectionClick(e, item.id)}
          aria-current={section === item.id ? 'page' : undefined}
          class="inline-flex min-h-11 shrink-0 items-center whitespace-nowrap border-b-2 px-3 py-2 text-sm font-medium transition-colors duration-150"
          style={section === item.id
            ? 'border-color: var(--pine); color: var(--pine-ink); font-weight: 600;'
            : 'border-color: transparent; color: var(--ink-muted);'}
        >
          {item.label}
        </a>
      {/each}
    </nav>
  </header>

  {#if error}
    <div role="alert" class="alert alert-error">{error}</div>
  {/if}

  {#if section === 'data'}
    <ImportView {onImported} embedded />
    <BulkIsbnImport />
    <section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
      <div><h2 class="section-heading">Extract impressions</h2><p class="mt-1 text-xs" style="color: var(--ink-muted);">Queue your unlocked reflections without impressions for extraction.</p></div>
      <div class="space-y-3"><button type="button" class="btn-secondary" disabled={backfillBusy} onclick={backfill}>{backfillBusy ? 'Queueing…' : 'Queue missing impressions'}</button>{#if backfillError}<div role="alert" class="alert alert-error">{backfillError}</div>{/if}{#if backfillResult}<p role="status" class="text-sm">{backfillResult}</p>{/if}</div>
    </section>
    <section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
      <div><h2 class="section-heading">Index book tags</h2><p class="mt-1 text-xs" style="color: var(--ink-muted);">Queue books without index tags to improve search and research.</p></div>
      <div class="space-y-3"><button type="button" class="btn-secondary" disabled={tagBackfillBusy} onclick={backfillTags}>{tagBackfillBusy ? 'Queueing…' : 'Index missing tags'}</button>{#if tagBackfillError}<div role="alert" class="alert alert-error">{tagBackfillError}</div>{/if}{#if tagBackfillResult}<p role="status" class="text-sm">{tagBackfillResult}</p>{/if}</div>
    </section>
    <OpenWarningsSettings {user} />
  {:else if section === 'household' && permissions.household}
    {#if usersError}
      <div role="alert" class="alert alert-error">{usersError}</div>
    {/if}

    <section class="grid grid-cols-1 gap-6 pt-2 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10">
      <div>
        <h2 class="section-heading">Household members</h2>
        <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
          Everyone has their own library of copies, TBR, ratings, private notes, and read history while sharing the book catalog.
        </p>
      </div>

      <div class="space-y-6">
        {#if users === null}
          {#if !usersError}
            <div class="space-y-2.5" aria-busy="true">
              <span class="sr-only" role="status">Loading household members…</span>
              <Skeleton class="h-5 w-2/3" />
              <Skeleton class="h-5 w-1/2" />
            </div>
          {/if}
        {:else}
          <ul class="divide-y text-sm" style="border-color: var(--border);">
            {#each users as u (u.id)}
              <li class="flex flex-wrap items-center justify-between gap-2 py-2.5">
                <span class="min-w-0" style="color: var(--ink);">
                  {u.display_name} <span class="text-xs" style="color: var(--ink-muted);">({u.email})</span>
                  {#if u.id === user.id}
                    <span class="ml-1 text-xs font-medium" style="color: var(--pine-ink);">(you)</span>
                  {/if}
                </span>
                <div class="flex shrink-0 items-center gap-3">
                  <span class="font-mono-meta text-xs uppercase" style="color: var(--ink-faint);">{u.role}</span>
                  {#if canResetMemberPassword(u, user.id)}
                    <button
                      type="button"
                      onclick={() => resetMemberPassword(u)}
                      class="btn-secondary"
                      aria-label="Reset password for {u.display_name}"
                    >
                      Reset password
                    </button>
                  {/if}
                </div>
              </li>
            {/each}
          </ul>
        {/if}

        <form onsubmit={createUser} class="space-y-3 border-t pt-5" style="border-color: var(--border);">
          <h3 class="subsection-heading">Add a household member</h3>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div>
              <label for="member-name" class="field-label">Name</label>
              <input id="member-name" type="text" required bind:value={newName} placeholder="Display name" class="input-field mt-1 w-full" />
            </div>
            <div>
              <label for="member-email" class="field-label">Email</label>
              <input id="member-email" type="email" required bind:value={newEmail} placeholder="name@example.com" class="input-field mt-1 w-full" />
            </div>
            <div>
              <label for="member-password" class="field-label">Password</label>
              <input id="member-password" type="password" required minlength="8" bind:value={newPass} placeholder="At least 8 characters" class="input-field mt-1 w-full" />
            </div>
            <div>
              <label for="member-role" class="field-label">Role</label>
              <select id="member-role" bind:value={newRole} class="input-field mt-1 w-full">
                {#each HOUSEHOLD_ROLE_OPTIONS as option (option.value)}
                  <option value={option.value}>{option.label}</option>
                {/each}
              </select>
            </div>
          </div>
          <button type="submit" class="btn-primary">Add member</button>
        </form>
      </div>
    </section>
    <EmbeddingSettings mode="backfill" />
    <HouseholdSearchLinks />
  {:else if section === 'instance' && permissions.instance}
    <VersionSettings />
    <FamiliesSettings {user} onChanged={handleFamilyChanged} />
    {#if canManageInstanceAdmins(user)}
      <InstanceAdminsSettings {user} revision={grantsRevision} onSelfRevoke={handleSelfRevoke} />
    {/if}
    {#if permissions.providers}
      <LlmSettings />
      <EmbeddingSettings mode="provider" />
      <RerankerSettings />
    {:else}
      <p class="text-sm" style="color: var(--ink-muted);">AI provider settings are unavailable without household admin access.</p>
    {/if}
  {:else}
    {#if loadError}
      <div role="alert" class="alert alert-error">{loadError}</div>
    {/if}

    <!-- Offline bookstore check -->
    <section class="grid grid-cols-1 gap-6 pt-2 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10">
      <div>
        <h2 class="section-heading">Offline bookstore check</h2>
        <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
          Keeps a read-only copy of your library on this device for Scan &amp; Check without a connection.
        </p>
      </div>

      <div class="space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <p class="text-sm" style="color: {shellStatus.state === 'failed' ? 'var(--danger)' : 'var(--ink-body)'};">{shellLine}</p>
          <button type="button" onclick={onSync} disabled={syncBusy} class="btn-secondary shrink-0">
            {syncBusy ? 'Syncing…' : 'Sync now'}
          </button>
        </div>
        <p class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-body);">
          {#if snapshot}
            {snapshot.works.length} books synced {when(snapshot.synced_at)} · usable offline until {when(snapshot.session_expires_at)}
          {:else}
            Not synced on this device yet.
          {/if}
        </p>
        {#if syncError}
          <div role="alert" class="alert alert-error">
            Offline sync failed: {syncError}
          </div>
        {/if}
        <p class="text-xs" style="color: var(--ink-muted);">
          Signing out, switching accounts or session expiry clears it. If your session is revoked on the server, this device only notices once it is back online.
        </p>
      </div>
    </section>

    <PasswordSettings hasPassword={user.has_password} {onPasswordSet} />

    <!-- API keys & MCP -->
    <section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
      <div>
        <h2 class="section-heading">API Keys &amp; MCP</h2>
        <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
          Connect scripts, assistants, or agents to <span class="font-mono-meta">/api/v1/</span> (<a href="/api/v1/openapi.yaml" target="_blank" rel="noopener noreferrer" class="underline" style="color: var(--pine-ink);">OpenAPI 3.1</a>, <a href="https://onshelf.cc/docs/" target="_blank" rel="noopener" class="underline" style="color: var(--pine-ink);">Documentation</a>).
        </p>
      </div>

      <div class="space-y-4">
        <form onsubmit={createKey} class="space-y-1.5">
          <label for="api-key-name" class="field-label">New key label</label>
          <div class="flex flex-wrap gap-2">
            <input id="api-key-name" type="text" required bind:value={keyName} placeholder="e.g. Home Assistant script" class="input-field min-w-0 flex-1" />
            <button type="submit" class="btn-primary shrink-0">Create key</button>
          </div>
        </form>

        {#if createdToken}
          <div class="space-y-1.5 text-xs" style="color: var(--ink-body);">
            <div class="font-semibold" style="color: var(--ink);">Copy this key now — it will not be shown again:</div>
            <code class="font-mono-meta block break-all rounded-lg border p-2.5" style="background-color: var(--panel); border-color: var(--border); color: var(--ink);">{createdToken}</code>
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
              <li class="flex flex-wrap items-center justify-between gap-2 py-2.5 text-sm">
                <div class="min-w-0">
                  <span class="font-medium" style="color: var(--ink);">{k.name}</span>
                  <span class="font-mono-meta ml-2 text-xs" style="color: var(--ink-faint);">{k.prefix}…</span>
                  <p class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink-muted);">
                    {apiKeyUsageLabel(k.last_used_at)} · {apiKeyCreatedLabel(k.created_at)}
                  </p>
                </div>
                <button type="button" onclick={() => revokeKey(k)} class="btn-destructive" aria-label="Revoke {k.name}">Revoke</button>
              </li>
            {/each}
          </ul>
        {/if}

        <div class="space-y-3 border-t pt-4" style="border-color: var(--border);">
          <div>
            <h3 class="subsection-heading">MCP connection</h3>
            <p class="text-xs" style="color: var(--ink-muted);">
              MCP uses a Bearer API key, not your session cookie, and acts as your account.
            </p>
          </div>

          <div class="flex flex-wrap items-center justify-between gap-2">
            <code class="font-mono-meta min-w-0 break-all text-xs" style="color: var(--ink);">{mcpURL}</code>
            <button type="button" onclick={() => copy('MCP URL', mcpURL)} class="btn-secondary shrink-0">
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
              <button type="button" onclick={() => copy('MCP config snippet', mcpSnippet)} class="btn-secondary shrink-0">
                Copy snippet
              </button>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Audiobookshelf -->
    <section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
      <div>
        <h2 class="section-heading">Audiobookshelf</h2>
        <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
          Keep your audiobook shelf in sync with your Audiobookshelf server, and import your finished listens into your personal read history.
        </p>
      </div>

      <div class="space-y-4">
        {#if abError}
          <div role="alert" class="alert alert-error">{abError}</div>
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

          <form onsubmit={saveAudiobookshelf} class="grid grid-cols-1 gap-3 sm:grid-cols-3 sm:items-end">
            <div>
              <label for="ab-server-url" class="field-label">Server URL</label>
              <select id="ab-server-url" bind:value={abServerURL} disabled={abBusy} class="input-field mt-1 w-full">
                {#each abStatus.allowed_server_urls as url (url)}
                  <option value={url}>{url}</option>
                {/each}
              </select>
            </div>
            <div>
              <label for="ab-api-token" class="field-label flex items-center justify-between">
                <span>API token</span>
                {#if abStatus.linked}
                  <span style="color: var(--pine-ink);">Saved</span>
                {/if}
              </label>
              <input id="ab-api-token" type="password" autocomplete="new-password" bind:value={abToken} disabled={abBusy} placeholder={tokenPlaceholder(abStatus.linked)} class="input-field mt-1 w-full" />
            </div>
            <button type="submit" disabled={!canSaveCredentials(abServerURL, abToken, abBusy)} class="btn-primary">Save</button>
          </form>

          <div class="flex flex-wrap items-center gap-2">
            <button type="button" onclick={testAudiobookshelf} disabled={!canRunAction(abStatus, abBusy)} class="btn-secondary">Test connection</button>
            <button type="button" onclick={syncAudiobookshelf} disabled={!canRunAction(abStatus, abBusy)} class="btn-primary">Sync now</button>
            <button type="button" onclick={disconnectAudiobookshelf} disabled={!canRunAction(abStatus, abBusy)} class="btn-destructive">Disconnect</button>
          </div>
          {#if abStatus.linked}
            <p class="text-xs" style="color: var(--ink-faint);">Disconnecting removes the saved token. Audiobookshelf copies synced only through this account are removed from your library; your manual copies and reading history are kept.</p>
          {/if}
        {/if}
      </div>
    </section>
  {/if}
</div>
