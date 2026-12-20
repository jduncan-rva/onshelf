<script lang="ts">
  import BrandMark from './BrandMark.svelte';
  import { api } from '../lib/api';
  import { ssoErrorMessage } from '../lib/sso.mjs';
  import type { User } from '../lib/types';

  interface Props {
    needsSetup: boolean;
    ssoEnabled: boolean;
    ssoLabel: string;
    ssoError: string;
    /** Session/offline state to explain, e.g. a pending server sign-out. */
    notice: string;
    /** Shown when the server could not be reached or a sign-out is pending. */
    onRetry: (() => void) | null;
    /** Finishes a pending server sign-out; false while it still cannot reach OnShelf. */
    beforeSignIn: () => Promise<boolean>;
    onSuccess: (user: User) => void;
  }
  let { needsSetup, ssoEnabled, ssoLabel, ssoError, notice, onRetry, beforeSignIn, onSuccess }: Props = $props();

  const PENDING_ERROR = "Can't reach OnShelf to finish the earlier sign-out. Try again once you are online.";

  let email = $state('');
  let displayName = $state('');
  let password = $state('');
  let busy = $state(false);
  let error = $state(ssoError ? ssoErrorMessage(ssoError, ssoLabel) : '');

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    busy = true;
    try {
      if (!(await beforeSignIn())) {
        error = PENDING_ERROR;
        return;
      }
      if (needsSetup) {
        const res = await api<{ user: User }>('/api/v1/auth/setup', {
          method: 'POST',
          body: JSON.stringify({ email, display_name: displayName, password })
        });
        onSuccess(res.user);
      } else {
        const res = await api<{ user: User }>('/api/v1/auth/login', {
          method: 'POST',
          body: JSON.stringify({ email, password })
        });
        onSuccess(res.user);
      }
    } catch (err) {
      error = err instanceof Error ? err.message : 'Authentication failed';
    } finally {
      busy = false;
    }
  }

  async function startSSO(e: MouseEvent) {
    e.preventDefault();
    const href = (e.currentTarget as HTMLAnchorElement).href;
    error = '';
    busy = true;
    try {
      if (await beforeSignIn()) window.location.assign(href);
      else error = PENDING_ERROR;
    } finally {
      busy = false;
    }
  }
</script>

<div class="canvas-bg flex min-h-screen items-center justify-center p-6">
  <div
    class="w-full max-w-md rounded-2xl border p-8"
    style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);"
  >
    <div class="mb-6 flex flex-col items-center text-center">
      <BrandMark size={64} />
      <h1 class="font-serif-editorial mt-3 text-3xl font-semibold tracking-tight" style="color: var(--ink);">
        OnShelf
      </h1>
      <p class="mt-1.5 text-sm" style="color: var(--ink-muted);">
        {needsSetup
          ? 'Create your household admin account to start cataloging.'
          : 'Sign in to check your home library and reading list.'}
      </p>
    </div>

    {#if notice}
      <div
        role="status"
        class="mb-4 flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3.5 py-2.5 text-sm"
        style="background-color: var(--panel); border-color: var(--border-strong); color: var(--ink-body);"
      >
        <span>{notice}</span>
        {#if onRetry}
          <button type="button" onclick={onRetry} class="btn-secondary min-h-11 rounded-lg px-3 text-xs font-semibold">Try again</button>
        {/if}
      </div>
    {/if}

    {#if error}
      <div
        role="alert"
        class="mb-4 rounded-lg border px-3.5 py-2.5 text-sm"
        style="background-color: var(--danger-soft); border-color: color-mix(in oklch, var(--danger) 35%, transparent); color: var(--danger);"
      >
        {error}
      </div>
    {/if}

    {#if !needsSetup && ssoEnabled}
      <a
        href="/api/v1/auth/sso/start"
        onclick={startSSO}
        class="btn-secondary flex min-h-11 w-full items-center justify-center rounded-xl px-4 py-2.5 text-sm font-semibold"
        style="background-color: var(--surface); border-color: var(--border-strong); color: var(--ink);"
      >
        Sign in with {ssoLabel}
      </a>

      <div class="my-5 flex items-center gap-3 text-xs uppercase tracking-wide" style="color: var(--ink-faint);">
        <span class="h-px flex-1" style="background-color: var(--border);"></span>
        or
        <span class="h-px flex-1" style="background-color: var(--border);"></span>
      </div>
    {/if}

    <form onsubmit={submit} class="space-y-4">
      {#if needsSetup}
        <div>
          <label for="display_name" class="mb-1.5 block text-xs font-medium uppercase tracking-wide" style="color: var(--ink-muted);">
            Display name
          </label>
          <input
            id="display_name"
            type="text"
            required
            bind:value={displayName}
            placeholder="Jamie"
            class="input-field w-full px-3.5 py-2.5 text-sm"
          />
        </div>
      {/if}

      <div>
        <label for="email" class="mb-1.5 block text-xs font-medium uppercase tracking-wide" style="color: var(--ink-muted);">
          Email
        </label>
        <input
          id="email"
          type="email"
          required
          autocomplete="email"
          bind:value={email}
          placeholder="reader@household.local"
          class="input-field w-full px-3.5 py-2.5 text-sm"
        />
      </div>

      <div>
        <label for="password" class="mb-1.5 block text-xs font-medium uppercase tracking-wide" style="color: var(--ink-muted);">
          Password
        </label>
        <input
          id="password"
          type="password"
          required
          minlength={needsSetup ? 8 : 1}
          autocomplete={needsSetup ? 'new-password' : 'current-password'}
          bind:value={password}
          placeholder={needsSetup ? 'At least 8 characters' : 'Your password'}
          class="input-field w-full px-3.5 py-2.5 text-sm"
        />
      </div>

      <button type="submit" disabled={busy} class="btn-primary w-full rounded-xl px-4 py-2.5 text-sm font-semibold">
        {busy ? 'Working…' : needsSetup ? 'Create admin account' : 'Sign in'}
      </button>
    </form>

    <div class="mt-6 text-center text-xs" style="color: var(--ink-faint);">
      Self-hosted home library · <span class="font-mono-meta">onshelf.cc</span>
    </div>
  </div>
</div>
