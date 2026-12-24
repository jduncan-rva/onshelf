#!/usr/bin/env bash
# Promotes prod-verified CI build artifacts to GHCR and GitHub Releases with
# zero rebuilds:
#   - Copies the exact digest-pinned multi-arch OCI manifest to ghcr.io
#   - Downloads and SHA-256-verifies the prebuilt binary bundle
#   - Idempotently creates the GitHub Release and uploads binaries + SHA256SUMS
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=deploy/github-release-lib.sh
source "$script_dir/github-release-lib.sh"

GHCR_IMAGE="${ONSHELF_GHCR_IMAGE:-ghcr.io/${GITHUB_REPO}}"
SRC_TLS_VERIFY="${ONSHELF_REGISTRY_TLS_VERIFY:-false}"

release_init

IMAGE_REF="$(release_output onshelf-image image_ref)"
if [[ ! "$IMAGE_REF" =~ @sha256:[0-9a-f]{64}$ ]]; then
  release_fail "onshelf-image.image_ref must be digest-pinned, got: $IMAGE_REF"
fi

work_dir="$(mktemp -d)"
cleanup() {
  rm -rf "$work_dir"
}
trap cleanup EXIT

download_bundle "$work_dir"

dest_auth_args=()
if [ -n "${REGISTRY_AUTH_FILE:-}" ] && [ -r "${REGISTRY_AUTH_FILE}" ]; then
  dest_auth_args=(--dest-authfile "$REGISTRY_AUTH_FILE")
fi

echo "Copying verified multi-arch manifest ${IMAGE_REF} to ${GHCR_IMAGE}:${VERSION} and :latest..."
skopeo copy --all \
  --src-tls-verify="$SRC_TLS_VERIFY" \
  ${dest_auth_args[@]+"${dest_auth_args[@]}"} \
  "docker://${IMAGE_REF}" \
  "docker://${GHCR_IMAGE}:${VERSION}"

skopeo copy --all \
  --src-tls-verify="$SRC_TLS_VERIFY" \
  ${dest_auth_args[@]+"${dest_auth_args[@]}"} \
  "docker://${IMAGE_REF}" \
  "docker://${GHCR_IMAGE}:latest"

resp_file="${work_dir}/gh-resp.json"
http_code="$(gh_lookup_release "$resp_file")"
if [ "$http_code" = "200" ]; then
  echo "GitHub Release ${VERSION} already exists; updating assets..."
elif [ "$http_code" = "404" ]; then
  echo "Creating GitHub Release ${VERSION} for commit ${COMMIT}..."
  release_body="Multi-arch container image (linux/amd64, linux/arm64):

\`\`\`bash
podman pull ${GHCR_IMAGE}:${VERSION}
# or
docker pull ${GHCR_IMAGE}:${VERSION}
\`\`\`

Static \`CGO_ENABLED=0\` binaries and \`SHA256SUMS\` are attached below."
  payload="$("$PYTHON" -c '
import json, sys
tag, target, body = sys.argv[1:]
print(json.dumps({"tag_name": tag, "target_commitish": target, "name": tag, "body": body,
                  "draft": False, "prerelease": False, "generate_release_notes": True}))
' "$VERSION" "$COMMIT" "$release_body")"
  create_code="$(gh_curl -o "$resp_file" -w '%{http_code}' -X POST \
    -H "Content-Type: application/json" \
    -d "$payload" \
    "${GITHUB_API}/repos/${GITHUB_REPO}/releases")"
  if [ "$create_code" != "201" ]; then
    release_fail "create release failed: HTTP ${create_code} $(cat "$resp_file")"
  fi
else
  release_fail "lookup release ${VERSION} failed: HTTP ${http_code} $(cat "$resp_file")"
fi

use_release "$resp_file"

shopt -s nullglob
tarballs=("${BUNDLE_DIR}"/onshelf-*.tar.gz)
if [ "${#tarballs[@]}" -eq 0 ]; then
  release_fail "no onshelf-*.tar.gz files found in bundle"
fi
for tb in "${tarballs[@]}"; do
  upload_asset "$tb"
done
upload_asset "${BUNDLE_DIR}/SHA256SUMS"

echo "Published GitHub Release ${VERSION} and GHCR tags ${VERSION}, latest"
