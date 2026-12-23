import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const read = (p) => readFileSync(fileURLToPath(new URL(`../${p}`, import.meta.url)), 'utf8');

test('App renders the catalog switcher outside Author Detail and focuses #catalog-search', () => {
  const app = read('App.svelte');
  assert.match(app, /<CatalogModeSwitcher/);
  assert.match(app, /isCatalogView\(route\.view\) && !\(route\.view === 'authors' && route\.author\)/);
  assert.match(app, /getElementById\('catalog-search'\)/);
  assert.match(app, /catalogModeRoute\(route, view\)/);
});

test('nav uses navItemIdForView and mobile grid follows PRIMARY_NAV_ITEMS.length', () => {
  assert.match(read('components/NavRail.svelte'), /navItemIdForView\(activeView\)/);
  const tabs = read('components/MobileTabBar.svelte');
  assert.match(tabs, /navItemIdForView\(activeView\)/);
  assert.match(tabs, /repeat\(\{PRIMARY_NAV_ITEMS\.length\}/);
  assert.doesNotMatch(tabs, /grid-cols-5/);
});

test('Series and Authors use the shared search field driven by route q', () => {
  for (const f of ['SeriesView', 'AuthorsView']) {
    const src = read(`components/${f}.svelte`);
    assert.match(src, /<CatalogSearchField/);
    assert.match(src, /onQueryChange/);
    assert.doesNotMatch(src, /series-search|authors-filter/);
  }
});

test('TBR variant reuses ShelfView, scoped facets, and omits post-read controls', () => {
  const app = read('App.svelte');
  assert.match(app, /route\.view === 'shelf' \|\| route\.view === 'tbr'/);
  assert.match(app, /variant=\{route\.view === 'tbr' \? 'tbr' : 'shelf'\}/);
  assert.doesNotMatch(app, /import TbrView|TbrView/);

  const shelf = read('components/ShelfView.svelte');
  assert.match(shelf, /Search your TBR…/);
  assert.match(shelf, /buildFacetUrl\('genres', facetScope\(\)\)/);
  assert.match(shelf, /buildFacetUrl\('tags', facetScope\(\)\)/);
  assert.match(shelf, /reading_state: 'tbr', ownership/);
  assert.match(shelf, /label: 'Wishlist'/);
  assert.match(shelf, /TBR_SORT_OPTIONS/);
  assert.match(shelf, /\{#if !isTbr\}\s*<!-- 1\. Reading state/);
  assert.match(shelf, /\{#if !isTbr\}\s*<!-- Structured filters/);
  const tbrSort = shelf.slice(shelf.indexOf('{#if isTbr}\n            <div>\n              <label for="shelf-sort"'));
  assert.doesNotMatch(tbrSort.slice(0, tbrSort.indexOf('{:else if readingState')), /Highest rated|Recently finished/);
});

test('TBR works query applies effectiveTbrSort so browsing requests sort=added', () => {
  const shelf = read('components/ShelfView.svelte');
  assert.match(shelf, /sort: isTbr \? effectiveTbrSort\(sort, q\) : sort/);
});
