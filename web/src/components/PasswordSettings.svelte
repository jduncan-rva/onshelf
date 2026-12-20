<script lang="ts">
  import { api } from '../lib/api';
  import { feedback } from '../lib/feedback.mjs';
  import { submitSelfPassword } from '../lib/passwords.mjs';

  interface Props {
    hasPassword: boolean;
    onPasswordSet: () => void;
  }
  let { hasPassword, onPasswordSet }: Props = $props();

  let currentPassword = $state('');
  let newPassword = $state('');
  let confirmPassword = $state('');
  let busy = $state(false);
  let error = $state('');

  function clearError() {
    if (error) error = '';
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (busy) return;
    error = '';
    busy = true;
    try {
      const result = await submitSelfPassword({
        request: api,
        hasPassword,
        currentPassword,
        newPassword,
        confirmPassword
      });
      if (!result.ok) {
        error = result.error;
        return;
      }
      currentPassword = '';
      newPassword = '';
      confirmPassword = '';
      onPasswordSet();
      feedback.success(result.message);
    } finally {
      busy = false;
    }
  }
</script>

<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
  <div>
    <h2 class="text-base font-semibold" style="color: var(--ink);">Password</h2>
    <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
      {#if hasPassword}
        Change your local sign-in password. Other browser sessions are signed out; this session stays signed in.
      {:else}
        Your account signs in with SSO and has no local password yet. Set a local password to also sign in with email and password.
      {/if}
    </p>
  </div>

  <form onsubmit={submit} novalidate class="space-y-4">
    {#if error}
      <div id="settings-password-error" role="alert" class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">
        {error}
      </div>
    {/if}

    {#if hasPassword}
      <div>
        <label for="settings-current-password" class="block text-xs font-medium" style="color: var(--ink-muted);">Current password</label>
        <input
          id="settings-current-password"
          type="password"
          autocomplete="current-password"
          bind:value={currentPassword}
          oninput={clearError}
          disabled={busy}
          aria-invalid={error ? 'true' : undefined}
          class="input-field mt-1 min-h-11 w-full px-3 py-2 text-sm"
        />
      </div>
    {/if}

    <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
      <div>
        <label for="settings-new-password" class="block text-xs font-medium" style="color: var(--ink-muted);">New password</label>
        <input
          id="settings-new-password"
          type="password"
          autocomplete="new-password"
          bind:value={newPassword}
          oninput={clearError}
          disabled={busy}
          aria-describedby="settings-password-hint"
          aria-invalid={error ? 'true' : undefined}
          class="input-field mt-1 min-h-11 w-full px-3 py-2 text-sm"
        />
      </div>
      <div>
        <label for="settings-confirm-password" class="block text-xs font-medium" style="color: var(--ink-muted);">Confirm new password</label>
        <input
          id="settings-confirm-password"
          type="password"
          autocomplete="new-password"
          bind:value={confirmPassword}
          oninput={clearError}
          disabled={busy}
          aria-invalid={error ? 'true' : undefined}
          class="input-field mt-1 min-h-11 w-full px-3 py-2 text-sm"
        />
      </div>
    </div>

    <p id="settings-password-hint" class="text-xs" style="color: var(--ink-muted);">
      Use 8–72 bytes (multi-byte characters count more than once). Leading and trailing spaces are kept.
    </p>

    <button type="submit" disabled={busy} class="btn-primary touch-target min-h-11 rounded-lg px-4 py-2 text-sm font-semibold">
      {busy ? 'Saving…' : hasPassword ? 'Change password' : 'Set password'}
    </button>
  </form>
</section>
