.PHONY: web web-deps build-web build build-linux fmt-check test-go test-web test run clean

ONSHELF_ADDR ?= :8085
ONSHELF_DATA_DIR ?= ./data

web:
	cd web && npm install && npm run build
	@touch web/dist/.keep

web-deps:
	cd web && ([ -d node_modules ] || npm install --no-audit --no-fund)

build-web: web-deps
	cd web && npm run build
	@touch web/dist/.keep

build: build-web
	VERSION='$(subst ','\'',$(VERSION))' COMMIT='$(subst ','\'',$(COMMIT))' BUILD_TIME='$(subst ','\'',$(BUILD_TIME))' \
		bash -euo pipefail -c '\
			v="$${VERSION:-dev}"; \
			c="$${COMMIT:-$$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}"; \
			t="$${BUILD_TIME:-$$(date -u +%Y-%m-%dT%H:%M:%SZ)}"; \
			LDFLAGS="-s -w -X github.com/jduncan-rva/onshelf/internal/version.Version=$${v} -X github.com/jduncan-rva/onshelf/internal/version.Commit=$${c} -X github.com/jduncan-rva/onshelf/internal/version.BuildTime=$${t}"; \
			CGO_ENABLED=0 go build -ldflags "$${LDFLAGS}" -o bin/onshelf ./cmd/onshelf'

build-linux: build-web
	@mkdir -p bin/linux-amd64 bin/linux-arm64
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "-s -w" -o bin/linux-amd64/onshelf ./cmd/onshelf
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags "-s -w" -o bin/linux-arm64/onshelf ./cmd/onshelf

fmt-check:
	@set -e; out=$$(gofmt -l .); if [ -n "$$out" ]; then printf 'unformatted Go files (run gofmt -w):\n%s\n' "$$out" >&2; exit 1; fi

test-go: fmt-check
	go vet ./...
	go test -timeout 15m ./...

test-web: web-deps
	cd web && npm test

test: test-go test-web build-web
	test -f web/dist/.keep

run: build
	ONSHELF_ADDR=$(ONSHELF_ADDR) ONSHELF_DATA_DIR=$(ONSHELF_DATA_DIR) ./bin/onshelf serve

clean:
	rm -rf bin
	find web/dist -mindepth 1 ! -name '.keep' -delete 2>/dev/null || true
