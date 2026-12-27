<script lang="ts">
  import { tick } from 'svelte';
  import { confirmer } from '../lib/feedback.mjs';
  import type { User } from '../lib/types';

  type SettingsSection = 'personal' | 'data' | 'household' | 'instance';

  interface Props {
    user: User;
    theme: 'light' | 'dark';
    activeView: string;
    activeSettingsSection?: SettingsSection;
    variant: 'rail' | 'header';
    compact?: boolean;
    onNavigateSettings: (section: SettingsSection) => void;
    onToggleTheme: () => void;
    onLogout: () => void;
  }
  let {
    user,
    theme,
    activeView,
    activeSettingsSection,
    variant,
    compact = false,
    onNavigateSettings,
    onToggleTheme,
    onLogout
  }: Props = $props();

  let open = $state(false);
  let containerEl = $state<HTMLDivElement | null>(null);
  let triggerEl = $state<HTMLButtonElement | null>(null);
  let menuEl = $state<HTMLDivElement | null>(null);

  const menuId = $derived(variant === 'rail' ? 'account-menu-rail' : 'account-menu-header');
  const initial = $derived((user.display_name.trim()[0] || user.email.trim()[0] || '?').toUpperCase());
  const isSettingsActive = $derived(activeView === 'settings');

  function menuItems(): HTMLElement[] {
    if (!menuEl) return [];
    return [...menuEl.querySelectorAll<HTMLElement>('[role="menuitem"]')];
  }

  async function toggle(focusFirst = false) {
    open = !open;
    if (open) {
      await tick();
      if (focusFirst) {
        menuItems()[0]?.focus();
      } else {
        menuEl?.focus({ preventScroll: true });
      }
    }
  }

  function close(restoreFocus = false) {
    if (!open) return;
    open = false;
    if (restoreFocus) {
      triggerEl?.focus();
    }
  }

  function onTriggerKeydown(e: KeyboardEvent) {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Enter' || e.key === ' ') {
      if (!open) {
        e.preventDefault();
        void toggle(true);
      }
    }
  }

  function onMenuKeydown(e: KeyboardEvent) {
    const items = menuItems();
    if (items.length === 0) return;
    const idx = items.indexOf(document.activeElement as HTMLElement);
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      items[(idx + 1) % items.length]?.focus();
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      items[(idx - 1 + items.length) % items.length]?.focus();
    } else if (e.key === 'Home') {
      e.preventDefault();
      items[0]?.focus();
    } else if (e.key === 'End') {
      e.preventDefault();
      items[items.length - 1]?.focus();
    } else if (e.key === 'Tab') {
      close(false);
    }
  }

  function onWindowKeydownCapture(e: KeyboardEvent) {
    if (e.key === 'Escape' && open && !e.defaultPrevented && !confirmer.current()) {
      e.preventDefault();
      e.stopPropagation();
      close(true);
    }
  }

  function onWindowPointerDown(e: PointerEvent) {
    if (open && containerEl && !containerEl.contains(e.target as Node)) {
      close(false);
    }
  }

  function goSettings(e: MouseEvent, section: SettingsSection) {
    if (!e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey && e.button === 0) {
      e.preventDefault();
      close(false);
      onNavigateSettings(section);
    }
  }

  function handleLogout() {
    close(false);
    onLogout();
  }

  const popoverPosition = $derived(
    variant === 'header'
      ? 'right-0 top-full mt-2 w-64 max-w-[calc(100vw-2rem)]'
      : compact
        ? 'bottom-0 left-full ml-2.5 w-64'
        : 'bottom-full left-0 mb-2 w-full min-w-[14.5rem]'
  );
</script>

<svelte:window onkeydowncapture={onWindowKeydownCapture} onpointerdown={onWindowPointerDown} onpopstate={() => close(false)} />

