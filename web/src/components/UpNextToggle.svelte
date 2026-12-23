<script lang="ts">
  import { api } from '../lib/api';
  import { feedback } from '../lib/feedback.mjs';
  import { toggleUpNextMembership } from '../lib/upNext.mjs';

  type Change =
    | { kind: 'added'; queue: any[] }
    | { kind: 'removed'; workId: string; position: number };

  let { workId, title, position = null, onChange }: {
    workId: string;
    title: string;
    position?: number | null;
    onChange: (change: Change) => void;
  } = $props();

  let busy = $state(false);
  // Optimistic flip while the request is in flight; undefined follows the prop.
  let optimistic = $state<boolean | undefined>(undefined);
  const propQueued = $derived(Number.isInteger(position) && (position as number) > 0);
  const queued = $derived(optimistic ?? propQueued);

  async function toggle() {
    if (busy) return;
    busy = true;
    optimistic = !queued;
    const change = await toggleUpNextMembership({
      workId,
      title,
      position,
      request: (path: string, init: RequestInit) => api<any>(path, init),
      notify: feedback
    });
    optimistic = undefined;
    busy = false;
    if (change) onChange(change);
  }
</script>

<button
  type="button"
  class="btn-quiet min-h-11 text-xs"
  aria-pressed={queued}
  aria-label={queued ? `Remove ${title} from Up Next` : `Add ${title} to Up Next`}
  disabled={busy}
  onclick={toggle}
>
  {#if queued}
    <span style="color: var(--brass-ink);">Up Next{#if propQueued} <span class="font-mono tabular-nums">#{position}</span>{/if}</span>
  {:else}
    + Up Next
  {/if}
</button>
