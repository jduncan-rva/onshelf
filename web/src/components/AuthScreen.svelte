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
    class="w-full max-w-md"
  >
    <div class="mb-6 flex flex-col items-center text-center">
      <BrandMark size={64} />
      <h1 class="page-title mt-3">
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
        class="alert alert-info mb-4"
      >
        <span>{notice}</span>
        {#if onRetry}
          <button type="button" onclick={onRetry} class="btn-secondary">Try again</button>
        {/if}
      </div>
    {/if}

    {#if error}
      <div
        role="alert"
        class="alert alert-error mb-4"
      >
        {error}
      </div>
    {/if}

    {#if !needsSetup && ssoEnabled}
      <a
        href="/api/v1/auth/sso/start"
        onclick={startSSO}
        class="btn-secondary flex w-full justify-center"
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
          <label for="display_name" class="field-label mb-1.5">
            Display name
          </label>
          <input
            id="display_name"
            type="text"
            required
            bind:value={displayName}
            placeholder="Alex"
            class="input-field w-full"
          />
        </div>
      {/if}

      <div>
        <label for="email" class="field-label mb-1.5">
          Email
        </label>
        <input
          id="email"
          type="email"
          required
          autocomplete="email"
          bind:value={email}
          placeholder="reader@example.com"
          class="input-field w-full"
        />
      </div>

      <div>
        <label for="password" class="field-label mb-1.5">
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
          class="input-field w-full"
        />
      </div>

      <button type="submit" disabled={busy} class="btn-primary w-full">
        {busy ? 'Working…' : needsSetup ? 'Create admin account' : 'Sign in'}
      </button>
    </form>

    <div class="mt-6 text-center text-xs" style="color: var(--ink-faint);">
      Self-hosted home library · <a href="https://onshelf.cc/" target="_blank" rel="noopener" class="font-mono-meta" style="color: inherit;">onshelf.cc</a>
    </div>
  </div>
</div>