<div bind:this={containerEl} class="relative {variant === 'rail' ? 'w-full' : ''}">
  {#if variant === 'header'}
    <button
      bind:this={triggerEl}
      type="button"
      onclick={() => void toggle(false)}
      onkeydown={onTriggerKeydown}
      aria-haspopup="menu"
      aria-expanded={open}
      aria-controls={menuId}
      aria-label="Account menu for {user.display_name}"
      class="nav-item touch-target flex min-h-11 min-w-11 items-center justify-center rounded-full p-0"
    >
      <span
        class="flex h-9 w-9 shrink-0 items-center justify-center rounded-full text-sm font-semibold"
        style="background-color: var(--pine-soft); color: var(--pine-ink);"
      >
        {initial}
      </span>
    </button>
  {:else}
    <button
      bind:this={triggerEl}
      type="button"
      onclick={() => void toggle(false)}
      onkeydown={onTriggerKeydown}
      aria-haspopup="menu"
      aria-expanded={open}
      aria-controls={menuId}
      aria-label={compact ? `Account menu (${user.display_name})` : undefined}
      class="nav-item rail-tip-host flex min-h-11 w-full items-center rounded-xl py-2 text-left {compact ? 'justify-center px-2' : 'gap-2.5 px-2.5'}"
      style={open || isSettingsActive ? 'background-color: var(--panel-hover); color: var(--ink);' : ''}
    >
      <span
        class="flex h-8 w-8 shrink-0 items-center justify-center rounded-full text-xs font-semibold"
        style="background-color: var(--pine-soft); color: var(--pine-ink);"
      >
        {initial}
      </span>
      {#if !compact}
        <div class="min-w-0 flex-1">
          <div class="truncate text-xs font-semibold" style="color: var(--ink);">{user.display_name}</div>
          <div class="font-mono-meta text-[10px]" style="color: var(--ink-faint);">{user.role}</div>
        </div>
        <svg class="h-4 w-4 shrink-0" style="color: var(--ink-faint);" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M8.25 15 12 18.75 15.75 15m-7.5-6L12 5.25 15.75 9" />
        </svg>
      {:else if !open}
        <span role="tooltip" class="rail-tip elevated rounded-lg px-2.5 py-1.5 text-xs font-medium" style="color: var(--ink);">
          {user.display_name}
        </span>
      {/if}
    </button>
  {/if}

  {#if open}
    <div
      bind:this={menuEl}
      id={menuId}
      role="menu"
      tabindex="-1"
      aria-label="Account and settings"
      onkeydown={onMenuKeydown}
      class="elevated absolute z-50 rounded-xl p-1.5 focus:outline-none {popoverPosition}"
    >
      <div class="border-b px-2.5 py-2" style="border-color: var(--border);">
        <div class="truncate text-xs font-semibold" style="color: var(--ink);">{user.display_name}</div>
        <div class="truncate text-[11px]" style="color: var(--ink-muted);">{user.email}</div>
        <div class="font-mono-meta mt-0.5 text-[10px] uppercase" style="color: var(--ink-faint);">{user.role}</div>
      </div>

      <div class="py-1" role="group" aria-label="Settings">
        <a
          href="/settings"
          role="menuitem"
          onclick={(e) => goSettings(e, 'personal')}
          aria-current={isSettingsActive && activeSettingsSection === 'personal' ? 'page' : undefined}
          class="nav-item flex min-h-11 items-center gap-2.5 rounded-lg px-2.5 py-2 text-sm"
        >
          <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M9.594 3.94c.09-.542.56-.94 1.11-.94h2.593c.55 0 1.02.398 1.11.94l.213 1.281c.063.374.313.686.645.87.074.04.147.083.22.127.325.196.72.257 1.075.124l1.217-.456a1.125 1.125 0 0 1 1.37.49l1.296 2.247a1.125 1.125 0 0 1-.26 1.431l-1.003.827c-.293.241-.438.613-.43.992a7.723 7.723 0 0 1 0 .255c-.008.378.137.75.43.991l1.004.827c.424.35.534.955.26 1.43l-1.298 2.247a1.125 1.125 0 0 1-1.369.491l-1.217-.456c-.355-.133-.75-.072-1.076.124a6.47 6.47 0 0 1-.22.128c-.331.183-.581.495-.644.869l-.213 1.281c-.09.543-.56.94-1.11.94h-2.594c-.55 0-1.019-.398-1.11-.94l-.213-1.281c-.062-.374-.312-.686-.644-.87a6.52 6.52 0 0 1-.22-.127c-.325-.196-.72-.257-1.076-.124l-1.217.456a1.125 1.125 0 0 1-1.369-.49l-1.297-2.247a1.125 1.125 0 0 1 .26-1.431l1.004-.827c.292-.24.437-.613.43-.991a6.932 6.932 0 0 1 0-.255c.007-.38-.138-.751-.43-.992l-1.004-.827a1.125 1.125 0 0 1-.26-1.43l1.297-2.247a1.125 1.125 0 0 1 1.37-.491l1.216.456c.356.133.751.072 1.076-.124.072-.044.146-.086.22-.128.332-.183.582-.495.644-.869l.214-1.28Z M15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z" />
          </svg>
          <span>Settings</span>
        </a>

        <a
          href="/settings/data"
          role="menuitem"
          onclick={(e) => goSettings(e, 'data')}
          aria-current={isSettingsActive && activeSettingsSection === 'data' ? 'page' : undefined}
          class="nav-item flex min-h-11 items-center gap-2.5 rounded-lg px-2.5 py-2 text-sm"
        >
          <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M3 16.5v2.25A2.25 2.25 0 0 0 5.25 21h13.5A2.25 2.25 0 0 0 21 18.75V16.5m-13.5-9L12 3m0 0 4.5 4.5M12 3v13.5" />
          </svg>
          <span>Import &amp; Export</span>
        </a>

        {#if user.role === 'admin'}
          <a
            href="/settings/household"
            role="menuitem"
            onclick={(e) => goSettings(e, 'household')}
            aria-current={isSettingsActive && activeSettingsSection === 'household' ? 'page' : undefined}
            class="nav-item flex min-h-11 items-center gap-2.5 rounded-lg px-2.5 py-2 text-sm"
          >
            <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <path d="M15 19.128a9.38 9.38 0 0 0 2.625.372 9.337 9.337 0 0 0 4.121-.952 4.125 4.125 0 0 0-7.533-2.493M15 19.128v-.003c0-1.113-.285-2.16-.786-3.07M15 19.128v.106A12.318 12.318 0 0 1 8.624 21c-2.331 0-4.512-.645-6.374-1.766l-.001-.109a6.375 6.375 0 0 1 11.964-3.07M12 6.375a3.375 3.375 0 1 1-6.75 0 3.375 3.375 0 0 1 6.75 0Zm8.25 2.25a2.625 2.625 0 1 1-5.25 0 2.625 2.625 0 0 1 5.25 0Z" />
            </svg>
            <span>Household</span>
          </a>
        {/if}

        {#if user.is_instance_admin === true}
          <a
            href="/settings/instance"
            role="menuitem"
            onclick={(e) => goSettings(e, 'instance')}
            aria-current={isSettingsActive && activeSettingsSection === 'instance' ? 'page' : undefined}
            class="nav-item flex min-h-11 items-center gap-2.5 rounded-lg px-2.5 py-2 text-sm"
          >
            <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <path d="M5.25 14.25h13.5m-13.5 0a3 3 0 0 1-3-3m3 3a3 3 0 1 0 0 6h13.5a3 3 0 1 0 0-6m-16.5-3a3 3 0 0 1 3-3h13.5a3 3 0 0 1 3 3m-19.5 0a4.5 4.5 0 0 1 .9-2.7L5.737 5.1a3.375 3.375 0 0 1 2.7-1.35h7.126c1.062 0 2.062.5 2.7 1.35l2.587 3.45a4.5 4.5 0 0 1 .9 2.7m0 0a3 3 0 0 1-3 3m0 3h.008v.008h-.008v-.008Zm0-6h.008v.008h-.008v-.008Zm-3 6h.008v.008h-.008v-.008Zm0-6h.008v.008h-.008v-.008Z" />
            </svg>
            <span>Instance</span>
          </a>
        {/if}
      </div>

      <div class="border-t py-1" style="border-color: var(--border);">
        <button
          type="button"
          role="menuitem"
          onclick={onToggleTheme}
          aria-label={theme === 'light' ? 'Switch theme to Midnight Cloth (dark)' : 'Switch theme to Rag Paper (light)'}
          class="nav-item flex min-h-11 w-full items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-left text-sm"
        >
          <span class="flex items-center gap-2.5">
            {#if theme === 'light'}
              <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M21.752 15.002A9.72 9.72 0 0 1 18 15.75c-5.385 0-9.75-4.365-9.75-9.75 0-1.33.266-2.597.748-3.752A9.753 9.753 0 0 0 3 11.25C3 16.635 7.365 21 12.75 21a9.753 9.753 0 0 0 9.002-5.998Z" />
              </svg>
            {:else}
              <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M12 3v2.25m6.364.386-1.591 1.591M21 12h-2.25m-.386 6.364-1.591-1.591M12 18.75V21m-4.773-4.227-1.591 1.591M5.25 12H3m4.227-4.773L5.636 5.636M15.75 12a3.75 3.75 0 1 1-7.5 0 3.75 3.75 0 0 1 7.5 0Z" />
              </svg>
            {/if}
            <span>Theme</span>
          </span>
          <span class="font-mono-meta text-[11px]" style="color: var(--ink-muted);">
            {theme === 'light' ? 'Rag Paper' : 'Midnight Cloth'}
          </span>
        </button>
      </div>

      <div class="border-t pt-1" style="border-color: var(--border);">
        <button
          type="button"
          role="menuitem"
          onclick={handleLogout}
          class="nav-item flex min-h-11 w-full items-center gap-2.5 rounded-lg px-2.5 py-2 text-left text-sm font-medium"
          style="color: var(--danger);"
        >
          <svg class="h-4 w-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M15.75 9V5.25A2.25 2.25 0 0 0 13.5 3h-6a2.25 2.25 0 0 0-2.25 2.25v13.5A2.25 2.25 0 0 0 7.5 21h6a2.25 2.25 0 0 0 2.25-2.25V15m3 0 3-3m0 0-3-3m3 3H9" />
          </svg>
          <span>Sign out</span>
        </button>
      </div>
    </div>
  {/if}
</div>
