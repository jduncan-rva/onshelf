<script lang="ts">
  import { api } from '../lib/api';
  import { feedback } from '../lib/feedback.mjs';
  import { backfillMessage, canBackfill } from '../lib/embeddings.mjs';
  import ProviderSettingsForm from './ProviderSettingsForm.svelte';

  const ENDPOINT = '/api/v1/household/embeddings';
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

<ProviderSettingsForm
  endpoint={ENDPOINT}
  heading="Embeddings"
  description="Optional OpenAI-compatible embeddings enable semantic Shelf search. Only catalog text (title, authors, series, genres, tags, description) is sent, never personal notes or ratings."
  enableLabel="Enable semantic search"
  idPrefix="emb"
  note="Test and Backfill use saved settings. Changing the model re-embeds every book."
  testSummary={(result: { model_id: string; dimensions: number }) => `Connection works (${result.model_id}, ${result.dimensions} dimensions).`}
>
  {#snippet extra({ saved, busy })}
    <button class="btn-secondary" type="button" onclick={backfill} disabled={busy || backfilling || !canBackfill(saved)}>Backfill</button>
    {#if backfillError}<div role="alert" class="alert alert-error basis-full">Backfill failed: {backfillError}</div>{/if}
  {/snippet}
</ProviderSettingsForm>
