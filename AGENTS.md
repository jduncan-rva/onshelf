# AGENTS.md

**OnShelf** (`onshelf`) is an open-source, self-hosted home library and reading essentials tracker built as one static Go + Svelte 5 binary.

| Path | Role |
| :--- | :--- |
| `cmd/onshelf/` | Single binary entrypoint (`serve`, `check`, `import storygraph`, `user create|set-password`, `version`) |
| `internal/version/` | Build-time version/commit/timestamp metadata |
| `internal/db/` | Embedded `modernc.org/sqlite` WAL database, append-only `migrations/*.sql`, `NewID`, `FTSQuery` |
| `internal/auth/` | Local bcrypt accounts, HTTP-only sessions, SHA-256 Bearer API keys (`onshelf_...`), optional OAuth2/OIDC SSO, role checks |
| `internal/metadata/` | Pluggable ISBN/work lookup (Open Library, Google Books, optional Hardcover `read:catalog`), local cover cache, background enrichment worker |
| `internal/library/` | 4-layer book store (`works`, `editions`, `copies`, `user_books`, `read_runs`), `series` gap detection, ISBN normalization, `CheckBook` verdict, time-series stats, FTS5 sync |
| `internal/importer/` | Idempotent StoryGraph CSV importer |
| `internal/discover/` | Discover worker (`RunOnce`, driven by the tenant coordinator pass and the `api.WithWorkerWake` request-context wake hook): per-user LLM suggestions verified against Open Library search, cached per user in SQLite, refreshed when due and on demand |
| `internal/audiobookshelf/` | Per-user encrypted Audiobookshelf connector and idempotent periodic sync |
| `internal/api/` | JSON REST API (`/api/v1/`), built-in stateless MCP server (`/api/v1/mcp`), embedded OpenAPI 3.1 spec, cover serving, embedded SPA fallback |
| `web/` | Svelte 5 + TypeScript + Tailwind CSS v4 SPA embedded via `web/embed.go` |
| `site/` | Independent static `onshelf.cc` site (`site/public/`) and nested Go checker module (`site/tools/sitecheck/`) |
| `deploy/` | `Containerfile`, the dev rootful Podman Quadlet (`onshelf-dev.container`), build/release scripts (`build-stamp.sh`, `build-image.sh`, `build-binaries.sh`, `publish-ghcr.sh`, `publish-github-release.sh`), and `examples/` operator templates (generic `onshelf.container`, compose, systemd, PaaS) |

Canonical specs: [`BRAND.md`](BRAND.md), [`UX.md`](UX.md), [`DESIGN.md`](DESIGN.md).

## Documentation Ownership

Three documentation tiers, each with one owner. Do not duplicate content across tiers.

- **`README.md` — human GitHub front door only.** Concise: what OnShelf is, top-level capabilities, and quickstart. Update it only when top-level capabilities or the quickstart materially change. Never add contract, API, or spec prose to it.
- **`site/` (`onshelf.cc`) — human user and operator docs.** Guides for using and running OnShelf. Put how-to and operations material here, not in `README.md`.
- **`DESIGN.md`, `UX.md`, `BRAND.md` — internal engineering, UX, and visual specs.** Authoritative for design, interaction, and visual rules. `site/` and `README.md` link to them rather than restating them.

Contract surfaces (REST routes in `internal/api/openapi.yaml`, MCP tools, CLI behavior) are documented in code and the OpenAPI spec, and must stay aligned with the canonical specs above.

## Engineering Standards

- **Zero-CGO dependency discipline:** Keep `CGO_ENABLED=0` compatibility intact (`modernc.org/sqlite`, standard library first).
- **Simple design & fail loudly:** Every element earns its keep. One implementation per behavior, never two; avoid speculative abstractions, duplicate helpers, or dead knobs. Fail loudly with clear error context—never swallow errors or fall back silently.
- **Privacy & scope boundaries:** Catalog `works`/`editions`/`series` are shared; manual copies belong to their owner, managed Audiobookshelf copies to each observing account, and ownerless legacy copies confer no ownership. Personal `user_books` (`reflection`, `impression`, ratings, status), `read_runs`, and Audiobookshelf credentials belong to each user; the UI surfaces four reading states (`tbr`/`reading`/`read`/`dnf`) with `none` as unlabeled internal unset, and leaving TBR goes only through the confirmed atomic `POST /api/v1/works/{id}/leave-tbr` / MCP `leave_tbr` (removes just the caller's confirmed manual print copies, drops an emptied personal entry and its Up Next slot); other users' states are surfaced only as minimal owner name, formats and read/unread summaries inside `CheckBook`.
- **Contract & doc parity:** Keep REST routes, `internal/api/openapi.yaml`, MCP tools, CLI behavior, and the canonical specs (`DESIGN.md`, `UX.md`, `BRAND.md`) aligned in the same change. `README.md` is not a canonical spec; see Documentation Ownership.
- **Go test parallelism & fixtures:** Place `t.Parallel()` at the entry of isolated top-level `Test*` functions. Give each test its own `t.TempDir()`, file-backed SQLite (never `db.Open(":memory:")`), and clean `t.Cleanup` teardown order. Do not parallelize tests mutating process-global state.
- **Embedded assets invariant:** Keep `web/dist/.keep` tracked in git so `go build` / `go test` compile `web/embed.go` without running Vite first.

## Engineer Pre-Submit

- Before running any Go tests, including focused `go test -run ...` runs, execute `make fmt-check`. It runs `gofmt -l` over the repo and fails on unformatted Go files (fix with `gofmt -w`) before tests start.
- The existing full Go gate is `make test-go`: it runs `fmt-check`, `go vet ./...`, and `go test ./...`. Use it before reporting Go changes done. `make test` additionally runs the web tests and build, so it is not required for Go-only changes.
