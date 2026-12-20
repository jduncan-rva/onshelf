# OnShelf — Architecture & Design Spec

## 1. System Boundary

Single static zero-CGO Go binary (`cmd/onshelf`) backed by embedded SQLite (`modernc.org/sqlite`, WAL + FTS5), local cover image storage (`<data_dir>/covers/`), and an embedded Svelte 5 + TypeScript + Tailwind CSS v4 PWA (`web/embed.go`).

- **Phase 1 (Current):** Local accounts (`bcrypt` + HTTP-only sessions) + Bearer API keys (`onshelf_...`), 4-layer book model, Open Library / Google Books / optional Hardcover catalog enrichment, local cover cache, idempotent StoryGraph CSV import, Bookstore Check & browser barcode scanner, Series gaps, Author directory, Time-Series stats, REST + OpenAPI 3.1, built-in MCP server (`/api/v1/mcp`, see §7), CLI.
- **Phase 2:** Generic OAuth2/OIDC client (connecting to Sadie's OAuth server via `/oauth/userinfo`, or PocketID/Authentik/Authelia) and periodic Audiobookshelf sync polling finished/in-progress audiobooks into `read_runs`.
- **Phase 3:** Thin Android companion app (CameraX + ML Kit Barcode Scanning + offline Room/SQLite mirror of owned works and TBR).

## 2. 4-Layer Data Model

1. **`works`** — Logical book (`title`, `sort_title`, `normalized_key`, `description`, `first_published_year`, `openlibrary_work_key`, `hardcover_book_id`, `cover_path`, `metadata_overrides_json`, `enrichment_status`), linked to `authors` (`work_authors`) and many-to-many `series` (`work_series` with decimal `position REAL` and `position_label TEXT`).
2. **`editions`** — Specific manifestation (`isbn10`, `isbn13`, `asin`, `format`, `title`, `publisher`, `published_year`, `page_count`, `duration_seconds`, `language`, `cover_path`) with partial unique indexes on non-empty identifiers.
3. **`copies`** — Household physical inventory (`work_id`, `edition_id`, `format`, `quantity`, `shelf_location`, `owner_user_id`, `lent_to`, `notes`, `acquired_at`).
4. **`user_books` + `read_runs`** — Per-user reading state (`status`: `tbr` | `reading` | `read` | `dnf` | `none`, quarter-star `rating` `0.25–5.0`, `review`, `private_notes`, `tags_json`, `date_added`) and separate timestamped `read_runs` (`status`: `reading` | `finished` | `dnf`, `started_at`, `finished_at`, `pages_read`, `duration_seconds`, `source`: `manual` | `storygraph` | `audiobookshelf`, unique `source_key` per user when non-empty).

## 3. Bookstore Verdict (`CheckBook`)

`GET /api/v1/check?q=<isbn_or_title>` resolves in order:
1. If `q` parses as an ISBN-10/13, normalize both forms and look up `editions`.
2. If no local edition matches and metadata enrichment is enabled, resolve upstream to obtain `openlibrary_work_key`, `title`, and `authors`, then re-match local `works` by `openlibrary_work_key` or normalized `title + primary_author`.
3. Otherwise search `works_fts` and return the strongest match (or multiple matches for selection).
4. Compute verdict: `owned_unread` | `owned_reading` | `owned_read` | `not_owned_tbr` | `not_owned_read` | `not_in_library`, including household copies, current user's reading state & runs, other household members' compact read summaries, and optional upstream `candidate` ready for 1-tap add.

## 4. Metadata Enrichment & Cover Cache

Lookup order:
1. **Open Library** (free, no key): ISBN endpoint → Work endpoint → Author lookup → Cover archive.
2. **Google Books** fallback (uses `ONSHELF_GOOGLE_BOOKS_KEY` if set).
3. **Hardcover catalog** (optional, uses `ONSHELF_HARDCOVER_TOKEN` GraphQL `read:catalog` for series/position/covers when configured).

Cover images download asynchronously into `<data_dir>/covers/<work_id>.<ext>`, validating MIME type (`jpeg`, `png`, `webp`) and capping size at 5 MB. Fields listed in `metadata_overrides_json` are never overwritten by background enrichment.

## 5. Idempotent StoryGraph CSV Import

Matches exact StoryGraph headers (`Title`, `Author`, `Contributors`, `ISBN/UID`, `Format`, `Read Status`, `Date Added`, `Last Date Read`, `Dates Read`, `Read Count`, `Moods`, `Pace`, `Star Rating`, `Review`, `Tags`, `Owned?`), strips UTF-8 BOM, splits multi-range `Dates Read` into deterministic `read_runs` (`source='storygraph'`, `source_key`), creates a household `copy` when `Owned?` is truthy only if no imported copy already exists for that work, preserves quarter-star ratings (`0.25`), and queues new works for enrichment.

## 6. REST API & OpenAPI 3.1

Served under `/api/v1/` with session cookie or `Authorization: Bearer onshelf_...` API key. Spec embedded and served at `GET /api/v1/openapi.yaml`.

- Auth: `GET /auth/status`, `POST /auth/setup`, `POST /auth/login`, `POST /auth/logout`, `GET /auth/me`, `GET/POST /api-keys`, `DELETE /api-keys/{id}`, `GET/POST /users` (admin).
- Books: `GET /check`, `GET /lookup`, `GET/POST /works`, `GET/PATCH/DELETE /works/{id}`, `POST /works/{id}/enrich`, `POST /works/{id}/copies`, `PATCH/DELETE /copies/{id}`, `PUT /works/{id}/user-state`, `POST /works/{id}/read-runs`, `PATCH/DELETE /read-runs/{id}`.
- Browse & Data: `GET /authors`, `GET /series`, `GET /series/{id}`, `GET /stats`, `POST /import/storygraph`, `GET /covers/{work_id}`, `GET /health`, `GET /openapi.yaml`.

## 7. MCP Server (Streamable HTTP)

`POST /api/v1/mcp` serves the Model Context Protocol on the same listener and in the same binary as the REST API.

- **Transport:** Stateless Streamable HTTP with JSON responses (no SSE streams, no `Mcp-Session-Id`). `GET` and `DELETE` return `405` after authentication. Request bodies are capped at 2 MiB.
- **Cross-origin protection:** Requests carrying a cross-origin `Origin` / `Sec-Fetch-Site` are rejected with `403`. Native MCP clients omit `Origin` and are unaffected.
- **Auth:** Bearer API key only (`Authorization: Bearer onshelf_...`). Session cookies are rejected, there is no OAuth flow, and missing, invalid, or revoked keys get `401` with `WWW-Authenticate: Bearer`. Revoking a key in Settings takes effect on the next request.
- **Tools (6):** `check_book`, `search_library`, `get_work`, `set_reading_status`, `mark_copy_owned`, `log_read_run`. Each mirrors an existing REST operation and is documented in README.md.
- **Privacy & household boundaries:** Tools run as the key's owner, and no tool accepts a user ID. Personal state (`user_books`, `read_runs`, ratings, reviews, private notes) is read and written only for the caller. `check_book` and `get_work` expose other members' activity only as minimal read/unread summaries, and `get_work` omits it entirely. `mark_copy_owned` adds household `copies` attributed to the caller and never edits other members' copies. Status, copy, and run tools only act on existing `works` (they never create catalog works).
- **Errors:** Invalid arguments, unknown work IDs, and library failures are tool results with `isError: true`. Unknown tools are JSON-RPC errors.
- **Parity with REST:** The MCP tools call the same library layer as the REST handlers, so verdicts, validation, and privacy rules match `GET /api/v1/check`, `GET /api/v1/works`, and the `/works/{id}` user-state and read-run routes.
- **Discovery:** Settings → API Keys shows the endpoint URL and a copyable MCP connection snippet alongside key management and the OpenAPI 3.1 link (`GET /api/v1/openapi.yaml`).