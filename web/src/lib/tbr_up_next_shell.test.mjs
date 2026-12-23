import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const read = (p) => readFileSync(fileURLToPath(new URL(`../${p}`, import.meta.url)), 'utf8');

test('ShelfView renders UpNextToggle on TBR tiles outside the cover button and drops duplicate badge', () => {
  const shelf = read('components/ShelfView.svelte');
  assert.match(shelf, /import UpNextToggle from '\.\/UpNextToggle\.svelte';/);

  const articleStart = shelf.indexOf('<article class="group relative flex flex-col">');
  assert.ok(articleStart !== -1, 'cover-wall article must exist');
  const articleEnd = shelf.indexOf('</article>', articleStart);
  assert.ok(articleEnd !== -1, 'cover-wall article closing tag must exist');
  const article = shelf.slice(articleStart, articleEnd);

  const buttonStart = article.indexOf('<button');
  const buttonEnd = article.indexOf('</button>', buttonStart);
  assert.ok(buttonStart !== -1 && buttonEnd !== -1, 'tile detail button must exist');
  const button = article.slice(buttonStart, buttonEnd);
  const afterButton = article.slice(buttonEnd + '</button>'.length);

  assert.match(button, /onclick=\{\(\) => onSelectWork\(work\.id\)\}/);
  assert.doesNotMatch(button, /<UpNextToggle/);
  assert.match(button, /\{#if work\.up_next_position && !isTbr\}/);

  assert.match(afterButton, /\{#if isTbr\}[\s\S]*?<UpNextToggle[\s\S]*?workId=\{work\.id\}[\s\S]*?title=\{work\.title\}[\s\S]*?position=\{work\.up_next_position\}[\s\S]*?onChange=\{handleUpNextChange\}[\s\S]*?\/\>[\s\S]*?\{\/if\}/);
});

test('ShelfView updates Up Next positions in place with pure helpers without refetching', () => {
  const shelf = read('components/ShelfView.svelte');
  assert.match(shelf, /import \{[^}]*\bapplyQueuePositions\b[^}]*\bcompactAfterRemoval\b[^}]*\} from '\.\.\/lib\/upNext\.mjs';/);

  const fnStart = shelf.indexOf('function handleUpNextChange(');
  assert.ok(fnStart !== -1, 'handleUpNextChange must exist');
  const fnEnd = shelf.indexOf('\n  }', fnStart);
  const fn = shelf.slice(fnStart, fnEnd + 4);

  assert.match(fn, /applyQueuePositions\(works,\s*change\.queue\)/);
  assert.match(fn, /compactAfterRemoval\(works,\s*change\.workId,\s*change\.position\)/);
  assert.doesNotMatch(fn, /loadWorks/);
});

test('ShelfView empty Up Next queue copy points at the TBR + Up Next toggle', () => {
  const shelf = read('components/ShelfView.svelte');
  const start = shelf.indexOf('Your Up Next queue is empty');
  assert.ok(start !== -1, 'empty Up Next heading must exist');
  const section = shelf.slice(start, shelf.indexOf('</div>', shelf.indexOf('Browse all books', start)));
  assert.match(section, /TBR/);
  assert.match(section, /\+ Up Next/);
  assert.doesNotMatch(section, /add a title to Up Next from its details/i);
});
