import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const libDir = dirname(fileURLToPath(import.meta.url));
const srcDir = dirname(libDir);
const readSrc = (rel) => readFileSync(join(srcDir, rel), 'utf8');

function stripComments(css) {
  return css.replace(/\/\*[\s\S]*?\*\//g, '');
}

// Parse balanced top-level blocks from a CSS string (comment-stripped).
function parseBlocks(css) {
  const blocks = [];
  let i = 0;
  while (i < css.length) {
    while (i < css.length && /\s/.test(css[i])) i++;
    if (i >= css.length) break;
    if (css[i] === '@') {
      const semi = css.indexOf(';', i);
      const brace = css.indexOf('{', i);
      if (semi !== -1 && (brace === -1 || semi < brace)) {
        blocks.push({ prelude: css.slice(i, semi).trim(), body: null });
        i = semi + 1;
        continue;
      }
    }
    const brace = css.indexOf('{', i);
    if (brace === -1) break;
    const prelude = css.slice(i, brace).trim();
    let depth = 1;
    let j = brace + 1;
    while (j < css.length && depth > 0) {
      if (css[j] === '{') depth++;
      else if (css[j] === '}') depth--;
      j++;
    }
    blocks.push({ prelude, body: css.slice(brace + 1, j - 1) });
    i = j;
  }
  return blocks;
}

function collectDecls(blocks, preludeMatch) {
  const block = blocks.find((b) => b.prelude === preludeMatch && b.body !== null);
  assert.ok(block, `missing block ${preludeMatch}`);
  return new Map(
    [...block.body.matchAll(/(--[a-z0-9-]+)\s*:\s*([^;]+);/g)].map((m) => [m[1], m[2].trim()])
  );
}

function findRuleBody(blocks, selectorPattern) {
  const matching = blocks.filter((b) => b.body !== null && selectorPattern.test(b.prelude));
  assert.ok(matching.length > 0, `missing rule matching ${selectorPattern}`);
  return matching.map((b) => b.body).join('\n');
}

function findNestedRuleIndex(blocks, mediaPrelude, exactPrelude) {
  const matches = blocks.filter((b) => b.prelude === mediaPrelude && b.body !== null);
  assert.ok(matches.length > 0, `missing media block ${mediaPrelude}`);
  for (const media of matches) {
    const inner = parseBlocks(media.body);
    const idx = inner.findIndex((b) => b.body !== null && b.prelude === exactPrelude);
    if (idx !== -1) return idx;
  }
  assert.fail(`missing rule ${exactPrelude} inside ${mediaPrelude}`);
}

function findRuleIndex(blocks, exactPrelude) {
  const idx = blocks.findIndex((b) => b.body !== null && b.prelude === exactPrelude);
  assert.notEqual(idx, -1, `missing rule ${exactPrelude}`);
  return idx;
}

function hasPositivePadding(body) {
  const match = body.match(/padding\s*:\s*([^;]+);/);
  if (!match) return false;
  const nums = [...match[1].matchAll(/(-?\d*\.?\d+)(?:rem|px|em)/g)].map((m) => Number(m[1]));
  return nums.length > 0 && nums.every((n) => n > 0);
}

const rawCss = readSrc('app.css');
const css = stripComments(rawCss);
const topBlocks = parseBlocks(css);
const componentsBlock = topBlocks.find((b) => b.prelude === '@layer components' && b.body !== null);
assert.ok(componentsBlock, 'app.css must declare @layer components');
const componentBlocks = parseBlocks(componentsBlock.body);

test('app.css keeps all non-token rules inside Tailwind layers (#164 cascade guard)', () => {
  const allowedTopPreludes = new Set([':root', ':root[data-theme="dark"]', '@layer base', '@layer components']);
  for (const block of topBlocks) {
    if (block.body === null) {
      assert.match(block.prelude, /^@import\b/, `unexpected top-level statement: ${block.prelude}`);
      continue;
    }
    assert.ok(
      allowedTopPreludes.has(block.prelude),
      `unlayered top-level rule could override Tailwind v4 utilities: ${block.prelude}`
    );
  }
  assert.doesNotMatch(css, /button,\s*input,\s*select,\s*textarea\s*\{/, 'must not reintroduce form font reset');
});

test('app.css shared controls use semantic theme tokens present in both themes', () => {
  assert.doesNotMatch(componentsBlock.body, /#[0-9a-fA-F]{3,8}\b/, 'no hardcoded hex colors in @layer components');

  const lightTokens = collectDecls(topBlocks, ':root');
  const darkTokens = collectDecls(topBlocks, ':root[data-theme="dark"]');
  const sharedOnlyInRoot = new Set(['--font-sans', '--font-serif', '--font-mono']);

  const referenced = new Set([...componentsBlock.body.matchAll(/var\((--[a-z0-9-]+)/g)].map((m) => m[1]));
  for (const token of referenced) {
    assert.ok(lightTokens.has(token), `token ${token} missing from :root`);
    if (!sharedOnlyInRoot.has(token)) {
      assert.ok(darkTokens.has(token), `token ${token} missing from :root[data-theme="dark"]`);
    }
  }
});

test('shared buttons, fields, segments, and alerts meet phone-first sizing, border, and state contract', () => {
  const sharedBtnBody = findRuleBody(componentBlocks, /^\.btn-primary,[\s\S]*\.btn-destructive$/);
  assert.ok(hasPositivePadding(sharedBtnBody), 'shared buttons must have nonzero padding');
  assert.match(sharedBtnBody, /min-height\s*:\s*2\.75rem/);

  const sharedBtnDisabled = findRuleBody(componentBlocks, /^\.btn-primary:disabled,[\s\S]*\.btn-destructive:disabled$/);
  assert.match(sharedBtnDisabled, /cursor\s*:\s*not-allowed/);
  assert.match(sharedBtnDisabled, /opacity\s*:/);

  for (const variant of ['.btn-primary', '.btn-secondary', '.btn-quiet', '.btn-destructive']) {
    findRuleIndex(componentBlocks, variant);
    findNestedRuleIndex(componentBlocks, '@media (hover: hover)', `${variant}:hover:not(:disabled)`);
  }

  // Calm resting borders (#164 guard): never use --border-strong on resting inputs/secondary/segmented/alerts.
  for (const sel of ['.btn-secondary', '.input-field', '.segmented', '.alert']) {
    const body = componentBlocks[findRuleIndex(componentBlocks, sel)].body;
    assert.match(body, /border(?:-color)?\s*:[^;]*var\(--border\)/, `${sel} must use --border hairline`);
    assert.doesNotMatch(body, /--border-strong/, `${sel} must not regress to --border-strong`);
  }

  const inputBody = componentBlocks[findRuleIndex(componentBlocks, '.input-field')].body;
  assert.ok(hasPositivePadding(inputBody), '.input-field must have nonzero padding');
  assert.match(inputBody, /min-height\s*:\s*2\.75rem/);
  assert.match(inputBody, /font-size\s*:\s*1rem/, '.input-field must be 16px base to prevent iOS Safari auto-zoom');
  assert.match(componentBlocks[findRuleIndex(componentBlocks, '.input-field:focus')].body, /border-color\s*:\s*var\(--pine\)/);
  findNestedRuleIndex(componentBlocks, '@media (hover: hover)', '.input-field:hover:not(:disabled)');
  assert.match(componentBlocks[findRuleIndex(componentBlocks, '.input-field:disabled')].body, /cursor\s*:\s*not-allowed/);
  assert.match(componentBlocks[findRuleIndex(componentBlocks, 'select.input-field')].body, /padding-right\s*:\s*2rem/);
  assert.match(componentBlocks[findRuleIndex(componentBlocks, 'textarea.input-field')].body, /min-height\s*:\s*5\.5rem/);
  findRuleIndex(componentBlocks, '.field-label');

  // Desktop fine-pointer tightening steps down phone-first defaults cleanly.
  const desktopTight = componentBlocks.find((b) => b.prelude === '@media (min-width: 768px) and (pointer: fine)' && b.body !== null);
  assert.ok(desktopTight, 'missing desktop fine-pointer tightening media query');
  assert.match(desktopTight.body, /min-height\s*:\s*2\.25rem/);
  assert.match(desktopTight.body, /font-size\s*:\s*0\.875rem/);

  // Editorial headers: serif page/section headings, sans subsection micro-heading.
  for (const sel of ['.page-header', '.page-title', '.page-subtitle', '.section-heading', '.section-subtitle', '.subsection-heading']) {
    findRuleIndex(componentBlocks, sel);
  }
  assert.match(componentBlocks[findRuleIndex(componentBlocks, '.page-title')].body, /font-family\s*:\s*var\(--font-serif\)/);
  assert.match(componentBlocks[findRuleIndex(componentBlocks, '.section-heading')].body, /font-family\s*:\s*var\(--font-serif\)/);
  assert.doesNotMatch(componentBlocks[findRuleIndex(componentBlocks, '.subsection-heading')].body, /--font-serif/);

  // Segmented control: recessed track with selected surface state.
  assert.match(componentBlocks[findRuleIndex(componentBlocks, '.segmented')].body, /background-color\s*:\s*var\(--panel\)/);
  const segBtnBody = componentBlocks[findRuleIndex(componentBlocks, '.segment-btn')].body;
  assert.ok(hasPositivePadding(segBtnBody), '.segment-btn must have nonzero desktop padding');
  const segSelected = componentBlocks.find((b) => b.body !== null && b.prelude.includes('.segment-btn[aria-pressed="true"]'));
  assert.ok(segSelected, 'missing selected state for .segment-btn');
  for (const attr of ['aria-pressed="true"', 'aria-selected="true"', 'data-selected="true"']) {
    assert.ok(segSelected.prelude.includes(attr), `selected rule must handle [${attr}]`);
  }
  assert.match(segSelected.body, /background-color\s*:\s*var\(--surface\)/);
  assert.match(segSelected.body, /color\s*:\s*var\(--ink\)/);
  assert.match(componentBlocks[findRuleIndex(componentBlocks, '.segment-btn:disabled')].body, /cursor\s*:\s*not-allowed/);

  // Inline alert variants.
  for (const sel of ['.alert-error', '.alert-info', '.alert-success', '.alert-warning']) {
    findRuleIndex(componentBlocks, sel);
  }
  assert.match(componentBlocks[findRuleIndex(componentBlocks, '.alert-error')].body, /var\(--danger-soft\)/);
  assert.match(componentBlocks[findRuleIndex(componentBlocks, '.alert-error')].body, /var\(--danger\)/);
});

test('role typography helpers follow shared controls so font composition wins', () => {
  const lastControlIdx = Math.max(
    findRuleIndex(componentBlocks, '.btn-destructive'),
    findRuleIndex(componentBlocks, '.input-field'),
    findRuleIndex(componentBlocks, '.segment-btn'),
    findRuleIndex(componentBlocks, '.alert')
  );
  for (const helper of ['.font-serif-editorial', '.font-mono-meta', '.tabular-nums']) {
    assert.ok(
      findRuleIndex(componentBlocks, helper) > lastControlIdx,
      `${helper} must appear after shared controls in @layer components`
    );
  }
});

test('focus-visible, coarse-pointer 44px targets, and reduced-motion rules are intact', () => {
  const focusBody = componentBlocks[findRuleIndex(componentBlocks, ':focus-visible')].body;
  assert.match(focusBody, /outline\s*:\s*2px solid var\(--pine\)/);
  assert.match(focusBody, /outline-offset\s*:\s*2px/);

  const coarseBlock = componentBlocks.find((b) => b.prelude === '@media (pointer: coarse)' && b.body !== null);
  assert.ok(coarseBlock, 'missing @media (pointer: coarse)');
  for (const sel of ['.touch-target', '.btn-primary', '.btn-secondary', '.btn-quiet', '.btn-destructive', '.segment-btn', '.shelf-wishlist-btn', '.filter-pill', '.filter-chip', '.input-field']) {
    assert.ok(coarseBlock.body.includes(sel), `coarse-pointer block must include ${sel}`);
  }
  assert.match(coarseBlock.body, /min-height\s*:\s*2\.75rem/);

  const reducedBlock = componentBlocks.find((b) => b.prelude === '@media (prefers-reduced-motion: reduce)' && b.body !== null);
  assert.ok(reducedBlock, 'missing @media (prefers-reduced-motion: reduce)');
  assert.match(reducedBlock.body, /transition\s*:\s*none\s*!important/);
  assert.match(reducedBlock.body, /animation\s*:\s*none\s*!important/);
});

function findOpenTags(source, tagName) {
  const tags = [];
  const re = new RegExp(`<${tagName}(?=[\\s>])`, 'g');
  let match;
  while ((match = re.exec(source)) !== null) {
    let i = match.index + match[0].length;
    let braceDepth = 0;
    let quote = null;
    while (i < source.length) {
      const ch = source[i];
      if (quote) {
        if (ch === '\\') i++;
        else if (ch === quote) quote = null;
      } else if (ch === '"' || ch === "'") {
        quote = ch;
      } else if (ch === '{') {
        braceDepth++;
      } else if (ch === '}') {
        if (braceDepth > 0) braceDepth--;
      } else if (ch === '>' && braceDepth === 0) {
        tags.push(source.slice(match.index, i + 1));
        break;
      }
      i++;
    }
  }
  return tags;
}

test('StatsView adopts the reference headers, segments, fields, and alerts', () => {
  const stats = readSrc('components/StatsView.svelte');
  assert.match(stats, /<header\s+class="page-header">/);
  assert.match(stats, /<h1\s+class="page-title\b[^"]*">/);
  assert.match(stats, /<p\s+class="page-subtitle\b[^"]*">/);
  assert.match(stats, /id="stats-year"[^>]*class="input-field font-mono-meta"/);
  assert.ok(stats.indexOf('id="library-snapshot-heading"') < stats.indexOf('id="stats-year"'), 'year picker belongs below present-day snapshot');
  assert.match(stats, /role="alert"\s+class="alert alert-error"/);
  assert.match(stats, /class="btn-secondary">Retry<\/button>/);

  const h2s = [...stats.matchAll(/<h2\b([^>]*)>([\s\S]*?)<\/h2>/g)];
  assert.ok(h2s.length >= 10, `expected >= 10 section headings, got ${h2s.length}`);
  for (const [, attrs, text] of h2s) {
    assert.match(attrs, /\bclass="[^"]*\bsection-heading\b/, `Stats h2 "${text.trim()}" must use .section-heading`);
  }
  assert.match(stats, /id="book-lengths-heading"\s+class="section-heading">Book lengths<\/h2>/);

  const h3s = [...stats.matchAll(/<h3\b([^>]*)>/g)];
  assert.ok(h3s.length >= 2);
  for (const [, attrs] of h3s) {
    assert.match(attrs, /\bclass="[^"]*\bsubsection-heading\b/, 'Stats h3 must use .subsection-heading');
  }

  const groups = findOpenTags(stats, 'div').filter((t) => /\brole="group"/.test(t));
  assert.equal(groups.length, 4, 'StatsView must have 4 metric/time-range segmented groups');
  for (const tag of groups) {
    assert.match(tag, /\bclass="segmented"/, `segmented group missing shared class: ${tag}`);
  }
  const segBtns = findOpenTags(stats, 'button').filter((t) => /\baria-pressed=/.test(t));
  assert.equal(segBtns.length, 4, 'expected 4 templated segmented toggle buttons');
  for (const tag of segBtns) {
    assert.match(tag, /\bclass="segment-btn"/, `segment button missing shared class: ${tag}`);
  }
  assert.doesNotMatch(stats, /background-color:\s*var\(--surface\)/, 'selected segment state must come from .segment-btn CSS, not inline style');

  // Snapshot links replace the obsolete unread backlog disclaimer and duplicated KPIs.
  assert.match(stats, /id="library-snapshot-heading"[^>]*>Library right now<\/h2>/);
  assert.doesNotMatch(stats, /Unread backlog|Unowned TBR|Wanted, not owned|no household copy|backlogComparison|unownedTbrShelfHref/i);
  assert.match(stats, /href=\{item\.href\}/);
  assert.match(stats, /onOpenShelf\(targetRoute\)/);
  assert.doesNotMatch(stats, /Owned works/);
  assert.equal((stats.match(/Read in \$\{stats\.year\}/g) ?? []).length, 1);
});

test('GoalsPanel adopts shared headings, field labels, inputs, alerts, and action buttons', () => {
  const goals = readSrc('components/GoalsPanel.svelte');
  const h2s = [...goals.matchAll(/<h2\b([^>]*)>/g)];
  assert.equal(h2s.length, 2);
  for (const [, attrs] of h2s) {
    assert.match(attrs, /\bclass="[^"]*\bsection-heading\b/);
  }
  const labels = [...goals.matchAll(/<label\b([^>]*)>/g)];
  assert.equal(labels.length, 3);
  for (const [, attrs] of labels) {
    assert.match(attrs, /\bclass="field-label"/);
  }
  const inputs = [...goals.matchAll(/<input\b([^>]*)>/g)];
  assert.equal(inputs.length, 3);
  for (const [, attrs] of inputs) {
    assert.match(attrs, /\bclass="[^"]*\binput-field\b/);
  }
  assert.match(goals, /role="alert"\s+class="alert alert-error\b/);
  assert.match(goals, /class="btn-primary">Save<\/button>/);
  assert.match(goals, /class="btn-secondary">Clear goal<\/button>/);
  assert.match(goals, /class="btn-quiet">Cancel<\/button>/);
  assert.match(goals, /class="btn-quiet\b[^"]*">Edit<\/button>/);
  assert.match(goals, /class="btn-quiet\b[^"]*">Set a reading goal<\/button>/);
});

test('Shelf toolbar CSS uses single-row sticky bar, horizontal applied-filter chip strip, and semantic tokens', () => {
  const toolbarBody = componentBlocks[findRuleIndex(componentBlocks, '.shelf-toolbar')].body;
  assert.match(toolbarBody, /top\s*:\s*0/);
  assert.match(toolbarBody, /env\(safe-area-inset-top/);
  assert.equal(componentBlocks.some((b) => b.prelude === '.shelf-status-strip'), false, 'horizontal reading-state strip must stay removed');
  assert.equal(componentBlocks.some((b) => b.prelude === '.mobile-top-bar'), false, 'sticky mobile top bar must stay removed');

  const chipStripBody = componentBlocks[findRuleIndex(componentBlocks, '.filter-chip-strip')].body;
  assert.match(chipStripBody, /flex-wrap\s*:\s*nowrap/);
  assert.match(chipStripBody, /overflow-x\s*:\s*auto/);

  const pillBody = componentBlocks[findRuleIndex(componentBlocks, '.filter-pill')].body;
  assert.match(pillBody, /border\s*:\s*1px solid var\(--border\)/);
  assert.match(pillBody, /min-height\s*:\s*2\.75rem/);
  const pillActive = componentBlocks[findRuleIndex(componentBlocks, '.filter-pill[aria-pressed="true"]')].body;
  assert.match(pillActive, /var\(--pine-soft\)/);
  assert.match(pillActive, /var\(--pine-ink\)/);

  const chipBody = componentBlocks[findRuleIndex(componentBlocks, '.filter-chip')].body;
  assert.match(chipBody, /border\s*:\s*1px solid var\(--border\)/);
  assert.match(chipBody, /flex-shrink\s*:\s*0/);
  assert.doesNotMatch(chipBody, /--border-strong/);
  assert.match(chipBody, /background-color\s*:\s*var\(--panel\)/);

  const wishlistBody = componentBlocks[findRuleIndex(componentBlocks, '.shelf-wishlist-btn')].body;
  assert.match(wishlistBody, /border\s*:\s*1px solid var\(--border\)/);
  assert.match(wishlistBody, /min-height\s*:\s*2\.75rem/);
  const wishlistActive = componentBlocks[findRuleIndex(componentBlocks, '.shelf-wishlist-btn[aria-pressed="true"]')].body;
  assert.match(wishlistActive, /var\(--brass-soft\)/);
  assert.match(wishlistActive, /var\(--brass-ink\)/);
});

test('mobile PWA viewport, toast clearance, and BookDetailDrawer sticky sheet invariants', () => {
  const indexHtml = readFileSync(join(dirname(srcDir), 'index.html'), 'utf8');
  assert.match(indexHtml, /viewport-fit=cover/);

  const toast = readSrc('components/ToastHost.svelte');
  assert.match(toast, /env\(safe-area-inset-bottom/);

  const app = readSrc('App.svelte');
  const mainMatch = app.match(/<main\s+[^>]*class="([^"]+)"[^>]*data-focus-fallback/);
  assert.ok(mainMatch, 'App.svelte must render authenticated <main data-focus-fallback>');
  assert.match(mainMatch[1], /pb-\[calc\(5\.25rem\+env\(safe-area-inset-bottom,0px\)\)\]/);
  assert.match(mainMatch[1], /\bmd:pb-8\b/);
  assert.doesNotMatch(mainMatch[1], /\bp-5\b/, 'shorthand p-5 must not override mobile bottom clearance');
  assert.doesNotMatch(app, /mobile-top-bar/, 'sticky mobile top bar must stay removed');
  assert.match(app, /<div class="page-title truncate" aria-hidden="true">/, 'mobile root header must not render a duplicate h1');

  const drawer = readSrc('components/BookDetailDrawer.svelte');
  assert.match(drawer, /h-\[100dvh\]/);
  assert.match(drawer, /shrink-0[\s\S]*?aria-label="Close"/);
  const readingStateIdx = drawer.indexOf('id="reading-state-label"');
  const synopsisIdx = drawer.indexOf('<h3 class="subsection-heading mb-2.5">Synopsis</h3>');
  const genresIdx = drawer.indexOf('<h3 class="subsection-heading">Genres &amp; tags</h3>');
  assert.ok(readingStateIdx !== -1 && synopsisIdx !== -1 && readingStateIdx < synopsisIdx, 'Reading state must precede Synopsis');
  assert.ok(genresIdx !== -1 && readingStateIdx < genresIdx, 'Reading state must precede Genres');
});

test('Book Detail read history logs honestly: + Log a read, Today helpers, no Pages read, Undated cue', () => {
  const drawer = readSrc('components/BookDetailDrawer.svelte');
  assert.match(drawer, /'\+ Log a read'/);
  assert.match(drawer, /'\+ Log another read'/);
  assert.match(drawer, /aria-label="Set Started to today"[^>]*min-h-11 min-w-11|min-h-11 min-w-11[^>]*aria-label="Set Started to today"/);
  assert.match(drawer, /aria-label="Set Finished to today"[^>]*min-h-11 min-w-11|min-h-11 min-w-11[^>]*aria-label="Set Finished to today"/);
  assert.match(drawer, /onclick=\{\(\) => \(runStart = localDateString\(\)\)\}/);
  assert.match(drawer, /onclick=\{\(\) => \(runFinish = localDateString\(\)\)\}/);
  assert.doesNotMatch(drawer, /Pages read|run-pages|runPages|run\.pages_read/, 'per-run page field and readout must be gone');
  assert.match(drawer, /\{#if !run\.started_at && !run\.finished_at\}[\s\S]*?· Undated/, 'undated runs show an Undated cue');
});

test('ShelfView uses unified sticky Search+Filters bar, applied-filter chip strip, and unified Filters & sort sheet', () => {
  const shelf = readSrc('components/ShelfView.svelte');

  // Desktop header shows only title and count (no stray buttons).
  const headerMatch = shelf.match(/<header\s+class="page-header[^"]*">([\s\S]*?)<\/header>/);
  assert.ok(headerMatch, 'ShelfView must render .page-header');
  assert.doesNotMatch(headerMatch[1], /<button\b/);

  // Search uses the shared CatalogSearchField (labelled #catalog-search) and cross-entity CatalogMatches.
  assert.match(shelf, /<CatalogSearchField\b/);
  assert.match(shelf, /<CatalogMatches\b/);
  const field = readSrc('components/CatalogSearchField.svelte');
  assert.match(field, /<label\s+for="catalog-search"\s+class="field-label\b[^"]*">[\s\S]*?Search[\s\S]*?<\/label>/);
  assert.match(field, /id="catalog-search"/);
  assert.match(shelf, /placeholder=\{isTbr \? 'Search your TBR…' : 'Search books…'\}/);

  // Obsolete horizontal reading-state tab strip is gone.
  assert.doesNotMatch(shelf, /shelf-status-strip|shelf-status-tab/);
  assert.doesNotMatch(shelf, /Unowned TBR|unowned_tbr|owned_unread/i);

  // Filters disclosure button and overlay panel exist outside .shelf-toolbar at z-50.
  assert.match(shelf, /aria-expanded=\{filtersOpen\}/);
  assert.match(shelf, /aria-controls="shelf-filters-panel"/);
  assert.match(shelf, /aria-haspopup="dialog"/);
  assert.match(shelf, /fixed inset-0 z-50[\s\S]*?id="shelf-filters-panel"[\s\S]*?role="dialog"/);

  // Escape handler restores focus to trigger while respecting confirmer.
  assert.match(shelf, /e\.key === 'Escape' && filtersOpen && !e\.defaultPrevented && !confirmer\.current\(\)/);
  assert.match(shelf, /closeFilters\(true\)/);
  assert.match(shelf, /filtersTriggerEl\?\.focus\(\{ preventScroll: true \}\)/);

  // Reading state, Ownership, Wishlist, Format (scoped to Owned), Genre, Tag (no-store), Sort, and Impressions ALL live inside the sheet.
  const panelStart = shelf.indexOf('id="shelf-filters-panel"');
  const queueHintStart = shelf.indexOf('{#if queueFiltered}');
  assert.ok(panelStart !== -1 && queueHintStart !== -1 && panelStart < queueHintStart);
  const panelSrc = shelf.slice(panelStart, queueHintStart);
  for (const id of ['shelf-reading-label', 'shelf-ownership-label', 'shelf-format-label', 'shelf-provider-label', 'shelf-genre', 'shelf-tag', 'shelf-sort']) {
    assert.ok(panelSrc.includes(id), `expected ${id} inside Filters disclosure panel`);
  }
  assert.match(panelSrc, /aria-label="Reading state"/);
  assert.match(panelSrc, /class="filter-pill"/);
  assert.match(panelSrc, /class="shelf-wishlist-btn"/);
  assert.match(panelSrc, /aria-pressed=\{isWishlist\}/);
  assert.match(panelSrc, /Owned copies/);
  assert.match(panelSrc, /Impressions/);
  assert.match(panelSrc, /visibleImpressionSelectors/);
  assert.match(panelSrc, /Show \$\{total\}/);
  assert.match(shelf, /cache:\s*'no-store'/);

  // Queue restriction mentions ownership, structured filters, and impressions alongside other filters.
  assert.match(shelf, /Clear the search, ownership, format, provider, author, series, genre, tag, title, length, rating, or impression filter to reorder your full queue\./);

  // Scroll-triggered loading stays guarded against error loops and keeps fallback button.
  assert.match(shelf, /new IntersectionObserver\(/);
  assert.match(shelf, /canLoadMore && !loadingMore && !loadMoreError/);
  assert.match(shelf, /Load more \(\$\{remainingCount\} remaining\)/);

  // Applied Filters overview uses horizontal .filter-chip-strip from buildShelfFilterState.
  assert.match(shelf, /buildShelfFilterState\(/);
  assert.match(shelf, /class="filter-chip-strip/);
  assert.match(shelf, /class="filter-chip"/);
  assert.match(shelf, /const routeKey = JSON\.stringify\(\[q, ownership, readingState, format, provider, sort, genre, authorId, tag, seriesId, mood, pace, worked, dragged, dnfReason, keep, title, authorName, length, minPages, maxPages, minDurationMinutes, maxDurationMinutes, minRating, maxRating, rated\]\)/);
  assert.match(shelf, /filterState\.resetPatch/);
});

test('WrapUpSheet is the sole impression editor with moods, modal accessibility, and read-only Book Detail display', () => {
  const sheet = readSrc('components/WrapUpSheet.svelte');
  const drawer = readSrc('components/BookDetailDrawer.svelte');
  const display = readSrc('components/ImpressionDisplay.svelte');

  assert.equal(existsSync(join(srcDir, 'components/ImpressionEditor.svelte')), false, 'inline ImpressionEditor must be removed');
  assert.doesNotMatch(drawer, /ImpressionEditor|saveImpression|impression-summary|Add notes & details|personal-details-form/);
  assert.doesNotMatch(sheet, /impression-summary/);
  assert.doesNotMatch(display, /<button\b|<input\b|<textarea\b|<select\b/);

  // Book Detail renders one unified Impression header + trigger, read-only saved impression, and divide-y lists (no double borders).
  assert.match(drawer, /<h3 class="subsection-heading">Impression<\/h3>[\s\S]*?aria-haspopup="dialog"[\s\S]*?onclick=\{openImpressionSheet\}/);
  assert.match(drawer, /<ImpressionDisplay userBook=\{detail\.user_book\} \/>/);
  assert.doesNotMatch(display, /<section\b|<h4\b|border-t/);
  assert.match(drawer, /Re-extract impression/);
  assert.match(drawer, /Genres &amp; tags/);
  assert.match(drawer, /indexWorkTags/);
  assert.match(drawer, /id="add-index-tag"/);
  assert.match(drawer, /aria-label="Remove tag \{tag\}"/);
  assert.match(drawer, /id="meta-index-tags"/);
  assert.doesNotMatch(drawer, /#[0-9a-fA-F]{3,8}\b/, 'drawer must use semantic theme tokens');
  assert.equal((drawer.match(/<ul class="divide-y" style="border-color: var\(--border\);">/g) ?? []).length, 2, 'Your copies and Read history use divide-y without double borders');
  assert.doesNotMatch(drawer, /<li class="flex items-center justify-between gap-2 border-b/);
  const llm = readSrc('components/LlmSettings.svelte');
  const settings = readSrc('components/SettingsView.svelte');
  assert.match(llm, /LLM Provider/);
  assert.doesNotMatch(llm, /household llm/i);
  assert.match(settings, /Index book tags/);
  assert.doesNotMatch(settings, /household llm/i);
  assert.equal((drawer.match(/<WrapUpSheet\b/g) ?? []).length, 1);
  assert.match(drawer, /await chooseStatus\(session, st\)/);
  assert.match(drawer, /session\.saveWrapUp\(prompt, draft, openingImpression\)/);
  assert.match(drawer, /promptOpener = opener/);
  assert.match(drawer, /opener && opener\.isConnected\) opener\.focus\(\{ preventScroll: true \}\)/);
  assert.match(drawer, /!prompt && !e\.defaultPrevented/);
  assert.match(display, /hasSavedImpression\(userBook\)/);
  assert.match(display, /\{#if visible\}/);
  assert.match(display, /Imported values:/);

  // Unified sheet supports all statuses, visible canonical moods, DNF restrictions, and accessible modal invariants.
  assert.match(sheet, /fixed inset-0 z-50 flex items-end md:items-center md:justify-center/);
  assert.match(sheet, /role="dialog"/);
  assert.match(sheet, /aria-modal="true"/);
  assert.match(sheet, /trapTabKey\(e, dialogEl\)/);
  assert.match(sheet, /impressionSheetTitle\(status\)/);
  assert.match(sheet, /impressionSheetSubtitle\(status, mode\)/);
  assert.match(sheet, /\{#if isAuto\}[\s\S]*?<QuarterStarPicker /);
  assert.match(sheet, /\{#if isAuto && showRating\}[\s\S]*?<QuarterStarPicker /);
  assert.match(sheet, /keepOptionsForStatus\(status\)/);
  assert.match(sheet, /statusCleanedImpression\(impression, status\)/);
  assert.match(sheet, /\}, initial\);/);
  assert.match(sheet, /toggleImpression\(/);
  assert.match(sheet, /\{#each MOODS as mood\}/);
  assert.match(sheet, /\{#each DNF_REASONS as reason\}/);
  assert.match(sheet, /<QuarterStarPicker /);
  assert.match(sheet, /class="filter-pill/);
  assert.match(sheet, /class="segmented/);
  assert.match(sheet, /role="alert" class="alert alert-error"/);
  assert.match(sheet, /env\(safe-area-inset-bottom/);
  assert.match(sheet, /e\.stopPropagation\(\)/);
  assert.match(sheet, /\+ Anything drag\?/);
  assert.match(sheet, /\+ Add a note/);
  assert.doesNotMatch(sheet, /#[0-9a-fA-F]{3,8}\b/, 'sheet must use semantic theme tokens');
  assert.doesNotMatch(display, /#[0-9a-fA-F]{3,8}\b/, 'display must use semantic theme tokens');
});

test('SeriesStrip centralizes compact snap strips and is reused by SeriesView and AuthorDetailView', () => {
  const strip = readSrc('components/SeriesStrip.svelte');
  const series = readSrc('components/SeriesView.svelte');
  const authorDetail = readSrc('components/AuthorDetailView.svelte');
  assert.match(strip, /series-strip-scroll/);
  assert.match(strip, /scrollbar-width:\s*none/);
  assert.doesNotMatch(strip, /· OWN/);
  assert.match(series, /<SeriesStrip /);
  assert.match(series, /aria-pressed=\{missingOnly\}/);
  assert.match(series, /Gaps only/);
  assert.doesNotMatch(series, /decimal slots/i);
  assert.doesNotMatch(series, /series-strip-scroll/);
  assert.match(authorDetail, /<SeriesStrip /);
  assert.doesNotMatch(authorDetail, /series-strip-scroll/);
});

test('AuthorsView and AuthorDetailView render circular headshot previews and integrated detail', () => {
  const list = readSrc('components/AuthorsView.svelte');
  const detail = readSrc('components/AuthorDetailView.svelte');
  const avatar = readSrc('components/AuthorAvatar.svelte');
  assert.match(avatar, /rounded-full/);
  assert.match(avatar, /object-cover object-top/);
  assert.match(list, /<AuthorAvatar /);
  assert.match(list, /<AuthorDetailView/);
  assert.match(detail, /<AuthorAvatar /);
  assert.match(detail, /safeExternalUrl\(/);
  assert.match(detail, /Refresh bio/);
  assert.match(detail, /Filter on Shelf/);
});

test('Shelf scroll, pagination depth, and focus cursor preservation invariants hold', () => {
  const baseBlock = topBlocks.find((b) => b.prelude === '@layer base' && b.body !== null);
  assert.ok(baseBlock, 'app.css must declare @layer base');
  assert.match(baseBlock.body, /min-height\s*:\s*100%/, 'html, body must use min-height: 100% so scroll-lock cannot collapse scroll height');
  assert.doesNotMatch(baseBlock.body, /(^|[^\w-])height\s*:\s*100%/, 'html, body must not clamp height to 100%');

  const app = readSrc('App.svelte');
  assert.match(app, /window\.history\.scrollRestoration = 'manual'/);
  assert.match(app, /window\.history\.scrollRestoration = prevScrollRestoration/);

  const drawer = readSrc('components/BookDetailDrawer.svelte');
  const lockIdx = drawer.indexOf('lockBodyScroll()');
  const focusRestoreIdx = drawer.indexOf('restoreFocus(rawTrigger, undefined, neighbors)');
  assert.ok(lockIdx !== -1 && focusRestoreIdx !== -1 && lockIdx < focusRestoreIdx, 'scroll lock effect must precede focus restore effect');
  assert.match(drawer, /findWorkTrigger\(workId\) \?\? document\.activeElement/);
  assert.match(drawer, /captureFocusNeighbors\(trigger\)/);
  assert.match(drawer, /drawer\?\.focus\(\{ preventScroll: true \}\)/);
  assert.match(drawer, /deletedWorkId = id/);

  const shelf = readSrc('components/ShelfView.svelte');
  assert.match(shelf, /lockBodyScroll\(\)/);
  assert.match(shelf, /\[data-filters-first\]'\)\?\.focus\(\{ preventScroll: true \}\)/);
  assert.match(shelf, /fetchWorksUpTo\(/);
  assert.match(shelf, /shelfRefreshTarget\(works\.length\)/);
  assert.match(shelf, /canStartShelfAppend\(/);
  assert.match(shelf, /canLoadMore && !loadingMore && !loadMoreError && !refreshing/);
  assert.match(shelf, /disabled=\{loadingMore \|\| refreshing\}/);
  assert.match(shelf, /createPendingFocusRestore\(\)/);
  assert.match(shelf, /const preserveExisting = !queryChanged && tickChanged/);
  assert.match(shelf, /refreshError && works\.length > 0/);
  assert.match(shelf, /data-work-id=\{work\.id\}/);

  const upNext = readSrc('components/UpNextQueue.svelte');
  assert.match(upNext, /data-work-id=\{work\.id\}[\s\S]*?aria-label=\{`Open details for \$\{work\.title\}`\}/);

  const confirm = readSrc('components/ConfirmDialog.svelte');
  assert.match(confirm, /restoreDialogFallback\(trigger, dialog\)/);
});

test('per-reader ownership wording, Settings Data Bulk ISBN placement, and Scan family alert contract', () => {
  const scanSheet = readSrc('components/ScanResultSheet.svelte');
  assert.match(scanSheet, /\{#if familyOwners\.length > 0\}/);
  assert.doesNotMatch(scanSheet, /result\.work\?\.owned && result\.household_activity/);
  assert.match(scanSheet, /Your copies/);
  assert.doesNotMatch(scanSheet, /Household copies/);
  assert.match(scanSheet, /\{#if canOpenRecord\}/);

  const offlineVerdict = readSrc('components/OfflineVerdict.svelte');
  assert.doesNotMatch(offlineVerdict, /household_activity|familyOwners|Owned in your family/i);

  const drawer = readSrc('components/BookDetailDrawer.svelte');
  assert.match(drawer, /Your copies/);
  assert.doesNotMatch(drawer, /household library|Household copies/i);
  assert.match(drawer, /Other users’ copies and personal data are kept\./);
  assert.match(drawer, /Managed by Audiobookshelf/);

  const authors = readSrc('components/AuthorsView.svelte');
  assert.doesNotMatch(authors, /household copies/i);
  assert.match(authors, /Owned counts your copies; Read counts your reads\./);

  const bulk = readSrc('components/BulkIsbnImport.svelte');
  assert.doesNotMatch(bulk, /household shelf/i);
  assert.match(bulk, /your shelf/);

  const settings = readSrc('components/SettingsView.svelte');
  const dataStart = settings.indexOf("{#if section === 'data'}");
  const householdStart = settings.indexOf("{:else if section === 'household'");
  assert.ok(dataStart !== -1 && householdStart !== -1 && dataStart < householdStart);
  const dataSection = settings.slice(dataStart, householdStart);
  const householdSection = settings.slice(householdStart);
  assert.match(dataSection, /<BulkIsbnImport \/>/);
  assert.doesNotMatch(householdSection, /<BulkIsbnImport \/>/);
  assert.doesNotMatch(settings, /household shelf|Household audiobook copies/i);
});

test('four-state reading UI omits Unlisted, blank status summaries, and wires confirmed leave-TBR', () => {
  const checkedFiles = [
    'components/BookDetailDrawer.svelte',
    'components/AddBookModal.svelte',
    'components/SeriesStrip.svelte',
    'components/AuthorDetailView.svelte',
    'components/OfflineVerdict.svelte',
    'lib/format.mjs',
    'lib/book_detail.mjs',
    'lib/book_workflows.mjs',
    'lib/scan.mjs'
  ];
  for (const rel of checkedFiles) {
    assert.doesNotMatch(readSrc(rel), /Unlisted/i, `${rel} must not contain Unlisted`);
  }

  const drawer = readSrc('components/BookDetailDrawer.svelte');
  assert.match(drawer, /\['tbr', 'reading', 'read', 'dnf'\] as const/);
  assert.match(drawer, /st === 'tbr' && s\.status === 'tbr'/);
  assert.match(drawer, /buildLeaveTBRConfirm\(current\)/);
  assert.match(drawer, /session\.leaveTBR\(confirmSpec\.copies, \{ workId: id \}\)/);
  assert.match(drawer, /onDisappeared:/);
  assert.match(drawer, /!prompt && !e\.defaultPrevented && !confirmer\.current\(\)/);

  const addModal = readSrc('components/AddBookModal.svelte');
  assert.doesNotMatch(addModal, /<option value="none">/);
  assert.match(addModal, /<option value="tbr">TBR<\/option>/);
  assert.match(addModal, /<option value="reading">Reading<\/option>/);
  assert.match(addModal, /<option value="read">Read<\/option>/);
  assert.match(addModal, /<option value="dnf">DNF<\/option>/);

  const strip = readSrc('components/SeriesStrip.svelte');
  assert.match(strip, /\{#if meta\}/);

  const authorDetail = readSrc('components/AuthorDetailView.svelte');
  assert.match(authorDetail, /\{#if meta\}/);

  const offline = readSrc('components/OfflineVerdict.svelte');
  assert.match(offline, /\{#if singleStatus\}/);
  assert.match(offline, /\.filter\(Boolean\)\.join\(' · '\)/);
});

test('OpenWarnings overlay, override/dismiss/restore UX, and Absence != Safe rendering hold across views', () => {
  const cw = readSrc('components/ContentWarnings.svelte');
  const detail = readSrc('components/ContentWarningDetail.svelte');
  const drawer = readSrc('components/BookDetailDrawer.svelte');
  const scanSheet = readSrc('components/ScanResultSheet.svelte');
  const offline = readSrc('components/OfflineVerdict.svelte');

  // Semantic tokens only, no hex literals in extracted overlay or ContentWarnings.
  assert.doesNotMatch(cw, /#[0-9a-fA-F]{3,8}\b/);
  assert.doesNotMatch(detail, /#[0-9a-fA-F]{3,8}\b/);

  // Detail overlay extracted with Tier 2 popover/bottom-sheet, Escape focus restore, and safe links.
  assert.match(cw, /<ContentWarningDetail\b/);
  assert.match(detail, /role="dialog"/);
  assert.match(detail, /aria-modal="true"/);
  assert.match(detail, /env\(safe-area-inset-bottom/);
  assert.match(detail, /e\.key === 'Escape'/);
  assert.match(detail, /onClose\(true\)/);
  assert.match(detail, /safeExternalUrl\(/);
  assert.match(detail, /rel="noopener noreferrer"/);
  assert.match(detail, /isOpenWarnings \? 'Dismiss' : 'Remove'/);

  // Override, confirm-then-dismiss, and quiet restore disclosure wiring.
  assert.match(cw, /openwarnings_id:/);
  assert.match(cw, /content-warnings\/dismissals/);
  assert.match(cw, /confirmer\.ask\(/);
  assert.match(cw, /method:\s*'DELETE'/);
  assert.match(cw, /Dismissed \(\{dismissedWarnings\.length\}\)/);
  assert.match(cw, /shouldShowVerifiedNone\(status,\s*sortedWarnings\)/);
  assert.match(cw, /\+ Add content warning/);
  assert.doesNotMatch(cw, /\b(Trigger-free|Safe)\b/);

  // BookDetailDrawer passes status and dismissed warnings.
  assert.match(drawer, /status=\{detail\.content_warning_status\}/);
  assert.match(drawer, /dismissedWarnings=\{detail\.dismissed_content_warnings \?\? \[\]\}/);

  // ScanResultSheet uses resolveCheckContentWarnings and shows honest verified_none copy only when reviewed.
  assert.match(scanSheet, /resolveCheckContentWarnings\(result\)/);
  assert.match(scanSheet, /shouldShowVerifiedNone\(warningInfo\.status,\s*warningInfo\.warnings\)/);
  assert.match(scanSheet, /VERIFIED_NONE_COPY/);
  assert.doesNotMatch(scanSheet, /\bTrigger-free\b/i);

  // OfflineVerdict renders warnings and verified_none copy below cover/ownership without touching cover art.
  assert.match(offline, /formatWarningSummary\(single\.content_warnings\)/);
  assert.match(offline, /shouldShowVerifiedNone\(single\.content_warning_status,\s*single\.content_warnings\)/);
  assert.match(offline, /VERIFIED_NONE_COPY/);
  assert.doesNotMatch(offline, /\bTrigger-free\b/i);
  assert.ok(offline.indexOf('Cached verdict') < offline.indexOf('aria-label="Content warnings"'));
});

test('OpenWarnings reader suggestion flow and Settings uphold direct-only BRAND/UX invariants', () => {
  const modal = readSrc('components/OpenWarningsContributeModal.svelte');
  const cw = readSrc('components/ContentWarnings.svelte');
  const drawer = readSrc('components/BookDetailDrawer.svelte');
  const settings = readSrc('components/OpenWarningsSettings.svelte');

  // Semantic tokens only, no hex literals, no slate/zinc, no window.confirm, no sub-12px text.
  assert.doesNotMatch(modal, /#[0-9a-fA-F]{3,8}\b/);
  assert.doesNotMatch(modal, /window\.confirm/);
  assert.doesNotMatch(modal, /\bslate-|\bzinc-/);
  assert.doesNotMatch(modal, /text-\[(?:[0-9]|1[01])px\]/);

  // Obsolete developer/GitHub/YAML/JSON-preview/ID-table surfaces stay removed.
  assert.doesNotMatch(
    modal,
    /GitHub Issue|github\.com|Copy YAML|Download YAML|\.yaml|Preview exact|<pre\b|unmapped_labels|pr_url|issue_url|Pull request|file_path|Explicit CC0-1\.0 review|ONSHELF_DISABLE_ENRICHMENT|isbn13|isbn10|openlibrary_work|font-mono-meta|\/bytes|bytes/i
  );
  assert.doesNotMatch(settings, /safeContributeUrl|contribute_url|contributeUrl/);

  // Tier 2 accessible dialog overlay with focus trap, Escape handling, safe-area inset, and >=44px targets.
  assert.match(modal, /fixed inset-0 z-50 flex items-end md:items-center md:justify-center/);
  assert.match(modal, /role="dialog"/);
  assert.match(modal, /aria-modal="true"/);
  assert.match(modal, /trapTabKey\(e, dialogEl\)/);
  assert.match(modal, /e\.key === 'Escape'/);
  assert.match(modal, /e\.stopPropagation\(\)/);
  assert.match(modal, /env\(safe-area-inset-bottom/);
  assert.match(modal, /min-h-11/);

  // State 1 (Review & send): unified checklist, collapsed Edit details, single unchecked checkbox.
  assert.match(modal, /Edit details/);
  assert.match(modal, /bind:open=\{item\.expanded\}/);
  assert.match(modal, /let confirmed = \$state\(false\);/);
  assert.match(modal, /cc0Confirmed: confirmed/);
  assert.match(modal, /originalObservation: confirmed/);
  assert.match(modal, /StoryGraph, Hardcover, or DoesTheDogDie/);
  assert.match(modal, /CC0-1\.0/);
  assert.match(modal, /disabled=\{!canSubmit\}/);
  assert.match(modal, /rel="noopener noreferrer"/);

  // State 2 (Sending): prefers-reduced-motion spinner, locked close/backdrop/Escape, focus kept on dialog.
  assert.match(modal, /Sending suggestion…/);
  assert.match(modal, /prefers-reduced-motion: reduce/);
  assert.match(modal, /if \(!submitting\) onClose\(true\);/);
  assert.match(modal, /disabled=\{submitting\}/);
  assert.match(modal, /submitting = true;\s*dialogEl\?\.focus\(\{ preventScroll: true \}\);/);

  // State 3 (Confirmed): checkmark, reader thank-you copy, Done button.
  assert.match(modal, /Suggestion sent — thanks for helping improve OpenWarnings for other readers/);
  assert.match(modal, /Done/);
  assert.match(modal, /formatContributionError\(/);

  // ContentWarnings wires quiet trigger + omission caption and protects Escape while modal is open.
  assert.match(cw, /Contribute to OpenWarnings/);
  assert.match(cw, /<OpenWarningsContributeModal\b/);
  assert.match(cw, /formatCompactExclusionCaption/);
  assert.match(cw, /if \(confirmer\.current\(\) \|\| activeWarning \|\| contributeOpen\) return;/);

  // BookDetailDrawer passes backend-gated openwarnings_contribution_eligible and bookTitle.
  assert.match(drawer, /contributionEligible=\{Boolean\(detail\.openwarnings_contribution_eligible\)\}/);
  assert.match(drawer, /bookTitle=\{detail\.title\}/);
});

test('Scan & Check and AddBookModal uphold Kindle capture, short-link, and BRAND/UX invariants', () => {
  const scanView = readSrc('components/ScanView.svelte');
  const scanSheet = readSrc('components/ScanResultSheet.svelte');
  const addModal = readSrc('components/AddBookModal.svelte');

  // Semantic tokens only, no hardcoded hex.
  for (const [name, src] of [['ScanView', scanView], ['ScanResultSheet', scanSheet], ['AddBookModal', addModal]]) {
    assert.doesNotMatch(src, /#[0-9a-fA-F]{3,8}\b/, `${name} must use semantic theme tokens`);
  }

  // Unified Scan & Check input uses textarea (preserves multi-line share text), short-circuits short links, retains pendingAsin.
  assert.match(scanView, /<label for="scan-manual-input" class="field-label[^"]*">\s*Title, author, ISBN, ASIN, or Amazon link\s*<\/label>/);
  assert.match(scanView, /<textarea[\s\S]*?id="scan-manual-input"[\s\S]*?min-h-11/);
  assert.match(scanView, /<textarea[\s\S]*?aria-describedby="scan-manual-help"/);
  assert.match(scanView, /<p id="scan-manual-help"[^>]*>\s*Kindle share text and full Amazon\/Kindle links work\. Short a\.co and amzn\.to links need the title, the full link, or the ASIN instead\.\s*<\/p>/);
  assert.match(scanView, /parsed\.kind === 'short_link'/);
  assert.match(scanView, /role="status" class="alert alert-info"/);
  assert.match(scanView, /pendingAsin/);
  assert.ok(scanView.indexOf("parsed.kind === 'short_link'") < scanView.indexOf('/api/v1/check?q='));

  // ScanResultSheet uses dynamic availableFormats, bare-ASIN miss inline title search, and retained pendingAsin note.
  assert.match(scanSheet, /\{#each availableFormats as fmt \(fmt\)\}/);
  assert.match(scanSheet, /id="scan-asin-title-search"/);
  assert.match(scanSheet, /onSearchTitleWithAsin/);
  assert.match(scanSheet, /retainedAsin && availableFormats\.includes\('kindle'\)/);
  assert.match(scanSheet, /onClearPendingAsin/);

  // AddBookModal single lookup field uses planAddBookLookup and displays inline short-link notice without network call.
  assert.match(addModal, /<label for="add-isbn" class="field-label">Look up by ISBN, ASIN, or Amazon link<\/label>/);
  assert.match(addModal, /<input[\s\S]*?id="add-isbn"[\s\S]*?aria-describedby="add-isbn-help"/);
  assert.match(addModal, /<p id="add-isbn-help"[^>]*>\s*If this field is empty, Lookup searches by the Title field\.\s*<\/p>/);
  assert.match(addModal, /planAddBookLookup\(/);
  assert.match(addModal, /plan\.action === 'short_link'/);
  assert.match(addModal, /role="status" class="alert alert-info mt-2"/);
  assert.ok(addModal.indexOf("plan.action === 'short_link'") < addModal.indexOf('/api/v1/lookup?q='));
});

test('MissingVolumeSheet, conditional ExternalSearchLinks heading, and series gap wiring uphold BRAND/UX invariants', () => {
  const sheet = readSrc('components/MissingVolumeSheet.svelte');
  const links = readSrc('components/ExternalSearchLinks.svelte');
  const strip = readSrc('components/SeriesStrip.svelte');
  const seriesView = readSrc('components/SeriesView.svelte');
  const authorDetail = readSrc('components/AuthorDetailView.svelte');
  const authorsView = readSrc('components/AuthorsView.svelte');
  const desk = readSrc('components/ReadingDeskView.svelte');
  const addModal = readSrc('components/AddBookModal.svelte');
  const app = readSrc('App.svelte');

  // Semantic tokens only, no hardcoded hex or slate/zinc.
  assert.doesNotMatch(sheet, /#[0-9a-fA-F]{3,8}\b/);
  assert.doesNotMatch(sheet, /\bslate-|\bzinc-/);

  // Tier 2 bottom-sheet/centered-modal, safe-area padding, >=44px targets, >=12px text.
  assert.match(sheet, /fixed inset-0 z-50 flex items-end justify-center[\s\S]*?sm:items-center/);
  assert.match(sheet, /role="dialog"/);
  assert.match(sheet, /aria-modal="true"/);
  assert.match(sheet, /data-modal-search-lock/);
  assert.match(sheet, /env\(safe-area-inset-bottom/);
  assert.match(sheet, /min-h-11/);
  assert.doesNotMatch(sheet, /text-\[(?:[0-9]|1[01])px\]/);

  // Scroll lock precedes focus restore, Escape + backdrop + Tab trap + clean handoff guard.
  const lockIdx = sheet.indexOf('lockBodyScroll()');
  const restoreIdx = sheet.indexOf('restoreFocus(returnFocus)');
  assert.ok(lockIdx !== -1 && restoreIdx !== -1 && lockIdx < restoreIdx);
  assert.match(sheet, /trapTabKey\(e, dialogEl\)/);
  assert.match(sheet, /e\.key === 'Escape'/);
  assert.match(sheet, /e\.target === e\.currentTarget/);
  assert.match(sheet, /if \(!handingOff\) restoreFocus\(returnFocus\)/);
  assert.match(sheet, /Add to library/);
  assert.match(sheet, /<ExternalSearchLinks[\s\S]*?owned=\{false\}/);

  // ExternalSearchLinks renders optional heading strictly inside the non-empty expanded branch.
  const expandedIdx = links.indexOf('{#if expanded.length}');
  const headingRenderIdx = links.indexOf('{#if heading}', expandedIdx);
  assert.ok(expandedIdx !== -1 && headingRenderIdx > expandedIdx);
  assert.match(links, /heading = ''/);

  // Gap tiles open MissingVolumeSheet across Series, Author Detail, and Reading Desk with trigger capture.
  assert.match(strip, /missingVolumeContext\(series, slot\.pos\)/);
  assert.match(strip, /e\.currentTarget/);
  assert.match(desk, /missingVolumeContext\(item\.series, item\.position\)/);
  assert.match(desk, /e\.currentTarget/);
  assert.match(seriesView, /\{onSelectMissing\}/);
  assert.match(authorDetail, /\{onSelectMissing\}/);
  assert.match(authorsView, /\{onSelectMissing\}/);

  // AddBookModal accepts optional resolved title/author/ISBN prefill and returnFocusEl.
  assert.match(addModal, /prefill\?: AddBookPrefill \| null/);
  assert.match(addModal, /returnFocusEl\?: HTMLElement \| null/);
  assert.match(addModal, /title = prefill\.title \?\? ''/);
  assert.match(addModal, /authors = prefill\.author \?\? ''/);
  assert.match(addModal, /isbn = prefill\.isbn \?\? ''/);
  assert.match(addModal, /trigger = returnFocusEl \?\?/);

  // App wires MissingVolumeSheet, handoff via missingVolumeAddPrefill, and clears state in resetTransient.
  assert.match(app, /<MissingVolumeSheet\b/);
  assert.match(app, /missingVolumeAddPrefill\(selection\)/);
  assert.match(app, /returnFocusEl=\{addReturnFocus\}/);
  const resetStart = app.indexOf('function resetTransient()');
  const resetEnd = app.indexOf('}', resetStart);
  const resetBody = app.slice(resetStart, resetEnd);
  assert.match(resetBody, /missingVolume = null/);
  assert.match(resetBody, /missingVolumeTrigger = null/);
  assert.match(resetBody, /addReturnFocus = null/);
});
