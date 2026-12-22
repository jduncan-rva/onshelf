<script lang="ts">
  import { authorInitials } from '../lib/authors.mjs';

  interface Props {
    name: string;
    photoUrl?: string;
    size?: 'sm' | 'md' | 'lg';
  }
  let { name, photoUrl = '', size = 'sm' }: Props = $props();
  let failedUrl = $state('');

  $effect(() => {
    void photoUrl;
    failedUrl = '';
  });

  let showImage = $derived(Boolean(photoUrl) && failedUrl !== photoUrl);
  let initials = $derived(authorInitials(name));
  let sizeClass = $derived(
    size === 'lg'
      ? 'h-[4.5rem] w-[4.5rem] text-xl'
      : size === 'md'
        ? 'h-12 w-12 text-base'
        : 'h-10 w-10 text-sm'
  );
</script>

<div
  class="relative shrink-0 overflow-hidden rounded-full border select-none {sizeClass}"
  style="border-color: var(--border); background-color: var(--pine-soft); color: var(--pine-ink);"
  aria-hidden="true"
>
  {#if showImage}
    <img
      src={photoUrl}
      alt=""
      loading="lazy"
      class="h-full w-full object-cover object-top"
      onerror={() => { failedUrl = photoUrl; }}
    />
  {:else}
    <span class="font-serif-editorial flex h-full w-full items-center justify-center font-semibold tracking-tight">
      {initials}
    </span>
  {/if}
</div>
