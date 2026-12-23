<script lang="ts">
  import type { Snippet } from 'svelte';
  import { scrollFadeState } from '../lib/series.mjs';

  interface Props {
    label: string;
    children: Snippet;
  }
  let { label, children }: Props = $props();

  function fades(node: HTMLElement) {
    const update = () => {
      const state = scrollFadeState(node);
      node.parentElement?.classList.toggle('fade-left', state.left);
      node.parentElement?.classList.toggle('fade-right', state.right);
    };
    const observer = new ResizeObserver(update);
    observer.observe(node);
    if (node.firstElementChild) observer.observe(node.firstElementChild);
    node.addEventListener('scroll', update, { passive: true });
    update();
    return () => {
      observer.disconnect();
      node.removeEventListener('scroll', update);
    };
  }
</script>

<div class="rail-wrapper relative overflow-hidden">
  <div class="rail-scroll snap-x snap-proximity overflow-x-auto pb-1" role="list" aria-label={label} {@attach fades}>
    <div class="flex w-max gap-3 px-1 py-1 sm:gap-4">
      {@render children()}
    </div>
  </div>
</div>

<style>
  .rail-scroll {
    scrollbar-width: none;
  }
  .rail-scroll::-webkit-scrollbar {
    display: none;
  }
  .rail-wrapper::before, .rail-wrapper::after {
    content: '';
    position: absolute;
    top: 0;
    bottom: 0;
    width: 24px;
    pointer-events: none;
    z-index: 1;
    opacity: 0;
  }
  .rail-wrapper::before { left: 0; background: linear-gradient(to right, var(--bg), transparent); }
  .rail-wrapper::after { right: 0; background: linear-gradient(to left, var(--bg), transparent); }
  .rail-wrapper:global(.fade-left)::before, .rail-wrapper:global(.fade-right)::after { opacity: 1; }
</style>
