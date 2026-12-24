# Contributing to OnShelf

Thank you for your interest in OnShelf.

## Policy: issues welcome, no pull requests

OnShelf is open source under the [MIT License](LICENSE), and it is developed and maintained internally. **We do not accept external pull requests on GitHub**, and unsolicited pull requests are closed automatically without review.

What *is* welcome:

- **Bug reports** — open an issue using the [bug report template](.github/ISSUE_TEMPLATE/bug_report.md). Include your OnShelf version (`onshelf version` or image digest), install method, browser/OS, and steps to reproduce.
- **Feature requests & design feedback** — open an issue using the [feature request template](.github/ISSUE_TEMPLATE/feature_request.md). Describe the problem you are trying to solve and any constraints.
- **Documentation fixes** — open a bug report issue naming the page and what is wrong or missing.
- **Security vulnerabilities** — do not open a public issue. Report them privately through GitHub Security Advisories as described in [SECURITY.md](SECURITY.md).

## Forking

Because OnShelf is released under the [MIT License](LICENSE), you are free to fork the repository, modify it for your own needs, and build or distribute your own version under the terms of the license.

The sections below are provided for anyone building from source, verifying releases, or maintaining a fork.

## Prerequisites

- **Go** — the version in `go.mod` (currently `go 1.26.0`).
- **Node.js and npm** — used only for the Svelte 5 SPA in `web/`. The release container builds with Node 22.
- **make** and **git**.

No C toolchain is needed. OnShelf builds with `CGO_ENABLED=0` (it uses `modernc.org/sqlite`): prefer the standard library, and avoid dependencies that require cgo.

## Dev setup and run

```sh
make run    # builds the SPA and binary, then starts `onshelf serve`
```

`make run` listens on `:8085` and stores data in `./data`. Override with `ONSHELF_ADDR` and `ONSHELF_DATA_DIR`:

```sh
make run ONSHELF_ADDR=:9000 ONSHELF_DATA_DIR=/tmp/onshelf-data
```

Build artifacts go to `bin/`. `make clean` removes `bin/` and the generated `web/dist` output, keeping `web/dist/.keep`.

For frontend iteration with hot reload, run `npm run dev` inside `web/` in a separate terminal while the Go server runs.

## Make targets

| Target | What it does |
| :--- | :--- |
| `make run` | Build the SPA and binary, then run `onshelf serve`. |
| `make build` | Build the SPA and `bin/onshelf` with version metadata. |
| `make build-linux` | Build static `linux/amd64` and `linux/arm64` binaries into `bin/`. |
| `make web` / `make build-web` | Build the SPA into `web/dist`. `web` also runs `npm install`. |
| `make fmt-check` | Fail if `gofmt -l .` reports any Go file. |
| `make test-go` | `fmt-check`, then `go vet ./...` and `go test -timeout 15m ./...`. |
| `make test-web` | Install web dependencies if needed, then `npm test` in `web/`. |
| `make test` | `test-go`, `test-web`, a web build, and the `web/dist/.keep` check. |
| `make clean` | Remove `bin/` and generated web output. |

Run `make fmt-check` before any Go test, including focused `go test -run ...` runs. Run `gofmt -w` on any reported files.

## Formatting

Go code is formatted with `gofmt`. Web code follows the existing Svelte and TypeScript style in `web/src`.

## Embedded web assets

`web/embed.go` embeds `web/dist`. Keep `web/dist/.keep` tracked in git so `go build` and `go test` compile without running Vite first. `make clean` preserves it.

## The `site/` module

`site/` is the independent static `onshelf.cc` site. It has its own nested Go module (`site/go.mod`) and is not part of `make test`. Run its checks from `site/`, as described in [site/README.md](site/README.md):

```sh
cd site && test -z "$(gofmt -l .)" && go vet ./... && go test ./... && go run ./tools/sitecheck public
```

## Design and specs

Reference specs for the project:

- [DESIGN.md](DESIGN.md) — engineering design specification.
- [UX.md](UX.md) — UX and interaction rules.
- [BRAND.md](BRAND.md) — brand and visual tokens.
- [AGENTS.md](AGENTS.md) — repository layout and engineering invariants.
