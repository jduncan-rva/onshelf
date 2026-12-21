import { isbnImportRequest, isbnSourceError } from './importer.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import {
  IMPORT_SOURCES,
  csvFileError,
  formatFileSize,
  importEndpoint,
  importResultHeading,
  importSourceConfig
} from './importer.mjs';

test('IMPORT_SOURCES defines StoryGraph and Goodreads with distinct endpoints and guidance', () => {
  assert.deepEqual(IMPORT_SOURCES.map((s) => s.id), ['storygraph', 'goodreads']);
  assert.equal(importEndpoint('storygraph'), '/api/v1/import/storygraph');
  assert.equal(importEndpoint('goodreads'), '/api/v1/import/goodreads');
  assert.match(importSourceConfig('storygraph').guidance, /StoryGraph/);
  assert.match(importSourceConfig('goodreads').guidance, /Goodreads/);
  assert.throws(() => importEndpoint('unknown'), /Unknown import source/);
  assert.throws(() => importSourceConfig('calibre'), /Unknown import source/);
});

test('csvFileError accepts CSV by extension regardless of case', () => {
  assert.equal(csvFileError({ name: 'storygraph.csv', type: '', size: 10 }), null);
  assert.equal(csvFileError({ name: 'LIBRARY.CSV', type: '', size: 10 }, 'goodreads'), null);
});

test('csvFileError accepts CSV by MIME type when the extension is missing', () => {
  assert.equal(csvFileError({ name: 'export', type: 'text/csv', size: 10 }), null);
});

test('csvFileError rejects non-CSV files with generic or source-aware wording', () => {
  assert.equal(
    csvFileError({ name: 'backup.json', type: 'application/json', size: 10 }),
    '"backup.json" is not a CSV file. Choose a .csv export.'
  );
  assert.equal(
    csvFileError({ name: 'photo.png', type: 'image/png', size: 10 }, 'storygraph'),
    '"photo.png" is not a CSV file. Choose a StoryGraph .csv export.'
  );
  assert.equal(
    csvFileError({ name: 'notes.txt', type: 'text/plain', size: 10 }, 'goodreads'),
    '"notes.txt" is not a CSV file. Choose a Goodreads .csv export.'
  );
  assert.throws(
    () => csvFileError({ name: 'notes.txt', type: 'text/plain', size: 10 }, 'unknown'),
    /Unknown import source/
  );
});

test('csvFileError rejects empty CSV files with generic or source-aware wording', () => {
  assert.equal(
    csvFileError({ name: 'empty.csv', type: 'text/csv', size: 0 }),
    '"empty.csv" is empty. Choose a .csv export with rows.'
  );
  assert.equal(
    csvFileError({ name: 'empty.csv', type: 'text/csv', size: 0 }, 'goodreads'),
    '"empty.csv" is empty. Choose a Goodreads .csv export with rows.'
  );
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

test('ISBN import requires exactly one source', () => {
  assert.match(isbnSourceError('  ', false), /Paste/);
  assert.match(isbnSourceError('978123', true), /not both/);
  assert.equal(isbnSourceError('978123', false), '');
  assert.equal(isbnSourceError('', true), '');
});

test('ISBN import sends unmodified text and selected format', () => {
  assert.deepEqual(isbnImportRequest('isbn\n978123', 'hardcover'), {
    path: '/api/v1/import/isbns?format=hardcover',
    init: { method: 'POST', headers: { 'Content-Type': 'text/plain' }, body: 'isbn\n978123' }
  });
  assert.equal(isbnImportRequest('123', 'paperback').path, '/api/v1/import/isbns?format=paperback');
});
