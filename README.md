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
| `ONSHELF_DATA_DIR` | `./data` | Directory holding `onshelf.db`, `audiobookshelf.key`, and `covers/` |
| `ONSHELF_AUDIOBOOKSHELF_URLS` | *(unset / disabled)* | Comma-separated allowlist of approved Audiobookshelf `http://` or `https://` base URLs (with optional reverse-proxy path prefix); empty disables outbound connector requests |
| `ONSHELF_GOOGLE_BOOKS_KEY` | *(unset)* | Optional Google Books API key for fallback enrichment |
| `ONSHELF_HARDCOVER_TOKEN` | *(unset)* | Optional Hardcover `read:catalog` token for series/edition enrichment |
| `ONSHELF_DISABLE_ENRICHMENT` | `0` | Set to `1` to disable outbound background metadata lookups |
| `ONSHELF_COOKIE_SECURE` | `0` | Set to `1` when served behind HTTPS |

## Audiobookshelf Connector

Each household member can link a personal Audiobookshelf account over the authenticated REST API:

- `GET /api/v1/audiobookshelf` — inspect `{linked, server_url, allowed_server_urls, last_sync_at, last_error}`
- `PUT /api/v1/audiobookshelf` — save `{"server_url": "...", "token": "..."}` (encrypted at rest, never echoed back; resets sync status when credentials change)
- `POST /api/v1/audiobookshelf/test` — probe `GET /api/me` with no request body and without importing
- `POST /api/v1/audiobookshelf/sync` — run an immediate sync pass with no request body
- `DELETE /api/v1/audiobookshelf` — delete stored credentials while retaining already-imported works and audiobook `read_runs`

### Trust Boundary & Networking

Because the production Podman Quadlet runs with host networking (`Network=host`), outbound Audiobookshelf requests are disabled by default and permitted only to exact canonical base URLs listed in `ONSHELF_AUDIOBOOKSHELF_URLS` (including any reverse-proxy path prefix, e.g. `https://media.example.com/audiobookshelf`). Userinfo, query strings, fragments, and HTTP redirects are refused on every request. Plain `http://` is supported for trusted LAN / self-hosted instances, though `https://` is preferred whenever traffic crosses untrusted networks.

### Encryption Key & Data Directory Protection

Saved Audiobookshelf tokens are encrypted with AES-256-GCM (using the OnShelf `user_id` as associated data and a fresh random nonce per write) under a 32-byte key stored at `$ONSHELF_DATA_DIR/audiobookshelf.key` (`0600`). Restrict filesystem access to `$ONSHELF_DATA_DIR` and back up `audiobookshelf.key` separately from `onshelf.db` backups. If encrypted credentials exist in SQLite and `audiobookshelf.key` is missing or corrupt, OnShelf fails loudly on startup rather than silently regenerating a new key over saved credentials.

### Polling Interval & Snapshot Semantics

Linked accounts are polled on server startup and on a fixed **15-minute** interval (or on demand via `POST /api/v1/audiobookshelf/sync`). Sync reads Audiobookshelf's `GET /api/me` (`mediaProgress`) and `GET /api/items/{id}` endpoints, which expose a **current per-item listening snapshot** rather than multi-reread playback history. Podcast episodes, ebook-only items, and unstarted items are ignored; in-progress and finished audiobooks (even if hidden from continue-listening) match catalog works in order (`ISBN` → `ASIN` → normalized `Title + Author`) and idempotently update the caller's audiobook `read_runs` and reading status without creating physical household copies or deleting runs.

## Roadmap

- **Phase 2:** OAuth2/OIDC client login (Sadie IdP via `/oauth/userinfo` + PocketID/Authentik/Authelia), built-in MCP server, and Audiobookshelf Settings UI controls.
- **Phase 3:** Thin Android companion app (CameraX + ML Kit barcode scanner + offline Room/SQLite bookstore cache).

## Verification

```bash
make test
```

Runs `gofmt`, `go vet ./...`, `go test -timeout 15m ./...`, `web` unit tests, `web` production build, and the `web/dist/.keep` check.
