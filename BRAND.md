# OnShelf — Brand Identity & Visual Standards

Companion to [UX.md](UX.md), which owns behavior, navigation, and interaction rules. This file owns visual tokens, surfaces, typography, covers, and focus. Defines how **OnShelf** looks, reads, and sounds across the Svelte 5 Web UI, future Android companion app, CLI, and `onshelf.cc` documentation.

---

## 1. Identity & The Mark

- **Name:** **OnShelf** in UI chrome, page titles, manifests, and docs; `onshelf` for repo, binary, CLI, and Go packages.
- **The Mark (Option C — Circular Shelf Seal):** A bold circular **Bookcloth Pine** `O` ring crossed across the lower interior by a crisp horizontal shelf bar, holding two upright book spines and one gently leaning spine seated flush on the shelf, accented below the shelf with a notched **Gilded Brass** bookmark ribbon tab.
- **Personality:**
  1. **Quiet & archival** — lets book covers provide the color; chrome stays recessed and calm.
  2. **Practical & direct** — leads with the ownership/read verdict (*"Owned · On your TBR"*).
  3. **Physical & tactile** — evokes clothbound hardcovers, rag paper, and stamped ownership plates.

---

## 2. Color System — Bookcloth Pine & Gilded Brass

Never use cold blue-grays (`slate`/`zinc`), pure `#000000`, or pure `#FFFFFF`. Canvases are solid; no patterns, textures, or decorative gradients.

### Light Neutrals — Rag Paper (OKLCH Hue `84°`)

| Token | OKLCH | Role |
|---|---|---|
| `paper-50` | `oklch(0.982 0.006 84)` | Primary light canvas (Rag Paper) |
| `paper-100` | `oklch(0.955 0.008 84)` | Recessed panel / left rail fill (Tier 1) |
| `paper-200` | `oklch(0.910 0.010 84)` | Subtle border / divider |
| `paper-300` | `oklch(0.840 0.012 84)` | Strong border / input frame |
| `paper-400` | `oklch(0.680 0.014 84)` | Placeholder / tertiary ink |
| `paper-500` | `oklch(0.540 0.014 84)` | Metadata ink |
| `paper-600` | `oklch(0.410 0.015 84)` | Secondary body ink |
| `paper-700` | `oklch(0.280 0.016 140)` | Primary body ink (deep pine-charcoal) |
| `paper-900` | `oklch(0.200 0.016 155)` | Headline / strong ink |

### Dark Neutrals — Midnight Cloth (OKLCH Hue `175°`)

| Token | OKLCH | Role |
|---|---|---|
| `cloth-950` | `oklch(0.155 0.010 175)` | Primary dark canvas (Midnight Cloth) |
| `cloth-900` | `oklch(0.205 0.012 175)` | Recessed panel / left rail fill (Tier 1) |
| `cloth-850` | `oklch(0.255 0.013 175)` | Row hover / panel hover tint (Tier 1) |
| `cloth-800` | `oklch(0.315 0.014 175)` | Dark border / input frame |
| `cloth-600` | `oklch(0.520 0.013 160)` | Muted ink on dark |
| `cloth-400` | `oklch(0.710 0.011 100)` | Secondary ink on dark |
| `cloth-200` | `oklch(0.900 0.010 86)` | Primary ink on dark (warm ivory) |

### Primary Brand Accent — Bookcloth Pine (OKLCH Hue `160°`)

| Token | OKLCH | Role |
|---|---|---|
| `pine-50` | `oklch(0.960 0.018 160)` | Light subtle tint |
| `pine-100` | `oklch(0.915 0.036 160)` | Light badge fill / nav wash |
| `pine-200` | `oklch(0.835 0.060 160)` | Light border tint |
| `pine-300` | `oklch(0.730 0.088 160)` | Dark accent text |
| `pine-400` | `oklch(0.640 0.115 160)` | **Dark primary action fill** and dark focus ring |
| `pine-500` | `oklch(0.540 0.112 160)` | Mid brand pine |
| `pine-600` | `oklch(0.460 0.105 160)` | **Light primary action fill** and light focus ring (`#1D5441` anchor) |
| `pine-700` | `oklch(0.390 0.092 160)` | Light hover fill |
| `pine-900` | `oklch(0.255 0.056 160)` | Dark deep tint / active pill fill |

