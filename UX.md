# OnShelf — UX Laws & Design Standards

OnShelf is built for **households and avid readers** tracking the books they own (physical and digital/audiobook) and the books they read. This file owns behavior, navigation, and interaction. Visual tokens, surfaces, and typography live in [BRAND.md](BRAND.md).

## Core Laws

1. **Bookstore Verdict in `<100ms`:** Searching or scanning an ISBN immediately answers *"Do we own a copy, where is it, and have I read it?"* before showing secondary metadata. Edition mismatches (paperback scan vs. owned hardcover) are resolved at the Work level. A scan adds a copy with one clear action; personal reading status changes only when explicitly selected.
2. **Covers Lead, Chrome Recedes:** Book covers carry the visual richness. Navigation, rails, and panels stay on flat canvas or recessed tiers (see BRAND.md §3) so covers and ownership verdicts stand out.
3. **Zero Gamification, Full Reading History:** No streaks, badges, XP, leaderboards, or social feeds. Keep the essentials avid readers value: quarter-star ratings (`0.25–5.0`), reviews, personal notes, tags, series gap detection, and honest time-series reading charts.
4. **Shared Shelf, Personal Reading State:** Household `copies` (physical and digital/audiobook, including Audiobookshelf-managed copies, with format, quantity, and lent-to) and catalog `works`/`editions`/`series`/`genres` belong to the household. Status (`tbr`/`reading`/`read`/`dnf`), ratings, private notes, personal `tags`, and `read_runs` belong to each individual user.
5. **Single-Step Capture & Safe Reversibility:** Adding a book, marking a copy owned, changing reading status, or logging a read run takes one clear action with immediate feedback. Explicitly marking a book Read in Book Detail also records today's finished read when none exists (never a duplicate reread); removing the only finished read returns a Read status to Unlisted. Historical status changes (imports, sync, Scan's Read checkbox) never invent dated history. Destructive actions (deleting a book, copy, read run, or connector) confirm through an in-app dialog that names the object and the consequence. Nothing is deleted silently or without confirmation.
6. **Idempotent Imports & Manual Overrides:** Re-importing a StoryGraph or Goodreads CSV does not duplicate books, copies, or read runs. Goodreads unknown reading dates remain unknown, owned copies specify a non-destructive household minimum, and re-imports reconcile Goodreads finished runs non-destructively (updating an undated or most recent dated run in place when `Read Count` is unchanged, adding only deficits on count growth, and never clearing known dates or pruning history). Every auto-enriched metadata field can be manually edited and locked against future overwrites.
7. **Agent & API Parity:** Core workflows are exposed cleanly via JSON REST + OpenAPI 3.1 and the `onshelf` CLI so AI agents (Sadie, Claude, Gemini CLI) are first-class citizens alongside the Web UI.
8. **Accessible Dual-Theme Design:** Support both **Rag Paper (Light)** and **Midnight Cloth (Dark)** with WCAG AA contrast, visible focus (BRAND.md §7), full keyboard operation, and touch targets of at least 44px. Every behavior in this file works in both themes and with reduced motion.

---

## Shell & Navigation

### Desktop
- **Left rail:** a collapsible recessed rail (tier 1) that toggles between an expanded state (icon + label) and a compact icon-only state. Icon-only items show a tooltip on hover and focus. The chosen state persists per browser.
- **Primary views (exactly five):** Shelf, Scan & Check, Series, Authors, Stats. Plus a quick-search cue at the top of the rail that focuses global search.
- **Account trigger** is pinned to the bottom of the rail and opens an account popover (tier 2) containing:
  - **Settings**, grouped as *Personal*, *Data / Import-Export*, and *Admin / Household* (reachable by every member; member management and search-link editing shown to admins only);
  - a single **Theme** toggle (Rag Paper / Midnight Cloth);
  - **Sign out**.

### Mobile
- **Top bar:** sticky, translucent, showing the current view title and a compact account trigger that opens the same popover.
- **Bottom tab bar:** fixed, translucent, with the five primary views. Each target is at least 44px.
- The rail is not rendered on mobile; Settings is reached through the account popover only.

### URL & History
- The active view, active filters, and the open book detail are reflected in the URL. Reload restores them, and browser back and forward move through them without losing filter state.
- Closing the book detail returns the URL to the underlying view.

---

## Signature View Patterns

