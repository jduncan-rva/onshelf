<script lang="ts">
  import { api } from '../lib/api';
  import type { ImportSummary } from '../lib/types';

  interface Props {
    onImported: () => void;
  }
  let { onImported }: Props = $props();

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

<div class="mx-auto max-w-2xl space-y-6">
  <header>
    <h1 class="font-serif-editorial text-3xl font-semibold tracking-tight" style="color: var(--ink);">Import &amp; export</h1>
    <p class="mt-1 text-sm" style="color: var(--ink-muted);">
      Bring your reading history in from StoryGraph, or take it out again.
    </p>
  </header>

  <section class="rounded-2xl border p-6 space-y-4" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
    <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Export your library</h2>
    <p class="text-sm" style="color: var(--ink-muted);">
      The StoryGraph CSV re-imports into StoryGraph or OnShelf. The JSON backup is the complete copy, including private notes. Exports include only your own reading data.
    </p>
    <div class="flex flex-wrap gap-3">
      <a href="/api/v1/export/storygraph" download class="btn-primary rounded-xl px-5 py-2.5 text-sm font-semibold">Download StoryGraph CSV</a>
      <a href="/api/v1/export/json" download class="btn-secondary rounded-xl px-5 py-2.5 text-sm font-semibold">Download OnShelf backup (JSON)</a>
    </div>
  </section>

  <div>
    <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Import StoryGraph</h2>
    <p class="mt-1 text-sm" style="color: var(--ink-muted);">
      Upload your official StoryGraph CSV export. Re-imports are idempotent and will not duplicate books, copies, or read runs.
    </p>
  </div>

  <form onsubmit={upload} class="rounded-2xl border p-6 space-y-4" style="background-color: var(--surface); border-color: var(--border); box-shadow: var(--shadow-card);">
    <div class="rounded-xl border-2 border-dashed p-8 text-center" style="border-color: var(--border-strong); background-color: var(--panel);">
      <input
        type="file"
        accept=".csv,text/csv"
        onchange={(e) => {
          const input = e.currentTarget as HTMLInputElement;
          file = input.files?.[0] ?? null;
        }}
        class="text-sm"
      />
      <p class="mt-2 text-xs" style="color: var(--ink-muted);">
        In StoryGraph: Manage Account → Manage Your Data → Export StoryGraph Library.
      </p>
    </div>

    {#if error}
      <div class="rounded-lg px-3.5 py-2.5 text-sm" style="background-color: var(--danger-soft); color: var(--danger);">{error}</div>
    {/if}

    <button type="submit" disabled={!file || busy} class="btn-primary rounded-xl px-5 py-2.5 text-sm font-semibold">
      {busy ? 'Importing…' : 'Import CSV'}
    </button>
  </form>

  {#if summary}
    <section class="rounded-2xl border p-5" style="background-color: var(--pine-soft); border-color: color-mix(in oklch, var(--pine) 35%, transparent); color: var(--pine-ink);">
      <h2 class="font-serif-editorial text-lg font-semibold">Import complete</h2>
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
