# OnShelf

**Do we already own this at home, and have I read it?**

OnShelf is a self-hosted home library and reading essentials tracker. Scan a barcode in a bookstore, see whether a copy is already on the shelf, and check your reading history in under a second.

It ships as one static, zero-CGO Go binary with an embedded Svelte 5 web app, a SQLite database, and a local cover cache. Homepage: [onshelf.cc](https://onshelf.cc/) · Docs: [onshelf.cc/docs](https://onshelf.cc/docs/) · License: [MIT](LICENSE)

## Screenshots

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="site/public/assets/screenshots/scan-check-dark.png">
  <img alt="Bookstore check result: you already own this book at home" src="site/public/assets/screenshots/scan-check-light.png" width="360">
</picture>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="site/public/assets/screenshots/catalog-dark.png">
  <img alt="Catalog view of the household library" src="site/public/assets/screenshots/catalog-light.png" width="720">
</picture>

## Features

- **Bookstore check and barcode scanning.** Scan an ISBN with the browser camera or type it in. OnShelf matches the exact edition and also the same work in another format, so a paperback in the store matches the hardcover at home. Results say plainly whether you have a print copy, an audiobook, both, or only an ebook.
- **Shared catalog, private reading.** Books, editions and series are shared by the household. Each person keeps their own copies, status, ratings, notes, tags and reading history, so one person's reading never leaks into another's view.
- **Reading states and history.** Track *To Be Read*, *Reading*, *Read* and *Did Not Finish*. Re-reads are recorded as separate read runs, so you keep the full timeline.
- **Series gaps.** See which volumes of a series you are missing.
- **Full-text search and filters.** Search titles, authors and notes, and filter by genre, format and personal tags.
- **Offline bookstore check.** Sign in and sync once, and the scan view keeps working when the server is unreachable (secure browser context required).
- **Metadata and covers.** Book details come from Open Library, with Google Books and optional Hardcover as fallbacks. Covers are cached locally, and you can override any field by hand.
- **StoryGraph import.** Re-runnable CSV import that keeps ratings, multiple read dates and owned formats without creating duplicates.
- **Audiobookshelf connector.** Optional, per-user sync of your audiobook library.
- **Single sign-on (optional).** Sign in through one OAuth2/OIDC provider such as Keycloak, PocketID or Authentik, alongside local accounts.
- **AI agent integration.** A built-in MCP server lets assistants look up and update your library with an API key you create in Settings.
- **REST API.** A documented JSON API with an OpenAPI 3.1 spec for scripts and integrations.

## Quickstart

### Run locally

You need Go and Node.js for the web build.

```bash
git clone https://github.com/jduncan-rva/onshelf.git
cd onshelf
make run
```

Then open <http://localhost:8085>. The first visit asks you to create the admin account. Data is stored in `./data` by default; set `ONSHELF_DATA_DIR` and `ONSHELF_ADDR` to change that.

### Run the container with Podman

The reference image is built from `deploy/Containerfile`, which compiles the web app and the Go binary in one build:

```bash
podman build -f deploy/Containerfile -t onshelf:local .
podman run --rm -p 8089:8089 -v onshelf-data:/data onshelf:local
```

Open <http://localhost:8089> and create the admin account. The container listens on port 8089 and stores its data in `/data`.

For a production host, `deploy/onshelf.container` is a rootful Podman Quadlet unit. Host-local secrets and overrides belong in `/etc/onshelf/onshelf.env`, a root-owned file with mode `0600`; see [Host Environment Overrides](#host-environment-overrides) for the details.

### Configuration

Configuration is entirely through environment variables. The most common ones:

| Variable | Default | Purpose |
| --- | --- | --- |
| `ONSHELF_ADDR` | `:8085` | HTTP listen address |
| `ONSHELF_DATA_DIR` | `./data` | Database, encryption keys and cover cache |
| `ONSHELF_COOKIE_SECURE` | `0` | Set to `1` when served over HTTPS |
| `ONSHELF_DISABLE_ENRICHMENT` | `0` | Set to `1` to turn off outbound metadata lookups |

The full list is in the [configuration reference](https://onshelf.cc/docs/reference/). Setup guides cover [self-hosting](https://onshelf.cc/docs/self-hosting/), [single sign-on](https://onshelf.cc/docs/sso/) and [integrations](https://onshelf.cc/docs/integrations/), including Audiobookshelf.

## Host Environment Overrides

`deploy/deploy.sh` replaces the Quadlet unit on every deploy, so local settings live outside the repository in `/etc/onshelf/onshelf.env`:

```bash
sudo install -d -o root -g root -m 0700 /etc/onshelf
sudo install -o root -g root -m 0600 /dev/null /etc/onshelf/onshelf.env
sudoedit /etc/onshelf/onshelf.env
sudo systemctl restart onshelf.service
```

Use one `KEY=VALUE` per line in systemd `EnvironmentFile` format. Only SSO, metadata, Audiobookshelf and enrichment settings are forwarded into the container; deployment defaults such as the data path and port stay fixed in the Quadlet unit.

## Documentation

- **Guides and reference:** [onshelf.cc/docs](https://onshelf.cc/docs/)
- **Design and UX:** [DESIGN.md](DESIGN.md), [UX.md](UX.md), [BRAND.md](BRAND.md)
- **API contract:** `internal/api/openapi.yaml`, served by the running server

## Contributing

Bug reports, fixes and feature ideas are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request. To report a security issue, follow the [security overview](https://onshelf.cc/docs/reference/#security) rather than opening a public issue.

## License

OnShelf is released under the [MIT License](LICENSE).
