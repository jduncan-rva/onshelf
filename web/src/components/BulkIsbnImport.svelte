<script lang="ts">
  import { api } from '../lib/api';
  import { isbnImportRequest, isbnSourceError } from '../lib/importer.mjs';
  import type { IsbnImportSummary } from '../lib/types';

  let text = $state('');
  let files = $state<FileList>();
  let format = $state('paperback');
  let busy = $state(false);
  let error = $state('');
  let result = $state<IsbnImportSummary | null>(null);

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    error = isbnSourceError(text, !!files?.length);
    result = null;
    if (error) return;
    busy = true;
    try {
      const body = files?.[0] ? await files[0].text() : text;
      const request = isbnImportRequest(body, format);
      result = await api<IsbnImportSummary>(request.path, request.init);
    } catch (err) {
      error = err instanceof Error ? err.message : 'Could not import ISBNs';
    } finally {
      busy = false;
    }
  }
</script>

<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
  <div>
    <h2 class="text-base font-semibold" style="color: var(--ink);">Bulk ISBN import</h2>
    <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">Add physical books to the household shelf from pasted ISBNs or a text or CSV file.</p>
  </div>
  <div class="space-y-4">
    <form onsubmit={submit} class="space-y-4">
      <div>
        <label for="isbn-text" class="block text-xs font-medium" style="color: var(--ink-muted);">ISBNs</label>
        <textarea id="isbn-text" bind:value={text} disabled={busy} rows="5" class="input-field mt-1 w-full px-3 py-2 text-sm" placeholder="Paste ISBNs here"></textarea>
      </div>
      <div>
        <label for="isbn-file" class="block text-xs font-medium" style="color: var(--ink-muted);">Or choose a .txt or .csv file</label>
        <input id="isbn-file" type="file" accept=".txt,.csv,text/plain,text/csv" bind:files disabled={busy} class="input-field mt-1 min-h-11 w-full px-3 py-2 text-sm" />
      </div>
      <div>
        <label for="isbn-format" class="block text-xs font-medium" style="color: var(--ink-muted);">Book format</label>
        <select id="isbn-format" bind:value={format} disabled={busy} class="input-field mt-1 min-h-11 w-full px-3 py-2 text-sm">
          <option value="paperback">Paperback</option>
          <option value="hardcover">Hardcover</option>
        </select>
      </div>
      <button type="submit" disabled={busy} class="btn-primary touch-target min-h-11 rounded-lg px-4 py-2 text-sm font-semibold">{busy ? 'Importing…' : 'Import ISBNs'}</button>
    </form>
    {#if busy}<p role="status" class="text-sm" style="color: var(--ink-muted);">Importing ISBNs…</p>{/if}
    {#if error}<p role="alert" class="text-sm" style="color: var(--danger);">{error}</p>{/if}
    {#if result}
      <div aria-live="polite" class="space-y-2 text-sm" style="color: var(--ink-body);">
        <p class="font-mono-meta">Added: {result.added} · Already owned: {result.matched} · Invalid: {result.invalid?.length ?? 0}</p>
        {#if result.invalid?.length}
          <div><p class="font-semibold">Invalid entries</p><ul class="list-inside list-disc break-all">{#each result.invalid as value}<li>{value}</li>{/each}</ul></div>
        {/if}
        {#if result.errors?.length}
          <div style="color: var(--danger);"><p class="font-semibold">Errors</p><ul class="list-inside list-disc break-words">{#each result.errors as message}<li>{message}</li>{/each}</ul></div>
        {/if}
      </div>
    {/if}
  </div>
</section>
