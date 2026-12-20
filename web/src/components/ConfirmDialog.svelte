<script lang="ts">
  import { confirmer } from '../lib/feedback.mjs';
  import { validateNewPassword } from '../lib/passwords.mjs';

  let state = $state(confirmer.current());
  let dialog = $state<HTMLDialogElement | null>(null);
  let cancelBtn = $state<HTMLButtonElement | null>(null);
  let newPasswordInput = $state<HTMLInputElement | null>(null);
  let trigger: HTMLElement | null = null;
  let newPassword = $state('');
  let confirmPassword = $state('');
  let localError = $state('');

  function clearPasswords() {
    newPassword = '';
    confirmPassword = '';
    localError = '';
  }

  $effect(() => confirmer.subscribe(() => { state = confirmer.current(); }));

  // Open in the top layer (above the drawer) and close with focus restored.
  $effect(() => {
    if (!dialog) return;
    if (state && !dialog.open) {
      trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null;
      clearPasswords();
      dialog.showModal();
      if (state.password) {
        newPasswordInput?.focus();
      } else {
        cancelBtn?.focus();
      }
    } else if (!state && dialog.open) {
      clearPasswords();
      dialog.close();
      const target = trigger?.isConnected ? trigger : [...document.querySelectorAll<HTMLElement>('[data-focus-fallback]')].at(-1);
      if (target) {
        if (!target.matches('button, a, input, select, textarea, [tabindex]')) target.tabIndex = -1;
        target.focus();
      }
      trigger = null;
    }
  });

  function onCancel(e: Event) {
    // Escape: keep the native dialog under our control and stop it reaching the drawer.
    e.preventDefault();
    confirmer.cancel();
  }

  function onPasswordSubmit(e: SubmitEvent) {
    e.preventDefault();
    if (!state || state.busy) return;
    const validationError = validateNewPassword(newPassword, confirmPassword);
    if (validationError) {
      localError = validationError;
      return;
    }
    localError = '';
    void confirmer.confirm(newPassword);
  }
</script>

<dialog
  bind:this={dialog}
  oncancel={onCancel}
  class="confirm-dialog elevated {state?.password ? 'w-full' : ''}"
  aria-labelledby="confirm-title"
  aria-describedby="confirm-message"
>
  {#if state}
    <div class="p-6">
      <h2 id="confirm-title" class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">{state.title}</h2>
      <p id="confirm-message" class="mt-2 text-sm" style="color: var(--ink-body);">{state.message}</p>
      {#if state.password}
        <form onsubmit={onPasswordSubmit} novalidate class="mt-4 space-y-3">
          <div>
            <label for="confirm-new-password" class="block text-xs font-medium" style="color: var(--ink-muted);">New password</label>
            <input
              id="confirm-new-password"
              type="password"
              autocomplete="new-password"
              bind:this={newPasswordInput}
              bind:value={newPassword}
              oninput={() => { localError = ''; }}
              disabled={state.busy}
              aria-describedby="confirm-password-hint"
              aria-invalid={localError || state.error ? 'true' : undefined}
              class="input-field mt-1 min-h-11 w-full px-3 py-2 text-sm"
            />
          </div>
          <div>
            <label for="confirm-repeat-password" class="block text-xs font-medium" style="color: var(--ink-muted);">Confirm new password</label>
            <input
              id="confirm-repeat-password"
              type="password"
              autocomplete="new-password"
              bind:value={confirmPassword}
              oninput={() => { localError = ''; }}
              disabled={state.busy}
              aria-invalid={localError || state.error ? 'true' : undefined}
              class="input-field mt-1 min-h-11 w-full px-3 py-2 text-sm"
            />
          </div>
          <p id="confirm-password-hint" class="text-xs" style="color: var(--ink-muted);">
            Use 8–72 bytes (multi-byte characters count more than once). Leading and trailing spaces are kept.
          </p>
          {#if localError || state.error}
            <p role="alert" class="text-sm" style="color: var(--danger);">{localError || state.error}</p>
          {/if}
          <div class="mt-5 flex flex-wrap justify-end gap-2">
            <button type="button" bind:this={cancelBtn} onclick={() => confirmer.cancel()} disabled={state.busy} class="btn-secondary touch-target min-h-11 rounded-lg px-4 text-sm font-medium">Cancel</button>
            <button
              type="submit"
              disabled={state.busy}
              class="touch-target min-h-11 rounded-lg px-4 text-sm font-semibold"
              style="background-color: var(--danger); color: var(--pine-on);"
            >
              {state.busy ? 'Working…' : state.confirmLabel}
            </button>
          </div>
        </form>
      {:else}
        {#if state.error}
          <p role="alert" class="mt-3 text-sm" style="color: var(--danger);">{state.error}</p>
        {/if}
        <div class="mt-5 flex justify-end gap-2">
          <button type="button" bind:this={cancelBtn} onclick={() => confirmer.cancel()} disabled={state.busy} class="btn-secondary touch-target min-h-9 rounded-lg px-4 text-sm font-medium">Cancel</button>
          <button
            type="button"
            onclick={() => void confirmer.confirm()}
            disabled={state.busy}
            class="touch-target min-h-9 rounded-lg px-4 text-sm font-semibold"
            style="background-color: var(--danger); color: var(--pine-on);"
          >
            {state.busy ? 'Working…' : state.confirmLabel}
          </button>
        </div>
      {/if}
    </div>
  {/if}
</dialog>
