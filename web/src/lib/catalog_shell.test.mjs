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
