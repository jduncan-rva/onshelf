<script lang="ts">
  import { untrack } from 'svelte';
  import { THRIFTBOOKS_BUYBACK_URL, copyISBN, normalizeBuyBackISBN } from '../lib/buyback.mjs';
  import { feedback } from '../lib/feedback.mjs';

  interface Props {
    isbn: string;
    label?: string;
    compact?: boolean;
  }

  let { isbn, label = 'Check BuyBack', compact = false }: Props = $props();

  let cleanIsbn = $derived(normalizeBuyBackISBN(isbn));
  let copyError = $state('');
  let copying = $state(false);
  let copySeq = 0;

  $effect(() => {
    void cleanIsbn;
    untrack(() => {
      copySeq += 1;
      copyError = '';
      copying = false;
    });
  });

  function runCopy() {
    const target = cleanIsbn;
    if (!target) return;
    const seq = ++copySeq;
    copyError = '';
    copying = true;
    const pending = copyISBN(target);
    void pending.then((res) => {
      if (seq !== copySeq) return;
      copying = false;
      if (res.ok) {
        feedback.success(`Copied ISBN ${res.value}`);
      } else {
        copyError = res.error;
      }
    });
  }
</script>

{#if cleanIsbn}
  <div class={compact ? 'inline-flex flex-col items-end gap-1.5' : 'inline-flex flex-col gap-1.5'}>
    <div class="flex flex-wrap items-center gap-2">
      {#if compact}
        <button
          type="button"
          onclick={runCopy}
          disabled={copying}
          aria-label={`Copy ISBN ${cleanIsbn}`}
          class="touch-target inline-flex min-h-11 items-center rounded-lg px-2.5 text-xs font-medium hover:underline"
          style="color: var(--ink-body);"
        >
          Copy
        </button>
      {/if}
      <a
        href={THRIFTBOOKS_BUYBACK_URL}
        target="_blank"
        rel="noopener noreferrer"
        onclick={runCopy}
        aria-label={compact ? `Check ThriftBooks BuyBack for ISBN ${cleanIsbn} (opens in new tab)` : `${label} for ISBN ${cleanIsbn} (copies ISBN and opens ThriftBooks in new tab)`}
        class={compact
          ? 'touch-target inline-flex min-h-11 items-center gap-1 rounded-lg px-2.5 text-xs font-semibold hover:underline'
          : 'inline-flex min-h-11 items-center gap-1 text-sm font-medium hover:underline'}
        style={compact ? 'color: var(--pine-ink);' : 'color: var(--ink-muted);'}
      >
        <span>{compact ? 'BuyBack' : label}</span>
        {#if compact}
          <svg class="h-3.5 w-3.5 shrink-0 opacity-75" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M13.5 6H5.25A2.25 2.25 0 0 0 3 8.25v10.5A2.25 2.25 0 0 0 5.25 21h10.5A2.25 2.25 0 0 0 18 18.75V10.5m-10.5 6L21 3m0 0h-5.25M21 3v5.25" />
          </svg>
        {:else}
          <span aria-hidden="true">↗</span>
        {/if}
      </a>
    </div>

    {#if copyError}
      <div
        role="alert"
        class="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-lg px-3 py-2 text-xs"
        style="background-color: var(--danger-soft); color: var(--danger);"
      >
        <span>{copyError}</span>
        <code class="font-mono-meta select-all font-semibold tabular-nums">{cleanIsbn}</code>
        <button
          type="button"
          onclick={() => { copyError = ''; }}
          class="touch-target min-h-11 px-1.5 text-xs font-semibold underline"
          aria-label={`Dismiss clipboard error for ISBN ${cleanIsbn}`}
        >
          Dismiss
        </button>
      </div>
    {/if}
  </div>
{/if}
