<script lang="ts" generics="T">
  import type { Snippet } from 'svelte';
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import { providerPayload } from '../lib/embeddings.mjs';
  import type { ProviderSettings } from '../lib/types';

  interface Props {
    endpoint: string;
    heading: string;
    description: string;
    enableLabel: string;
    idPrefix: string;
    note: string;
    testSummary: (result: T) => string;
    extra?: Snippet<[{ saved: ProviderSettings | null; busy: boolean }]>;
  }
  let { endpoint, heading, description, enableLabel, idPrefix, note, testSummary, extra }: Props = $props();

  let settings = $state<ProviderSettings | null>(null);
  let saved = $state<ProviderSettings | null>(null);
  let key = $state('');
  let busy = $state(false);
  let loadError = $state('');
  let saveError = $state('');
  let testError = $state('');
  let testResult = $state('');

  function apply(next: ProviderSettings) {
    settings = { ...next };
    saved = next;
  }
  async function load() {
    loadError = '';
    try { apply(await api<ProviderSettings>(endpoint)); }
    catch (err) { loadError = err instanceof Error ? err.message : `Could not load ${heading.toLowerCase()} settings`; }
  }
  void load();
  async function save(clear = false) {
    if (!settings) return;
    busy = true; saveError = ''; testResult = ''; testError = '';
    try {
      apply(await api<ProviderSettings>(endpoint, { method: 'PUT', body: JSON.stringify(providerPayload(settings, key, clear)) }));
      key = '';
      feedback.success(clear ? `${heading} API key cleared` : `${heading} settings saved`);
    } catch (err) { saveError = err instanceof Error ? err.message : `Could not save ${heading.toLowerCase()} settings`; }
    finally { busy = false; }
  }
  function clearKey() {
    confirmer.ask({ title: `Clear ${heading.toLowerCase()} API key?`, message: 'The saved key will be removed. This also saves the current settings.', confirmLabel: 'Clear key', run: () => save(true) });
  }
  async function testConnection() {
    busy = true; testError = ''; testResult = '';
    try {
      testResult = testSummary(await api<T>(`${endpoint}/test`, { method: 'POST' }));
    } catch (err) { testError = err instanceof Error ? err.message : 'Connection test failed'; }
    finally { busy = false; }
  }
</script>

<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
  <div><h2 class="section-heading">{heading}</h2><p class="mt-1 text-xs" style="color: var(--ink-muted);">{description}</p></div>
  <div class="space-y-3">
    {#if loadError}<div role="alert" class="alert alert-error">{loadError} <button type="button" class="underline" onclick={load}>Retry</button></div>{/if}
    {#if settings}
      <form class="space-y-3" onsubmit={(e) => { e.preventDefault(); void save(); }}>
        <label class="flex min-h-11 items-center gap-2 text-sm"><input type="checkbox" bind:checked={settings.enabled} disabled={busy} /> {enableLabel}</label>
        <div><label for="{idPrefix}-url" class="field-label">Base URL</label><input id="{idPrefix}-url" class="input-field mt-1 w-full" type="url" bind:value={settings.base_url} disabled={busy} /></div>
        <div><label for="{idPrefix}-model" class="field-label">Model ID</label><input id="{idPrefix}-model" class="input-field mt-1 w-full" bind:value={settings.model_id} disabled={busy} /></div>
        <div><label for="{idPrefix}-key" class="field-label">API key ({settings.api_key_set ? 'set' : 'not set'})</label><input id="{idPrefix}-key" type="password" autocomplete="new-password" class="input-field mt-1 w-full" bind:value={key} disabled={busy} placeholder={settings.api_key_set ? 'Leave blank to keep saved key' : 'Optional API key'} /></div>
        {#if saveError}<div role="alert" class="alert alert-error">Save failed: {saveError}</div>{/if}
        <div class="flex flex-wrap gap-2"><button class="btn-primary" type="submit" disabled={busy}>Save settings</button><button class="btn-secondary" type="button" onclick={testConnection} disabled={busy}>Test connection</button>{@render extra?.({ saved, busy })}{#if settings.api_key_set}<button class="btn-destructive" type="button" onclick={clearKey} disabled={busy}>Clear key</button>{/if}</div>
        <p class="text-xs" style="color: var(--ink-muted);">{note}</p>
        {#if testError}<div role="alert" class="alert alert-error">Connection test failed: {testError}</div>{/if}
        {#if testResult}<p role="status" class="text-sm">{testResult}</p>{/if}
      </form>
    {:else if !loadError}<p role="status">Loading {heading.toLowerCase()} settings…</p>{/if}
  </div>
</section>
