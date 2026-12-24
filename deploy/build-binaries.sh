#!/usr/bin/env bash
# Cross-compiles the static OnShelf release binaries (linux/amd64, linux/arm64,
# darwin/amd64, darwin/arm64, windows/amd64) once in CI and writes
# dist/onshelf-binaries.tar.gz containing the tarballs, SHA256SUMS, and
# metadata.json.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd "$script_dir/.." && pwd)"
# shellcheck source=deploy/build-stamp.sh
source "$script_dir/build-stamp.sh" --canonical

strip_scheme() {
  local raw="$1"
  raw="${raw#https://}"
  raw="${raw#http://}"
  printf '%s' "${raw%/}"
}

REGISTRY="$(strip_scheme "${WEDGWOOD_REGISTRY_DEFAULT:-${WEDGWOOD_REGISTRY:-apps.tail73a9d1.ts.net:5000}}")"
TLS_VERIFY="${ONSHELF_REGISTRY_TLS_VERIFY:-false}"

auth_args=()
if [ -n "${REGISTRY_AUTH_FILE:-}" ] && [ -r "${REGISTRY_AUTH_FILE}" ]; then
  auth_args=(--authfile "$REGISTRY_AUTH_FILE")
fi

stage_dir="$(mktemp -d)"
cleanup() {
  rm -rf "$stage_dir"
}
trap cleanup EXIT

cd "$repo_root"

echo "Building release binaries ${VERSION} for commit=${COMMIT}..."
buildah build \
  --file deploy/Containerfile \
  --target binaries-out \
  --output "type=local,dest=${stage_dir}" \
  --tls-verify="$TLS_VERIFY" \
  ${auth_args[@]+"${auth_args[@]}"} \
  --build-arg "VERSION=${VERSION}" \
  --build-arg "COMMIT=${COMMIT}" \
  --build-arg "BUILD_TIME=${BUILD_TIME}" \
  --build-arg "NODE_IMAGE=${REGISTRY}/wedgwood/stack-node:latest" \
  --build-arg "GO_IMAGE=${REGISTRY}/wedgwood/stack-go:latest" \
  --volume /go/pkg/mod:/go/pkg/mod \
  --volume /go/cache:/go/cache \
  --volume /cache/npm:/cache/npm \
  .

for required in SHA256SUMS metadata.json; do
  if [ ! -s "${stage_dir}/${required}" ]; then
    echo "build-binaries.sh: missing ${required} in build output" >&2
    exit 1
  fi
done

mkdir -p "$repo_root/dist"
out_bundle="$repo_root/dist/onshelf-binaries.tar.gz"
tar -C "$stage_dir" -czf "$out_bundle" .
echo "Wrote ${out_bundle}"
