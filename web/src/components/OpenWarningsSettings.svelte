<script lang="ts">
  import { api } from '../lib/api';
  import { feedback } from '../lib/feedback.mjs';
  import {
    canManageOpenWarnings,
    canRefreshOpenWarnings,
    customBaseUrlLabel,
    formatOpenWarningsCount,
    formatOpenWarningsTimestamp,
    openWarningsStatusLabel,
    parseNoticeBlocks,
    safeContributeUrl,
    taxonomySourceLabel
  } from '../lib/openwarnings.mjs';
  import type { User } from '../lib/types';
  import Skeleton from './Skeleton.svelte';

  interface OpenWarningsCounts {
    domains: number;
    taxonomy_warnings: number;
    works: number;
    warnings: number;
    assertions: number;
    verified_none: number;
  }
  interface OpenWarningsStatus {
    enabled: boolean;
    enrichment_disabled: boolean;
    installed: boolean;
    version: string;
    schema_version: number | string;
    taxonomy_version: string;
    taxonomy_source: string;
    generated_at: string;
    contribute_url?: string;
    counts: OpenWarningsCounts;
    last_checked_at: string;
    last_synced_at: string;
    last_error: string;
    syncing: boolean;
    notice: string;
    custom_base_url: boolean | string;
  }

  type NoticeSegment = { type: 'text'; text: string } | { type: 'link'; text: string; href: string };

  interface Props {
    user: User;
  }

  let { user }: Props = $props();

  let status = $state<OpenWarningsStatus | null>(null);
  let loadError = $state('');
  let actionError = $state('');
  let busy = $state(false);

  const isAdmin = $derived(canManageOpenWarnings(user));
  const statusLine = $derived(openWarningsStatusLabel(status));
  const mirrorLabel = $derived(status ? customBaseUrlLabel(status.custom_base_url) : '');
  const contributeUrl = $derived(safeContributeUrl(status));
  const generatedAt = $derived(status ? formatOpenWarningsTimestamp(status.generated_at) : '');
  const lastCheckedAt = $derived(status ? formatOpenWarningsTimestamp(status.last_checked_at) : '');
  const lastSyncedAt = $derived(status ? formatOpenWarningsTimestamp(status.last_synced_at) : '');
  const noticeBlocks = $derived(status ? parseNoticeBlocks(status.notice) : []);
  const refreshDisabled = $derived(!canRefreshOpenWarnings(status, user, busy));

  async function load() {
    loadError = '';
    try {
      status = await api<OpenWarningsStatus>('/api/v1/household/openwarnings', { cache: 'no-store' });
    } catch (err) {
      loadError = err instanceof Error ? err.message : 'Could not load OpenWarnings status';
    }
  }

  void load();

  async function toggleEnabled(e: Event) {
    if (!status || !isAdmin || busy) return;
    const input = e.currentTarget as HTMLInputElement;
    const nextEnabled = input.checked;
    busy = true;
    actionError = '';
    try {
      status = await api<OpenWarningsStatus>('/api/v1/household/openwarnings', {
        method: 'PUT',
        body: JSON.stringify({ enabled: nextEnabled })
      });
      feedback.success(nextEnabled ? 'OpenWarnings sync enabled' : 'OpenWarnings sync paused');
    } catch (err) {
      input.checked = Boolean(status?.enabled);
      actionError = err instanceof Error ? err.message : 'Could not update OpenWarnings setting';
    } finally {
      busy = false;
    }
  }

  async function refreshNow() {
    if (!status || refreshDisabled) return;
    busy = true;
    actionError = '';
    try {
      status = await api<OpenWarningsStatus>('/api/v1/household/openwarnings/refresh', {
        method: 'POST'
      });
      feedback.success('OpenWarnings dataset checked');
    } catch (err) {
      actionError = err instanceof Error ? err.message : 'Could not refresh OpenWarnings dataset';
      // Reload status so server-recorded last_error and last_checked_at appear immediately.
      await load();
    } finally {
      busy = false;
    }
  }
</script>

