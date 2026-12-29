#!/usr/bin/env bash
# Runs natively on the mac-mini. With zero rebuilds it:
#   - Validates env, GitHub token, and apple-macos-cli-sign-notarize before any HTTP call
#   - Downloads and SHA-256-verifies the prebuilt onshelf-binaries bundle once
#   - Signs and notarizes both darwin binaries via apple-macos-cli-sign-notarize
#     (auto-selects bound apple_dev_id + apple_asc store publishers)
#   - Repacks both darwin tarballs, recomputes SHA256SUMS over all tarballs
#   - Idempotently creates/reuses the GitHub Release and uploads all assets
#     atomically (no unsigned darwin window)
# Stock macOS only: bash 3.2, BSD tar, shasum, curl, /usr/bin/python3.
set -euo pipefail

GITHUB_API="${ONSHELF_GITHUB_API_URL:-https://api.github.com}"
GITHUB_UPLOAD_API="${ONSHELF_GITHUB_UPLOAD_URL:-https://uploads.github.com}"
PUBLISHER_FILE="${ONSHELF_GITHUB_PUBLISHER_FILE:-${WEDGWOOD_STORE_PUBLISHER_GITHUB_RELEASES_ONSHELF_FILE:-}}"
PYTHON="${ONSHELF_PYTHON:-/usr/bin/python3}"
SIGN_TOOL="${ONSHELF_APPLE_CLI_SIGN_TOOL:-$HOME/.local/bin/apple-macos-cli-sign-notarize}"
# Keep BSD tar from adding AppleDouble ._ entries to the repacked archives.
export COPYFILE_DISABLE=1

fail() {
  echo "publish-github-release.sh: $*" >&2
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

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

gh_curl() {
  curl -sS \
    -H "Accept: application/vnd.github+json" \
    -H "Authorization: Bearer ${GITHUB_TOKEN}" \
    -H "X-GitHub-Api-Version: 2022-11-28" \
    "$@"
}

upload_asset() {
  local file_path="$1" name content_type existing_id del_code up_code scratch
  name="$(basename "$file_path")"
  scratch="$(dirname "$RELEASE_FILE")"
  content_type="application/octet-stream"
  case "$name" in
    *.tar.gz) content_type="application/gzip" ;;
    SHA256SUMS) content_type="text/plain" ;;
  esac

  existing_id="$("$PYTHON" -c '
import json, sys
for a in json.load(open(sys.argv[1])).get("assets") or []:
    if a.get("name") == sys.argv[2]:
        print(a["id"])
        break
' "$RELEASE_FILE" "$name")" || fail "parse release assets failed"
  if [ -n "$existing_id" ]; then
    del_code="$(gh_curl -o "${scratch}/del.json" -w '%{http_code}' -X DELETE "${GITHUB_API}/repos/${GITHUB_REPO}/releases/assets/${existing_id}")"
    if [ "$del_code" != "204" ]; then
      fail "delete existing asset ${name} failed: HTTP ${del_code}"
    fi
  fi

  up_code="$(gh_curl -o "${scratch}/up.json" -w '%{http_code}' -X POST \
    -H "Content-Type: ${content_type}" \
    --data-binary "@${file_path}" \
    "${GITHUB_UPLOAD_API}/repos/${GITHUB_REPO}/releases/${RELEASE_ID}/assets?name=${name}")"
  if [ "$up_code" != "201" ]; then
    fail "upload asset ${name} failed: HTTP ${up_code} $(cat "${scratch}/up.json")"
  fi
  echo "Uploaded asset ${name}"
}

if [ -z "${WEDGWOOD_RELEASE_OUTPUTS:-}" ]; then
  fail "WEDGWOOD_RELEASE_OUTPUTS is required"
fi
if [ -z "${WEDGWOOD_API_URL:-}" ] || [ -z "${WEDGWOOD_POD_TOKEN:-}" ]; then
  fail "WEDGWOOD_API_URL and WEDGWOOD_POD_TOKEN are required"
fi

if [ -z "$PUBLISHER_FILE" ]; then
  fail "WEDGWOOD_STORE_PUBLISHER_GITHUB_RELEASES_ONSHELF_FILE is required"
fi
if [ ! -s "$PUBLISHER_FILE" ]; then
  fail "GitHub publisher file missing or empty at $PUBLISHER_FILE"
fi
GITHUB_TOKEN="$(json_get token < "$PUBLISHER_FILE")" || fail "GitHub publisher file missing token"
case "$GITHUB_TOKEN" in
  *[![:space:]]*) ;;
  *) fail "GitHub publisher token is blank" ;;
esac
GITHUB_REPO="${ONSHELF_GITHUB_REPO:-$(json_get repository < "$PUBLISHER_FILE" || true)}"
case "$GITHUB_REPO" in
  *[![:space:]]*) ;;
  *) fail "GitHub publisher file missing repository" ;;
esac

if [ ! -x "$SIGN_TOOL" ]; then
  fail "apple-macos-cli-sign-notarize not executable at $SIGN_TOOL"
fi

work_dir="$(mktemp -d)"
cleanup() {
  rm -rf "$work_dir"
}
trap cleanup EXIT

bin_path="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | json_get onshelf-binaries download_path)" \
  || fail "invalid WEDGWOOD_RELEASE_OUTPUTS: missing onshelf-binaries.download_path"
