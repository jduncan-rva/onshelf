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
- **REST + OpenAPI 3.1, MCP & CLI:** Full API under `/api/v1/` with revocable Bearer API keys (`onshelf_...`), embedded spec at `/api/v1/openapi.yaml`, a built-in MCP server at `/api/v1/mcp` for AI agents (six user-scoped tools), and `onshelf` CLI subcommands (`serve`, `check`, `import storygraph`, `user create`, `version`).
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

### Single Sign-On (optional)

OnShelf can sign users in through **one** external OAuth2/OIDC provider using the authorization code flow with PKCE (S256). SSO is disabled unless `ONSHELF_SSO_*` variables are set; a partial, conflicting or invalid configuration stops `onshelf serve` at startup with an error. Local password login and API keys keep working either way.

| Variable | Default | Purpose |
| --- | --- | --- |
| `ONSHELF_SSO_CLIENT_ID` | *(unset)* | OAuth2 client ID registered with the provider (required) |
| `ONSHELF_SSO_CLIENT_SECRET` | *(unset)* | OAuth2 client secret (required) |
| `ONSHELF_SSO_REDIRECT_URL` | *(unset)* | Absolute public URL of this server ending in `/api/v1/auth/sso/callback` (required); register exactly this value as the redirect URI at the provider |
| `ONSHELF_SSO_ISSUER_URL` | *(unset)* | **Discovery mode:** HTTPS OIDC issuer; endpoints and signing keys come from `/.well-known/openid-configuration` |
| `ONSHELF_SSO_AUTH_URL`, `ONSHELF_SSO_TOKEN_URL`, `ONSHELF_SSO_USERINFO_URL` | *(unset)* | **Explicit mode:** HTTPS authorization, token and UserInfo endpoints of a trusted plain OAuth2 provider (all three required) |
| `ONSHELF_SSO_NAMESPACE` | *(unset)* | **Explicit mode:** stable name for this provider's identities (required). Changing it later orphans existing links |
| `ONSHELF_SSO_SCOPES` | `openid profile email` | Space-separated scopes to request; discovery mode must include `openid` |
| `ONSHELF_SSO_ALLOW_EMAIL_LINKING` | `0` | Set to `1` to let a first-time SSO identity sign in as the existing local account with the same verified email |
| `ONSHELF_SSO_ALLOW_PROVISIONING` | `0` | Set to `1` to create a new member account for a first-time SSO identity with no matching local account |
| `ONSHELF_SSO_TRUST_ADMIN_ROLE` | `0` | Set to `1` to create newly provisioned accounts as `admin` when the provider reports `role: admin` |

Set either the issuer URL **or** the explicit endpoints plus namespace, never both. In discovery mode the identity namespace is the issuer URL exactly as configured.

- **Provider trust and claims:** provider URLs must be HTTPS with a certificate trusted by the host; provider requests are time- and size-bounded and redirects are never followed. The identity is read server-side from the UserInfo endpoint and must contain a stable non-empty `sub`, a valid `email` with `email_verified: true` (JSON boolean), and a non-empty `name`. An optional `role` must be `admin` or `member`. In discovery mode the ID token's issuer, signature, audience, expiry and nonce are verified and its `sub` must equal the UserInfo `sub`. In explicit mode OnShelf trusts whatever the configured UserInfo endpoint returns for the exchanged access token.
- **Local bootstrap:** the first admin account is always created locally (`/api/v1/auth/setup`). Until it exists, SSO cannot sign anyone in and `sso_enabled` in `GET /api/v1/auth/status` is `false`.
- **Policy defaults:** with both `ALLOW_*` settings unset, only identities that are already linked can sign in. A linked identity is recognised by provider namespace + `sub` alone, so a later email change at the provider never moves it to a different account. Linking never changes an existing account's password, role or data, and an account can be linked to one identity only. Accounts created through SSO have no local password.
- **Endpoints and errors:** `GET /api/v1/auth/sso/start` redirects the browser to the provider; `GET /api/v1/auth/sso/callback` finishes sign-in, sets the normal session cookie and redirects (`303`) to `/`. Failures return a generic JSON `{"error": "..."}` and never create a session: `400` invalid, expired or replayed attempt, `403` consent denied, unacceptable identity or sign-in not permitted by policy, `404` SSO disabled, `409` local setup not completed, `502` provider request failed, `503` too many pending attempts. Details are written to the server log only.

## MCP Server

