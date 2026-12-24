<script lang="ts">
  import { untrack } from 'svelte';
  import { THRIFTBOOKS_BUYBACK_URL, copyISBN, normalizeBuyBackISBN } from '../lib/buyback.mjs';
  import { feedback } from '../lib/feedback.mjs';

  interface Props {
    isbn: string;
    label?: string;
  }

  let { isbn, label = 'Check BuyBack' }: Props = $props();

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
  <div class="inline-flex flex-col gap-1.5">
    <a
      href={THRIFTBOOKS_BUYBACK_URL}
      target="_blank"
      rel="noopener noreferrer"
      onclick={runCopy}
      aria-label={`${label} for ISBN ${cleanIsbn} (copies ISBN and opens ThriftBooks in new tab)`}
      class="btn-quiet"
    >
      <span>{label}</span>
      <span aria-hidden="true">↗</span>
    </a>
    {#if copyError}
      <div role="alert" class="alert alert-error text-xs">
        <span class="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span>{copyError}</span>
          <code class="font-mono-meta select-all font-semibold tabular-nums">{cleanIsbn}</code>
        </span>
        <button
          type="button"
          onclick={() => { copyError = ''; }}
          class="btn-quiet text-xs underline"
          style="color: var(--danger);"
          aria-label={`Dismiss clipboard error for ISBN ${cleanIsbn}`}
        >
          Dismiss
        </button>
      </div>
    {/if}
  </div>
{/if}
