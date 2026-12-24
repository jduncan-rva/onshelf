#!/usr/bin/env bash
# Promotes prod-verified CI build artifacts to GHCR and GitHub Releases with
# zero rebuilds:
#   - Copies the exact digest-pinned multi-arch OCI manifest to ghcr.io
#   - Downloads and SHA-256-verifies the prebuilt binary bundle
#   - Idempotently creates the GitHub Release and uploads binaries + SHA256SUMS
set -euo pipefail

GITHUB_REPO="${ONSHELF_GITHUB_REPO:-jduncan-rva/onshelf}"
GITHUB_API="${ONSHELF_GITHUB_API_URL:-https://api.github.com}"
GITHUB_UPLOAD_API="${ONSHELF_GITHUB_UPLOAD_URL:-https://uploads.github.com}"
GHCR_IMAGE="${ONSHELF_GHCR_IMAGE:-ghcr.io/${GITHUB_REPO}}"
SRC_TLS_VERIFY="${ONSHELF_REGISTRY_TLS_VERIFY:-false}"

if [ -z "${WEDGWOOD_RELEASE_OUTPUTS:-}" ]; then
  echo "publish-github-release.sh: WEDGWOOD_RELEASE_OUTPUTS is required" >&2
  exit 1
fi
if [ -z "${WEDGWOOD_API_URL:-}" ] || [ -z "${WEDGWOOD_POD_TOKEN:-}" ]; then
  echo "publish-github-release.sh: WEDGWOOD_API_URL and WEDGWOOD_POD_TOKEN are required" >&2
  exit 1
fi

TOKEN_FILE="${WEDGWOOD_SECRETS_DIR:-/run/secrets}/onshelf-github-release-token"
if [ ! -s "$TOKEN_FILE" ]; then
  echo "publish-github-release.sh: GitHub token secret missing or empty at $TOKEN_FILE" >&2
  exit 1
fi
GITHUB_TOKEN="$(tr -d '\r\n' < "$TOKEN_FILE")"
if [ -z "$GITHUB_TOKEN" ]; then
  echo "publish-github-release.sh: GitHub token secret at $TOKEN_FILE is blank" >&2
  exit 1
fi

IMAGE_REF="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | jq -er '.["onshelf-image"].image_ref // empty')"
if [[ ! "$IMAGE_REF" =~ @sha256:[0-9a-f]{64}$ ]]; then
  echo "publish-github-release.sh: onshelf-image.image_ref must be digest-pinned, got: $IMAGE_REF" >&2
  exit 1
fi
BIN_PATH="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | jq -er '.["onshelf-binaries"].download_path // empty')"
BIN_SHA256="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | jq -er '.["onshelf-binaries"].sha256 // empty')"

work_dir="$(mktemp -d)"
cleanup() {
  rm -rf "$work_dir"
}
trap cleanup EXIT

bundle_file="${work_dir}/onshelf-binaries.tar.gz"
extract_dir="${work_dir}/binaries"
mkdir -p "$extract_dir"

echo "Downloading prebuilt binaries from ${WEDGWOOD_API_URL}${BIN_PATH}..."
curl -fsS \
  -H "Authorization: Bearer ${WEDGWOOD_POD_TOKEN}" \
  -o "$bundle_file" \
  "${WEDGWOOD_API_URL}${BIN_PATH}"

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

actual_sha="$(sha256_file "$bundle_file")"
if [ "$actual_sha" != "$BIN_SHA256" ]; then
  echo "publish-github-release.sh: onshelf-binaries SHA-256 mismatch (got ${actual_sha}, want ${BIN_SHA256})" >&2
  exit 1
fi

tar -C "$extract_dir" -xzf "$bundle_file"
metadata_file="${extract_dir}/metadata.json"
if [ ! -s "$metadata_file" ]; then
  echo "publish-github-release.sh: metadata.json missing from binaries bundle" >&2
  exit 1
fi

VERSION="$(jq -er '.version // empty' "$metadata_file")"
COMMIT="$(jq -er '.commit // empty' "$metadata_file")"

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

gh_curl() {
  curl -sS \
    -H "Accept: application/vnd.github+json" \
    -H "Authorization: Bearer ${GITHUB_TOKEN}" \
    -H "X-GitHub-Api-Version: 2022-11-28" \
    "$@"
}

resp_file="${work_dir}/gh-resp.json"
http_code="$(gh_curl -o "$resp_file" -w '%{http_code}' "${GITHUB_API}/repos/${GITHUB_REPO}/releases/tags/${VERSION}")"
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
  payload="$(jq -n \
    --arg tag "$VERSION" \
    --arg target "$COMMIT" \
    --arg name "$VERSION" \
    --arg body "$release_body" \
    '{tag_name: $tag, target_commitish: $target, name: $name, body: $body, draft: false, prerelease: false, generate_release_notes: true}')"
  create_code="$(gh_curl -o "$resp_file" -w '%{http_code}' -X POST \
    -H "Content-Type: application/json" \
    -d "$payload" \
    "${GITHUB_API}/repos/${GITHUB_REPO}/releases")"
  if [ "$create_code" != "201" ]; then
    echo "publish-github-release.sh: create release failed: HTTP ${create_code} $(cat "$resp_file")" >&2
    exit 1
  fi
else
  echo "publish-github-release.sh: lookup release ${VERSION} failed: HTTP ${http_code} $(cat "$resp_file")" >&2
  exit 1
fi

RELEASE_ID="$(jq -er '.id' "$resp_file")"
EXISTING_ASSETS="$(jq -c '.assets // []' "$resp_file")"

upload_asset() {
  local file_path="$1" name content_type existing_id del_code up_code
  name="$(basename "$file_path")"
  content_type="application/octet-stream"
  case "$name" in
    *.tar.gz) content_type="application/gzip" ;;
    SHA256SUMS) content_type="text/plain" ;;
  esac

  existing_id="$(printf '%s' "$EXISTING_ASSETS" | jq -r --arg n "$name" '.[] | select(.name == $n) | .id' | head -n 1)"
  if [ -n "$existing_id" ]; then
    del_code="$(gh_curl -o "${work_dir}/del.json" -w '%{http_code}' -X DELETE "${GITHUB_API}/repos/${GITHUB_REPO}/releases/assets/${existing_id}")"
    if [ "$del_code" != "204" ]; then
      echo "publish-github-release.sh: delete existing asset ${name} failed: HTTP ${del_code}" >&2
      exit 1
    fi
  fi

  up_code="$(gh_curl -o "${work_dir}/up.json" -w '%{http_code}' -X POST \
    -H "Content-Type: ${content_type}" \
    --data-binary "@${file_path}" \
    "${GITHUB_UPLOAD_API}/repos/${GITHUB_REPO}/releases/${RELEASE_ID}/assets?name=${name}")"
  if [ "$up_code" != "201" ]; then
    echo "publish-github-release.sh: upload asset ${name} failed: HTTP ${up_code} $(cat "${work_dir}/up.json")" >&2
    exit 1
  fi
  echo "Uploaded asset ${name}"
}

shopt -s nullglob
tarballs=("${extract_dir}"/onshelf-*.tar.gz)
if [ "${#tarballs[@]}" -eq 0 ]; then
  echo "publish-github-release.sh: no onshelf-*.tar.gz files found in bundle" >&2
  exit 1
fi
for tb in "${tarballs[@]}"; do
  upload_asset "$tb"
done
upload_asset "${extract_dir}/SHA256SUMS"

echo "Published GitHub Release ${VERSION} and GHCR tags ${VERSION}, latest"