OnShelf exposes a [Model Context Protocol](https://modelcontextprotocol.io) server on the same listener as the REST API:

```
POST http://<host>:8085/api/v1/mcp      # Streamable HTTP, stateless, JSON responses
```

**Authentication is a Bearer API key only.** Create a key under **Settings → API Keys** (or `POST /api/v1/api-keys` while signed in) and send it on every request as `Authorization: Bearer onshelf_...`. Session cookies are never accepted on this endpoint and there is no OAuth flow; requests without a valid key (including revoked keys) get `401` with a `WWW-Authenticate: Bearer` challenge. Every tool acts as the key's owner. Revoking the key in Settings cuts off access immediately.

Settings also shows the endpoint URL and a copyable connection snippet next to your API keys.

### Client setup

Generic Streamable HTTP JSON (same snippet as Settings; works in Claude Code `.mcp.json`, Cursor, Sadie, and other clients that accept custom headers):

```json
{
  "mcpServers": {
    "onshelf": {
      "type": "http",
      "url": "https://onshelf.example.com/api/v1/mcp",
      "headers": { "Authorization": "Bearer onshelf_your_key_here" }
    }
  }
}
```

Claude Code CLI:

```bash
claude mcp add --transport http onshelf https://onshelf.example.com/api/v1/mcp --header "Authorization: Bearer onshelf_your_key_here"
```

Gemini CLI (`~/.gemini/settings.json`; Gemini uses `httpUrl` for Streamable HTTP):

```json
{
  "mcpServers": {
    "onshelf": {
      "httpUrl": "https://onshelf.example.com/api/v1/mcp",
      "headers": { "Authorization": "Bearer onshelf_your_key_here" }
    }
  }
}
```

Or add it from the command line with `gemini mcp add --transport http onshelf https://onshelf.example.com/api/v1/mcp --header "Authorization: Bearer onshelf_your_key_here"`.

Smoke test with `curl` (lists the six tools; a `200` JSON-RPC response confirms the key and endpoint work):

```bash
curl -sS -X POST https://onshelf.example.com/api/v1/mcp \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -H "Authorization: Bearer onshelf_your_key_here" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'
```

The server is stateless: only `POST` is served (`GET`/`DELETE` return `405` after authentication), no `Mcp-Session-Id` is issued, and no SSE stream is kept open. Request bodies are capped at 2 MiB. Browser requests carrying a cross-origin `Origin`/`Sec-Fetch-Site` are rejected with `403`; native clients omit `Origin` and are unaffected. When a reverse proxy connects to OnShelf over loopback (`127.0.0.1`), have it forward a loopback `Host` header or listen on a non-loopback address, because the MCP SDK's DNS-rebinding guard rejects loopback connections with a non-loopback `Host`.

| Tool | Arguments | Behavior |
| --- | --- | --- |
| `check_book` | `q` (required): ISBN-10/13 or title/author text | Bookstore verdict (owned / read / TBR) with matched work, your reading state, and compact household read/unread summaries — same lookup as `GET /api/v1/check`. |
| `search_library` | optional `q`, `filter` (`all`, `owned`, `owned_unread`, `tbr`, `reading`, `read`, `dnf`), `author_id`, `series_id`, `shelf`, `tag`, `sort` (`updated`, `title`, `year`, `author`, `rating`, `finished`), `limit` (default 200, max 500), `offset` | Returns `{works, total}` like `GET /api/v1/works`. |
| `get_work` | `work_id` (required) | Editions, household copies, and **your** reading state and read runs. Other members' activity is omitted. |
| `set_reading_status` | `work_id`, `status` (`tbr`, `reading`, `read`, `dnf`) required; optional `rating` (0.25–5 in quarter steps), `review`, `private_notes` | Creates or updates your personal entry for an existing work; omitted optional fields keep their current values. |
| `mark_copy_owned` | `work_id` (required); optional `edition_id`, `format` (default `paperback`), `quantity` (default 1), `shelf_location`, `lent_to`, `notes`, `acquired_at` | Adds a household copy owned by you. Additive: each call adds another copy record. |
| `log_read_run` | `work_id` (required); optional `status` (`reading`, `finished`, `dnf`; default `finished`), `edition_id`, `format`, `started_at`, `finished_at`, `pages_read`, `duration_seconds` | Logs one of your read-throughs; `finished` also sets your status to `read`, `reading` sets it to `reading`. |

Status, copy, and run tools only act on existing work IDs (from `check_book` or `search_library`); they never import new catalog works. Invalid arguments, unknown work IDs, and library failures come back as MCP tool errors (`isError: true`); unknown tools are JSON-RPC errors. No tool accepts a user ID, so a key can never read or change another member's notes, reviews, ratings, or runs.

## Roadmap

- **Phase 2:** OAuth2/OIDC sign-in UI and provider guides (backend flow implemented, see above) and periodic Audiobookshelf sync feeding audiobook `read_runs`.
- **Phase 3:** Thin Android companion app (CameraX + ML Kit barcode scanner + offline Room/SQLite bookstore cache).

## Verification

```bash
make test
```

Runs `gofmt`, `go vet ./...`, `go test -timeout 15m ./...`, `web` unit tests, `web` production build, and the `web/dist/.keep` check.
