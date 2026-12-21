<script lang="ts">
  import { tick } from 'svelte';
  import { createShelfActions } from '../lib/shelfActions.mjs';

  interface Props {
    buybackAvailable: boolean;
    onAdd: () => void;
    onBuyBack: () => void;
    triggerEl: HTMLButtonElement | null;
  }
  let { buybackAvailable, onAdd, onBuyBack, triggerEl = $bindable(null) }: Props = $props();
  let open = $state(false);
  let root: HTMLElement;
  let menu: HTMLElement;
  const controller = createShelfActions({
    setOpen: (value: boolean) => { open = value; },
    trigger: () => triggerEl,
    items: () => Array.from(menu?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]') ?? []),
    contains: (target: Node) => root?.contains(target),
    dispatch: (action: string) => action === 'add' ? onAdd() : onBuyBack()
  });
  async function focusOpened(index: number | undefined) {
    if (index === undefined) return;
    await tick();
    const items = menu?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]');
    items?.[index < 0 ? items.length - 1 : index]?.focus();
  }
  function keydown(event: KeyboardEvent) { void focusOpened(controller.keydown(event)); }
</script>

<svelte:document onpointerdown={controller.outside} />
<div bind:this={root} class="relative z-30 ms-auto" onkeydown={keydown}>
  <button bind:this={triggerEl} type="button" class="btn-secondary min-h-11 rounded-xl px-4 py-2 text-sm font-semibold"
    aria-haspopup="menu" aria-expanded={open} aria-controls="shelf-actions-menu"
    onclick={() => void focusOpened(controller.toggle())}>
    Shelf actions <span aria-hidden="true">⌄</span>
  </button>
  {#if open}
    <div bind:this={menu} id="shelf-actions-menu" role="menu" aria-label="Shelf actions"
      class="elevated absolute right-0 top-full mt-1 w-52 max-w-[calc(100vw-2rem)] rounded-xl border p-1"
      style="background-color: var(--surface); border-color: var(--border); color: var(--ink);">
      <button type="button" role="menuitem" tabindex="-1" class="menu-item" onclick={() => controller.activate('add')}>Add book</button>
      <button type="button" role="menuitem" tabindex="-1" aria-disabled={!buybackAvailable} class="menu-item" onclick={() => controller.activate('buyback', buybackAvailable)}>BuyBack check</button>
    </div>
  {/if}
</div>

<style>
  .menu-item { display: block; width: 100%; min-height: 44px; padding: 0.5rem 0.75rem; border-radius: 0.5rem; text-align: left; font-size: 0.875rem; }
  .menu-item:hover { background: var(--panel); }
  .menu-item[aria-disabled="true"] { color: var(--ink-muted); }
</style>
