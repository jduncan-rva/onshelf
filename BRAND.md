# OnShelf — Brand Identity & Visual Standards

Companion to [UX.md](UX.md). Defines how **OnShelf** looks, reads, and sounds across the Svelte 5 Web UI, future Android companion app, CLI, and `onshelf.cc` documentation.

---

## 1. Identity & The Mark

- **Name:** **OnShelf** in UI chrome, page titles, manifests, and docs; `onshelf` for repo, binary, CLI, and Go packages.
- **The Mark (Option C — Circular Shelf Seal):** A bold circular **Bookcloth Pine** `O` ring crossed across the lower interior by a crisp horizontal shelf bar, holding two upright book spines and one gently leaning spine seated flush on the shelf, accented below the shelf with a notched **Gilded Brass** bookmark ribbon tab.
- **Personality:**
  1. **Quiet & archival** — lets book covers provide the color; chrome stays recessed and calm.
  2. **Practical & direct** — leads with the ownership/read verdict (*"Owned · Living Room · On your TBR"*).
  3. **Physical & tactile** — evokes clothbound hardcovers, rag paper, and stamped ownership plates.

---

## 2. Color System — Bookcloth Pine & Gilded Brass

Never use cold blue-grays (`slate`/`zinc`) or pure `#000000` / `#FFFFFF` glare.

### Light Neutrals — Rag Paper (OKLCH Hue `84°`)

| Token | OKLCH | Role |
|---|---|---|
| `paper-50` | `oklch(0.982 0.006 84)` | Primary light canvas (Rag Paper) |
| `paper-100` | `oklch(0.955 0.008 84)` | Elevated panel / sidebar |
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
| `cloth-900` | `oklch(0.205 0.012 175)` | Elevated card / sidebar |
| `cloth-850` | `oklch(0.255 0.013 175)` | Hover surface / raised tile |
| `cloth-800` | `oklch(0.315 0.014 175)` | Dark border / input frame |
| `cloth-600` | `oklch(0.520 0.013 160)` | Muted ink on dark |
| `cloth-400` | `oklch(0.710 0.011 100)` | Secondary ink on dark |
| `cloth-200` | `oklch(0.900 0.010 86)` | Primary ink on dark (warm ivory) |

### Primary Brand Accent — Bookcloth Pine (OKLCH Hue `160°`)

| Token | OKLCH | Role |
|---|---|---|
| `pine-50` | `oklch(0.960 0.018 160)` | Light subtle tint |
| `pine-100` | `oklch(0.915 0.036 160)` | Light badge fill / nav wash |
| `pine-200` | `oklch(0.835 0.060 160)` | Light focus ring / border tint |
| `pine-300` | `oklch(0.730 0.088 160)` | Dark accent text |
| `pine-400` | `oklch(0.640 0.115 160)` | **Dark primary action fill** |
| `pine-500` | `oklch(0.540 0.112 160)` | Mid brand pine |
| `pine-600` | `oklch(0.460 0.105 160)` | **Light primary action fill** (`#1D5441` anchor) |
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

---

## 3. Typography (Self-Contained, Zero External CDNs)

Bundled directly into the Vite build as variable `.woff2` fonts via `@fontsource-variable/*`:

| Role | Typeface | Where Used |
|---|---|---|
| **UI Sans** | `Figtree Variable` | Navigation, buttons, forms, filters, stats controls |
| **Editorial Serif** | `Literata Variable` | Book titles, authors, synopses, fallback clothbound covers, reviews/notes |
| **Monospace** | `JetBrains Mono Variable` | ISBN-10/13, ASIN, series positions (`#2.5`), dates, telemetry counts, CLI/API output |

Use `tabular-nums` on counts, years, ratings, ISBNs, and chart axes.

---

## 4. Iconography

- **Heroicons Outline idiom:** `24×24` viewBox, `1.5px` stroke, round caps and joins.
- Never use emoji as primary navigation or action icons.
- Never use AI sparkle (`✨`) icons, neon glows, or purple-blue gradients.

---

## 5. Voice & Microcopy

- Short imperative buttons (`Save`, `Add copy`, `Check ISBN`, `Import CSV`, `Revoke`).
- Verdict headlines read plainly:
  - *"Owned · Reading"* / *"Owned · Unread (TBR)"* / *"Owned · Read"*
  - *"Not owned · On your TBR"* / *"Not owned · Already read"*
  - *"Not in your library"*
- Errors state what failed and the single clearest next step.
