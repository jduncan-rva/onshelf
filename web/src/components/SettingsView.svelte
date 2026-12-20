<script lang="ts">
  import { api } from '../lib/api';
  import { mcpConfigSnippet, mcpEndpointURL } from '../lib/mcp.mjs';
  import type { APIKey, User } from '../lib/types';

  interface Props {
    user: User;
    theme: 'light' | 'dark';
    onToggleTheme: () => void;
    onLogout: () => void;
  }
  let { user, theme, onToggleTheme, onLogout }: Props = $props();

  let keys = $state<APIKey[]>([]);
  let users = $state<User[]>([]);
  let keyName = $state('');
  let createdToken = $state('');
  let newEmail = $state('');
  let newName = $state('');
  let newPass = $state('');
  let error = $state('');
  let notice = $state('');
  let copied = $state('');
  let copyTimer: ReturnType<typeof setTimeout> | undefined;

  const mcpURL = $derived(mcpEndpointURL(window.location.origin));
  const mcpSnippet = $derived(mcpConfigSnippet(window.location.origin, createdToken));

  async function copy(label: 'url' | 'snippet', text: string) {
    try {
      await navigator.clipboard.writeText(text);
      error = '';
      copied = label;
      clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copied = '';
      }, 2000);
    } catch {
      error = 'Could not copy to the clipboard. Select the text and copy it by hand.';
    }
  }

  async function load() {
    const kr = await api<{ api_keys: APIKey[] }>('/api/v1/api-keys');
    keys = kr.api_keys;
    if (user.role === 'admin') {
      const ur = await api<{ users: User[] }>('/api/v1/users');
      users = ur.users;
    }
  }

  $effect(() => {
    void load();
  });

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
      await load();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not create API key';
    }
  }

  async function revokeKey(id: string) {
    await api(`/api/v1/api-keys/${id}`, { method: 'DELETE' });
    await load();
  }

  async function createUser(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    notice = '';
    try {
      await api('/api/v1/users', {
        method: 'POST',
        body: JSON.stringify({ email: newEmail, display_name: newName, password: newPass, role: 'member' })
      });
      newEmail = '';
      newName = '';
      newPass = '';
      notice = 'Household member added';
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
    <div class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{error}</div>
  {/if}
  {#if notice}
    <div class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--pine-soft); color: var(--pine-ink);">{notice}</div>
  {/if}

  <section class="rounded-2xl border p-5 flex items-center justify-between" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
    <div>
      <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Appearance</h2>
      <p class="text-xs" style="color: var(--ink-muted);">Switch between Rag Paper (light) and Midnight Cloth (dark).</p>
    </div>
    <div class="flex gap-2">
      <button type="button" onclick={onToggleTheme} class="btn-secondary rounded-lg px-3.5 py-2 text-xs font-medium">
        {theme === 'light' ? 'Switch to Dark' : 'Switch to Light'}
      </button>
      <button type="button" onclick={onLogout} class="btn-secondary rounded-lg px-3.5 py-2 text-xs font-medium" style="color: var(--danger);">
        Sign out
      </button>
    </div>
  </section>

  <!-- API keys -->
  <section class="rounded-2xl border p-5 space-y-4" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
    <div>
      <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">API Keys</h2>
      <p class="text-xs" style="color: var(--ink-muted);">
        Connect Sadie, scripts, or agents to <span class="font-mono-meta">/api/v1/</span> (<a href="/api/v1/openapi.yaml" target="_blank" class="underline" style="color: var(--pine-ink);">OpenAPI 3.1</a>).
      </p>
    </div>

    <form onsubmit={createKey} class="flex gap-2">
      <input type="text" required bind:value={keyName} placeholder="Key label (e.g. Sadie)" class="input-field flex-1 px-3 py-2 text-sm" />
      <button type="submit" class="btn-primary rounded-lg px-4 py-2 text-sm font-semibold">Create key</button>
    </form>

    {#if createdToken}
      <div class="rounded-xl border p-3 text-xs" style="background-color: var(--brass-soft); border-color: color-mix(in oklch, var(--brass) 45%, transparent); color: var(--brass-ink);">
        <div class="font-semibold">Copy this key now — it will not be shown again:</div>
        <code class="font-mono-meta mt-1 block break-all rounded bg-black/5 p-2">{createdToken}</code>
      </div>
    {/if}

    {#if keys.length === 0}
      <p class="text-xs" style="color: var(--ink-faint);">No active API keys.</p>
    {:else}
      <ul class="divide-y" style="border-color: var(--border);">
        {#each keys as k (k.id)}
          <li class="flex items-center justify-between py-2.5 text-sm">
            <div>
              <span class="font-medium" style="color: var(--ink);">{k.name}</span>
              <span class="font-mono-meta ml-2 text-xs" style="color: var(--ink-faint);">{k.prefix}…</span>
            </div>
            <button type="button" onclick={() => revokeKey(k.id)} class="text-xs font-medium hover:underline" style="color: var(--danger);">Revoke</button>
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
        <button type="button" onclick={() => copy('url', mcpURL)} class="btn-secondary shrink-0 rounded-lg px-3 py-1.5 text-xs font-medium">
          {copied === 'url' ? 'Copied' : 'Copy URL'}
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
          <button type="button" onclick={() => copy('snippet', mcpSnippet)} class="btn-secondary shrink-0 rounded-lg px-3 py-1.5 text-xs font-medium">
            {copied === 'snippet' ? 'Copied' : 'Copy snippet'}
          </button>
        </div>
      </div>
    </div>
  </section>

  <!-- Household users -->
  {#if user.role === 'admin'}
    <section class="rounded-2xl border p-5 space-y-4" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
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
        <button type="submit" class="btn-primary rounded-lg px-3 py-2 text-sm font-semibold">Add member</button>
      </form>
    </section>
  {/if}
</div>
