<script lang="ts">
  import BrandMark from './BrandMark.svelte';
  import AccountMenu from './AccountMenu.svelte';
  import { PRIMARY_NAV_ITEMS, navItemIdForView } from '../lib/route.mjs';
  import type { User } from '../lib/types';

  type PrimaryView = 'reading' | 'catalog' | 'tbr' | 'shelf' | 'scan' | 'stats';
  type SettingsSection = 'personal' | 'data' | 'household' | 'instance';

  interface Props {
    user: User;
    theme: 'light' | 'dark';
    activeView: string;
    activeSettingsSection?: SettingsSection;
    collapsed: boolean;
    onToggleCollapse: () => void;
    onNavigate: (view: PrimaryView) => void;
    onNavigateSettings: (section: SettingsSection) => void;
    onQuickSearch: () => void;
    onToggleTheme: () => void;
    onLogout: () => void;
  }
  let {
    user,
    theme,
    activeView,
    activeSettingsSection,
    collapsed,
    onToggleCollapse,
    onNavigate,
    onNavigateSettings,
    onQuickSearch,
    onToggleTheme,
    onLogout
  }: Props = $props();

  const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent);
  const shortcutLabel = isMac ? '⌘K' : 'Ctrl+K';

  function handleNavClick(e: MouseEvent, view: PrimaryView) {
    if (!e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey && e.button === 0) {
      e.preventDefault();
      onNavigate(view);
    }
  }
</script>

<aside
  aria-label="Sidebar"
  class="rail-shell sticky top-0 z-30 hidden h-screen shrink-0 flex-col border-r md:flex {collapsed ? 'w-[4.5rem] px-2.5 py-4' : 'w-60 p-4'}"
>
  <!-- Brand + collapse toggle -->
  <div class="mb-4 flex items-center {collapsed ? 'flex-col gap-2' : 'justify-between gap-2 px-1'}">
    <a
      href="/"
      onclick={(e) => handleNavClick(e, 'reading')}
      aria-label={collapsed ? 'OnShelf home' : undefined}
      class="flex items-center gap-2.5 rounded-lg focus-visible:outline-2"
    >
      <BrandMark size={collapsed ? 30 : 32} />
      {#if !collapsed}
        <div class="min-w-0">
          <div class="font-serif-editorial text-lg font-semibold leading-none" style="color: var(--ink);">OnShelf</div>
          <div class="font-mono-meta mt-0.5 text-[10px]" style="color: var(--ink-faint);">home library</div>
        </div>
      {/if}
    </a>

    <button
      type="button"
      onclick={onToggleCollapse}
      aria-label={collapsed ? 'Expand sidebar' : 'Collapse sidebar'}
      aria-expanded={!collapsed}
      class="nav-item rail-tip-host touch-target flex h-9 w-9 shrink-0 items-center justify-center rounded-lg"
    >
      {#if collapsed}
        <svg class="h-[18px] w-[18px]" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="m5.25 4.5 7.5 7.5-7.5 7.5m6-15 7.5 7.5-7.5 7.5" />
        </svg>
        <span role="tooltip" class="rail-tip elevated rounded-lg px-2.5 py-1.5 text-xs font-medium" style="color: var(--ink);">
          Expand sidebar
        </span>
      {:else}
        <svg class="h-[18px] w-[18px]" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="m18.75 4.5-7.5 7.5 7.5 7.5m-6-15L5.25 12l7.5 7.5" />
        </svg>
      {/if}
    </button>
  </div>

  <!-- Quick-search cue -->
  <button
    type="button"
    onclick={onQuickSearch}
    aria-label="Search library (/ or {shortcutLabel})"
    class="nav-item rail-tip-host mb-4 flex min-h-11 w-full items-center rounded-xl border text-xs {collapsed ? 'justify-center px-2' : 'justify-between gap-2 px-3'}"
    style="border-color: var(--border);"
  >
    <span class="flex items-center gap-2" style="color: var(--ink-muted);">
      <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <path d="m21 21-4.35-4.35m0 0A7.5 7.5 0 1 0 6.05 6.05a7.5 7.5 0 0 0 10.6 10.6Z" />
      </svg>
      {#if !collapsed}
        <span>Search…</span>
      {/if}
    </span>
    {#if !collapsed}
      <span class="flex items-center gap-1">
        <kbd class="font-mono-meta rounded border px-1.5 py-0.5 text-[10px]" style="border-color: var(--border); color: var(--ink-faint);">/</kbd>
        <kbd class="font-mono-meta rounded border px-1.5 py-0.5 text-[10px]" style="border-color: var(--border); color: var(--ink-faint);">{shortcutLabel}</kbd>
      </span>
    {:else}
      <span role="tooltip" class="rail-tip elevated rounded-lg px-2.5 py-1.5 text-xs font-medium" style="color: var(--ink);">
        Search <span class="font-mono-meta ml-1 text-[10px]" style="color: var(--ink-muted);">/ · {shortcutLabel}</span>
      </span>
    {/if}
  </button>

  <!-- Primary views -->
  <nav aria-label="Primary" class="flex-1 space-y-1">
    {#each PRIMARY_NAV_ITEMS as item (item.id)}
      <a
        href={item.path}
        onclick={(e) => handleNavClick(e, item.id as PrimaryView)}
        aria-current={navItemIdForView(activeView) === item.id ? 'page' : undefined}
        aria-label={collapsed ? item.label : undefined}
        class="nav-item rail-tip-host flex min-h-11 w-full items-center rounded-xl py-2.5 text-sm font-medium {collapsed ? 'justify-center px-2' : 'gap-3 px-3'}"
      >
        <svg class="h-[18px] w-[18px] shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d={item.icon} />
        </svg>
        {#if !collapsed}
          <span class="truncate">{item.label}</span>
        {:else}
          <span role="tooltip" class="rail-tip elevated rounded-lg px-2.5 py-1.5 text-xs font-medium" style="color: var(--ink);">
            {item.label}
          </span>
        {/if}
      </a>
    {/each}
  </nav>

  <!-- Bottom-pinned account trigger -->
  <div class="mt-auto border-t pt-3" style="border-color: var(--border);">
    <AccountMenu
      {user}
      {theme}
      {activeView}
      {activeSettingsSection}
      variant="rail"
      compact={collapsed}
      {onNavigateSettings}
      {onToggleTheme}
      {onLogout}
    />
  </div>
</aside>