bin_sha="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | json_get onshelf-binaries sha256)" \
  || fail "invalid WEDGWOOD_RELEASE_OUTPUTS: missing onshelf-binaries.sha256"

bundle_file="${work_dir}/onshelf-binaries.tar.gz"
bundle_dir="${work_dir}/binaries"
mkdir -p "$bundle_dir"

echo "Downloading prebuilt binaries from ${WEDGWOOD_API_URL}${bin_path}..."
curl -fsS \
  -H "Authorization: Bearer ${WEDGWOOD_POD_TOKEN}" \
  -o "$bundle_file" \
  "${WEDGWOOD_API_URL}${bin_path}"

actual_sha="$(sha256_file "$bundle_file")"
if [ "$actual_sha" != "$bin_sha" ]; then
  fail "onshelf-binaries SHA-256 mismatch (got ${actual_sha}, want ${bin_sha})"
fi

tar -C "$bundle_dir" -xzf "$bundle_file"
if [ ! -s "${bundle_dir}/metadata.json" ]; then
  fail "metadata.json missing from binaries bundle"
fi
VERSION="$(json_get version < "${bundle_dir}/metadata.json")" || fail "metadata.json has no version"
COMMIT="$(json_get commit < "${bundle_dir}/metadata.json")" || fail "metadata.json has no commit"

# Extract both darwin binaries before invoking sign-notarize once.
for arch in amd64 arm64; do
  tarball="${bundle_dir}/onshelf-${VERSION}-darwin-${arch}.tar.gz"
  if [ ! -f "$tarball" ]; then
    fail "$(basename "$tarball") missing from binaries bundle"
  fi
  stage="${work_dir}/darwin-${arch}"
  mkdir -p "$stage"
  tar -C "$stage" -xzf "$tarball"
  if [ ! -f "${stage}/onshelf" ]; then
    fail "$(basename "$tarball") does not contain onshelf"
  fi
done

echo "Signing and notarizing darwin binaries for ${VERSION}..."
"$SIGN_TOOL" \
  "${work_dir}/darwin-amd64/onshelf" \
  "${work_dir}/darwin-arm64/onshelf"

for arch in amd64 arm64; do
  tarball="${bundle_dir}/onshelf-${VERSION}-darwin-${arch}.tar.gz"
  tar -C "${work_dir}/darwin-${arch}" -czf "$tarball" onshelf
done

# Recompute SHA256SUMS over all tarballs in sorted order.
sums="${bundle_dir}/SHA256SUMS"
: > "$sums"
sorted_tarballs="$(cd "$bundle_dir" && LC_ALL=C ls -1 onshelf-*.tar.gz 2>/dev/null || true)"
if [ -z "$sorted_tarballs" ]; then
  fail "no onshelf-*.tar.gz files found in bundle"
fi
while IFS= read -r name; do
  [ -n "$name" ] || continue
  printf '%s  %s\n' "$(sha256_file "${bundle_dir}/${name}")" "$name" >> "$sums"
done <<EOF
$sorted_tarballs
EOF

RELEASE_FILE="${work_dir}/gh-resp.json"
http_code="$(gh_curl -o "$RELEASE_FILE" -w '%{http_code}' "${GITHUB_API}/repos/${GITHUB_REPO}/releases/tags/${VERSION}")"
if [ "$http_code" = "200" ]; then
  echo "GitHub Release ${VERSION} already exists; updating assets..."
elif [ "$http_code" = "404" ]; then
  echo "Creating GitHub Release ${VERSION} for commit ${COMMIT}..."
  GHCR_IMAGE="${ONSHELF_GHCR_IMAGE:-ghcr.io/${GITHUB_REPO}}"
  release_body="Multi-arch container image (linux/amd64, linux/arm64):

\`\`\`bash
podman pull ${GHCR_IMAGE}:${VERSION}
# or
docker pull ${GHCR_IMAGE}:${VERSION}
\`\`\`

Static \`CGO_ENABLED=0\` binaries (macOS binaries signed and notarized) and \`SHA256SUMS\` are attached below."
  payload="$("$PYTHON" -c '
import json, sys
tag, target, body = sys.argv[1:]
print(json.dumps({"tag_name": tag, "target_commitish": target, "name": tag, "body": body,
                  "draft": False, "prerelease": False, "generate_release_notes": True}))
' "$VERSION" "$COMMIT" "$release_body")"
  create_code="$(gh_curl -o "$RELEASE_FILE" -w '%{http_code}' -X POST \
    -H "Content-Type: application/json" \
    -d "$payload" \
    "${GITHUB_API}/repos/${GITHUB_REPO}/releases")"
  if [ "$create_code" != "201" ]; then
    fail "create release failed: HTTP ${create_code} $(cat "$RELEASE_FILE")"
  fi
else
  fail "lookup release ${VERSION} failed: HTTP ${http_code} $(cat "$RELEASE_FILE")"
fi

RELEASE_ID="$(json_get id < "$RELEASE_FILE")" || fail "release response has no id: $(cat "$RELEASE_FILE")"

while IFS= read -r name; do
  [ -n "$name" ] || continue
  upload_asset "${bundle_dir}/${name}"
done <<EOF
$sorted_tarballs
EOF
upload_asset "$sums"

echo "Published GitHub Release ${VERSION} with signed darwin binaries and SHA256SUMS"
