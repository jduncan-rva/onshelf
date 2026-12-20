# OnShelf

Self-hosted home library and reading essentials tracker with first-class AI agent integration.

Homepage: [onshelf.cc](https://onshelf.cc) · License: [MIT](LICENSE)

OnShelf answers the bookstore question in under a second: **"Do we already own a copy of this at home, and have I read it?"**

One static zero-CGO Go binary serves the JSON REST API, embedded Svelte 5 PWA, SQLite (WAL + FTS5) database, local cover cache, StoryGraph CSV importer, and CLI.

## Phase 1 Features (Implemented)

- **4-layer book model:** `works` → `editions` (`isbn10`/`isbn13`/`asin`) → household `copies` (format, qty, shelf location, lent-to) → per-user `user_books` (status, quarter-star rating `0.25–5.0`, notes, tags) & timestamped `read_runs` (re-reads & time-series).
- **Bookstore Check & Barcode Scanner:** Exact ISBN match plus work-level matching (scanning a paperback in a bookstore matches an owned hardcover at home). Browser camera scanning (`BarcodeDetector` with `@zxing/browser` fallback).
- **Idempotent StoryGraph CSV Import:** Exact StoryGraph export headers, multi-range `Dates Read` split into separate `read_runs`, quarter-star ratings preserved, safe re-imports without duplicate copies or runs.
- **Metadata & Cover Cache:** Open Library → Google Books → optional Hardcover (`read:catalog`) enrichment queue, local cover image caching, and manual field overrides.
- **Quiet, Attractive Visual Views:** Cover Wall (including **Owned & Unread** physical TBR), Series gap strips (with decimal positions like `0.5` / `2.5`), Author directory, and Time-Series charts (zero gamification, zero social noise).
- **REST + OpenAPI 3.1 & CLI:** Full API under `/api/v1/` with revocable Bearer API keys (`onshelf_...`), embedded spec at `/api/v1/openapi.yaml`, and `onshelf` CLI subcommands (`serve`, `check`, `import storygraph`, `user create`, `version`).
- **Dual-theme Editorial Brand:** **Bookcloth Pine** & **Gilded Brass** on **Rag Paper** (Light) / **Midnight Cloth** (Dark), bundled variable fonts (`Figtree`, `Literata`, `JetBrains Mono`) — zero external font CDNs.

## Quickstart

```bash
make run
# Opens http://localhost:8085 (first visit prompts to create the admin account)
```

### Environment Variables

| Variable | Default | Purpose |
| --- | --- | --- |
| `ONSHELF_ADDR` | `:8085` | HTTP listen address |
| `ONSHELF_DATA_DIR` | `./data` | Directory holding `onshelf.db` and `covers/` |
| `ONSHELF_GOOGLE_BOOKS_KEY` | *(unset)* | Optional Google Books API key for fallback enrichment |
| `ONSHELF_HARDCOVER_TOKEN` | *(unset)* | Optional Hardcover `read:catalog` token for series/edition enrichment |
| `ONSHELF_DISABLE_ENRICHMENT` | `0` | Set to `1` to disable outbound background metadata lookups |
| `ONSHELF_COOKIE_SECURE` | `0` | Set to `1` when served behind HTTPS |

## Roadmap

- **Phase 2:** OAuth2/OIDC client login (Sadie IdP via `/oauth/userinfo` + PocketID/Authentik/Authelia), built-in MCP server, and periodic Audiobookshelf sync feeding audiobook `read_runs`.
- **Phase 3:** Thin Android companion app (CameraX + ML Kit barcode scanner + offline Room/SQLite bookstore cache).

## Verification

```bash
make test
```

Runs `gofmt`, `go vet ./...`, `go test -timeout 15m ./...`, `web` unit tests, `web` production build, and the `web/dist/.keep` check.
