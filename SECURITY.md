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

- **HTTPS reverse proxy.** Run OnShelf behind an HTTPS reverse proxy and set `ONSHELF_COOKIE_SECURE=1`. Session cookies are HTTP-only, but without this flag they are not marked `Secure`.
- **Data directory and key files.** The data directory (`ONSHELF_DATA_DIR`) holds the SQLite database and encryption key files. Newly created data directories are `0700`, and key files are created `0600`. Existing directories are not chmodded, so check them yourself. Anyone who can read the key files can decrypt stored connector credentials. At startup OnShelf logs a warning naming any `.key` file with group or world permission bits and suggests `chmod 600`; it still loads the file.
- **Admin-configured endpoints.** LLM URLs are set by an administrator and are treated as trusted. Audiobookshelf URLs are entered per account, so they are trusted as configured by that account holder. OnShelf does not defend against a malicious endpoint a trusted operator chose to configure.
- **Server timeouts.** The server bounds `ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout` (set above the 90s LLM client timeout, about 120s) and `IdleTimeout`. Long-running import, export, sync, backfill and MCP routes get extended per-request deadlines. Keep it behind a proxy that also enforces request limits.
- **Import and search bounds.** Uploads are size-limited and oversized ones are rejected with `413`. Concurrent imports are capped and excess requests get `429`. Row, ISBN and runs-per-row counts are capped. Search `q` is truncated to 256 characters and 16 terms. More than 20 `genre` filters or more than 20 `tag` filters returns `400`. Ratings reject NaN and Infinity values.
- **Formula-safe CSV export.** Exported CSV cells that start with spreadsheet formula characters are neutralised, so opening an export in a spreadsheet does not execute injected formulas. Re-importing an export remains lossless.

Accounts are local bcrypt passwords, optional OIDC SSO, or SHA-256-hashed API keys. Protect API keys and passwords as you would any other credential.