### Secondary Accent — Gilded Brass (OKLCH Hue `78°`, `#C89B3C` anchor)

Reserved for quarter-star ratings, TBR badges, and the bookmark ribbon tab in the logo mark.

### Restrained Semantic Statuses

- **Owned:** Bookcloth Pine (`160°`)
- **TBR:** Gilded Brass (`78°`)
- **Reading:** Cerulean (`225°`)
- **Read:** Sage (`145°`)
- **DNF:** Umber (`50°`)
- **Destructive:** Terracotta (`20°`)

### Functional Gradients Only

Only these three gradients are allowed:

1. Horizontal scroll edge fades on strips.
2. A subtle ambient wash on the auth screen.
3. Clothbound shading on fallback covers.

No other gradients: no decorative backgrounds, purple-blue gradients, or gradient-filled surfaces, buttons, or progress indicators.

---

## 3. Surface & Elevation

Three tiers. Every surface belongs to exactly one tier; prefer tier 0 and tier 1 and reserve tier 2 for layers that float above the page.

| Tier | Treatment | Used for |
|---|---|---|
| **Tier 0 — Flat canvas** | Canvas color (`--bg`), no border, no shadow | Shelf wall, series strips, author directory, charts, settings sections, drawer rows |
| **Tier 1 — Recessed** | Panel fill (`--panel`) with a 1px hairline (`--border`) | Left rail, inputs, segmented control tracks, open inline forms, code and MCP blocks, row hover tints (`--panel-hover`) |
| **Tier 2 — Elevated** | Surface fill (`--surface`) plus shadow (`--shadow-card` or `--shadow-drawer`); lighter than the canvas in both themes; 1px top highlight in dark mode | Overlays (slide-over inspector, popover, dialogs, toasts) and the Bookstore Verdict hero only |

Rules:
- **No card-in-card.** A tier 1 or tier 2 surface never contains another tier 1 or tier 2 surface.
- **Segmented control exception:** A Stats-style segmented control pairs a recessed tier 1 track (`--panel` + `--border` hairline) with a raised selected option (`--surface` fill). Because it is a single inline control rather than a nested container—and carries no decorative shadow—it is compatible with the three-tier system.
- **Whitespace and hairlines over rounded cards.** Group content with spacing and `--border` rules, not boxed tiles.
- **Shadows are for tier 2 only.** Covers carry their own physical shadow (see §6).
- Dark-mode tier 2 surfaces get a 1px inset top highlight (lighter than the surface) so they read as raised over the canvas.

Token mapping (existing `web/src/app.css` tokens; do not add new surface tokens): `--bg` = tier 0, `--panel` / `--border` = tier 1, `--surface` + `--shadow-card` / `--shadow-drawer` = tier 2.

---

## 4. Typography (Self-Contained, Zero External CDNs)

Bundled directly into the Vite build as variable `.woff2` fonts via `@fontsource-variable/*`. Each face has a fixed role; do not swap roles per component.

| Role | Typeface | Use for |
|---|---|---|
| **Editorial Serif** | `Literata Variable` | Page headings, primary editorial section headings, book titles, authors, synopses, reviews, personal notes, and fallback clothbound covers |
| **UI Sans** | `Figtree Variable` | UI chrome, navigation, buttons, forms, field labels, and table headers |
| **Monospace** | `JetBrains Mono Variable` | ISBN-10/13, ASIN, series positions (`#2.5`), dates, counts, ratings, chart axes, and API and MCP snippets |

- Use `tabular-nums` on counts, years, ratings, ISBNs, and chart axes.
- **Type scale & readability floor:** All mobile `<input>`, `<select>`, and `<textarea>` controls use `≥ 16px` (`1rem`) font size to prevent iOS Safari auto-zoom. All UI chrome, badges, tab labels, metadata, and chart axes stay `≥ 12px` (`0.75rem`) — never render `8px–11px` UI text.
- Tables: headers and labels in Figtree; title and author cells in Literata; ISBN, count, date, and rating cells in JetBrains Mono.
- Page headings and primary editorial section headings are Literata; UI chrome, navigation, and field labels are Figtree. Book titles are never set in Figtree.

