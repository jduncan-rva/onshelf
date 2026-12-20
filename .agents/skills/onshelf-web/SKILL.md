---
name: onshelf-web
description: Build or update OnShelf's Svelte 5 + TypeScript + Tailwind CSS v4 Web UI in web/src/ following BRAND.md and UX.md. Use whenever changing web/src/App.svelte, web/src/app.css, web/src/components/*, or web/src/lib/*.
---

# OnShelf Web UI

OnShelf's Web UI (`web/`) is a Svelte 5 + TypeScript + Tailwind CSS v4 SPA embedded into the Go binary via `web/embed.go`. Read `BRAND.md` and `UX.md` before changing views or copy.

## Visual & Brand Rules (`BRAND.md`)

- **Semantic tokens only (`web/src/app.css`):** Use the Rag Paper (Light, OKLCH Hue 84°) and Midnight Cloth (Dark, OKLCH Hue 175°) custom properties (`--bg`, `--surface`, `--panel`, `--border`, `--ink`, `--ink-body`, `--ink-muted`, `--pine`, `--brass`, status tokens). Never introduce cold `slate`/`zinc` grays, hardcoded hex colors, purple gradients, AI sparkles, or decorative emoji icons.
- **Accent discipline:** Reserve Bookcloth Pine (`--pine`) for primary actions and ownership; reserve Gilded Brass (`--brass`) for quarter-star ratings, TBR badges, and the brand mark's ribbon tab.
- **Typography & icons:** Use bundled `@fontsource-variable/*` fonts (`Figtree Variable` UI, `.font-serif-editorial` `Literata Variable` titles/prose, `.font-mono-meta` `JetBrains Mono Variable` with `tabular-nums` for ISBNs, counts, ratings, and dates). Use Heroicons Outline (`24x24`, `1.5px` stroke, round caps/joins).

## UX & Engineering Rules (`UX.md`)

- **Covers lead, chrome recedes:** Keep navigation and panels quiet so book covers and ownership/reading verdicts stand out immediately. Never add gamification (streaks, badges, XP, leaderboards).
- **Single-step capture & honest states:** Keep actions direct with clear confirmation on destructive deletes. Surface explicit loading, empty, and API error states—never swallow errors or fabricate default values.
- **Accessibility:** Maintain WCAG AA contrast, keyboard navigation, and `>=44px` touch targets in both Light and Dark themes.
- **Zero dead UI & testable helpers:** Delete obsolete inputs, fetches, and labels in the same change as backend removals. Extract pure formatting, URL/snippet builders, and state predicates into `web/src/lib/*.mjs` with unit tests in `web/src/lib/*.test.mjs`.
- **Embedded assets invariant:** Keep `web/dist/.keep` tracked in git so `go build` / `go test` compile `web/embed.go` without running Vite first.

## Verify

```sh
make test-web && make build-web
test -f web/dist/.keep
```
