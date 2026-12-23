---
name: onshelf-web
description: Build or update OnShelf's Svelte 5 + TypeScript + Tailwind CSS v4 Web UI in web/src/ following BRAND.md and UX.md. Use whenever changing web/src/App.svelte, web/src/app.css, web/src/components/*, or web/src/lib/*.
---

# OnShelf Web UI

OnShelf's Web UI (`web/`) is a Svelte 5 + TypeScript + Tailwind CSS v4 SPA embedded into the Go binary via `web/embed.go`. **`BRAND.md` (visual contract) and `UX.md` (behavior contract) are authoritative.** This checklist summarizes them; when in doubt, follow the source files. Existing UI may not yet comply with the target contract.

## Visual Checklist (`BRAND.md`)

- Tokens only: use `web/src/app.css` semantic variables (`--bg`, `--panel`, `--border`, `--surface`, `--ink*`, `--pine*`, `--brass*`, status tokens). No `slate`/`zinc`, hardcoded hex, `#FFFFFF`, decorative or purple gradients, sparkles, or emoji icons.
- Three surface tiers: flat canvas (tier 0), recessed `--panel` + `--border` hairline (tier 1), elevated `--surface` + shadow (tier 2, overlays and the verdict hero only). No card-in-card; prefer spacing and hairlines over boxed cards. Exception: Stats-style segmented controls pair a recessed tier 1 track with a raised `--surface` selected option (no decorative shadow) as a single control, not a nested card.
- Gradients only where BRAND.md allows: horizontal scroll edge fades, the auth-screen ambient wash, and fallback cover clothbound shading.
- Fonts by role: Literata for page headings, primary editorial section headings, titles, authors, synopses, reviews, notes, and fallback covers; Figtree for UI chrome, navigation, buttons, forms, field labels, and table headers; JetBrains Mono (`tabular-nums`) for ISBNs, series positions, dates, counts, ratings, chart axes, and API/MCP snippets. Enforce `≥ 16px` mobile inputs (zero iOS auto-zoom) and `≥ 12px` minimum for all UI chrome, badges, tabs, and chart axes.
- Shared control vocabulary: reuse one token-based set of controls across views (page/section headings, primary/secondary/destructive buttons, labeled recessed tier 1 inputs/selects, Stats-style segmented controls, and semantic inline alerts) in both Rag Paper and Midnight Cloth themes.
- Covers: art unobstructed; ownership, status, and brass quarter-stars below the cover; physical shadow with a dark-mode inner edge; non-interactive top-corner headphones mark on audiobook tiles (interactive Audiobookshelf link lives in Book Detail and Scan Verdict).
- Focus: 2px Bookcloth Pine ring on `:focus-visible` only, with a 2px offset. Guard hover-only visual effects with `@media (hover: hover)`.
- Accent discipline: Pine for primary actions and ownership; Brass for quarter-star ratings, TBR badges, and the logo ribbon.
- Icons: Heroicons Outline idiom (`24×24`, `1.5px` stroke, round caps and joins).

## Behavior Checklist (`UX.md`)

- Navigation: mobile-first scrolling root header (title + circular `44×44` account button, suppressed on nested views) plus fixed high-opacity bottom tabs (`env(safe-area-inset-bottom)`, `≥ 12px` labels); toasts clear bottom tabs and safe area; desktop collapsible recessed rail with five primary views in order (Reading `/`, TBR, Scan & Check, Catalog Books·Series·Authors, Stats) and a bottom-pinned account popover. Use `viewport-fit=cover` and `dvh` sizing. View, filters, and book detail sync to the URL.
- View patterns: Reading (`/`) landing page with a Literata header and one quiet hairline year/goal line linking to `/stats` (no KPI boxes, no gamification), then hairline-separated vertical rails: Currently Reading (cover-led; one-line prompt when empty), Up Next (horizontal snap-scrolling cover rail with brass `#N` badges, edge fades, inline Reorder toggle opening the accessible drag/arrow/keyboard list in place), Next in Series (conditional; gap tiles offer `+ Add missing`), From Your TBR (compact rail + `See all TBR →`), and a single empty-library onboarding state; Stats is the rearview mirror and a future async Discover rail slots at the bottom; unified Shelf has one sticky Search + Filters row (`top: 0`), a single-row scrollable Applied Filters chip strip when filtered, and all filters (wrapping Reading State pill grid, Ownership + Wishlist, Format, Sort, Genre, Tag, Impressions, and sticky `Show X books` footer) inside the `Filters & sort` overlay (`z-50` bottom sheet on `< md`, popover on `md:+`, empty facets collapsed); verdict hero first on Scan & Check with manual lookup above the fold; series strips with overflow-clipped skeletons; Authors single-column hairline list with circular headshots on `< sm`, hairline table on `sm:+`, and integrated Author Detail; Stats year picker below present-day metric strip, no underlined KPI numerals, collapsed empty impression lists, and `≥ 12px` chart labels; Book Detail scroll-locked `100dvh` sheet with sticky header on mobile and Reading State above Synopsis/Genres; Settings single-row scrollable tabs on mobile.
- Motion: 120–200ms, removed under `prefers-reduced-motion`. Quiet shape-matched skeletons; auto-dismissing success toasts.
- Destructive actions confirm through an in-app dialog, never `window.confirm()`, and are never silent.
- Escape closes overlays and restores focus. Explicit form labels (compact `< sm` search bars may use icon + `sr-only` label + placeholder). Phone-first `44px` base touch targets (tightened only on desktop fine-pointer viewports) with `≥ 8px` spacing around destructive actions; no density settings. Honest loading, empty, and error states; never fabricate default values.
- Zero gamification (no streaks, badges, XP, leaderboards).

## Engineering Rules

- **Zero dead UI & testable helpers:** Delete obsolete inputs, fetches, and labels in the same change as backend removals. Extract pure formatting, URL/snippet builders, and state predicates into `web/src/lib/*.mjs` with unit tests in `web/src/lib/*.test.mjs`.
- **Embedded assets invariant:** Keep `web/dist/.keep` tracked in git so `go build` / `go test` compile `web/embed.go` without running Vite first.

## Verify

```sh
make test-web && make build-web
test -f web/dist/.keep
```
