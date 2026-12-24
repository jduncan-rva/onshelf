# Contributing to OnShelf

Thanks for helping. This file covers how to set up, build, and check a change. For what the project is and how it is laid out, see [README.md](README.md). For internal engineering rules, see [AGENTS.md](AGENTS.md).

## Prerequisites

- **Go** — the version in `go.mod` (currently `go 1.26.0`).
- **Node.js and npm** — used only for the Svelte 5 SPA in `web/`. The release container builds with Node 22.
- **make** and **git**.

No C toolchain is needed. OnShelf must build with `CGO_ENABLED=0` (it uses `modernc.org/sqlite`), so keep it that way: prefer the standard library, and do not add dependencies that require cgo.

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

Before reporting a Go change done, run `make test-go`. Run `make test` only when you touch `web/` or need the full gate. Run `make fmt-check` before any Go test, including focused `go test -run ...` runs. To fix formatting, run `gofmt -w` on the reported files.

## Formatting

Go code is formatted with `gofmt`. Run `gofmt -w <file>` to fix a file, or `make fmt-check` to see every file that needs it. Web code follows the existing Svelte and TypeScript style in `web/src`.

## Embedded web assets

`web/embed.go` embeds `web/dist`. Keep `web/dist/.keep` tracked in git so `go build` and `go test` compile without running Vite first. Never delete it. `make clean` preserves it.

## The `site/` module

`site/` is the independent static `onshelf.cc` site. It has its own nested Go module (`site/go.mod`) and is not part of `make test`. Its checks run from `site/`, as described in [site/README.md](site/README.md):

```sh
cd site && test -z "$(gofmt -l .)" && go vet ./... && go test ./... && go run ./tools/sitecheck public
```

Run these when you change anything under `site/`.

## Design and specs

Read these before changing UI or user-facing copy:

- [DESIGN.md](DESIGN.md) — engineering design specification.
- [UX.md](UX.md) — UX and interaction rules.
- [BRAND.md](BRAND.md) — brand and visual tokens.

Changes to REST routes must keep `internal/api/openapi.yaml`, MCP tools, CLI behavior, and these docs in step. See [AGENTS.md](AGENTS.md) for the full contract rules.

## Pull requests

- Keep changes focused. One behavior per change.
- Run the checks above that match what you touched.
- Describe what changed and how you verified it.
