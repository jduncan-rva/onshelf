<script lang="ts">
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import { backfillMessage, canBackfill, embeddingPayload } from '../lib/embeddings.mjs';
  import type { EmbeddingSettings } from '../lib/types';

  const URL = '/api/v1/household/embeddings';
  let settings = $state<EmbeddingSettings | null>(null);
  let saved = $state<EmbeddingSettings | null>(null);
  let key = $state('');
  let busy = $state(false);
  let loadError = $state('');
  let saveError = $state('');
  let testError = $state('');
  let testResult = $state('');
  let backfillError = $state('');

  function apply(next: EmbeddingSettings) {
    settings = { ...next };
    saved = next;
  }
  async function load() {
    loadError = '';
    try { apply(await api<EmbeddingSettings>(URL)); }
    catch (err) { loadError = err instanceof Error ? err.message : 'Could not load embedding settings'; }
  }
  void load();
  async function save(clear = false) {
    if (!settings) return;
    busy = true; saveError = ''; testResult = ''; testError = ''; backfillError = '';
    try {
      apply(await api<EmbeddingSettings>(URL, { method: 'PUT', body: JSON.stringify(embeddingPayload(settings, key, clear)) }));
      key = '';
      feedback.success(clear ? 'Embedding API key cleared' : 'Embedding settings saved');
    } catch (err) { saveError = err instanceof Error ? err.message : 'Could not save embedding settings'; }
    finally { busy = false; }
  }
  function clearKey() {
    confirmer.ask({ title: 'Clear embedding API key?', message: 'The saved key will be removed. This also saves the current settings.', confirmLabel: 'Clear key', run: () => save(true) });
  }
  async function testConnection() {
    busy = true; testError = ''; testResult = ''; backfillError = '';
    try {
      const result = await api<{ model_id: string; dimensions: number }>(`${URL}/test`, { method: 'POST' });
      testResult = `Connection works (${result.model_id}, ${result.dimensions} dimensions).`;
    } catch (err) { testError = err instanceof Error ? err.message : 'Connection test failed'; }
    finally { busy = false; }
  }
  async function backfill() {
    busy = true; backfillError = ''; testError = ''; testResult = '';
    try {
      const result = await api<{ queued: number }>(`${URL}/backfill`, { method: 'POST' });
      feedback.success(backfillMessage(result.queued));
    } catch (err) { backfillError = err instanceof Error ? err.message : 'Backfill failed'; }
    finally { busy = false; }
  }
</script>

<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
  <div><h2 class="section-heading">Embeddings</h2><p class="mt-1 text-xs" style="color: var(--ink-muted);">Optional OpenAI-compatible embeddings enable semantic Shelf search. Only catalog text (title, authors, series, genres, tags, description) is sent, never personal notes or ratings.</p></div>
  <div class="space-y-3">
    {#if loadError}<div role="alert" class="alert alert-error">{loadError} <button type="button" class="underline" onclick={load}>Retry</button></div>{/if}
    {#if settings}
      <form class="space-y-3" onsubmit={(e) => { e.preventDefault(); void save(); }}>
        <label class="flex min-h-11 items-center gap-2 text-sm"><input type="checkbox" bind:checked={settings.enabled} disabled={busy} /> Enable semantic search</label>
        <div><label for="emb-url" class="field-label">Base URL</label><input id="emb-url" class="input-field mt-1 w-full" type="url" bind:value={settings.base_url} disabled={busy} /></div>
        <div><label for="emb-model" class="field-label">Model ID</label><input id="emb-model" class="input-field mt-1 w-full" bind:value={settings.model_id} disabled={busy} /></div>
        <div><label for="emb-key" class="field-label">API key ({settings.api_key_set ? 'set' : 'not set'})</label><input id="emb-key" type="password" autocomplete="new-password" class="input-field mt-1 w-full" bind:value={key} disabled={busy} placeholder={settings.api_key_set ? 'Leave blank to keep saved key' : 'Optional API key'} /></div>
        {#if saveError}<div role="alert" class="alert alert-error">Save failed: {saveError}</div>{/if}
        <div class="flex flex-wrap gap-2"><button class="btn-primary" type="submit" disabled={busy}>Save settings</button><button class="btn-secondary" type="button" onclick={testConnection} disabled={busy}>Test connection</button><button class="btn-secondary" type="button" onclick={backfill} disabled={busy || !canBackfill(saved)}>Backfill</button>{#if settings.api_key_set}<button class="btn-destructive" type="button" onclick={clearKey} disabled={busy}>Clear key</button>{/if}</div>
        <p class="text-xs" style="color: var(--ink-muted);">Test and Backfill use saved settings. Changing the model re-embeds every book.</p>
        {#if testError}<div role="alert" class="alert alert-error">Connection test failed: {testError}</div>{/if}
        {#if backfillError}<div role="alert" class="alert alert-error">Backfill failed: {backfillError}</div>{/if}
        {#if testResult}<p role="status" class="text-sm">{testResult}</p>{/if}
      </form>
    {:else if !loadError}<p role="status">Loading embedding settings…</p>{/if}
  </div>
</section>
