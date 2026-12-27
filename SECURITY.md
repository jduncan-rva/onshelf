# Security Policy

## Reporting a vulnerability

Please report security issues privately. Do not open a public GitHub issue, pull request, or discussion for a suspected vulnerability.

- Use GitHub private vulnerability reporting: open the repository's **Security** tab and choose **Report a vulnerability** (security advisory).
- Include the affected version or commit, steps to reproduce, and the impact you expect.

We aim to acknowledge reports within a few days and will coordinate a fix and disclosure timeline with you.

## Supported versions

Only the latest release of OnShelf receives security fixes. Run the most recent release, or `main` if you build from source.

## Trust boundaries

OnShelf is a self-hosted, single-binary application. Its security depends on how it is deployed:

- **HTTPS reverse proxy.** Run OnShelf behind an HTTPS reverse proxy and set `ONSHELF_COOKIE_SECURE=1`. Session cookies are HTTP-only, but without this flag they are not marked `Secure`. Leave `ONSHELF_COOKIE_SECURE` off for plain HTTP. When it is on, the proxy must overwrite any client-supplied `X-Forwarded-Proto` with the actual scheme, and the OnShelf backend must not be reachable by untrusted clients, because OnShelf does not verify that a forwarded header came from a proxy. Trusted `X-Forwarded-Proto: https` then makes OnShelf send `Strict-Transport-Security: max-age=31536000` (no `includeSubDomains` or `preload`). Direct TLS requests always receive HSTS. Plain HTTP never does.
- **Data directory and master key.** The data directory (`ONSHELF_DATA_DIR`) holds the SQLite database and cover cache. Newly created data directories are `0700`; existing directories are not chmodded, so check them yourself. Stored Audiobookshelf tokens and AI provider API keys are encrypted at rest with AES-256-GCM using separate, domain-separated keys derived from a single externally provisioned 32-byte master key. `onshelf serve` requires exactly one of `ONSHELF_MASTER_KEY_FILE` (path to exactly 32 raw bytes, located outside `ONSHELF_DATA_DIR`) or `ONSHELF_MASTER_KEY_BASE64` (standard Base64 decoding to exactly 32 bytes). Startup fails loudly—without logging raw or encoded key material—if neither source is set, both are set, or the configured source is missing, unreadable, malformed, wrong length, or inside the data directory. OnShelf never creates key files in `ONSHELF_DATA_DIR` and has no `/data/*.key` fallback. A valid 32-byte master key that does not match existing ciphertext passes startup and fails at runtime when those credentials are decrypted. Offline CLI subcommands (`healthcheck`, `version`, `backup`, `check`, `import`, `export`, `user`) do not require the master key. Keep database backups and master-key backups separate so a leaked database snapshot cannot decrypt stored credentials.
- **Master-key cutover and rollback.** Legacy `/data/*.key` files are not read and old ciphertexts are not migrated. After cutover, perform a one-time re-save of the user's Audiobookshelf token and the admin LLM, embeddings, and reranker API keys in Settings. A failed initial rollout before re-saving can revert to the previous image/unit and unchanged data; after re-saving, the old release cannot decrypt newly sealed credentials. Keep pre-cutover recovery material (pre-upgrade database backup and any legacy `*.key` files) protected and separate from the active data directory.
- **Outbound integration endpoints.** Saving or testing the LLM, embeddings, and reranker endpoints requires the control-registry instance-admin grant, not the family `admin` role; other family admins get `403`. Serve force-disables stored AI providers in any family with no instance-admin member, so a one-family install, whose bootstrap owner holds the grant, keeps its providers. Audiobookshelf URLs are entered per account but must match the operator allowlist `ONSHELF_AUDIOBOOKSHELF_URLS`, enforced at save, test, and every sync of already-stored URLs. OnShelf does not defend against a malicious endpoint an instance admin or operator chose to configure. See [DESIGN.md](DESIGN.md) for the contract.
- **Instance administration.** The first family's owner receives the instance admin grant during setup, and offline operators can also grant it with `onshelf user create --instance-admin`. Further grants and revocations over HTTP (`PUT`/`DELETE /api/v1/families/{id}/instance-admins/{user_id}`) exist only when the operator sets `ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES=1`; the default is off, and both routes then return `403`. The last-grant guard refuses revoking the final holder with `409`. The grant controls the family lifecycle (`/api/v1/families`) and instance operations such as version checks and OpenWarnings sync. A family `admin` role never implies it. Suspending a family (`PATCH /api/v1/families/{id}` with `suspended`) makes it non-routable and fails its requests closed; `DELETE` removes the family's storage, so take a backup first. Family routes add no role gating beyond the instance grant; outbound endpoint hardening and per-family limits are separate controls. Protect instance-admin credentials accordingly.
- **Trusted proxies.** Auth throttling ignores `X-Forwarded-For` from untrusted peers. Loopback is trusted by default; `ONSHELF_TRUSTED_PROXIES` optionally adds comma-separated IPs or CIDRs (whitespace is trimmed; empty means unset). Configure only proxies that sanitize forwarding headers: for trusted peers, the chain is walked right-to-left across header lines to the first untrusted address, falling back to the peer on malformed or exhausted chains. Invalid entries prevent startup.
- **Server timeouts.** The server bounds `ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout` (set above the 90s LLM client timeout, about 120s) and `IdleTimeout`. Long-running import, export, sync, backfill and MCP routes get extended per-request deadlines. Keep it behind a proxy that also enforces request limits.
- **Import and search bounds.** Uploads are size-limited and oversized ones are rejected with `413`. Concurrent imports are capped and excess requests get `429`. Row, ISBN and runs-per-row counts are capped. Search `q` is truncated to 256 characters and 16 terms. More than 20 `genre` filters or more than 20 `tag` filters returns `400`. Ratings reject NaN and Infinity values.
- **Endpoint rate limits.** Expensive authenticated API routes enforce bounded in-memory, per-server fixed-window limits with per-user and strictly higher household-wide caps after authentication/admin checks (so unauthenticated or unauthorized calls consume no budget). Both buckets are checked atomically before either is consumed; rejected requests return `429` with a positive integer `Retry-After` header in seconds and JSON `{"error": "..."}`. Limits apply to imports (`POST /api/v1/import/storygraph`, `/import/goodreads`, `/import/isbns`: 10/15m per user, 20/15m household, alongside the 2 concurrent-import cap), metadata lookup and enrichment (`GET /api/v1/lookup`, `POST /api/v1/works/{id}/enrich`, `/authors/{id}/enrich`, `/series/{id}/enrich`: 60/1m per user, 120/1m household), Discover refresh (`POST /api/v1/discover/refresh`: 6/15m per user, 15/15m household), and AI extraction, tag indexing, and embedding backfills (`POST /api/v1/works/{id}/impression/extract`, `/impression-extractions/backfill`, `/works/{id}/tags/index`, `/works/tags/backfill`, `/household/embeddings/backfill`: 20/15m per user, 40/15m household).
- **Per-family resource caps.** `ONSHELF_FAMILY_MAX_MEMBERS` (default `50`), `ONSHELF_FAMILY_MAX_WORKS` (default `100000`), and `ONSHELF_FAMILY_MAX_COVER_MIB` (default `4096`, in MiB) bound how much one family can add: members, catalog works, and cover-cache bytes. `0` means unlimited, and a negative or non-integer value fails startup. The caps limit only new admissions and never remove or hide data. A family that is over a cap, including after an operator lowers the cap, keeps full read, edit, delete, and match access to existing works. Denials return `403` with `family member limit reached` or `family work limit reached`, and each one writes a `family_limit` audit record. The caps protect shared disk and resources from one family's growth; they are not a defense against a malicious operator.
- **Formula-safe CSV export.** Exported CSV cells that start with spreadsheet formula characters are neutralised, so opening an export in a spreadsheet does not execute injected formulas. Re-importing an export remains lossless.

