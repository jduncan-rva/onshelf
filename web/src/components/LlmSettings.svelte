<script lang="ts">
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import { llmPayload } from '../lib/llm.mjs';
  import type { LlmSettings } from '../lib/types';

  let settings = $state<LlmSettings | null>(null);
  let key = $state('');
  let busy = $state(false);
  let loadError = $state('');
  let saveError = $state('');
  let testError = $state('');
  let testResult = $state('');
  async function load() {
    loadError = '';
    try { settings = await api<LlmSettings>('/api/v1/household/llm'); }
    catch (err) { loadError = err instanceof Error ? err.message : 'Could not load LLM settings'; }
  }
  void load();
  async function save(clear = false) {
    if (!settings) return;
    busy = true; saveError = ''; testResult = ''; testError = '';
    try {
      settings = await api<LlmSettings>('/api/v1/household/llm', { method: 'PUT', body: JSON.stringify(llmPayload(settings, key, clear)) });
      key = '';
      feedback.success(clear ? 'LLM API key cleared' : 'LLM settings saved');
    } catch (err) { saveError = err instanceof Error ? err.message : 'Could not save LLM settings'; }
    finally { busy = false; }
  }
  function clearKey() {
    confirmer.ask({ title: 'Clear LLM API key?', message: 'The saved key will be removed. This also saves the current settings.', confirmLabel: 'Clear key', run: () => save(true) });
  }
  async function testConnection() {
    busy = true; testError = ''; testResult = '';
    try {
      const result = await api<{ response_format: string }>('/api/v1/household/llm/test', { method: 'POST' });
      testResult = `Connection works (${result.response_format}).`;
    } catch (err) { testError = err instanceof Error ? err.message : 'Connection test failed'; }
    finally { busy = false; }
  }
</script>

<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
  <div><h2 class="section-heading">LLM extraction</h2><p class="mt-1 text-xs" style="color: var(--ink-muted);">Extract structured impressions from reflections using an OpenAI-compatible service. Reflections and reading context are sent to the configured provider.</p></div>
  <div class="space-y-3">
    {#if loadError}<div role="alert" class="alert alert-error">{loadError} <button type="button" class="underline" onclick={load}>Retry</button></div>{/if}
    {#if settings}
      <form class="space-y-3" onsubmit={(e) => { e.preventDefault(); void save(); }}>
        <label class="flex min-h-11 items-center gap-2 text-sm"><input type="checkbox" bind:checked={settings.enabled} disabled={busy} /> Enable extraction</label>
        <div><label for="llm-url" class="field-label">Base URL</label><input id="llm-url" class="input-field mt-1 w-full" type="url" bind:value={settings.base_url} disabled={busy} /></div>
        <div><label for="llm-model" class="field-label">Model ID</label><input id="llm-model" class="input-field mt-1 w-full" bind:value={settings.model_id} disabled={busy} /></div>
        <div><label for="llm-key" class="field-label">API key ({settings.api_key_set ? 'set' : 'not set'})</label><input id="llm-key" type="password" autocomplete="new-password" class="input-field mt-1 w-full" bind:value={key} disabled={busy} placeholder={settings.api_key_set ? 'Leave blank to keep saved key' : 'Optional API key'} /></div>
        <label class="flex min-h-11 items-center gap-2 text-sm"><input type="checkbox" bind:checked={settings.suppress_reasoning} disabled={busy} /> Suppress reasoning</label>
        {#if saveError}<div role="alert" class="alert alert-error">Save failed: {saveError}</div>{/if}
        <div class="flex flex-wrap gap-2"><button class="btn-primary" type="submit" disabled={busy}>Save settings</button><button class="btn-secondary" type="button" onclick={testConnection} disabled={busy}>Test connection</button>{#if settings.api_key_set}<button class="btn-destructive" type="button" onclick={clearKey} disabled={busy}>Clear key</button>{/if}</div>
        <p class="text-xs" style="color: var(--ink-muted);">Test connection uses saved settings. Save changes before testing.</p>
        {#if testError}<div role="alert" class="alert alert-error">Connection test failed: {testError}</div>{/if}
        {#if testResult}<p role="status" class="text-sm">{testResult}</p>{/if}
      </form>
    {:else if !loadError}<p role="status">Loading LLM settings…</p>{/if}
  </div>
</section>
