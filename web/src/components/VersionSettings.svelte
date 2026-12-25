<script lang="ts">
  import { api } from '../lib/api';
  import type { HouseholdVersion, HouseholdVersionCheck } from '../lib/types';

  let info = $state<HouseholdVersion | null>(null);
  let loadError = $state('');
  let checking = $state(false);
  let checkResult = $state<HouseholdVersionCheck | null>(null);
  let checkError = $state('');

  const isDev = $derived(info !== null && (info.version.trim() === '' || info.version.trim() === 'dev'));

  async function load() {
    try {
      info = await api<HouseholdVersion>('/api/v1/household/version');
      loadError = '';
    } catch (err) {
      loadError = err instanceof Error ? err.message : 'Could not load version';
    }
  }

  async function checkForUpdates() {
    if (checking || isDev) return;
    checking = true;
    checkError = '';
    checkResult = null;
    try {
      checkResult = await api<HouseholdVersionCheck>('/api/v1/household/version/check', { method: 'POST' });
    } catch (err) {
      checkError = err instanceof Error ? err.message : 'Could not check for updates';
    } finally {
      checking = false;
    }
  }

  void load();
</script>

<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
  <div>
    <h2 class="section-heading">Version</h2>
    <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
      The OnShelf build this server is running. Check on demand whether a newer public release is available.
    </p>
  </div>

  <div>
    {#if loadError}
      <p role="alert" class="text-xs" style="color: var(--danger);">{loadError}</p>
    {:else if info === null}
      <span class="sr-only" role="status">Loading version…</span>
    {:else}
      <div class="space-y-3">
        <div class="flex flex-wrap items-center gap-3">
          {#if info.version.trim()}
            <span class="font-mono-meta text-xs tabular-nums" style="color: var(--ink);">{info.version}</span>
          {/if}
          {#if !isDev}
            <button
              type="button"
              onclick={checkForUpdates}
              disabled={checking}
              class="btn-secondary shrink-0"
            >
              {checking ? 'Checking…' : 'Check for updates'}
            </button>
          {/if}
        </div>
        {#if isDev}
          <p class="text-xs" style="color: var(--ink-muted);">
            Update checks are unavailable on dev builds.
          </p>
        {:else if checkError}
          <p role="alert" class="text-xs" style="color: var(--danger);">{checkError}</p>
        {:else if checkResult}
          {#if checkResult.update_available}
            <a
              href={checkResult.url}
              target="_blank"
              rel="noopener noreferrer"
              class="inline-block rounded-full border px-2.5 py-0.5 text-xs font-medium"
              style="border-color: var(--border); color: var(--pine-ink);"
            >
              Update available · <span class="font-mono-meta">{checkResult.tag}</span>
            </a>
          {:else}
            <p role="status" class="text-xs" style="color: var(--ink-muted);">Up to date</p>
          {/if}
        {/if}
      </div>
    {/if}
  </div>
</section>
