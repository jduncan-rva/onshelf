<script lang="ts">
  import { hasOwnedAudiobook } from '../lib/format.mjs';

  interface Props {
    ownedFormats?: string[];
    size?: 'sm' | 'md';
  }
  let { ownedFormats = [], size = 'md' }: Props = $props();

  let visible = $derived(hasOwnedAudiobook(ownedFormats));
  let isSmall = $derived(size === 'sm');
</script>

{#if visible}
  <span
    role="img"
    aria-label="Owned as audiobook"
    class="audiobook-mark pointer-events-none absolute z-10 flex items-center justify-center rounded-full {isSmall ? '-top-1 -right-1 h-5 w-5' : 'top-1.5 right-1.5 h-7 w-7'}"
  >
    <svg
      class={isSmall ? 'h-3 w-3' : 'h-4 w-4'}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="1.5"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <path d="M4 13.5V12a8 8 0 0 1 16 0v1.5" />
      <path d="M4 13.5a2 2 0 0 1 2-2h1a1 1 0 0 1 1 1v5a1 1 0 0 1-1 1H6a2 2 0 0 1-2-2v-3Zm16 0a2 2 0 0 0-2-2h-1a1 1 0 0 0-1 1v5a1 1 0 0 0 1 1h1a2 2 0 0 0 2-2v-3Z" />
    </svg>
  </span>
{/if}
