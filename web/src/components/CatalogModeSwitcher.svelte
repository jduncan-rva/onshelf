<script lang="ts">
  import { CATALOG_MODES, catalogModeRoute, formatRoute } from '../lib/route.mjs';

  type CatalogView = 'shelf' | 'series' | 'authors';

  interface Props {
    activeView: CatalogView;
    q: string;
    onSelect: (view: CatalogView) => void;
  }
  let { activeView, q, onSelect }: Props = $props();

  function handleClick(e: MouseEvent, view: CatalogView) {
    if (!e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey && e.button === 0) {
      e.preventDefault();
      onSelect(view);
    }
  }
</script>

<div role="group" aria-label="Catalog mode" class="segmented">
  {#each CATALOG_MODES as mode (mode.view)}
    <a
      href={formatRoute(catalogModeRoute({ view: activeView, filters: { q }, book: null }, mode.view))}
      aria-current={activeView === mode.view ? 'page' : undefined}
      data-selected={activeView === mode.view ? 'true' : undefined}
      onclick={(e) => handleClick(e, mode.view as CatalogView)}
      class="segment-btn"
    >
      {mode.label}
    </a>
  {/each}
</div>
