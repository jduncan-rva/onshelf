<script lang="ts">
  import { api } from '../lib/api';
  import type { HouseholdVersion } from '../lib/types';

  let info = $state<HouseholdVersion | null>(null);
  let error = $state('');

  async function load() {
    try {
      info = await api<HouseholdVersion>('/api/v1/household/version');
      error = '';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not load version';
    }
  }

  void load();
</script>

<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
  <div>
    <h2 class="section-heading">Version</h2>
    <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
      The OnShelf build this server is running, and whether a newer public release is available.
    </p>
  </div>

  <div>
    {#if error}
      <p role="alert" class="text-xs" style="color: var(--ink-muted);">{error}</p>
    {:else if info === null}
      <span class="sr-only" role="status">Loading version…</span>
    {:else}
      <div class="flex flex-wrap items-center gap-3">
        <span class="font-mono-meta text-xs tabular-nums" style="color: var(--ink);">{info.version}</span>
        {#if info.update}
          <a
            href={info.update.url}
            target="_blank"
            rel="noopener noreferrer"
            class="rounded-full border px-2.5 py-0.5 text-xs font-medium"
            style="border-color: var(--border); color: var(--pine-ink);"
          >
            Update available · <span class="font-mono-meta">{info.update.tag}</span>
          </a>
        {/if}
      </div>
    {/if}
  </div>
</section>
