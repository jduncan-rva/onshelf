# OnShelf

**Do we already own this at home, and have I read it?**

OnShelf is a self-hosted home library and reading essentials tracker. Scan a barcode in a bookstore, see whether a copy is already on the shelf, and check your reading history in under a second.

It ships as one static, zero-CGO Go binary with an embedded Svelte 5 web app, a SQLite database, and a local cover cache. Homepage: [onshelf.cc](https://onshelf.cc/) · Docs: [onshelf.cc/docs](https://onshelf.cc/docs/) · License: [MIT](LICENSE)

## Screenshots

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://static.onshelf.cc/screenshots/scan-check-dark.png">
  <img alt="Bookstore check result: you already own this book at home" src="https://static.onshelf.cc/screenshots/scan-check-light.png" width="360">
</picture>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://static.onshelf.cc/screenshots/catalog-dark.png">
  <img alt="Catalog view of the household library" src="https://static.onshelf.cc/screenshots/catalog-light.png" width="720">
</picture>

## Features

- **Bookstore check and barcode scanning.** Scan an ISBN with the browser camera or type it in. OnShelf matches the exact edition and also the same work in another format, so a paperback in the store matches the hardcover at home. Results say plainly whether you have a print copy, an audiobook, both, or only an ebook.
- **Shared catalog, private reading.** Books, editions and series are shared by the household. Each person keeps their own copies, status, ratings, notes, tags and reading history, so one person's reading never leaks into another's view.
- **Reading states and history.** Track *To Be Read*, *Reading*, *Read* and *Did Not Finish*. Re-reads are recorded as separate read runs, so you keep the full timeline.
- **Series gaps.** See which volumes of a series you are missing.
- **Full-text search and filters.** Search titles, authors and notes, and filter by genre, format and personal tags.
- **Offline bookstore check.** Sign in and sync once, and the scan view keeps working when the server is unreachable (secure browser context required).
- **Metadata and covers.** Book details come from Open Library, with Google Books and optional Hardcover as fallbacks. Covers are cached locally, and you can override any field by hand.
- **Imports and exports.** Idempotent StoryGraph CSV, Goodreads CSV, and bulk ISBN imports, plus StoryGraph CSV and lossless JSON v1 exports.
- **Audiobookshelf connector.** Optional, per-user sync of your audiobook library.
- **Single sign-on (optional).** Sign in through one OAuth2/OIDC provider such as Keycloak, PocketID or Authentik, alongside local accounts.
- **Optional AI features.** Off by default. Connect an OpenAI-compatible endpoint for impression extraction, semantic search, reranking, and verified Discover recommendations.
- **AI agent integration.** A built-in MCP server lets assistants look up and update your library with an API key you create in Settings.
- **REST API.** A documented JSON API with an OpenAPI 3.1 spec for scripts and integrations.

## Quickstart

### Run with Docker or Podman (recommended)

Multi-arch images (`linux/amd64`, `linux/arm64`) are published to `ghcr.io/jduncan-rva/onshelf` on every release:

```bash
docker run --rm -p 127.0.0.1:8089:8089 -v onshelf-data:/data ghcr.io/jduncan-rva/onshelf:latest
# or with Podman:
podman run --rm -p 127.0.0.1:8089:8089 -v onshelf-data:/data ghcr.io/jduncan-rva/onshelf:latest
```

Open <http://localhost:8089> and create the first admin account. For persistent deployments, see the ready-to-use templates in [`deploy/examples/`](deploy/examples/) (`compose.yaml`, `onshelf.container`, `onshelf.service`, `.env.example`, `fly.toml`, `render.yaml`, `railway.json`).

### Pre-built binaries & building from source

Download static `CGO_ENABLED=0` binaries for Linux, macOS, and Windows from [GitHub Releases](https://github.com/jduncan-rva/onshelf/releases), or build locally with Go and Node.js:

```bash
git clone https://github.com/jduncan-rva/onshelf.git
cd onshelf
make run
```

Open <http://localhost:8085>. Data is stored in `./data` by default; set `ONSHELF_DATA_DIR` and `ONSHELF_ADDR` (or `PORT`) to change that.

For a production Podman Quadlet host, keep host-local secrets and overrides in `/etc/onshelf/onshelf.env`, a root-owned file with mode `0600`; see [self-hosting](https://onshelf.cc/docs/self-hosting/#host-overrides) and [cloud hosting](https://onshelf.cc/docs/cloud-hosting/) for deployment guides.

### Configuration

Configuration is entirely through environment variables. The most common ones:

| Variable | Default | Purpose |
| --- | --- | --- |
| `ONSHELF_ADDR` | `:8085` | HTTP listen address |
| `PORT` | unset (`8089` in container) | Listen-port fallback when `ONSHELF_ADDR` is unset |
| `ONSHELF_DATA_DIR` | `./data` | Database, encryption keys and cover cache |
| `ONSHELF_COOKIE_SECURE` | `0` | Set to `1` when served over HTTPS |
| `ONSHELF_DISABLE_ENRICHMENT` | `0` | Set to `1` to turn off outbound metadata lookups |

The full list is in the [configuration reference](https://onshelf.cc/docs/reference/). Setup guides cover [self-hosting](https://onshelf.cc/docs/self-hosting/), [upgrading](https://onshelf.cc/docs/upgrading/), [cloud hosting](https://onshelf.cc/docs/cloud-hosting/), [single sign-on](https://onshelf.cc/docs/sso/), [integrations](https://onshelf.cc/docs/integrations/), and [troubleshooting](https://onshelf.cc/docs/troubleshooting/).

## Documentation

- **Guides and reference:** [onshelf.cc/docs](https://onshelf.cc/docs/)
- **Design and UX:** [DESIGN.md](DESIGN.md), [UX.md](UX.md), [BRAND.md](BRAND.md)
- **API contract:** `internal/api/openapi.yaml`, served at `/api/v1/openapi.yaml`

## Contributing

Bug reports and feature ideas are welcome via GitHub Issues. OnShelf is maintained internally, so external pull requests are not accepted (unsolicited PRs are closed automatically); forks are welcome under the [MIT License](LICENSE). Read [CONTRIBUTING.md](CONTRIBUTING.md) and our [Code of Conduct](CODE_OF_CONDUCT.md) before opening an issue. To report a security issue, follow [SECURITY.md](SECURITY.md) rather than opening a public issue.

## License

OnShelf is released under the [MIT License](LICENSE).
