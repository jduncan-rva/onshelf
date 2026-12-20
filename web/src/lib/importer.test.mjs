import test from 'node:test';
import assert from 'node:assert/strict';
import { csvFileError, formatFileSize, importResultHeading } from './importer.mjs';

test('csvFileError accepts CSV by extension regardless of case', () => {
  assert.equal(csvFileError({ name: 'storygraph.csv', type: '', size: 10 }), null);
  assert.equal(csvFileError({ name: 'LIBRARY.CSV', type: '', size: 10 }), null);
});

test('csvFileError accepts CSV by MIME type when the extension is missing', () => {
  assert.equal(csvFileError({ name: 'export', type: 'text/csv', size: 10 }), null);
});

test('csvFileError rejects non-CSV files by name and MIME type', () => {
  assert.match(csvFileError({ name: 'backup.json', type: 'application/json', size: 10 }), /not a CSV file/);
  assert.match(csvFileError({ name: 'photo.png', type: 'image/png', size: 10 }), /"photo.png" is not a CSV file/);
});

test('csvFileError rejects empty CSV files', () => {
  assert.match(csvFileError({ name: 'empty.csv', type: 'text/csv', size: 0 }), /is empty/);
});

test('formatFileSize uses bytes, KB and MB', () => {
  assert.equal(formatFileSize(512), '512 B');
  assert.equal(formatFileSize(2048), '2.0 KB');
  assert.equal(formatFileSize(5 * 1024 * 1024), '5.0 MB');
});

test('importResultHeading reports clean success only when there are no row errors', () => {
  assert.equal(importResultHeading(0), 'Import complete');
  assert.equal(importResultHeading(1), 'Imported with 1 row error');
  assert.equal(importResultHeading(3), 'Imported with 3 row errors');
});
