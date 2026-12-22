<script lang="ts">
  import QuarterStarPicker from './QuarterStarPicker.svelte';
  let { status, rating, reflection, onsave, onskip }: { status: 'read' | 'dnf'; rating: number | null; reflection: string; onsave: (rating: number | null, reflection: string) => void; onskip: () => void } = $props();
  let draftRating = $state(rating);
  let draftReflection = $state(reflection);
</script>
<form class="mt-3 space-y-3 border-t pt-3" style="border-color: var(--border);" onsubmit={(e) => { e.preventDefault(); onsave(draftRating, draftReflection); }} onkeydown={(e) => { if (e.key === 'Escape') { e.stopPropagation(); onskip(); } }}>
  <h4 class="subsection-heading">{status === 'read' ? 'Finished reading' : 'Did not finish'}</h4>
  {#if status === 'read'}<div><span id="prompt-rating" class="field-label">Rating</span><QuarterStarPicker value={draftRating} labelledby="prompt-rating" onchange={(v) => draftRating = v} /></div>{/if}
  <div><label for="prompt-reflection" class="field-label">Reflection</label><textarea id="prompt-reflection" rows="3" bind:value={draftReflection} placeholder={status === 'read' ? 'What stayed with you?' : 'What made you stop reading?'} class="input-field font-serif-editorial mt-1.5 w-full"></textarea></div>
  <div class="flex gap-2"><button type="submit" class="btn-primary">Save</button><button type="button" class="btn-quiet" onclick={onskip}>Skip</button></div>
</form>
