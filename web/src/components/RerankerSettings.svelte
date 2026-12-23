<script lang="ts">
  import ProviderSettingsForm from './ProviderSettingsForm.svelte';
</script>

<ProviderSettingsForm
  endpoint="/api/v1/household/reranker"
  heading="Reranker"
  description="Optional OpenAI-compatible reranker reorders the top search results for relevance. Only search text and catalog text are sent, never personal notes or ratings."
  enableLabel="Enable reranking"
  idPrefix="rr"
  note="Test uses saved settings."
  testSummary={(result: { model_id: string }) => `Connection works (${result.model_id}).`}
/>
