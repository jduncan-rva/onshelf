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
- **Data directory and key files.** The data directory (`ONSHELF_DATA_DIR`) holds the SQLite database and encryption key files. Restrict it to the service user: directories `0700`, key files `0600`. Anyone who can read the key files can decrypt stored connector credentials.
- **Admin-configured endpoints.** LLM and Audiobookshelf URLs are set by an administrator and are treated as trusted. OnShelf does not defend against a malicious endpoint an administrator chose to configure.
- **Server timeouts.** The HTTP server sets read-header timeouts to limit slow-client resource use. Keep it behind a proxy that also enforces request limits.
- **Import and search bounds.** CSV imports are capped in size, and search inputs and ratings are bounded and validated (NaN and Infinity ratings are rejected).
- **Formula-safe CSV export.** Exported CSV cells that start with spreadsheet formula characters are neutralised, so opening an export in a spreadsheet does not execute injected formulas. Re-importing an export remains lossless.

Accounts are local bcrypt passwords, optional OIDC SSO, or SHA-256-hashed API keys. Protect API keys and passwords as you would any other credential.
