<script lang="ts">
  import { PRIMARY_NAV_ITEMS, navItemIdForView } from '../lib/route.mjs';

  type PrimaryView = 'catalog' | 'tbr' | 'shelf' | 'scan' | 'stats';

  interface Props {
    activeView: string;
    onNavigate: (view: PrimaryView) => void;
  }
  let { activeView, onNavigate }: Props = $props();

  const active = (id: string) => navItemIdForView(activeView) === id;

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
  <div class="grid" style="grid-template-columns: repeat({PRIMARY_NAV_ITEMS.length}, minmax(0, 1fr));">
    {#each PRIMARY_NAV_ITEMS as item (item.id)}
      <a
        href={item.path}
        onclick={(e) => handleClick(e, item.id as PrimaryView)}
        aria-current={navItemIdForView(activeView) === item.id ? 'page' : undefined}
        aria-label={item.label}
        class="flex min-h-[3.25rem] flex-col items-center justify-center gap-0.5 px-1 py-1.5 text-xs font-medium transition-colors duration-150"
        style={active(item.id) ? 'color: var(--pine-ink); font-weight: 600;' : 'color: var(--ink-muted);'}
      >
        <span
          class="flex h-7 w-10 items-center justify-center rounded-full transition-colors duration-150"
          style={active(item.id) ? 'background-color: var(--pine-soft);' : ''}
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
