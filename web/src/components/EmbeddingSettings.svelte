<script lang="ts">
  import { api } from '../lib/api';
  import { feedback } from '../lib/feedback.mjs';
  import { backfillMessage, canBackfill } from '../lib/embeddings.mjs';
  import type { ProviderSettings } from '../lib/types';
  import ProviderSettingsForm from './ProviderSettingsForm.svelte';

  const ENDPOINT = '/api/v1/household/embeddings';
  let { mode }: { mode: 'provider' | 'backfill' } = $props();
  let saved = $state<ProviderSettings | null>(null);
  let loadError = $state('');
  async function load() {
    loadError = '';
    try { saved = await api<ProviderSettings>(ENDPOINT); }
    catch (err) { loadError = err instanceof Error ? err.message : 'Could not load embeddings settings'; }
  }
  if (mode === 'backfill') void load();
  let backfilling = $state(false);
  let backfillError = $state('');
  async function backfill() {
    backfilling = true; backfillError = '';
    try {
      const result = await api<{ queued: number }>(`${ENDPOINT}/backfill`, { method: 'POST' });
      feedback.success(backfillMessage(result.queued));
    } catch (err) { backfillError = err instanceof Error ? err.message : 'Backfill failed'; }
    finally { backfilling = false; }
  }
</script>

{#if mode === 'provider'}
<ProviderSettingsForm
  endpoint={ENDPOINT}
  heading="Embeddings"
  description="Optional OpenAI-compatible embeddings enable semantic Shelf search. Only catalog text (title, authors, series, genres, tags, description) is sent, never personal notes or ratings."
  enableLabel="Enable semantic search"
  idPrefix="emb"
  note="Test uses saved settings. Changing the model re-embeds every book."
  testSummary={(result: { model_id: string; dimensions: number }) => `Connection works (${result.model_id}, ${result.dimensions} dimensions).`}
 />
{:else}
<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
  <div><h2 class="section-heading">Embeddings backfill</h2><p class="mt-1 text-xs" style="color: var(--ink-muted);">Queue catalog books using the saved embeddings provider.</p></div>
  <div class="space-y-3">
    {#if loadError}<div role="alert" class="alert alert-error">{loadError} <button type="button" class="btn-secondary" onclick={load}>Retry</button></div>
    {:else if !saved}<p role="status">Loading embeddings settings…</p>
    {:else}
      <button class="btn-secondary" type="button" onclick={backfill} disabled={backfilling || !canBackfill(saved)}>Backfill</button>
      {#if !canBackfill(saved)}<p class="text-xs" style="color: var(--ink-muted);">A configured and enabled embeddings provider is required.</p>{/if}
    {/if}
    {#if backfillError}<div role="alert" class="alert alert-error">Backfill failed: {backfillError}</div>{/if}
  </div>
</section>
{/if}
