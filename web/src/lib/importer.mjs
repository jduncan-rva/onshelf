/**
 * StoryGraph import helpers shared by the Import view and node unit tests.
 */

/**
 * Returns a rejection message for a file that cannot be imported, or null when it is an acceptable CSV.
 * A file is CSV when its extension is .csv or its MIME type is text/csv.
 */
export function csvFileError(file) {
  const name = file?.name ?? '';
  const isCsv = name.toLowerCase().endsWith('.csv') || file?.type === 'text/csv';
  if (!isCsv) return `"${name || 'This file'}" is not a CSV file. Choose a StoryGraph .csv export.`;
  if (!file.size) return `"${name}" is empty. Choose a StoryGraph .csv export with rows.`;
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
