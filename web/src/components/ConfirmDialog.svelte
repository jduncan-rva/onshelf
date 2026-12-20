<script lang="ts">
  import { confirmer } from '../lib/feedback.mjs';

  let state = $state(confirmer.current());
  let dialog = $state<HTMLDialogElement | null>(null);
  let cancelBtn = $state<HTMLButtonElement | null>(null);
  let trigger: HTMLElement | null = null;

  $effect(() => confirmer.subscribe(() => { state = confirmer.current(); }));

  // Open in the top layer (above the drawer) and close with focus restored.
  $effect(() => {
    if (!dialog) return;
    if (state && !dialog.open) {
      trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null;
      dialog.showModal();
      cancelBtn?.focus();
    } else if (!state && dialog.open) {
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
</script>

<dialog
  bind:this={dialog}
  oncancel={onCancel}
  class="confirm-dialog elevated"
  aria-labelledby="confirm-title"
  aria-describedby="confirm-message"
>
  {#if state}
    <div class="p-6">
      <h2 id="confirm-title" class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">{state.title}</h2>
      <p id="confirm-message" class="mt-2 text-sm" style="color: var(--ink-body);">{state.message}</p>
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
    </div>
  {/if}
</dialog>