<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);" aria-labelledby="openwarnings-heading">
  <div>
    <h2 id="openwarnings-heading" class="section-heading">OpenWarnings dataset</h2>
    <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
      Local read-only copy of the OpenWarnings taxonomy and content-warning dataset. Checks run weekly when enabled.
    </p>
  </div>

  <div class="space-y-4">
    {#if loadError}
      <div role="alert" class="alert alert-error">
        <span>{loadError}</span>
        <button type="button" onclick={load} class="btn-quiet px-2 text-xs underline" style="color: var(--danger);">Retry</button>
      </div>
    {/if}

    {#if status === null}
      {#if !loadError}
        <div class="space-y-2.5" aria-busy="true">
          <span class="sr-only" role="status">Loading OpenWarnings dataset status…</span>
          <Skeleton class="h-5 w-1/2" />
          <Skeleton class="h-4 w-2/3" />
          <Skeleton class="h-4 w-1/3" />
        </div>
      {/if}
    {:else}
      <div class="space-y-1.5">
        <p class="text-sm font-medium" style="color: var(--ink);">{statusLine}</p>
        {#if status.enrichment_disabled}
          <p class="alert alert-warning text-xs" role="status">
            Remote enrichment is disabled on this server (<span class="font-mono-meta">ONSHELF_DISABLE_ENRICHMENT=1</span>). No OpenWarnings downloads will run.
          </p>
        {/if}
        {#if mirrorLabel}
          <p class="font-mono-meta text-xs break-all" style="color: var(--ink-muted);">{mirrorLabel}</p>
        {/if}
      </div>

      <dl class="grid grid-cols-1 gap-x-6 gap-y-2.5 border-t pt-4 text-sm sm:grid-cols-2" style="border-color: var(--border);">
        <div>
          <dt class="text-xs font-medium" style="color: var(--ink-muted);">Dataset version</dt>
          <dd class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink);">
            {status.installed ? (status.version || 'Installed') : 'Not installed'}
            {#if status.installed && status.schema_version !== '' && status.schema_version !== null && status.schema_version !== undefined}
              <span style="color: var(--ink-muted);"> · schema v{status.schema_version}</span>
            {/if}
          </dd>
        </div>

        <div>
          <dt class="text-xs font-medium" style="color: var(--ink-muted);">Generated</dt>
          <dd class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink);">
            {generatedAt || '—'}
          </dd>
        </div>

        <div>
          <dt class="text-xs font-medium" style="color: var(--ink-muted);">Active taxonomy</dt>
          <dd class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink);">
            {status.taxonomy_version || '—'}
            <span style="color: var(--ink-muted);"> · {taxonomySourceLabel(status.taxonomy_source)}</span>
          </dd>
        </div>

        <div>
          <dt class="text-xs font-medium" style="color: var(--ink-muted);">Last checked</dt>
          <dd class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink);">
            {lastCheckedAt || 'Never'}
          </dd>
        </div>

        {#if status.installed}
          <div>
            <dt class="text-xs font-medium" style="color: var(--ink-muted);">Works &amp; warnings</dt>
            <dd class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink);">
              {formatOpenWarningsCount(status.counts?.works)} works · {formatOpenWarningsCount(status.counts?.warnings)} warnings
            </dd>
          </div>

          <div>
            <dt class="text-xs font-medium" style="color: var(--ink-muted);">Taxonomy entries</dt>
            <dd class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink);">
              {formatOpenWarningsCount(status.counts?.taxonomy_warnings)} warnings · {formatOpenWarningsCount(status.counts?.domains)} domains
            </dd>
          </div>

          {#if status.counts?.assertions > 0 || status.counts?.verified_none > 0}
            <div>
              <dt class="text-xs font-medium" style="color: var(--ink-muted);">Assertions</dt>
              <dd class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink);">
                {formatOpenWarningsCount(status.counts?.assertions)} assertions · {formatOpenWarningsCount(status.counts?.verified_none)} verified none
              </dd>
            </div>
          {/if}

          {#if lastSyncedAt}
            <div>
              <dt class="text-xs font-medium" style="color: var(--ink-muted);">Last synced</dt>
              <dd class="font-mono-meta mt-0.5 text-xs tabular-nums" style="color: var(--ink);">{lastSyncedAt}</dd>
            </div>
          {/if}
        {/if}
      </dl>

      {#if status.last_error}
        <div role="alert" class="alert alert-error text-xs">
          <span>Last error: {status.last_error}</span>
        </div>
      {/if}

      {#if actionError && actionError !== status.last_error}
        <div role="alert" class="alert alert-error text-xs">
          <span>{actionError}</span>
        </div>
      {/if}

      {#if isAdmin}
        <div class="flex flex-wrap items-center justify-between gap-3 border-t pt-4" style="border-color: var(--border);">
          <label class="flex min-h-11 cursor-pointer items-center gap-2.5 text-sm" style="color: var(--ink);">
            <input
              type="checkbox"
              checked={status.enabled}
              disabled={busy || status.syncing}
              onchange={toggleEnabled}
              class="h-4 w-4 accent-[var(--pine)]"
            />
            <span>Enable weekly dataset sync</span>
          </label>
          <button type="button" onclick={refreshNow} disabled={refreshDisabled} class="btn-secondary shrink-0">
            {busy || status.syncing ? 'Checking…' : 'Refresh now'}
          </button>
        </div>
      {/if}

      {#if contributeUrl}
        <p class="text-xs" style="color: var(--ink-muted);">
          Spot a missing warning or correction?
          <a href={contributeUrl} target="_blank" rel="noopener noreferrer" class="font-medium underline" style="color: var(--pine-ink);">
            Contribute to OpenWarnings<span class="sr-only"> (opens in new tab)</span>
          </a>
        </p>
      {/if}

      {#if noticeBlocks.length > 0}
        <details class="border-t pt-2" style="border-color: var(--border);">
          <summary class="flex min-h-11 cursor-pointer items-center text-xs font-medium" style="color: var(--ink-muted);">
            Source attribution (NOTICE.md)
          </summary>
          <div class="mt-2 space-y-2 break-words rounded-[0.625rem] border p-3.5 text-xs leading-relaxed" style="background-color: var(--panel); border-color: var(--border); color: var(--ink-body);">
            {#each noticeBlocks as block, bi (bi)}
              {#if block.kind === 'heading'}
                <p class="font-semibold" style="color: var(--ink);">{@render noticeSegments(block.segments)}</p>
              {:else if block.kind === 'item'}
                <p class="pl-3 -indent-2"><span aria-hidden="true" style="color: var(--ink-muted);">• </span>{@render noticeSegments(block.segments)}</p>
              {:else}
                <p>{@render noticeSegments(block.segments)}</p>
              {/if}
            {/each}
          </div>
        </details>
      {/if}
    {/if}
  </div>
</section>

{#snippet noticeSegments(segments: NoticeSegment[])}
  {#each segments as seg, si (si)}
    {#if seg.type === 'link'}
      <a href={seg.href} target="_blank" rel="noopener noreferrer" class="underline" style="color: var(--pine-ink);">{seg.text}<span class="sr-only"> (opens in new tab)</span></a>
    {:else}{seg.text}{/if}
  {/each}
{/snippet}
