<script lang="ts">
  import { PRIMARY_NAV_ITEMS } from '../lib/route.mjs';

  type PrimaryView = 'shelf' | 'scan' | 'series' | 'authors' | 'stats';

  interface Props {
    activeView: string;
    onNavigate: (view: PrimaryView) => void;
  }
  let { activeView, onNavigate }: Props = $props();

  function handleClick(e: MouseEvent, view: PrimaryView) {
    if (!e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey && e.button === 0) {
      e.preventDefault();
      onNavigate(view);
    }
  }
</script>

<nav
  aria-label="Primary"
  class="chrome mobile-tab-bar fixed inset-x-0 bottom-0 z-30 border-t md:hidden"
>
  <div class="grid grid-cols-5">
    {#each PRIMARY_NAV_ITEMS as item (item.id)}
      <a
        href={item.path}
        onclick={(e) => handleClick(e, item.id as PrimaryView)}
        aria-current={activeView === item.id ? 'page' : undefined}
        aria-label={item.label}
        class="flex min-h-[3.25rem] flex-col items-center justify-center gap-0.5 px-1 py-1.5 text-[11px] font-medium transition-colors duration-150"
        style={activeView === item.id ? 'color: var(--pine-ink); font-weight: 600;' : 'color: var(--ink-muted);'}
      >
        <span
          class="flex h-7 w-10 items-center justify-center rounded-full transition-colors duration-150"
          style={activeView === item.id ? 'background-color: var(--pine-soft);' : ''}
        >
          <svg class="h-[18px] w-[18px]" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d={item.icon} />
          </svg>
        </span>
        <span class="truncate">{item.shortLabel}</span>
      </a>
    {/each}
  </div>
</nav>
