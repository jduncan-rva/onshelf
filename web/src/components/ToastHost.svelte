<script lang="ts">
  import { feedback } from '../lib/feedback.mjs';

  let toast = $state(feedback.current());
  $effect(() => feedback.subscribe(() => { toast = feedback.current(); }));
</script>

<!-- One fixed, always-mounted live region: toasts never shift layout. -->
<div class="pointer-events-none fixed inset-x-0 bottom-4 z-[60] flex justify-center px-4" role="status" aria-live="polite" aria-atomic="true">
  {#if toast}
    <div
      class="elevated pointer-events-auto flex max-w-md items-start gap-3 rounded-xl px-4 py-3 text-sm"
      style="color: {toast.kind === 'error' ? 'var(--danger)' : 'var(--ink)'};"
    >
      <span>{toast.kind === 'error' ? 'Error: ' : ''}{toast.message}</span>
      <button type="button" onclick={() => feedback.dismiss(toast!.id)} class="touch-target -my-1 -mr-2 rounded-lg px-2 text-xs font-medium" style="color: var(--ink-muted);" aria-label="Dismiss message">
        Dismiss
      </button>
    </div>
  {/if}
</div>
