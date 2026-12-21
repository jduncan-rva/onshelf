<script lang="ts">
  import { api } from '../lib/api';
  import type { ImportSummary } from '../lib/types';
  import {
    IMPORT_SOURCES,
    csvFileError,
    formatFileSize,
    importEndpoint,
    importResultHeading,
    importSourceConfig
  } from '../lib/importer.mjs';

  type ImportSource = 'storygraph' | 'goodreads';

  interface Props {
    onImported: () => void;
    embedded?: boolean;
  }
  let { onImported, embedded = false }: Props = $props();

  let source = $state<ImportSource>('storygraph');
  let activeSource = $derived(importSourceConfig(source));
  let file = $state<File | null>(null);
  let busy = $state(false);
  let dragging = $state(false);
  let summary = $state<ImportSummary | null>(null);
  let error = $state('');
  let fileInput: HTMLInputElement | undefined = $state();

  // Keeps the native input in step with the selected file so the two can never disagree.
  function syncInput(next: File | null) {
    if (!fileInput) return;
    const transfer = new DataTransfer();
    if (next) transfer.items.add(next);
    fileInput.files = transfer.files;
  }

  function selectFile(next: File | null) {
    error = '';
    summary = null;
    const rejection = next ? csvFileError(next, source) : null;
    if (next && !rejection) {
      file = next;
      syncInput(next);
      return;
    }
    file = null;
    error = rejection ?? '';
    syncInput(null);
  }

  function selectSource(next: ImportSource) {
    if (busy || next === source) return;
    source = next;
    dragging = false;
    selectFile(null);
  }

  function clearFile() {
    selectFile(null);
  }

  function onDragOver(e: DragEvent) {
    if (busy) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
    dragging = true;
  }

  function onDragLeave(e: DragEvent) {
    const next = e.relatedTarget as Node | null;
    if (next && e.currentTarget instanceof Node && e.currentTarget.contains(next)) return;
    dragging = false;
  }

  function onDrop(e: DragEvent) {
    e.preventDefault();
    dragging = false;
    if (busy) return;
    const dropped = e.dataTransfer?.files ?? [];
    if (dropped.length > 1) {
      selectFile(null);
      error = `Drop one ${activeSource.label} CSV at a time.`;
      return;
    }
    selectFile(dropped[0] ?? null);
  }

  async function upload(e: SubmitEvent) {
    e.preventDefault();
    if (!file) return;
    busy = true;
    error = '';
    summary = null;
    try {
      const fd = new FormData();
      fd.append('file', file);
      summary = await api<ImportSummary>(importEndpoint(source), {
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
      <h1 class="page-title">Import &amp; Export</h1>
      <p class="mt-1 text-sm" style="color: var(--ink-muted);">
        Bring your reading history in from StoryGraph or Goodreads, or take it out again.
      </p>
    </header>
  {/if}

  <section class="grid grid-cols-1 gap-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10 {embedded ? 'pt-2' : 'border-t pt-6'}" style="border-color: var(--border);">
    <div>
      <h2 class="section-heading">Export your library</h2>
      <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
        Download your own reading data as a StoryGraph CSV or a full JSON backup including private notes.
      </p>
    </div>
    <div class="space-y-3">
      <p class="text-sm" style="color: var(--ink-body);">
        The StoryGraph CSV re-imports into StoryGraph or OnShelf. The JSON backup is the complete copy, including private notes. Exports include only your own reading data.
      </p>
      <div class="flex flex-wrap gap-3">
        <a href="/api/v1/export/storygraph" download class="btn-primary">
          Download StoryGraph CSV
        </a>
        <a href="/api/v1/export/json" download class="btn-secondary">
          Download OnShelf backup (JSON)
        </a>
      </div>
    </div>
  </section>

  <section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
    <div>
      <h2 class="section-heading">Import {activeSource.label}</h2>
      <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
        {activeSource.description}
      </p>
    </div>

    <div class="space-y-4">
      <form onsubmit={upload} class="space-y-4">
        <fieldset disabled={busy} class="space-y-2">
          <legend class="field-label">Import source</legend>
          <div class="segmented flex-wrap">
            {#each IMPORT_SOURCES as option (option.id)}
              <button
                type="button"
                onclick={() => selectSource(option.id as ImportSource)}
                aria-pressed={source === option.id}
                disabled={busy}
                class="segment-btn"
              >
                {option.label}
              </button>
            {/each}
          </div>
        </fieldset>

        <div
          role="presentation"
          ondragenter={onDragOver}
          ondragover={onDragOver}
          ondragleave={onDragLeave}
          ondrop={onDrop}
          class="rounded-xl border border-dashed p-6 transition-colors"
          style="border-color: {dragging ? 'var(--pine)' : 'var(--border-strong)'}; background-color: var(--panel); {dragging ? 'box-shadow: inset 0 0 0 1px var(--pine);' : ''}"
        >
          <label for="import-csv-file" class="field-label">
            {activeSource.label} CSV file
          </label>
          <p class="mt-1 text-xs" style="color: var(--ink-muted);">
            {dragging ? 'Drop the CSV to select it.' : 'Drag a .csv here, or choose a file below.'}
          </p>
          <input
            id="import-csv-file"
            bind:this={fileInput}
            type="file"
            accept=".csv,text/csv"
            disabled={busy}
            onchange={(e) => selectFile((e.currentTarget as HTMLInputElement).files?.[0] ?? null)}
            class="input-field mt-3 block w-full"
          />

          {#if file}
            <div class="mt-3 flex items-center justify-between gap-3 border-y py-2" style="border-color: var(--border);">
              <p class="min-w-0 truncate text-sm" style="color: var(--ink);">
                {file.name}
                <span class="font-mono-meta ml-2 text-xs" style="color: var(--ink-muted);">{formatFileSize(file.size)}</span>
              </p>
              <button type="button" onclick={clearFile} disabled={busy} class="btn-secondary shrink-0">
                Clear file
              </button>
            </div>
          {/if}

          <p class="mt-3 text-xs" style="color: var(--ink-muted);">
            {activeSource.guidance}
          </p>
        </div>

        {#if error}
          <div role="alert" class="alert alert-error">{error}</div>
        {/if}

        <button type="submit" disabled={!file || busy} class="btn-primary">
          {busy ? 'Importing…' : `Import ${activeSource.label} CSV`}
        </button>
      </form>

      {#if summary}
        {@const errors = summary.errors ?? []}
        <section role="status" class="border-t pt-5" style="border-color: var(--border);">
          <h3 class="text-base font-semibold" style="color: {errors.length ? 'var(--brass-ink)' : 'var(--pine-ink)'};">{importResultHeading(errors.length)}</h3>
          <dl class="font-mono-meta mt-3 grid grid-cols-2 gap-3 text-xs sm:grid-cols-3" style="color: var(--ink-body);">
            <div><dt style="color: var(--ink-muted);">Rows processed</dt><dd class="text-lg font-semibold" style="color: var(--ink);">{summary.rows_processed}</dd></div>
            <div><dt style="color: var(--ink-muted);">Works created</dt><dd class="text-lg font-semibold" style="color: var(--ink);">{summary.works_created}</dd></div>
            <div><dt style="color: var(--ink-muted);">Works matched</dt><dd class="text-lg font-semibold" style="color: var(--ink);">{summary.works_updated}</dd></div>
            <div><dt style="color: var(--ink-muted);">Copies added</dt><dd class="text-lg font-semibold" style="color: var(--ink);">{summary.copies_added}</dd></div>
            <div><dt style="color: var(--ink-muted);">Read runs added</dt><dd class="text-lg font-semibold" style="color: var(--ink);">{summary.read_runs_added}</dd></div>
            <div><dt style="color: var(--ink-muted);">Skipped</dt><dd class="text-lg font-semibold" style="color: var(--ink);">{summary.skipped}</dd></div>
          </dl>

          {#if errors.length}
            <h4 class="mt-5 text-xs font-semibold uppercase tracking-wide" style="color: var(--ink-muted);">Row errors</h4>
            <ul role="list" class="mt-2">
              {#each errors as rowError}
                <li class="border-t py-2 text-sm first:border-t-0" style="border-color: var(--border); color: var(--ink-body);">{rowError}</li>
              {/each}
            </ul>
          {/if}
        </section>
      {/if}
    </div>
  </section>
</div>
