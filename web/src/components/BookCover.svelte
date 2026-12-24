<script lang="ts">
  import { clothPaletteForTitle } from '../lib/format.mjs';
  import { isSafeCoverUrl } from '../lib/cover.mjs';

  interface Props {
    title: string;
    author?: string;
    coverUrl?: string;
    size?: 'sm' | 'md' | 'lg';
  }
  let { title, author = '', coverUrl = '', size = 'md' }: Props = $props();
  let failedUrl = $state('');

  $effect(() => {
    void coverUrl;
    failedUrl = '';
  });

  let palette = $derived(clothPaletteForTitle(title));
  let showImage = $derived(isSafeCoverUrl(coverUrl) && failedUrl !== coverUrl);
  let titleClass = $derived(
    size === 'sm' ? 'text-[10px] leading-tight' : size === 'lg' ? 'text-xl leading-snug' : 'text-sm leading-snug'
  );
  let authorClass = $derived(
    size === 'sm' ? 'text-[8px]' : size === 'lg' ? 'text-xs' : 'text-[11px]'
  );
</script>

<div
  class="cover-edge relative w-full aspect-[2/3] overflow-hidden rounded-[6px] select-none"
  style="background-color: {palette.bg};"
>
  {#if showImage}
    <img
      src={coverUrl}
      alt={title}
      loading="lazy"
      referrerpolicy="no-referrer"
      class="h-full w-full object-cover"
      onerror={() => { failedUrl = coverUrl; }}
    />
  {:else}
    <!-- Tactile clothbound hardcover fallback cover -->
    <div
      class="flex h-full w-full flex-col justify-between p-3"
      style="background: linear-gradient(155deg, {palette.bg} 0%, color-mix(in srgb, {palette.bg} 82%, black) 100%); color: {palette.fg};"
    >
      <div class="flex items-start gap-2 h-full border rounded-[3px] px-2.5 py-3" style="border-color: color-mix(in srgb, {palette.accent} 45%, transparent);">
        <div class="flex h-full w-full flex-col justify-between text-center">
          <div class="mx-auto h-[2px] w-8 opacity-80" style="background-color: {palette.accent};"></div>
          <div class="font-serif-editorial font-semibold tracking-tight line-clamp-4 {titleClass}">
            {title}
          </div>
          <div class="space-y-1.5">
            {#if author}
              <div class="font-serif-editorial uppercase tracking-[0.08em] opacity-85 line-clamp-2 {authorClass}">
                {author}
              </div>
            {/if}
            <div class="mx-auto h-[2px] w-5 opacity-70" style="background-color: {palette.accent};"></div>
          </div>
        </div>
      </div>
    </div>
    <!-- Subtle spine crease -->
    <div class="pointer-events-none absolute inset-y-0 left-0 w-[6px] bg-black/15"></div>
  {/if}
</div>