- **Shelf:** A Cover Wall with a URL-synced format filter (`All` / `Physical` / `Audio` via `?format=physical|audiobook`, omitted when `All`) alongside status, genre, tag, and sort filters (the status set includes **Unowned TBR** via `?filter=unowned_tbr`: your TBR works with no household copy); browser back/forward restores it. A search query with no explicitly chosen sort ranks by relevance (exact title first), with a quiet typo fallback. Across Shelf, Series, and Up Next book tiles, works with an owned audiobook copy show the sole restrained top-corner headphones icon (BRAND.md §6). When synced with Audiobookshelf, activating the icon opens the audiobook in a new tab (`noopener noreferrer`) without intercepting cover/card clicks that open Book Detail. On both desktop and mobile layouts, the **Your Shelf** header shows only the heading, count, and active context, with no action menu or buttons. An empty shelf offers a direct **+ Add your first book** call to action.
- **Scan & Check:** A camera-first viewfinder leads, with a labeled manual ISBN/title entry bar and an inline one-tap camera-start state when permission is not granted. Keep the stream warm; pause detection on barcode lock. For books without a barcode or catalog match, online **Scan & Check** offers a quiet secondary action to open manual book entry (also available from Series missing-volume tiles); never show it in the read-only offline view. The result opens in a Tier 2 verdict sheet; Escape, backdrop, and close restore focus, while **Scan next** resumes scanning. Show local-snapshot-first feedback and shape-matched skeletons while lookup resolves. Lead with the format-aware verdict headline (*"Owned · Reading"*, distinguishing physical, audiobook, ebook, and mixed ownership without claiming a book is physically on the shelf when only an audiobook or ebook is owned), then quick metadata (cover, title, authors, year, pages, publisher, series); edition mismatches show the Work-level verdict with the edition noted beneath it. **Add to library** is a single-click action with an optional **Read** checkbox (unchecked leaves personal status untouched; checked marks read) and Paperback/Hardcover selector defaulting to detected format. Keep **Add to TBR** and **Open record** secondary. Works owned only as audiobook/ebook still offer the one-step Paperback/Hardcover add (one manual copy on the existing work). Text queries rank by relevance with a quiet typo fallback; when nothing local matches online, the sheet lists upstream candidates (cover, title, author, year, ISBN) as selectable rows, and the selected candidate's own verdict and real metadata drive **Add to TBR**, **Add to library**, and household search links. When other volumes of the series are owned, one quiet line beneath the headline gives the owned count and whether this book fills a gap. Offline, show a read-only cached sheet with the same format-aware verdict wording.
- **Series strips:** each series is a horizontal strip of covers in position order (tier 0), with gap markers for missing positions. Strips scroll horizontally with edge fade masks (the only functional gradient on this view).
- **Authors:** a hairline directory table (one row per author, hairline row dividers, no boxed tiles). Sorting and filters sit above the table.
- **Stats:** one hairline-divided metric strip at the top, where the Unowned TBR metric links to Shelf with `?filter=unowned_tbr`; canvas charts with no card wrappers; a hairline-divided reading log below. Charts follow the dataviz palette and use `tabular-nums` axes.
- **Book Detail:** opens as a slide-over inspector (tier 2, drawer shadow) from the right on desktop and as a full-height sheet on mobile. Shows format-aware ownership copy, household copy controls supporting `hardcover`, `paperback`, `audiobook`, and `ebook` (managed Audiobookshelf copies are read-only), and a clear external link to open synced audiobooks in Audiobookshelf in a new tab (`noopener noreferrer`). When an ISBN is stored, a client-only ThriftBooks BuyBack action copies the raw unhyphenated ISBN (preferring ISBN-13 over ISBN-10, with uppercase `X` when present on ISBN-10; distinct edition ISBNs remain individually actionable), opens `https://www.thriftbooks.com/buyback/` in a new tab (`noopener noreferrer`), and confirms the exact copied value via toast only on success; absent ISBNs hide the action, and clipboard failures stay inline with the selectable raw ISBN visible. The underlying view stays visible and scrollable behind it. Escape closes it.
- **Settings and Data:** two-column layout with hairline-separated sections. The left column holds the section name and a one-line description; the right column holds the controls. Stacks to one column on mobile. **Admin / Household** is reachable by every member while household member management, search-link editing, and the quiet **Bulk ISBN import** section remain admin-only. It hosts the **ThriftBooks BuyBack** section, which launches a client-only stepping overlay (tier 2) scoped to owned physical copies (optionally narrowed to owned & unread and/or one of the caller's own tags, never listing other users' tags) and fetching all pages via the caller-scoped API, never stopping at the first page, while explicitly skipping and reporting books without an ISBN. Inside the overlay, show progress, cover, title, author, raw unhyphenated ISBN (preferring ISBN-13 over ISBN-10), a safe link to `https://www.thriftbooks.com/buyback/` (`noopener noreferrer`), a locally generated EAN-13 barcode (converting ISBN-10 to ISBN-13) with dark bars and bright quiet zones in both Rag Paper and Midnight Cloth themes for mobile app scanning, and keyboard-operable **Copy ISBN & Next**, **Copy ISBN**, **Previous**, and **Next** controls (Copy & Next advances only on clipboard success). Escape closes the overlay and restores focus. No ThriftBooks credentials or server-side scraping are used. Single-book BuyBack stays in **Book Detail**. Admins also see the quiet **Bulk ISBN import** section under **Settings → Admin / Household** to paste or upload bare ISBN lists, choose `Paperback` or `Hardcover`, and review inline added/matched/invalid counts without leaving Settings or adding modes to **Scan & Check**.

---

## Motion, Feedback & Accessibility

- **Motion:** transitions run 120–200ms. Under `prefers-reduced-motion: reduce`, transitions and transforms are removed and state changes apply instantly. Nothing animates continuously.
- **Loading:** shape-matched quiet skeletons that mirror the real layout (book cover tiles, table rows, metric cells). Skeletons never show fake content values.
- **Empty and error states:** explicit, never blank and never defaulted. Errors name what failed and the next step (BRAND.md §8).
- **Toasts:** success and informational toasts auto-dismiss. Errors that need action stay inline until resolved.
- **Confirmations:** destructive confirmations are in-app dialogs (tier 2) that name the object and the consequence. Never use `window.confirm()`, and never delete silently without confirmation.
- **Overlays:** Escape closes the topmost overlay (popover, slide-over, dialog) and restores focus to the element that opened it.
- **Forms:** every input has a visible, explicit label. Placeholder text is never the only label.
- **Targets:** all interactive targets are at least 44px on touch layouts.
- **Keyboard:** every view, rail item, tab, and overlay is reachable and operable by keyboard alone, with the focus ring from BRAND.md §7.

The Shelf personal-tag selector is URL-synced via `?tag=` (browser back/forward restores it). `GET /api/v1/tags` returns only the authenticated user’s current tag labels and distinct-work counts across their entire library, including unowned works, independent of Shelf filters and pagination; responses are `Cache-Control: no-store`.
