#!/usr/bin/env bash
# Cross-compiles the static OnShelf release binaries (linux/amd64, linux/arm64,
# darwin/amd64, darwin/arm64, windows/amd64) directly inside stack-go with warm
# Go/npm caches and writes dist/onshelf-binaries.tar.gz containing the tarballs,
# SHA256SUMS, and metadata.json.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd "$script_dir/.." && pwd)"
# shellcheck source=deploy/build-stamp.sh
source "$script_dir/build-stamp.sh" --canonical

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

stage_dir="$(mktemp -d)"
pkg_root="$(mktemp -d)"
cleanup() {
  rm -rf "$stage_dir" "$pkg_root"
}
trap cleanup EXIT

cd "$repo_root"

echo "Building web assets..."
(cd "$repo_root/web" && npm ci --no-audit --no-fund && npm run build)
touch "$repo_root/web/dist/.keep"

echo "Building release binaries ${VERSION} for commit=${COMMIT}..."
ldflags="-s -w -X github.com/jduncan-rva/onshelf/internal/version.Version=${VERSION} -X github.com/jduncan-rva/onshelf/internal/version.Commit=${COMMIT} -X github.com/jduncan-rva/onshelf/internal/version.BuildTime=${BUILD_TIME}"

for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  os="${target%/*}"
  arch="${target#*/}"
  bin="onshelf"
  if [ "$os" = "windows" ]; then
    bin="onshelf.exe"
  fi
  pkg="${pkg_root}/${os}-${arch}"
  mkdir -p "$pkg"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "$ldflags" -o "${pkg}/${bin}" ./cmd/onshelf
  tar -C "$pkg" -czf "${stage_dir}/onshelf-${VERSION}-${os}-${arch}.tar.gz" "$bin"
done

shopt -s nullglob
tarballs=("${stage_dir}"/onshelf-*.tar.gz)
if [ "${#tarballs[@]}" -eq 0 ]; then
  echo "build-binaries.sh: no release tarballs produced" >&2
  exit 1
fi
LC_ALL=C printf '%s\n' "${tarballs[@]}" | sort | while IFS= read -r tb; do
  printf '%s  %s\n' "$(sha256_file "$tb")" "$(basename "$tb")"
done > "${stage_dir}/SHA256SUMS"

printf '{"version":"%s","commit":"%s","build_time":"%s"}\n' "$VERSION" "$COMMIT" "$BUILD_TIME" > "${stage_dir}/metadata.json"

mkdir -p "$repo_root/dist"
out_bundle="$repo_root/dist/onshelf-binaries.tar.gz"
tar -C "$stage_dir" -czf "$out_bundle" .
echo "Wrote ${out_bundle}"