---

## 5. Iconography

- **Heroicons Outline idiom:** `24×24` viewBox, `1.5px` stroke, round caps and joins.
- Never use emoji as primary navigation or action icons.
- Never use AI sparkle (`✨`) icons, neon glows, or purple-blue gradients.

---

## 6. Cover Presentation

- **Art is unobstructed.** No text pills, badges, or stacked format chips are overlaid on the cover image.
- **Sole permitted cover-corner mark (owned audiobooks):** A single restrained, **non-interactive** Heroicons-outline headphones icon (`24×24`, `1.5px` stroke) in the top corner of book tiles marks works with an owned audiobook copy (`pointer-events: none` so cover taps always open Book Detail without accidental external launches on touch devices). The interactive **Open in Audiobookshelf** link (`noopener noreferrer`) lives in **Book Detail** and **Scan Verdict**. Ebook and Kindle copies never get a cover-corner mark, badge, or pill; their ownership appears only in the metadata below the cover.
- **Metadata sits below the cover:** ownership verdict, reading status, and Gilded Brass quarter-star rating.
- **Physical depth:** a soft shadow beneath the cover, plus a 1px inner edge highlight in dark mode so covers do not sink into the Midnight Cloth canvas.
- **Fallback covers** are typeset in Literata on a solid cloth field. Subtle clothbound shading is their only gradient; they never use textures.

---

## 7. Shared Controls, Focus & Ergonomics

Reuse one shared, token-based control vocabulary across views instead of inventing per-view button, field, heading, segment, or alert styles. All controls must work identically in both Rag Paper (light) and Midnight Cloth (dark) themes.

- **Page & section headings:** Literata for page headings and primary editorial section headings; Figtree for subordinate chrome, navigation, and table headers.
- **Buttons:** Figtree labels with consistent padding and height across variants—primary (Bookcloth Pine fill), secondary/quiet (recessed or hairline-framed), and destructive (Terracotta).
- **Field labels & framing:** Explicit Figtree field labels associated with their controls; inputs, selects, and textareas sit on a tier 1 recessed surface (`--panel`) with a 1px `--border` hairline.
- **Segmented controls:** Stats-style recessed tier 1 track (`--panel` + `--border` hairline) with a raised selected option (`--surface` fill, no decorative shadow). Compatible with §3 as a single control rather than a nested card.
- **Inline alerts:** Restrained semantic status tint and `--border` hairline for error, warning, and confirmation feedback. State what failed and the single clearest next step.
- **Focus ring:** Every interactive element shows a **2px Bookcloth Pine ring** on `:focus-visible` (`--pine`, which is `pine-600` in light and `pine-400` in dark), with a 2px offset. Focus rings never show on mouse click (`:focus-visible` only) and are never removed without a replacement. Ring contrast must meet WCAG AA against the canvas and any tier 1 or tier 2 surface it sits on.
- **Ergonomics (phone-first, no density settings):** Base interactive controls default to `44px` height for one-handed phone use and tighten only on desktop fine-pointer viewports (`md:+` and `pointer: fine`). Maintain at least `8px` spacing around destructive actions, gate hover visual shifts behind `@media (hover: hover)`, keep sticky/fixed chrome at `≥ 94%` opacity so scrolling covers never erode text contrast, and never add user-facing density toggles.

---

## 8. Voice & Microcopy

- Short imperative buttons (`Save`, `Add copy`, `Check ISBN`, `Import CSV`, `Revoke`).
- Verdict headlines read plainly:
  - *"Owned · Reading"* / *"Owned · Unread (TBR)"* / *"Owned · Read"*
  - *"Not owned · On your TBR"* / *"Not owned · Already read"*
  - *"Not in your library"*
- Errors state what failed and the single clearest next step.
