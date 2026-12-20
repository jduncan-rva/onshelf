<script lang="ts">
  import { api } from '../lib/api';
  import type { ImportSummary } from '../lib/types';

  interface Props {
    onImported: () => void;
    embedded?: boolean;
  }
  let { onImported, embedded = false }: Props = $props();

  let file = $state<File | null>(null);
  let busy = $state(false);
  let summary = $state<ImportSummary | null>(null);
  let error = $state('');

  async function upload(e: SubmitEvent) {
    e.preventDefault();
    if (!file) return;
    busy = true;
    error = '';
    summary = null;
    try {
      const fd = new FormData();
      fd.append('file', file);
      summary = await api<ImportSummary>('/api/v1/import/storygraph', {
        method: 'POST',
        body: fd
      });
      onImported();
    } catch (err) {
      error = err instanceof Error ? err.message : 'Import failed';
    } finally {
      busy = false;
    }
  }
</script>

<div class={embedded ? 'space-y-8' : 'mx-auto max-w-4xl space-y-8'}>
  {#if !embedded}
    <header>
      <h1 class="text-2xl font-semibold tracking-tight" style="color: var(--ink);">Import &amp; Export</h1>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">
        Bring your reading history in from StoryGraph, or take it out again.
      </p>
    </header>
  {/if}

  <section class="grid grid-cols-1 gap-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10 {embedded ? 'pt-2' : 'border-t pt-6'}" style="border-color: var(--border);">
    <div>
      <h2 class="text-base font-semibold" style="color: var(--ink);">Export your library</h2>
      <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
        Download your own reading data as a StoryGraph CSV or a full JSON backup including private notes.
      </p>
    </div>
    <div class="space-y-3">
      <p class="text-sm" style="color: var(--ink-body);">
        The StoryGraph CSV re-imports into StoryGraph or OnShelf. The JSON backup is the complete copy, including private notes. Exports include only your own reading data.
      </p>
      <div class="flex flex-wrap gap-3">
        <a href="/api/v1/export/storygraph" download class="btn-primary touch-target inline-flex min-h-11 items-center rounded-xl px-5 py-2.5 text-sm font-semibold">
          Download StoryGraph CSV
        </a>
        <a href="/api/v1/export/json" download class="btn-secondary touch-target inline-flex min-h-11 items-center rounded-xl px-5 py-2.5 text-sm font-semibold">
          Download OnShelf backup (JSON)
        </a>
      </div>
    </div>
  </section>

  <section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
    <div>
      <h2 class="text-base font-semibold" style="color: var(--ink);">Import StoryGraph</h2>
      <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
        Upload your official StoryGraph CSV export. Re-imports are idempotent and will not duplicate books, copies, or read runs.
      </p>
    </div>

    <div class="space-y-4">
      <form onsubmit={upload} class="space-y-4">
        <div class="rounded-xl border border-dashed p-6" style="border-color: var(--border-strong); background-color: var(--panel);">
          <label for="storygraph-csv" class="block text-xs font-semibold" style="color: var(--ink);">
            StoryGraph CSV file
          </label>
          <input
            id="storygraph-csv"
            type="file"
            accept=".csv,text/csv"
            onchange={(e) => {
              const input = e.currentTarget as HTMLInputElement;
              file = input.files?.[0] ?? null;
            }}
            class="mt-2 block w-full text-sm"
            style="color: var(--ink-body);"
          />
          <p class="mt-2 text-xs" style="color: var(--ink-muted);">
            In StoryGraph: Manage Account → Manage Your Data → Export StoryGraph Library.
          </p>
        </div>

        {#if error}
          <div role="alert" class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{error}</div>
        {/if}

        <button type="submit" disabled={!file || busy} class="btn-primary touch-target min-h-11 rounded-xl px-5 py-2.5 text-sm font-semibold">
          {busy ? 'Importing…' : 'Import CSV'}
        </button>
      </form>

      {#if summary}
        <section role="status" class="rounded-xl border p-5" style="background-color: var(--pine-soft); border-color: color-mix(in oklch, var(--pine) 35%, transparent); color: var(--pine-ink);">
          <h3 class="text-base font-semibold">Import complete</h3>
          <dl class="font-mono-meta mt-3 grid grid-cols-2 gap-3 text-xs sm:grid-cols-3">
            <div><dt class="opacity-75">Rows processed</dt><dd class="text-lg font-semibold">{summary.rows_processed}</dd></div>
            <div><dt class="opacity-75">Works created</dt><dd class="text-lg font-semibold">{summary.works_created}</dd></div>
            <div><dt class="opacity-75">Works matched</dt><dd class="text-lg font-semibold">{summary.works_updated}</dd></div>
            <div><dt class="opacity-75">Copies added</dt><dd class="text-lg font-semibold">{summary.copies_added}</dd></div>
            <div><dt class="opacity-75">Read runs added</dt><dd class="text-lg font-semibold">{summary.read_runs_added}</dd></div>
            <div><dt class="opacity-75">Skipped</dt><dd class="text-lg font-semibold">{summary.skipped}</dd></div>
          </dl>
        </section>
      {/if}
    </div>
  </section>
</div>
