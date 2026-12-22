import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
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
  const sharedOnlyInRoot = new Set(['--font-sans', '--font-serif', '--font-mono', '--mobile-header-h']);

  const referenced = new Set([...componentsBlock.body.matchAll(/var\((--[a-z0-9-]+)/g)].map((m) => m[1]));
  for (const token of referenced) {
    assert.ok(lightTokens.has(token), `token ${token} missing from :root`);
    if (!sharedOnlyInRoot.has(token)) {
      assert.ok(darkTokens.has(token), `token ${token} missing from :root[data-theme="dark"]`);
    }
  }
});

test('shared buttons, fields, segments, and alerts meet sizing, border, and state contract', () => {
  const sharedBtnBody = findRuleBody(componentBlocks, /^\.btn-primary,[\s\S]*\.btn-destructive$/);
  assert.ok(hasPositivePadding(sharedBtnBody), 'shared buttons must have nonzero desktop padding');
  assert.match(sharedBtnBody, /min-height\s*:\s*2\.25rem/);

  const sharedBtnDisabled = findRuleBody(componentBlocks, /^\.btn-primary:disabled,[\s\S]*\.btn-destructive:disabled$/);
  assert.match(sharedBtnDisabled, /cursor\s*:\s*not-allowed/);
  assert.match(sharedBtnDisabled, /opacity\s*:/);

  for (const variant of ['.btn-primary', '.btn-secondary', '.btn-quiet', '.btn-destructive']) {
    findRuleIndex(componentBlocks, variant);
    findRuleIndex(componentBlocks, `${variant}:hover:not(:disabled)`);
  }

  // Calm resting borders (#164 guard): never use --border-strong on resting inputs/secondary/segmented/alerts.
  for (const sel of ['.btn-secondary', '.input-field', '.segmented', '.alert']) {
    const body = componentBlocks[findRuleIndex(componentBlocks, sel)].body;
    assert.match(body, /border(?:-color)?\s*:[^;]*var\(--border\)/, `${sel} must use --border hairline`);
    assert.doesNotMatch(body, /--border-strong/, `${sel} must not regress to --border-strong`);
  }

  const inputBody = componentBlocks[findRuleIndex(componentBlocks, '.input-field')].body;
  assert.ok(hasPositivePadding(inputBody), '.input-field must have nonzero desktop padding');
  assert.match(inputBody, /min-height\s*:\s*2\.25rem/);
  assert.match(findRuleBody(componentBlocks, /\.input-field:hover:not\(:disabled\),[\s\S]*\.input-field:focus/), /border-color\s*:\s*var\(--pine\)/);
  assert.match(componentBlocks[findRuleIndex(componentBlocks, '.input-field:disabled')].body, /cursor\s*:\s*not-allowed/);
  assert.match(componentBlocks[findRuleIndex(componentBlocks, 'select.input-field')].body, /padding-right\s*:\s*2rem/);
  assert.match(componentBlocks[findRuleIndex(componentBlocks, 'textarea.input-field')].body, /min-height\s*:\s*5\.5rem/);
  findRuleIndex(componentBlocks, '.field-label');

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
  for (const sel of ['.touch-target', '.btn-primary', '.btn-secondary', '.btn-quiet', '.btn-destructive', '.segment-btn', '.shelf-status-tab', '.shelf-wishlist-btn', '.filter-chip', '.input-field']) {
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
  assert.match(stats, /<h1\s+class="page-title">/);
  assert.match(stats, /<p\s+class="page-subtitle">/);
  assert.match(stats, /id="stats-year"[^>]*class="input-field font-mono-meta"/);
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

test('Shelf toolbar CSS stays non-wrapping hairline tabs and quiet chips with semantic tokens', () => {
  const stripBody = componentBlocks[findRuleIndex(componentBlocks, '.shelf-status-strip')].body;
  assert.match(stripBody, /flex-wrap\s*:\s*nowrap/);
  assert.match(stripBody, /overflow-x\s*:\s*auto/);

  const tabBody = componentBlocks[findRuleIndex(componentBlocks, '.shelf-status-tab')].body;
  assert.match(tabBody, /flex-shrink\s*:\s*0/);
  assert.match(tabBody, /white-space\s*:\s*nowrap/);
  assert.match(tabBody, /border-bottom\s*:\s*2px solid transparent/);

  const activeTabBody = componentBlocks[findRuleIndex(componentBlocks, '.shelf-status-tab[aria-pressed="true"]')].body;
  assert.match(activeTabBody, /border-bottom-color\s*:\s*var\(--pine\)/);
  assert.match(activeTabBody, /color\s*:\s*var\(--pine-ink\)/);

  const chipBody = componentBlocks[findRuleIndex(componentBlocks, '.filter-chip')].body;
  assert.match(chipBody, /border\s*:\s*1px solid var\(--border\)/);
  assert.doesNotMatch(chipBody, /--border-strong/);
  assert.match(chipBody, /background-color\s*:\s*var\(--panel\)/);

  const wishlistBody = componentBlocks[findRuleIndex(componentBlocks, '.shelf-wishlist-btn')].body;
  assert.match(wishlistBody, /border\s*:\s*1px solid var\(--border\)/);
  assert.match(wishlistBody, /min-height\s*:\s*2\.25rem/);
  const wishlistActive = componentBlocks[findRuleIndex(componentBlocks, '.shelf-wishlist-btn[aria-pressed="true"]')].body;
  assert.match(wishlistActive, /var\(--brass-soft\)/);
  assert.match(wishlistActive, /var\(--brass-ink\)/);
});

test('ShelfView uses compact two-axis toolbar, Wishlist shortcut, progressive disclosure, unified chips, and Escape focus restore', () => {
  const shelf = readSrc('components/ShelfView.svelte');

  // Header shows only title and count (no stray unstyled Series button or action menu).
  const headerMatch = shelf.match(/<header\s+class="page-header">([\s\S]*?)<\/header>/);
  assert.ok(headerMatch, 'ShelfView must render .page-header');
  assert.doesNotMatch(headerMatch[1], /<button\b/);

  // Explicit visible Search label paired with #shelf-search.
  assert.match(shelf, /<label\s+for="shelf-search"\s+class="field-label\b[^"]*">[\s\S]*?Search[\s\S]*?<\/label>/);
  assert.match(shelf, /id="shelf-search"/);

  // Independent Ownership and Reading State groups plus Wishlist shortcut; no obsolete Unowned TBR label.
  assert.match(shelf, /id="shelf-ownership-label"/);
  assert.match(shelf, /aria-label="Reading state"/);
  assert.match(shelf, /class="shelf-wishlist-btn"/);
  assert.match(shelf, /aria-pressed=\{isWishlist\}/);
  assert.doesNotMatch(shelf, /Unowned TBR|unowned_tbr|owned_unread/i);

  // Filters disclosure button and overlay panel exist on all widths (no md:hidden split).
  assert.match(shelf, /aria-expanded=\{filtersOpen\}/);
  assert.match(shelf, /aria-controls="shelf-filters-panel"/);
  assert.match(shelf, /aria-haspopup="dialog"/);
  assert.doesNotMatch(shelf, /aria-controls="shelf-secondary-filters"/);
  assert.match(shelf, /id="shelf-filters-panel"[\s\S]*?role="dialog"/);

  // Escape handler restores focus to trigger while respecting confirmer.
  assert.match(shelf, /e\.key === 'Escape' && filtersOpen && !e\.defaultPrevented && !confirmer\.current\(\)/);
  assert.match(shelf, /closeFilters\(true\)/);
  assert.match(shelf, /filtersTriggerEl\?\.focus\(\)/);

  // Reading state strip uses hairline tabs, not framed segmented pills.
  assert.match(shelf, /class="shelf-status-strip"/);
  assert.match(shelf, /class="shelf-status-tab"/);

  // Format (scoped to Owned), Genre, Tag (no-store), and Sort live inside the disclosure panel.
  const panelStart = shelf.indexOf('id="shelf-filters-panel"');
  const stripStart = shelf.indexOf('class="shelf-status-strip"');
  assert.ok(panelStart !== -1 && stripStart !== -1 && panelStart < stripStart);
  const panelSrc = shelf.slice(panelStart, stripStart);
  for (const id of ['shelf-format-label', 'shelf-genre', 'shelf-tag', 'shelf-sort']) {
    assert.ok(panelSrc.includes(id), `expected ${id} inside Filters disclosure panel`);
  }
  assert.match(panelSrc, /Owned copies/);
  assert.match(shelf, /cache:\s*'no-store'/);

  // Queue restriction mentions ownership and impressions alongside other filters.
  assert.match(shelf, /Clear the search, ownership, format, author, series, genre, tag, or impression filter to reorder your full queue\./);

  // Impression filter selectors live inside the Filters disclosure panel via impressionView.
  assert.match(panelSrc, /Impressions/);
  assert.match(panelSrc, /impressionView\.selectors/);

  // Unified chip rendering uses .filter-chip from buildShelfFilterState and includes both axes, seriesId, and impression filters in routeKey.
  assert.match(shelf, /buildShelfFilterState\(/);
  assert.match(shelf, /class="filter-chip"/);
  assert.match(shelf, /const routeKey = JSON\.stringify\(\[q, ownership, readingState, format, sort, genre, authorId, tag, seriesId, mood, pace, worked, dragged, dnfReason, keep\]\)/);
  assert.match(shelf, /commitFilters\(filterState\.resetPatch/);
});
