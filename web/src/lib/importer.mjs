/**
 * CSV import helpers shared by the Import view and node unit tests.
 */

export const IMPORT_SOURCES = [
  {
    id: 'storygraph',
    label: 'StoryGraph',
    endpoint: '/api/v1/import/storygraph',
    description: 'Upload your official StoryGraph CSV export. Re-imports are idempotent and will not duplicate books, copies, or read runs.',
    guidance: 'In StoryGraph: Manage Account → Manage Your Data → Export StoryGraph Library.'
  },
  {
    id: 'goodreads',
    label: 'Goodreads',
    endpoint: '/api/v1/import/goodreads',
    description: 'Upload your official Goodreads CSV export. Re-imports are idempotent and will not duplicate books, copies, or read runs.',
    guidance: 'In Goodreads: My Books → Tools → Import and export → Export Library.'
  }
];

/** Returns configuration metadata for a supported import source. */
export function importSourceConfig(source) {
  const match = IMPORT_SOURCES.find((item) => item.id === source);
  if (!match) {
    throw new Error(`Unknown import source: ${String(source)}`);
  }
  return match;
}

/** Returns the REST endpoint for the selected import source. */
export function importEndpoint(source) {
  return importSourceConfig(source).endpoint;
}

/**
 * Returns a rejection message for a file that cannot be imported, or null when it is an acceptable CSV.
 * A file is CSV when its extension is .csv or its MIME type is text/csv.
 * When source is provided, the rejection message names that source.
 */
export function csvFileError(file, source) {
  const label = source !== undefined ? `${importSourceConfig(source).label} ` : '';
  const name = file?.name ?? '';
  const isCsv = name.toLowerCase().endsWith('.csv') || file?.type === 'text/csv';
  if (!isCsv) return `"${name || 'This file'}" is not a CSV file. Choose a ${label}.csv export.`;
  if (!file.size) return `"${name}" is empty. Choose a ${label}.csv export with rows.`;
  return null;
}

/** Human-readable byte size for the selected file, e.g. "512 B", "48.3 KB". */
export function formatFileSize(bytes) {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

/** Heading for the import result; never reads as a clean success when rows failed. */
export function importResultHeading(errorCount) {
  if (errorCount === 0) return 'Import complete';
  return `Imported with ${errorCount} row ${errorCount === 1 ? 'error' : 'errors'}`;
}
/** Validate that exactly one ISBN source was supplied. */
export function isbnSourceError(text, hasFile) {
  if (text.trim() && hasFile) return 'Paste ISBNs or choose a file, not both.';
  if (!text.trim() && !hasFile) return 'Paste ISBNs or choose a file.';
  return '';
}

export function isbnImportRequest(text, format) {
  return {
    path: `/api/v1/import/isbns?format=${encodeURIComponent(format)}`,
    init: { method: 'POST', headers: { 'Content-Type': 'text/plain' }, body: text }
  };
}
