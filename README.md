# OnShelf

Self-hosted home library and reading essentials tracker with first-class AI agent integration.

Homepage: [onshelf.cc](https://onshelf.cc) · License: [MIT](LICENSE)

OnShelf answers the bookstore question in under a second: **"Do we already own a copy of this at home, and have I read it?"**

One static zero-CGO Go binary serves the JSON REST API, embedded Svelte 5 PWA, SQLite (WAL + FTS5) database, local cover cache, StoryGraph and Goodreads CSV importers, and CLI.

## Phase 1 Features (Implemented)

- **4-layer book model:** `works` (including shared catalog `genres`) → `editions` (`isbn10`/`isbn13`/`asin`) → per-reader `copies` (format, qty, lent-to) → per-user `user_books` (status, quarter-star rating `0.25–5.0`, notes, private `tags`) & timestamped `read_runs` (re-reads & time-series). Work summaries, details, checks, and offline snapshots expose non-null sorted distinct `owned_formats` and an optional read-only `audiobookshelf_url` for managed audiobook copies (links do not grant Audiobookshelf access). Filter owned copy format with `GET /api/v1/works?format=all|physical|audiobook` (mixed-format works match both `physical` and `audiobook`; ebook-only and unknown formats appear only under `all`; unsupported nonempty values return `400`).
- **Catalog Genres (Shared) vs. Tags (Private):** Enrichment extracts cleaned genres from Open Library subjects, Google Books categories, and Hardcover `cached_tags` (`Genre`). Filter with `GET /api/v1/works?genre=...` and `GET /api/v1/genres`, or edit and lock `genres` per work via `PATCH /api/v1/works/{id}`. Existing works are refreshed on demand with `POST /api/v1/works/{id}/enrich`.
- **Bookstore Check & Barcode Scanner:** Exact ISBN match plus work-level matching (scanning a paperback in a bookstore matches an owned hardcover at home), returning the six verdict codes with format-aware headlines (distinguishing print, audiobook-only, print + audiobook, and ebook without claiming unknown formats are physical). Browser camera scanning (`BarcodeDetector` with `@zxing/browser` fallback).
- **Household External Search Links:** Admin-managed ordered list of up to 5 external book search link templates (`{query}`, `{title}`, `{author}`, `{isbn}`), stored in SQLite and served at `GET /api/v1/household/search-links` (any authenticated user) and admin-only `PUT /api/v1/household/search-links` (`{"links":[{"label","url_template"}]}`; empty array clears the list). Only absolute `http://` and `https://` URL templates are accepted, with no environment-variable overrides and no server-side fetching—links open directly in the user's browser.
- **Offline Bookstore Check:** With a secure browser context (HTTPS or localhost), the read-only Scan & Check view can use a previously synchronized library when the server is unreachable. Sign in and sync online first. The browser fetches `GET /api/v1/offline-snapshot` using its session cookie (not an API key), retaining a minimal work-level index (including `owned_formats`, optional read-only `audiobookshelf_url`, and format-aware headlines) for the current user until the actual session expiry. Cached checks show the last sync time; a miss cannot confirm that an unknown edition is not owned because upstream metadata is unavailable. Offline sign-in and edits are not supported. Local sign-out, expiry, account changes and observed online authentication rejection clear the snapshot; server-side revocation cannot be detected while disconnected.
- **Idempotent StoryGraph CSV Import:** Exact StoryGraph export headers, multi-range `Dates Read` split into separate `read_runs`, quarter-star ratings preserved, explicit `ebook`/`audiobook` owned copy formats preserved (only blank or unknown formats fall back to `paperback`; existing copies are not rewritten), safe re-imports without duplicate copies or runs. Blank or unknown Read Status keeps your current status; newly added owned print copies land on TBR unless the row sets a status.
- **Metadata & Cover Cache:** Open Library → Google Books → optional Hardcover (`read:catalog`) enrichment queue, local cover image caching, and manual field overrides.
- **Quiet, Attractive Visual Views:** Cover Wall (including **Owned & Unread** and **Unowned TBR** filters and a URL-synced **All** / **Physical** / **Audio** format filter via `?format=physical|audiobook`), restrained top-corner headphones indicators on owned audiobook tiles (opening Audiobookshelf in a new tab when synced), Book Detail personal copy controls for `hardcover`/`paperback`/`audiobook`/`ebook` with Audiobookshelf links, Series gap strips (with decimal positions like `0.5` / `2.5`), Author directory, and Time-Series charts (zero gamification, zero social noise).
- **Goodreads CSV Import:** Import via `POST /api/v1/import/goodreads` or `onshelf import goodreads --user <email> <file.csv>`. Undated reading history remains undated, and reported owned copies are a non-destructive per-reader minimum (newly added print copies put an unset status on TBR; unknown shelves keep your status). Re-imports reconcile Goodreads finished runs non-destructively—enriching an undated completion or correcting the most recent dated completion in place when `Read Count` is unchanged, adding only genuine deficits on count growth, and never clearing known dates or pruning prior runs.
- **Bulk ISBN Import:** Import bare ISBN-10/13 lists idempotently via authenticated `POST /api/v1/import/isbns?format=paperback|hardcover` (raw `text/plain` or multipart `file`, 25 MiB cap), `onshelf import isbns --user <email> [--format paperback|hardcover] <file>`, or the quiet section under **Settings → Data / Import-Export**. Matches existing works at the Work level without duplicating copies; each newly added print copy puts your unset reading status on TBR (active statuses are kept), and queues new placeholder works for background enrichment.
- **Library Export:** Download a StoryGraph-shaped CSV (lossy, re-importable, includes your reflection) or a lossless versioned JSON backup (includes your reflection and impression; no credentials) from the Import view, the REST API, or the CLI. Only works visible to you are exported.
- **REST + OpenAPI 3.1, MCP & CLI:** Full API under `/api/v1/` with revocable Bearer API keys (`onshelf_...`), embedded spec at `/api/v1/openapi.yaml`, a built-in MCP server at `/api/v1/mcp` for AI agents (ten user-scoped tools), and `onshelf` CLI subcommands (`serve`, `check`, `import storygraph|goodreads|isbns`, `export storygraph|json`, `user create|set-password`, `version`).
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
| `ONSHELF_DATA_DIR` | `./data` | Directory holding `onshelf.db`, `audiobookshelf.key`, `llm.key`, and `covers/` |
| `ONSHELF_AUDIOBOOKSHELF_URLS` | *(unset / disabled)* | Comma-separated allowlist of approved Audiobookshelf `http://` or `https://` base URLs (with optional reverse-proxy path prefix); empty disables outbound connector requests |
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
| `ONSHELF_SSO_SCOPES` | `openid profile email` (plus `groups` when `TRUST_ADMIN_ROLE=1`) | Space-separated scopes to request; discovery mode must include `openid`. Explicit scopes are used as supplied, without adding `groups` |
| `ONSHELF_SSO_LABEL` | `SSO` | Optional display label for the sign-in button (trimmed, up to 64 characters, no control characters; setting it alone does not enable SSO) |
| `ONSHELF_SSO_AUTO_REDIRECT` | `0` | Set to `1` to automatically redirect unauthenticated online browser visits to the SSO provider once initial setup is complete (non-`0`/`1` values or setting it alone fails startup) |
| `ONSHELF_SSO_ALLOW_EMAIL_LINKING` | `0` | Set to `1` to let a first-time SSO identity sign in as the existing local account with the same verified email |
| `ONSHELF_SSO_ALLOW_PROVISIONING` | `0` | Set to `1` to create a new member account for a first-time SSO identity with no matching local account |
| `ONSHELF_SSO_TRUST_ADMIN_ROLE` | `0` | Set to `1` to create newly provisioned accounts as `admin` when the provider reports membership in the configured admin group; otherwise provision as `member`. Existing linked accounts keep their role |
| `ONSHELF_SSO_ADMIN_GROUP` | `admin` | Exact, case-sensitive group name in the UserInfo `groups` array that maps to admin membership (up to 255 bytes) |
| `ONSHELF_SSO_RESOURCE_URI` | *(unset)* | **Discovery mode only:** canonical absolute `https` URL of this API (for example `https://onshelf.example.com/api/v1`, no query or fragment) that opts in to accepting OIDC access tokens whose `aud` contains it exactly (see [OIDC access tokens](#oidc-access-tokens)). Setting it in explicit mode or without full provider config fails startup |
| `ONSHELF_SSO_INTROSPECTION` | `0` | Set to `1` to also require the provider's discovered RFC 7662 introspection endpoint to report every access token active (authenticated with the SSO client credentials; any provider error rejects the token). Requires `ONSHELF_SSO_RESOURCE_URI` |

Set either the issuer URL **or** the explicit endpoints plus namespace, never both. In discovery mode the identity namespace is the issuer URL exactly as configured.

- **Provider trust and claims:** provider URLs must be HTTPS with a certificate trusted by the host; provider requests are time- and size-bounded and redirects are never followed. The identity is read server-side from the UserInfo endpoint and must contain a stable non-empty `sub`, a valid `email` with `email_verified: true` (JSON boolean), and a non-empty `name`. The `groups` claim is ignored unless `ONSHELF_SSO_TRUST_ADMIN_ROLE=1`; when disabled, unused `groups` values of any shape or size (within the UserInfo response limit) do not block sign-in and never grant admin. When `ONSHELF_SSO_TRUST_ADMIN_ROLE=1`, an optional `groups` claim must be a JSON array of strings (at most 255 groups, each up to 255 bytes); invalid or oversized groups reject sign-in. Membership is matched exactly, including case and whitespace, against `ONSHELF_SSO_ADMIN_GROUP` (default `admin`); for example `["admin","family"]` maps to admin membership, while `["family","readers"]`, missing or null groups map to member. Admin membership is honored only for newly provisioned accounts. In discovery mode the ID token's issuer, signature, audience, expiry and nonce are verified and its `sub` must equal the UserInfo `sub`. In explicit mode OnShelf trusts whatever the configured UserInfo endpoint returns for the exchanged access token.
- **Local bootstrap:** the first admin account is always created locally (`/api/v1/auth/setup`). Until it exists, SSO cannot sign anyone in and `GET /api/v1/auth/status` reports `sso_enabled: false`, `sso_label: ""`, and `sso_auto_redirect: false`.
- **Automatic SSO sign-in (opt-in):** with the default `ONSHELF_SSO_AUTO_REDIRECT=0`, visitors always see the sign-in screen and click `Sign in with <ONSHELF_SSO_LABEL>`. When `ONSHELF_SSO_AUTO_REDIRECT=1`, `GET /api/v1/auth/status` reports `sso_auto_redirect: true` (only when `sso_enabled` is `true` and initial setup is complete), and an unauthenticated online browser visit navigates automatically to `/api/v1/auth/sso/start` using `location.replace` while showing a calm redirecting state (no password-form flash). To prevent redirect loops and preserve recovery and offline access, the browser never auto-redirects when initial setup is incomplete, when the URL arrives with `?sso_error=...`, on repeat visits/reloads/Back navigation in the same tab after an attempt (guarded in `sessionStorage`; fails safe to the manual sign-in screen if storage throws), after an explicit sign-out including offline sign-out (suppressed in `localStorage` across reloads and tabs until a user successfully signs in), or when the device or server is offline (preserving read-only offline Bookstore Check mode). In all fallback cases the standard sign-in screen remains available with both local email/password login and the manual SSO button, and Bearer API keys are unaffected.
- **Creating accounts from the CLI:** `onshelf user create --email reader@example.com --name Reader` prompts for the password (hidden, with confirmation) or reads the first stdin line when piped. `--password` still works but is deprecated and warns on stderr because argv is visible to other processes. New data directories are created `0700`, export files `0600`, and a key file with group/world permission bits logs a warning to run `chmod 600`.
- **Password recovery:** On the host with access to the same OnShelf database, run `onshelf user set-password --email reader@example.com`. Enter and confirm the new password at the hidden terminal prompts (scripted stdin reads the first line). This revokes every session for that user without changing API keys or SSO links. Signed-in users can change their own password via `PUT /api/v1/auth/password`; admins can reset another user's via `PUT /api/v1/users/{id}/password`.
- **Account linking vs. provisioning:** with both `ALLOW_EMAIL_LINKING` and `ALLOW_PROVISIONING` set to `0` (the default), only identities that are already linked to an OnShelf user can sign in. For a household, you can enable **both** `ONSHELF_SSO_ALLOW_EMAIL_LINKING=1` and `ONSHELF_SSO_ALLOW_PROVISIONING=1` together: existing local members match on their first SSO sign-in by verified email and are linked permanently (without changing their password, role, or library data), while new household members with no matching local account automatically receive a passwordless `member` account. Once linked, an identity is recognised by provider namespace + `sub` alone, so a later email change at the provider never moves it to a different account, and each local account can be linked to one SSO identity only.
- **Endpoints and errors:** `GET /api/v1/auth/sso/start` redirects (`302`) the browser to the provider; `GET /api/v1/auth/sso/callback` finishes sign-in, sets the normal session cookie and redirects (`303`) to `/`. Browser-facing failures never render raw JSON or leak provider payloads, codes or tokens: every failure clears the attempt cookie, sets `Cache-Control: no-store`, creates no session, writes details to the server log only, and redirects (`303`) to `/?sso_error=<code>`. When `sso_enabled` is `true`, the sign-in screen shows a `Sign in with <ONSHELF_SSO_LABEL>` button (defaulting to `Sign in with SSO`) and translates `sso_error` codes into plain, actionable messages:
  - `cancelled` — sign-in was cancelled or denied at the provider
  - `expired` — sign-in attempt expired, was replayed, came from another browser or lacked a code
  - `provider` — the provider request or OIDC discovery failed
  - `rejected` — the provider did not return an acceptable verified identity (`sub`, verified `email`, `name`)
  - `not_permitted` — linking/provisioning policy does not allow this account
  - `setup_required` — initial local admin setup is not complete yet
  - `disabled` — SSO is not configured
  - `busy` — too many pending sign-in attempts in flight; try again shortly
  - `failed` — unexpected internal error

#### Provider examples

Register the exact `ONSHELF_SSO_REDIRECT_URL` (`https://<your-onshelf-host>/api/v1/auth/sso/callback`) as an allowed redirect URI at the provider.

**Keycloak (OIDC discovery mode):**

Uses standard OIDC discovery with the default `openid profile email` scopes (omit `ONSHELF_SSO_SCOPES`). Set `ONSHELF_SSO_ALLOW_EMAIL_LINKING=1` and `ONSHELF_SSO_ALLOW_PROVISIONING=1` so existing local accounts link by verified email and new household members are auto-provisioned as `member`. Add `ONSHELF_SSO_AUTO_REDIRECT=1` if you want unauthenticated online visits to jump straight into SSO sign-in. The issuer is the realm URL (`https://<keycloak-host>/realms/<realm>`):

```bash
ONSHELF_SSO_LABEL=Keycloak
ONSHELF_SSO_CLIENT_ID=your-client-id
ONSHELF_SSO_CLIENT_SECRET=your-client-secret
ONSHELF_SSO_REDIRECT_URL=https://onshelf.example.com/api/v1/auth/sso/callback
ONSHELF_SSO_ISSUER_URL=https://auth.example.com/realms/onshelf
ONSHELF_SSO_ALLOW_EMAIL_LINKING=1
ONSHELF_SSO_ALLOW_PROVISIONING=1
# Optional: automatically redirect unauthenticated online visits to SSO
# ONSHELF_SSO_AUTO_REDIRECT=1
```

**PocketID (OIDC discovery mode):**

```bash
ONSHELF_SSO_LABEL=PocketID
ONSHELF_SSO_CLIENT_ID=your-client-id
ONSHELF_SSO_CLIENT_SECRET=your-client-secret
ONSHELF_SSO_REDIRECT_URL=https://onshelf.example.com/api/v1/auth/sso/callback
ONSHELF_SSO_ISSUER_URL=https://id.example.com
ONSHELF_SSO_ALLOW_EMAIL_LINKING=1
ONSHELF_SSO_ALLOW_PROVISIONING=1
```

**Authentik (OIDC discovery mode):**

Create an OAuth2/OpenID Provider in Authentik (Confidential client, with `https://onshelf.example.com/api/v1/auth/sso/callback` as the Redirect URI) and copy its OpenID Issuer URL (which includes the application slug and trailing slash):

```bash
ONSHELF_SSO_LABEL=Authentik
ONSHELF_SSO_CLIENT_ID=your-client-id
ONSHELF_SSO_CLIENT_SECRET=your-client-secret
ONSHELF_SSO_REDIRECT_URL=https://onshelf.example.com/api/v1/auth/sso/callback
ONSHELF_SSO_ISSUER_URL=https://auth.example.com/application/o/onshelf/
ONSHELF_SSO_ALLOW_EMAIL_LINKING=1
ONSHELF_SSO_ALLOW_PROVISIONING=1
```

#### OIDC access tokens

With `ONSHELF_SSO_RESOURCE_URI` set, REST routes and the MCP endpoint also accept `Authorization: Bearer <access token>` issued by the configured OIDC provider, alongside `onshelf_...` API keys and (REST only) session cookies. Tokens must be RS256 RFC 9068 JWTs (`typ` `at+jwt`) signed by a key in the discovered JWKS (rotated keys are refetched), from the exact issuer, with `aud` containing the resource URI, valid `exp`/`iat`/`nbf` (one minute of skew), and non-empty `sub` and `jti`; key-location headers (`jku`, `x5u`, `jwk`, `x5c`) and `crit` are rejected. The token's issuer + `sub` must already be linked to an OnShelf account by a previous SSO sign-in—access tokens never provision or email-link accounts.

The token's `scope` claim limits what it can do: `onshelf:read` allows `GET`/`HEAD` routes and the read-only MCP tools; `onshelf:write` (which implies read) also allows every other method and the mutating MCP tools (`set_reading_status`, `mark_copy_owned`, `leave_tbr`, `log_read_run`, `add_to_up_next`, `remove_from_up_next`, `reorder_up_next`). Scopes never change the account's role, so admin-only routes still require an admin account. Access tokens cannot create API keys, create accounts (`POST /users`), or change passwords (`PUT /auth/password`, `PUT /users/{id}/password`), even for admins (`403`). Rejected tokens (invalid, expired, wrong audience, inactive, or unlinked) get `401` with `WWW-Authenticate: Bearer error="invalid_token"`; a missing scope gets `403` with `error="insufficient_scope", scope="onshelf:write"` (or `onshelf:read`). Responses never echo the token or provider details. API keys and session cookies are not scope-limited.

### Host Environment Overrides (Podman Quadlet)

Because `deploy/deploy.sh` replaces `/etc/containers/systemd/onshelf.container` with the tracked reference unit `deploy/onshelf.container` on every deploy, host-local secrets and operator overrides live outside the repository and Quadlet unit at `/etc/onshelf/onshelf.env`.

- **Setup (root-owned, mode `0600`):**

  ```bash
  sudo install -d -o root -g root -m 0700 /etc/onshelf
  sudo install -o root -g root -m 0600 /dev/null /etc/onshelf/onshelf.env
  # Edit /etc/onshelf/onshelf.env as root (for example: sudoedit /etc/onshelf/onshelf.env)
  sudo systemctl restart onshelf.service
  ```

- **File syntax:** systemd `EnvironmentFile` format — one `KEY=VALUE` per line, blank lines and `#`/`;` comments ignored, optional single or double quotes for values containing spaces. Do **not** use `export`, shell expansion, command substitution, `source`, or `eval`. Because `[Service] EnvironmentFile=` loads entries into the `podman` service process environment, keep the file root-only (`0600`) and include only the allowed `ONSHELF_*` keys below (avoid unrelated host/process variables such as `PATH` or `LD_PRELOAD`).
- **Optional at startup:** `deploy/onshelf.container` uses `[Service] EnvironmentFile=-/etc/onshelf/onshelf.env` so a missing file is ignored normally at startup. It intentionally does not use `[Container] EnvironmentFile=` (which maps to `podman --env-file` and rejects systemd's optional `-` prefix) or `EnvironmentHost=true`.
- **Allowed forwarded settings:** Only the following host-local variables are forwarded into the container (via scoped `podman run --env` rules, including prefix matching for SSO):
  - `ONSHELF_SSO_*`
  - `ONSHELF_GOOGLE_BOOKS_KEY`
  - `ONSHELF_HARDCOVER_TOKEN`
  - `ONSHELF_AUDIOBOOKSHELF_URLS`
  - `ONSHELF_DISABLE_ENRICHMENT`

  Deployment-critical defaults (`ONSHELF_DATA_DIR=/data`, `ONSHELF_ADDR=:8089`, `ONSHELF_COOKIE_SECURE=1`, the timezone, `Network=host`, the data volume host path, and the health check) remain fixed in the Quadlet and are not forwarded from `/etc/onshelf/onshelf.env`. Adjust the Quadlet's `Volume=` and `Environment=TZ=` lines for your host before deploying.
- **Applying & removing overrides:** Changes take effect on `sudo systemctl restart onshelf.service` (no `daemon-reload` needed unless the Quadlet unit itself changed). To remove overrides, delete those lines or delete `/etc/onshelf/onshelf.env` and restart `onshelf.service`. Secret values stay host-local and are never written into the Quadlet unit, SSH payload, or rollout logs.
- **Deploy & rollback behavior:** `deploy/deploy.sh` never creates, reads, modifies, or deletes `/etc/onshelf/onshelf.env`, leaving it intact across both deploys and rollbacks. Rollbacks restore the exact predecessor Quadlet unit verbatim; if a rollout rolls back to a unit predating this feature, `/etc/onshelf/onshelf.env` remains preserved on disk, but that older unit cannot load or forward its settings until a supporting unit is deployed again.

## MCP Server

OnShelf exposes a [Model Context Protocol](https://modelcontextprotocol.io) server on the same listener as the REST API:

```
POST http://<host>:8085/api/v1/mcp      # Streamable HTTP, stateless, JSON responses
```

**Authentication is a Bearer credential.** Create a key under **Settings → API Keys** (or `POST /api/v1/api-keys` while signed in) and send it on every request as `Authorization: Bearer onshelf_...`, or, when `ONSHELF_SSO_RESOURCE_URI` is configured, send an OIDC access token from your provider (see [OIDC access tokens](#oidc-access-tokens)); OnShelf runs no OAuth authorization server itself. Session cookies are never accepted on this endpoint; requests without a valid key (including revoked keys) get `401` with a `WWW-Authenticate: Bearer` challenge, and rejected access tokens get `401` `error="invalid_token"`. Access tokens need `onshelf:read` for read tools and `onshelf:write` for mutating tools, otherwise the HTTP request gets `403` `error="insufficient_scope"`. Every tool acts as the credential's owner. Revoking the key in Settings cuts off access immediately.

Settings also shows the endpoint URL and a copyable connection snippet next to your API keys.

### Client setup

Generic Streamable HTTP JSON (same snippet as Settings; works in Claude Code `.mcp.json`, Cursor, Gemini CLI, and other clients that accept custom headers):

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

Smoke test with `curl` (lists the ten tools; a `200` JSON-RPC response confirms the key and endpoint work):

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
| `check_book` | `q` (required): ISBN-10/13 or title/author text | Bookstore verdict (owned / read / TBR) with format-aware headline, `owned_formats`, optional read-only `audiobookshelf_url` (does not grant Audiobookshelf access), matched work, your reading state, and other actual owners’ names, owned formats and read/unread summaries, plus optional `series_context` (other owned volumes, `fills_gap`). Text misses with metadata enabled return ordered upstream `candidates`, each with its own verdict — same lookup as `GET /api/v1/check`. |
| `search_library` | optional `q`, `filter` (`all`, `owned`, `owned_unread`, `unowned_tbr`, `tbr`, `reading`, `read`, `dnf`, `up_next`), `format` (`all`, `physical`, `audiobook`; omitted means `all`), `author_id`, `series_id`, `tag`, `genre`, `sort` (`updated`, `title`, `year`, `author`, `rating`, `finished`, `added`, `up_next`; omitted ranks text queries by relevance with a typo fallback), `limit` (default 200, max 500), `offset` | Returns `{works, total}` with `owned_formats` and optional read-only `audiobookshelf_url`, matching `GET /api/v1/works`. `tag` matches your private tags; `genre` matches shared catalog genres; `unowned_tbr` returns your tbr works with no caller-owned copy, the same set as Stats `unowned_tbr`; `added` orders the caller’s date added newest first, unknown dates last, then sort title and ID; unsupported nonempty `format` fails as a tool error. |
| `get_work` | `work_id` (required) | Editions, caller-owned copies, `owned_formats`, optional read-only `audiobookshelf_url` (does not grant Audiobookshelf access), and **your** reading state and read runs. Other members' activity is omitted. |
| `set_reading_status` | `work_id`, `status` (`tbr`, `reading`, `read`, `dnf`) required; optional `rating` (0.25–5 in quarter steps), `reflection`, `impression`, `log_completion` (only with `read` or `dnf`) | Creates or updates your personal entry for an existing work; omitted optional fields keep their current values. Status alone never creates read history; `log_completion: true` also logs one run dated today when you have no matching run yet (`finished` for `read`, `dnf` for `dnf`; dated or undated; never a reread). Deleting or editing away your last `finished`/`dnf` run returns a matching `read`/`dnf` status to TBR while you own a print copy, otherwise to `none`. |
| `mark_copy_owned` | `work_id` (required); optional `edition_id`, `format` (default `paperback`), `quantity` (default 1), `lent_to`, `notes`, `acquired_at` | Adds a caller-owned copy owned by you. Additive: each call adds another copy record. A `hardcover`/`paperback` copy also puts your unset (missing or `none`) status on TBR; `tbr`/`reading`/`read`/`dnf` are kept and `ebook`/`audiobook` copies never change status. |
| `log_read_run` | `work_id` (required); optional `status` (`reading`, `finished`, `dnf`; default `finished`), `edition_id` (if non-empty, must belong to `work_id`), `format`, `started_at`, `finished_at`, `pages_read`, `duration_seconds` | Logs one of your read-throughs; `finished` also sets your status to `read`, `reading` sets it to `reading`. Missing or wrong-work `edition_id` fails atomically as a tool error without changing status or Up Next. |
| `get_up_next` | none | Returns your complete ordered queue. |
| `add_to_up_next` | `work_id`, optional one-based `position` | Append or move a visible work. |
| `remove_from_up_next` | `work_id` | Remove a queued work. |
| `reorder_up_next` | `work_ids` (every queued ID exactly once) | Replace queue order. |

Up Next is personal, supports both owned and unowned visible works, and automatically removes a work when you start, finish, or abandon it. Queue tools return `{works, total}`. REST equivalents are GET and POST `/api/v1/up-next`, PUT `/api/v1/up-next/order`, and DELETE `/api/v1/up-next/{work_id}` (204). The `up_next` library filter defaults to queue order; summaries and details expose only the caller's `up_next_position`.

Status, copy, and run tools only act on existing work IDs (from `check_book` or `search_library`); they never import new catalog works. Invalid arguments, unknown work IDs, and library failures come back as MCP tool errors (`isError: true`); unknown tools are JSON-RPC errors. No tool accepts a user ID, so a key can never read or change another member's reflections, impressions, ratings, or runs.

## Audiobookshelf Connector

Each household member can link a personal Audiobookshelf account in **Settings** or over the authenticated REST API:

- `GET /api/v1/audiobookshelf` — inspect `{linked, server_url, allowed_server_urls, last_sync_at, last_error}`
- `PUT /api/v1/audiobookshelf` — save `{"server_url": "...", "token": "..."}` (encrypted at rest, never echoed back; resets sync status when credentials change)
- `GET /api/v1/export/storygraph` — StoryGraph CSV download (`onshelf-storygraph-YYYY-MM-DD.csv`)
- `GET /api/v1/export/json` — JSON backup download (`onshelf-backup-YYYY-MM-DD.json`); CLI: `onshelf export storygraph|json --user <email> [--output path]`
- `POST /api/v1/audiobookshelf/test` — probe `GET /api/me` with no request body and without importing
- `POST /api/v1/audiobookshelf/sync` — run an immediate sync pass with no request body
- `DELETE /api/v1/audiobookshelf` — delete stored credentials and retire that account’s inventory observations while retaining already-imported works and audiobook `read_runs`

### Trust Boundary & Networking

Because the reference Podman Quadlet (`deploy/onshelf.container`) runs with host networking (`Network=host`), outbound Audiobookshelf requests are disabled by default and permitted only to exact canonical base URLs listed in `ONSHELF_AUDIOBOOKSHELF_URLS` (including any reverse-proxy path prefix, e.g. `https://media.example.com/audiobookshelf`). Userinfo, query strings, fragments, and HTTP redirects are refused on every request. Plain `http://` is supported for trusted LAN / self-hosted instances, though `https://` is preferred whenever traffic crosses untrusted networks.

### Encryption Key & Data Directory Protection

Saved Audiobookshelf tokens are encrypted with AES-256-GCM (using the OnShelf `user_id` as associated data and a fresh random nonce per write) under a 32-byte key stored at `$ONSHELF_DATA_DIR/audiobookshelf.key` (`0600`). Restrict filesystem access to `$ONSHELF_DATA_DIR` and back up `audiobookshelf.key` separately from `onshelf.db` backups. If encrypted credentials exist in SQLite and `audiobookshelf.key` is missing or corrupt, OnShelf fails loudly on startup rather than silently regenerating a new key over saved credentials.

### Polling Interval & Snapshot Semantics

Linked accounts are polled on server startup and on a fixed **15-minute** interval (or on demand via `POST /api/v1/audiobookshelf/sync`). Sync reads Audiobookshelf's `GET /api/me` (`mediaProgress`) and `GET /api/items/{id}` endpoints, which expose a **current per-item listening snapshot** rather than multi-reread playback history. For personal progress, podcast episodes, ebook-only items, and unstarted items are ignored; in-progress and finished audiobooks (even if hidden from continue-listening) match catalog works in order (`ISBN` → `ASIN` → normalized `Title + Author`) and idempotently update the caller's audiobook `read_runs` and reading status without creating caller-owned copies from progress or deleting runs.

Separately, sync enumerates visible book libraries and their paginated items using `GET /api/libraries` and `GET /api/libraries/{id}/items`. Audio-bearing books, including unstarted ones, contribute one shared managed audiobook copy per canonical server/item; podcasts, ebook-only and unknown audio items do not. Each reader’s ownership reflects only their own account’s last complete observations. A complete successful refresh replaces only that account’s observations; incomplete or failed enumeration preserves them. Disappearing items are pruned once no remaining account observes them. Disconnecting or switching servers immediately retires that connection’s observations; rotating a token on the same server retains them until successful refresh. Catalog works, personal reading histories and manual copies are not pruned.

Managed copies expose an optional read-only `audiobookshelf_url` on managed copies and as the deterministic lexicographically first summary link on `WorkSummary`, `WorkDetail`, `OfflineWork`, and the JSON backup. This server-generated link includes any configured reverse-proxy prefix and never includes a token. The link is useful to household members who have access to Audiobookshelf; the connector does not grant such access. Manual copy requests cannot supply `audiobookshelf_url` (rejected with HTTP 400), and edits/deletes on managed copies return HTTP 409; inventory changes must be made in Audiobookshelf and reconcile on a subsequent successful sync.

## Household LLM Settings

An admin can point OnShelf at any OpenAI-compatible chat-completions server (OpenAI, OpenRouter, Ollama, vLLM, LM Studio, …) in **Settings → Admin / Household** or over the REST API. Members get `403` on all three routes.

- `GET /api/v1/household/llm` — inspect `{enabled, base_url, model_id, suppress_reasoning, api_key_set}`. The API key and its ciphertext are never returned, logged, or included in exports.
- `PUT /api/v1/household/llm` — replace the settings with `{"enabled": bool, "base_url": "https://host/v1", "model_id": "...", "suppress_reasoning": bool, "api_key": "..."}`. Omit `api_key` (or send `null`) to keep the stored key, send `""` to clear it, or send a new value to replace it. `base_url` must be an absolute `http(s)` URL without credentials, query, or fragment (trailing `/` is trimmed); `base_url` and `model_id` are required when `enabled` is true.
- `POST /api/v1/household/llm/test` — with no request body, sends one tiny structured request to `{base_url}/chat/completions` using the saved settings (works even while disabled) and returns `{"ok": true, "response_format": "json_schema"|"json_object"}`. Failures return `502` with a redacted `{"error", "code"}` where `code` is `unreachable`, `auth_rejected` (HTTP 401/403), `unknown_model` (HTTP 404, or a model-related 400/422), `bad_response` (no JSON object), or `upstream_error`; `409` means `base_url`/`model_id` are not saved yet or the stored key can no longer be decrypted.

Requests are bounded (90-second timeout, 1 MiB response cap) and never follow redirects. Output uses strict `json_schema` and falls back exactly once to `json_object` (with the schema in the system prompt) when the server rejects the schema request or returns non-JSON content. `suppress_reasoning` sends `reasoning_effort: "none"`; a leading `<think>…</think>` block is always ignored.

The API key is encrypted with AES-256-GCM under a separate 32-byte key at `$ONSHELF_DATA_DIR/llm.key` (`0600`), created with the same helper and rules as `audiobookshelf.key`: back it up separately, and if an encrypted API key is stored while `llm.key` is missing or corrupt, OnShelf fails loudly on startup instead of regenerating it.

### Impression extraction

Saving a reflection that changes to a non-empty value (REST `PUT /api/v1/works/{id}/user-state`, MCP `set_reading_status`, or a StoryGraph/Goodreads import) queues a background job that turns it into a structured impression. The save never waits on the LLM. Status-only writes (read runs, Audiobookshelf sync), unchanged reflections (idempotent re-imports), and locked impressions (manual edits, imported StoryGraph moods/pace) never queue. The worker runs at startup, when woken by a save, and every minute, in bounded batches. It sends only `{disposition, rating, format, genres, reflection}`, never the title, authors, or description. While the LLM is disabled, such a save still succeeds and records `failed` with the error `household LLM extraction is disabled`; a later backfill picks it up. Every result is checked with the same impression validation as manual edits, and a rejected result is recorded with the fixed error `model returned an invalid impression`. A valid result is written unlocked, and only if the impression is still unlocked and the reflection hasn't changed since the job was queued.

Your `user_book` includes `impression_extraction`: `null`, or `{status, error, updated_at}`, where `status` is `pending`, `succeeded`, `failed` (LLM disabled, unreachable, or rejected the request, or the model returned an invalid impression), or `skipped` (you edited the impression or reflection first). `error` is redacted. It never contains the API key or upstream bodies.

- `POST /api/v1/works/{id}/impression/extract` re-extracts one of your books. It clears the impression lock and returns `202` with your `user_book`. It returns `400` when you have no reflection and `404` when you have no personal state for the work.
- `POST /api/v1/impression-extractions/backfill` queues only your own non-empty reflections that have an unlocked, empty impression, and returns `202 {"queued": n}`.

Both routes accept no body and return `409` while the LLM is disabled. No other member's state is read or changed.

## Roadmap

- **Phase 2 (Implemented):** OAuth2/OIDC sign-in UI, built-in MCP server, periodic Audiobookshelf connector and library sync with Settings UI controls, per-reader audiobook/ebook copies, Shelf format filtering (`All` / `Physical` / `Audio`), and the top-corner headphones indicator *(see sections above)*.
- **Phase 3:** Thin Android companion app (CameraX + ML Kit barcode scanner + offline Room/SQLite bookstore cache).

## Verification

```bash
make test
```

Runs `gofmt`, `go vet ./...`, `go test -timeout 15m ./...`, `web` unit tests, `web` production build, and the `web/dist/.keep` check.

The Shelf personal-tag selector is URL-synced via `?tag=` (browser back/forward restores it). `GET /api/v1/tags` returns only the authenticated user’s current tag labels and distinct-work counts across their entire library, including unowned works, independent of Shelf filters and pagination; responses are `Cache-Control: no-store`.

Personal reflections replace review and private notes; structured impressions replace raw moods and pace. StoryGraph CSV maps Review to reflection and preserves imported moods/pace, including legacy overflow. JSON backup includes the caller’s impression, lock and overflow.
