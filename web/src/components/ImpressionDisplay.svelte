<script lang="ts">
  import { hasSavedImpression, impressionChips, impressionOverflowValues } from '../lib/impression.mjs';
  import type { UserBook } from '../lib/types';

  let { userBook }: { userBook: UserBook } = $props();

  let visible = $derived(hasSavedImpression(userBook));
  let summary = $derived(userBook.impression?.summary?.trim() ?? '');
  let chips = $derived(impressionChips(userBook.impression));
  let overflowValues = $derived(impressionOverflowValues(userBook));
</script>

{#if visible}
  <section class="mt-4 border-t pt-4" style="border-color: var(--border);" aria-label="Saved impression">
    <h4 class="subsection-heading">Impression</h4>
    {#if summary}
      <p class="font-serif-editorial mt-2 text-sm leading-relaxed" style="color: var(--ink-body);">{summary}</p>
    {/if}
    {#if chips.length > 0}
      <ul class="mt-2 flex flex-wrap gap-1.5 text-xs" style="color: var(--ink-muted);" aria-label="Saved impression labels">
        {#each chips as chip (`${chip.field}:${chip.value}`)}
          <li class="rounded-full border px-3 py-1 {chip.field === 'keep' ? '' : 'capitalize'}" style="border-color: var(--border);">
            {chip.text}
          </li>
        {/each}
      </ul>
    {/if}
    {#if overflowValues.length > 0}
      <p class="mt-2 text-xs" style="color: var(--ink-muted);">
        Imported values: {overflowValues.join(' · ')}
      </p>
    {/if}
  </section>
{/if}
