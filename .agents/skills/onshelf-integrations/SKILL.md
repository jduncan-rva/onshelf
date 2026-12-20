---
name: onshelf-integrations
description: Modify OnShelf external integrations, importers, or SSO: metadata enrichment (internal/metadata/), StoryGraph CSV import (internal/importer/), OAuth2/OIDC SSO (internal/auth/sso_*, internal/api/sso.go), or Audiobookshelf sync (internal/audiobookshelf/, internal/api/audiobookshelf.go). Use whenever touching external HTTP clients, encrypted connector credentials, importers, or SSO flows.
---

# OnShelf Integrations, Importers & SSO

## Metadata Enrichment & Cover Cache (`internal/metadata/`)

- Lookup order: Open Library → Google Books (if key set) → Hardcover `read:catalog` (if token set).
- Respect `metadata_overrides_json`: background enrichment must never overwrite manually edited fields.
- Download covers into `<data_dir>/covers/` after validating MIME type (`jpeg`, `png`, `webp`) and enforcing the 5 MB size cap. Keep outbound HTTP timeouts and `io.LimitReader` bounds intact.

## StoryGraph CSV Import (`internal/importer/`)

- Strip UTF-8 BOM, match exact StoryGraph headers, preserve quarter-star (`0.25`) ratings, and split multi-range `Dates Read` into deterministic `read_runs` (`source='storygraph'`, unique `source_key`).
- Re-importing the same CSV must be strictly idempotent—never duplicate works, physical copies, or read runs.

## OAuth2 / OIDC SSO (`internal/auth/sso_*.go`, `internal/api/sso.go`, `cmd/onshelf/sso.go`)

- Local `admin` bootstrap always comes first; while zero users exist, report `sso_enabled: false` and reject SSO endpoints (`setup_required`).
- Fail startup on partial or conflicting `ONSHELF_SSO_*` configuration.
- Enforce HTTPS, timeouts, bounded response reads, and no redirects on provider calls; bind single-use PKCE/state/nonce attempts to an HttpOnly `SameSite=Lax` cookie.
- On start/callback failure, log details server-side, clear the SSO cookie on callback, create no session, set `Cache-Control: no-store`, and `303` redirect to `/?sso_error=<code>` without exposing provider payloads or tokens.

## Audiobookshelf Sync (`internal/audiobookshelf/`, `internal/library/audiobookshelf.go`, `internal/api/audiobookshelf.go`)

- Encrypt per-user tokens at rest with AES-256-GCM (`<data_dir>/audiobookshelf.key`); fail explicitly if saved connections exist while the key is missing or corrupt.
- Never return plaintext or ciphertext tokens in API responses or logs; wrap client-facing errors via `SafeError`.
- Enforce configured server URL allowlists and safe outbound HTTP bounds. Keep polling idempotent via deterministic `source='audiobookshelf'` `source_key` values; upstream outages or auth errors must fail cleanly without erasing prior reading history.

## Testing & Verification

- Mock external HTTP endpoints with `httptest.NewServer`; never depend on live internet calls.
- Keep tests that mutate `t.Setenv` or process globals serial (no `t.Parallel()`).
- Run `make test-go`.
