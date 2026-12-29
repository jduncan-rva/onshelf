#!/usr/bin/env bash
# Promotes the verified digest-pinned multi-arch OCI manifest from CI to GHCR
# with zero rebuilds.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GITHUB_REPO="${ONSHELF_GITHUB_REPO:-jduncan-rva/onshelf}"
GHCR_IMAGE="${ONSHELF_GHCR_IMAGE:-ghcr.io/${GITHUB_REPO}}"
SRC_TLS_VERIFY="${ONSHELF_REGISTRY_TLS_VERIFY:-false}"
PYTHON="${ONSHELF_PYTHON:-python3}"

fail() {
  echo "publish-ghcr.sh: $*" >&2
  exit 1
}

json_get() {
  "$PYTHON" -c '
import json, sys
v = json.load(sys.stdin)
for k in sys.argv[1:]:
    v = v.get(k) if isinstance(v, dict) else None
if v is None or v == "":
    sys.exit("missing JSON field " + ".".join(sys.argv[1:]))
print(v)
' "$@"
}

if [ -z "${WEDGWOOD_RELEASE_OUTPUTS:-}" ]; then
  fail "WEDGWOOD_RELEASE_OUTPUTS is required"
fi

IMAGE_REF="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | json_get onshelf-image image_ref)" \
  || fail "missing onshelf-image.image_ref in WEDGWOOD_RELEASE_OUTPUTS"

if [[ ! "$IMAGE_REF" =~ @sha256:[0-9a-f]{64}$ ]]; then
  fail "onshelf-image.image_ref must be digest-pinned, got: $IMAGE_REF"
fi

SOURCE_SHA="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | "$PYTHON" -c '
import json, sys
v = (json.load(sys.stdin).get("onshelf-image") or {}).get("source_commit_sha") or ""
print(v)
')"

if [ -n "$SOURCE_SHA" ]; then
  commit_date="$(TZ=UTC git show -s --format=%cd --date=format-local:%Y.%m.%d "$SOURCE_SHA")" \
    || fail "cannot resolve onshelf-image.source_commit_sha ${SOURCE_SHA} in git"
  short_sha="$(git rev-parse --short=7 "$SOURCE_SHA")" \
    || fail "cannot shorten onshelf-image.source_commit_sha ${SOURCE_SHA}"
  VERSION="v${commit_date}-${short_sha}"
else
  # shellcheck source=deploy/build-stamp.sh
  source "$script_dir/build-stamp.sh" --canonical
fi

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

echo "Published GHCR tags ${GHCR_IMAGE}:${VERSION} and ${GHCR_IMAGE}:latest"