Accounts are local bcrypt passwords, optional OIDC SSO, or SHA-256-hashed API keys. Protect API keys and passwords as you would any other credential.

## Security audit log

OnShelf emits structured JSON security audit records via `slog` with `msg` set to `"audit"` so operators can inspect and alert on authentication, account, API key, and integration changes in their existing log pipeline.

### Record fields

Each record includes:

- `time` — RFC 3339 timestamp
- `level` — log level
- `msg` — always `"audit"`
- `event` — event name (listed below)
- `outcome` — `success`, `failure`, `throttled`, or `denied`
- `actor_id` — ID of the acting account when known
- `actor_role` — role of the acting account when known
- `target_id` — ID of the affected user, API key, or resource when applicable
- `client_ip` — resolved client IP (honors `X-Forwarded-For` only from loopback or `ONSHELF_TRUSTED_PROXIES`)
- `reason` — optional machine-readable reason on failures or throttled attempts
- `account_fingerprint` — optional non-secret fingerprint on failed logins instead of the raw email

### Audited events

- **Authentication:** `auth.setup`, `auth.login`, `auth.logout`, `auth.sso_login`, `auth.access_token`, `auth.password_change`
- **Accounts:** `user.create`, `user.password_reset`
- **API keys:** `api_key.create`, `api_key.revoke`
- **Settings:** `settings.llm.update`, `settings.embedding.update`, `settings.reranker.update`, `settings.openwarnings.update`, `settings.search_links.update`
- **Connectors:** `audiobookshelf.link`, `audiobookshelf.unlink`
- **Limits:** `family_limit` (`outcome` `denied`, with `limit` set to `members`, `works`, or `cover_bytes`, `max` set to the configured cap, and `family_id`)

### Redaction guarantee

Audit records never include secrets or credential material: no passwords, password hashes, session tokens, API keys, OIDC tokens, `Authorization` headers, encryption keys, or provider keys.
