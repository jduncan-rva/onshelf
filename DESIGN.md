# OnShelf — Architecture & Design Spec

## 1. System Boundary

Single static zero-CGO Go binary (`cmd/onshelf`) backed by embedded SQLite (`modernc.org/sqlite`, WAL + FTS5), local cover image storage (`<data_dir>/covers/`), and an embedded Svelte 5 + TypeScript + Tailwind CSS v4 PWA (`web/embed.go`).

- **Phase 1 (Current):** Local accounts (`bcrypt` + HTTP-only sessions), optional OAuth2/OIDC SSO (Sadie's OAuth server via `/oauth/userinfo`, PocketID, Authentik; see §8), Bearer API keys (`onshelf_...`), 4-layer book model, Open Library / Google Books / optional Hardcover catalog enrichment, local cover cache, idempotent StoryGraph and Goodreads CSV import, Bookstore Check & browser barcode scanner, Series gaps, Author directory, Time-Series stats (caller-scoped `available_years` (own run start/finish years of any status, date-added years, goal years, current and selected year) drive the year picker; `dnf_summary` is `{year, all_time, current_works}`: logged DNF runs by finish month for the selected year, all logged DNF runs including undated for all time, and a separate snapshot of works currently marked DNF (status changes alone log no runs); `books_by_year` stays the sparse dated-completions series the Years table joins against; `length_distribution` counts the caller's finished runs (including rereads) for the selected year and all time in short (<300 pages), medium (300–499), long (500+), and unknown order; length uses positive linked-edition pages for the same work, else positive run pages read, else positive work-edition pages ordered by edition ID, else unknown; `genre_breakdown` and `tag_breakdown` count the caller's finished runs per distinct catalog genre (shared `works.genres_json`) or private tag (`user_books.tags_json`), each attributed using the current stored labels so edits change historical attribution; a run counts once per distinct label, labels group on trimmed SQLite `lower()` (ASCII case folding only), and each scope is capped at the top 10 by count then label; the selected year requires a valid finish month while all-time includes undated and year-only completions; `rating_by_format` averages the caller's current ratings per run format over distinct rated works for the selected year and all time; `summary.owned_unread` and `summary.unowned_tbr` are present-day caller-scoped snapshots independent of `?year` (no ownership history is kept), and they are disjoint: owned-unread counts household-copied works the caller has as none or tbr, while unowned TBR counts the caller's tbr works with no household copy) with quiet personal annual reading goals, REST + OpenAPI 3.1, built-in MCP server (`/api/v1/mcp`, see §7), CLI.
- **Phase 2:** Periodic Audiobookshelf sync polling finished/in-progress audiobooks into `read_runs`.
- **Phase 3:** Thin Android companion app (CameraX + ML Kit Barcode Scanning + offline Room/SQLite mirror of owned works and TBR).

Completed audiobook listening statistics sum media durations, not measured elapsed playback time; undated completions contribute only to the all-time total.

## 2. 4-Layer Data Model

1. **`works`** — Logical book (`title`, `sort_title`, `normalized_key`, `description`, `first_published_year`, `openlibrary_work_key`, `hardcover_book_id`, `cover_path`, `genres_json`, `metadata_overrides_json`, `enrichment_status`), linked to `authors` (`work_authors`) and many-to-many `series` (`work_series` with decimal `position REAL` and `position_label TEXT`). Catalog `genres_json` is shared across the household and distinct from personal `user_books.tags_json`.
2. **`editions`** — Specific manifestation (`isbn10`, `isbn13`, `asin`, `format`, `title`, `publisher`, `published_year`, `page_count`, `duration_seconds`, `language`, `cover_path`) with partial unique indexes on non-empty identifiers.
3. **`copies`** — Household physical inventory (`work_id`, `edition_id`, `format`, `quantity`, `owner_user_id`, `lent_to`, `notes`, `acquired_at`).
4. **`user_books` + `read_runs`** — Per-user reading state (`status`: `tbr` | `reading` | `read` | `dnf` | `none`, quarter-star `rating` `0.25–5.0`, `review`, `private_notes`, `tags_json`, `date_added`) and separate timestamped `read_runs` (`status`: `reading` | `finished` | `dnf`, `started_at`, `finished_at`, `pages_read`, `duration_seconds`, `source`: `manual` | `storygraph` | `goodreads` | `audiobookshelf`, unique `source_key` per user when non-empty).

## 3. Bookstore Verdict (`CheckBook`)

`GET /api/v1/check?q=<isbn_or_title>` resolves in order:
1. If `q` parses as an ISBN-10/13, normalize both forms and look up `editions`.
2. If no local edition matches and metadata enrichment is enabled, resolve upstream to obtain `openlibrary_work_key`, `title`, and `authors`, then re-match local `works` by `openlibrary_work_key` or normalized `title + primary_author`.
3. Otherwise search `works_fts` and return the strongest match (or multiple matches for selection).
4. Only works with a household copy, a caller-owned `user_books` row (including `none`), a caller read run, or a caller Up Next entry are visible. Hidden catalog matches are treated like misses; add/import still use the shared catalog for deduplication. Compute verdict: `owned_unread` | `owned_reading` | `owned_read` | `not_owned_tbr` | `not_owned_read` | `not_in_library`, including household copies, current user's reading state & runs, other household members' read/unread summaries (top-level `household_activity`, only for household-owned works), and optional upstream `candidate` ready for 1-tap add.

### Offline browser check

In a secure context (HTTPS or localhost), the production PWA can cache its static shell for offline access. API responses are not HTTP-cached. The browser explicitly syncs `GET /api/v1/offline-snapshot` (`Cache-Control: no-store`, cookie session only; no Bearer fallback). The response contains the caller's ID, exact server-side session expiry and sync time (Unix milliseconds), and all visible works. Each entry contains ID, title, author/series refs, shared copy total, caller status, all known edition ISBNs, and the same verdict/headline as the online check. No ratings, reviews, notes, tags, read runs, household member summaries, or covers are included.

Offline access is read-only Scan & Check, not a new authenticated session. The browser retains a single previously synchronized user's snapshot, bound to its original session expiry, and clears it on local sign-out, expiry, account switch or observed online authentication rejection. Remote revocation cannot be observed without connectivity. Results describe cached data as of the last successful sync; even an exact match may be stale, and a miss cannot establish the book is not owned (unknown editions and upstream work matching are unavailable). No offline login or queued writes.

## 4. Metadata Enrichment & Cover Cache

Lookup order:
1. **Open Library** (free, no key): ISBN endpoint → Work endpoint → Author lookup → Cover archive.
2. **Google Books** fallback (uses `ONSHELF_GOOGLE_BOOKS_KEY` if set).
3. **Hardcover catalog** (optional, uses `ONSHELF_HARDCOVER_TOKEN` GraphQL `read:catalog` for series/position/covers when configured).

Cover images download asynchronously into `<data_dir>/covers/<work_id>.<ext>`, validating MIME type (`jpeg`, `png`, `webp`) and capping size at 5 MB. Fields listed in `metadata_overrides_json` are never overwritten by background enrichment. Enrichment also populates cleaned catalog `genres_json` (Open Library `subjects`, Google Books `categories`, or Hardcover `cached_tags` `Genre`, preferring Hardcover when non-empty) unless `genres` is locked in `metadata_overrides_json`. Existing works are not automatically backfilled; refresh per work via `POST /api/v1/works/{id}/enrich`.

## 5. Idempotent CSV Import

Matches exact StoryGraph headers (`Title`, `Authors` (legacy `Author` accepted), `Contributors`, `ISBN/UID`, `Format`, `Read Status`, `Date Added`, `Last Date Read`, `Dates Read`, `Read Count`, `Moods`, `Pace`, `Star Rating`, `Review`, `Tags`, `Owned?`), strips UTF-8 BOM, splits multi-range `Dates Read` into deterministic `read_runs` (`source='storygraph'`, `source_key`), creates a household `copy` when `Owned?` is truthy only if no household copy already exists for that work (unknown, ebook and audiobook copy formats fall back to paperback), preserves quarter-star ratings (`0.25`), and queues new works for enrichment.

CSV input is capped at 25 MiB before any import writes. REST applies the same cap to the entire request body (including multipart framing), returning HTTP 413 for oversized uploads.

### Export

`GET /api/v1/export/storygraph` (CLI `onshelf export storygraph`) writes a UTF-8 BOM StoryGraph CSV with the real export headers (`Authors`, `Contributors`, ... `Owned?`) so it round-trips through the importer. It is lossy by design: a DNF run with both dates re-imports as finished, and series and copy details are dropped. `GET /api/v1/export/json` (CLI `onshelf export json`) is the lossless format: `{format:"onshelf-backup", version:1, exported_at, user:{id,email,display_name}, works:[WorkDetail]}` including series positions, editions, copies, the caller's `user_book` (with `private_notes`) and all caller runs. Both export only works visible to the caller (household copy, caller `user_books`, caller `read_runs`, or caller Up Next entry) and never other users' personal state, credentials, sessions, or API keys; the CSV never includes `private_notes`. JSON restore is not implemented.

Goodreads exports are accepted via `POST /api/v1/import/goodreads` and `onshelf import goodreads --user <email> <file.csv>`. Missing reading dates stay unknown, and Owned Copies is a non-destructive household minimum. Re-importing is non-destructive and reconciles the caller's Goodreads finished runs against each row's `Date Read` and `Read Count`: exact repeats are idempotent, a newly known or corrected date with an unchanged count updates an existing Goodreads run in place (retaining its ID), count growth adds only the deficit while preserving older dates, and blank dates or smaller counts never clear known dates or prune prior history.

## 6. REST API & OpenAPI 3.1

Served under `/api/v1/` with session cookie or `Authorization: Bearer onshelf_...` API key. Spec embedded and served at `GET /api/v1/openapi.yaml`.

- Auth: `GET /auth/status`, `POST /auth/setup`, `POST /auth/login`, `POST /auth/logout`, `GET /auth/sso/start`, `GET /auth/sso/callback`, `GET /auth/me`, `GET/POST /api-keys`, `DELETE /api-keys/{id}`, `GET/POST /users` (admin).
- Books: `GET /check`, `GET /lookup`, `GET/POST /works`, `GET/PATCH/DELETE /works/{id}`, `POST /works/{id}/enrich`, `POST /works/{id}/copies`, `PATCH/DELETE /copies/{id}`, `PUT /works/{id}/user-state`, `POST /works/{id}/read-runs`, `PATCH/DELETE /read-runs/{id}`.
- Browse & Data: `GET /authors`, `GET /genres`, `GET /series`, `GET /series/{id}`, `GET /stats` (`available_years`: the caller's newest-first years from run start/finish dates, `date_added` and goals plus current/selected year; exact-year and valid-month dates qualify, but year-only history is not counted in `books_by_year`; non-four-digit `year` is 400), `PUT /goals/{year}`, `DELETE /goals/{year}`, `POST /import/storygraph`, `POST /import/goodreads`, `GET /export/storygraph`, `GET /export/json`, `GET /covers/{work_id}`, `GET /health`, `GET /openapi.yaml`. (`GET /works` supports `?genre=` for shared catalog genres alongside `?tag=` for private tags.)

## 7. MCP Server (Streamable HTTP)

`POST /api/v1/mcp` serves the Model Context Protocol on the same listener and in the same binary as the REST API.

- **Transport:** Stateless Streamable HTTP with JSON responses (no SSE streams, no `Mcp-Session-Id`). `GET` and `DELETE` return `405` after authentication. Request bodies are capped at 2 MiB.
- **Cross-origin protection:** Requests carrying a cross-origin `Origin` / `Sec-Fetch-Site` are rejected with `403`. Native MCP clients omit `Origin` and are unaffected.
- **Auth:** Bearer API key only (`Authorization: Bearer onshelf_...`). Session cookies are rejected, there is no OAuth flow, and missing, invalid, or revoked keys get `401` with `WWW-Authenticate: Bearer`. Revoking a key in Settings takes effect on the next request.
- **Tools (10):** `check_book`, `search_library`, `get_work`, `set_reading_status`, `mark_copy_owned`, `log_read_run`, `get_up_next`, `add_to_up_next`, `remove_from_up_next`, `reorder_up_next`. Each mirrors an existing REST operation and is documented in README.md.
- **Privacy & household boundaries:** Tools run as the key's owner, and no tool accepts a user ID. Personal state (`user_books`, `read_runs`, ratings, reviews, private notes) is read and written only for the caller. `search_library` and `get_work` show only household-owned or personally tracked works, just like REST library, author, series and stats views. Only `check_book` exposes other members' activity as read/unread summaries for household-owned works; `get_work` never exposes household activity. `mark_copy_owned` adds household `copies` attributed to the caller and never edits other members' copies. Status, copy, and run tools only act on existing `works` (they never create catalog works).
- **Errors:** Invalid arguments, unknown work IDs, and library failures are tool results with `isError: true`. Unknown tools are JSON-RPC errors.
- **Parity with REST:** The MCP tools call the same library layer as the REST handlers, so verdicts, validation, and privacy rules match `GET /api/v1/check`, `GET /api/v1/works`, and the `/works/{id}` user-state and read-run routes.
- **Discovery:** Settings → API Keys shows the endpoint URL and a copyable MCP connection snippet alongside key management and the OpenAPI 3.1 link (`GET /api/v1/openapi.yaml`).

## 8. Authentication & Single Sign-On

- **Local bootstrap first:** The initial `admin` account is always created locally via `POST /api/v1/auth/setup`. While zero users exist, `GET /api/v1/auth/status` reports `sso_enabled: false` and `sso_label: ""`, and SSO endpoints reject attempts (`setup_required`). Local password login and Bearer API keys remain active when SSO is enabled.
- **Single optional provider:** Configured via `ONSHELF_SSO_*` in either OIDC discovery mode (`ONSHELF_SSO_ISSUER_URL`) or explicit HTTPS OAuth2 mode (`AUTH_URL`, `TOKEN_URL`, `USERINFO_URL`, `NAMESPACE`). Partial or conflicting config fails startup; provider HTTP calls enforce HTTPS, timeouts, response size limits, and no redirects.
- **PKCE & browser binding:** `GET /api/v1/auth/sso/start` creates a single-use attempt (state, S256 PKCE verifier, OIDC nonce in discovery mode, 10-minute TTL, bounded in-memory store) bound to the browser with an HttpOnly `SameSite=Lax` `onshelf_sso` cookie. `GET /api/v1/auth/sso/callback` consumes the attempt once, exchanges the code, verifies the ID token (discovery mode), and reads `sub`, verified `email`, `name`, and optional `role` from UserInfo.
- **Operator label:** `ONSHELF_SSO_LABEL` (trimmed, up to 64 characters, no control characters; defaults to `"SSO"`) is returned by `GET /api/v1/auth/status` as `sso_label` when `sso_enabled` is `true` (and `""` otherwise) for the auth screen's SSO button.
- **Browser error redirects (`sso_error`):** Failures on `/auth/sso/start` and `/auth/sso/callback` never render JSON or expose provider payloads, codes, or tokens; they log details server-side, set `Cache-Control: no-store`, clear `onshelf_sso` on callback, create no session, and redirect (`303`) to `/?sso_error=<code>` with one of: `cancelled`, `expired`, `provider`, `rejected`, `not_permitted`, `setup_required`, `disabled`, `busy`, or `failed`.
- **Linking & provisioning policy:** Linked identities match on `(provider_namespace, sub)` alone. By default (`ALLOW_EMAIL_LINKING=0`, `ALLOW_PROVISIONING=0`), only pre-linked identities can sign in. `ALLOW_EMAIL_LINKING=1` links a first-time identity to an existing account by verified email without altering its password, role, or data; `ALLOW_PROVISIONING=1` creates a passwordless `member` account (or `admin` only when `TRUST_ADMIN_ROLE=1` and the provider claims `role: admin`).

## Personal Up Next queue

Each user has an ordered `user_up_next` queue of visible owned or unowned works. Positions are contiguous and one-based; reordering preserves the original addition timestamp. Queue membership grants visibility only to that user, and only their own `up_next_position` is returned. Starting, finishing, or abandoning a read removes the entry, including manual read runs and changed Audiobookshelf runs; historical CSV-imported read runs preserve queued entries when the imported current status still permits queuing (`tbr`/`none`), while imported `read`/`reading`/`dnf` status removes them; unchanged syncs preserve re-read queues. Deleting a work referenced by another user’s queue conflicts. REST exposes GET/POST `/api/v1/up-next`, PUT `/api/v1/up-next/order`, and DELETE `/api/v1/up-next/{work_id}`; the four MCP queue tools mirror these operations.
