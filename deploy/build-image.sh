#!/usr/bin/env bash
# Builds the multi-arch (linux/amd64, linux/arm64) OnShelf OCI image manifest
# once in CI and pushes it to the default OCI registry, recording the digest
# for Wedgwood release promotion.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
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
PLATFORMS="${ONSHELF_IMAGE_PLATFORMS:-linux/amd64,linux/arm64}"
MANIFEST_NAME="onshelf-multiarch-${VERSION}"
DEST_IMAGE="${REGISTRY}/onshelf/onshelf:${VERSION}"

auth_args=()
if [ -n "${REGISTRY_AUTH_FILE:-}" ] && [ -r "${REGISTRY_AUTH_FILE}" ]; then
  auth_args=(--authfile "$REGISTRY_AUTH_FILE")
fi

# Clean up any leftover local manifest of the same name before building.
buildah manifest rm "$MANIFEST_NAME" >/dev/null 2>&1 || true

echo "Building multi-arch image ${DEST_IMAGE} (${PLATFORMS}) for commit=${COMMIT}..."
buildah build \
  --file deploy/Containerfile \
  --platform "$PLATFORMS" \
  --manifest "$MANIFEST_NAME" \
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

digest_args=()
if [ -n "${WEDGWOOD_OUTPUT_DIR:-}" ]; then
  mkdir -p "$WEDGWOOD_OUTPUT_DIR"
  digest_args=(--digestfile "${WEDGWOOD_OUTPUT_DIR}/onshelf-image")
fi

echo "Pushing multi-arch manifest to docker://${DEST_IMAGE}..."
buildah manifest push --all \
  --tls-verify="$TLS_VERIFY" \
  ${auth_args[@]+"${auth_args[@]}"} \
  ${digest_args[@]+"${digest_args[@]}"} \
  "$MANIFEST_NAME" \
  "docker://${DEST_IMAGE}"

buildah manifest rm "$MANIFEST_NAME" >/dev/null 2>&1 || true
