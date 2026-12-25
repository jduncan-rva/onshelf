#!/usr/bin/env bash
# Runs natively on the mac-mini after publish-github-release.sh. With zero
# rebuilds it:
#   - Downloads and SHA-256-verifies the prebuilt onshelf-binaries bundle
#   - Codesigns each darwin onshelf binary (hardened runtime, secure timestamp)
#   - Notarizes it with notarytool and fails unless Apple returns Accepted
#     (bare Mach-O binaries cannot be stapled)
#   - Repacks the darwin tarballs, recomputes SHA256SUMS over all tarballs and
#     replaces just those three assets on the existing GitHub Release
# Stock macOS only: bash 3.2, BSD tar, shasum, curl, /usr/bin/python3.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=deploy/github-release-lib.sh
source "$script_dir/github-release-lib.sh"

# hostd's PATH omits ~/.local/bin, so call the keychain wrapper by absolute path.
KEYCHAIN_EXEC="${ONSHELF_APPLE_KEYCHAIN_EXEC:-$HOME/.local/bin/apple-keychain-exec}"
ASC_FILE="${SECRETS_DIR}/apple-asc-api"
# Keep BSD tar from adding AppleDouble ._ entries to the repacked archives.
export COPYFILE_DISABLE=1

release_init
if [ ! -x "$KEYCHAIN_EXEC" ]; then
  release_fail "apple-keychain-exec not executable at $KEYCHAIN_EXEC"
fi
if [ ! -s "$ASC_FILE" ]; then
  release_fail "App Store Connect API secret missing or empty at $ASC_FILE"
fi

work_dir="$(mktemp -d)"
cleanup() {
  rm -rf "$work_dir"
}
trap cleanup EXIT

# apple-asc-api is JSON {team_id, key_id, issuer_id, key_p8_b64}; the p8 is
# decoded with python (base64 flags differ across macOS releases) into a
# private file that the EXIT trap removes. Key material is never echoed.
ASC_KEY_ID="$(json_get key_id < "$ASC_FILE")" || release_fail "apple-asc-api has no key_id"
ASC_ISSUER_ID="$(json_get issuer_id < "$ASC_FILE")" || release_fail "apple-asc-api has no issuer_id"
ASC_KEY_FILE="${work_dir}/AuthKey_${ASC_KEY_ID}.p8"
(umask 077 && "$PYTHON" -c '
import base64, json, sys
sys.stdout.buffer.write(base64.b64decode(json.load(sys.stdin)["key_p8_b64"], validate=True))
' < "$ASC_FILE" > "$ASC_KEY_FILE") 2>/dev/null || release_fail "apple-asc-api key_p8_b64 is missing or not valid base64"
if [ ! -s "$ASC_KEY_FILE" ]; then
  release_fail "apple-asc-api key_p8_b64 is missing or not valid base64"
fi

download_bundle "$work_dir"

# sign_and_notarize TARBALL codesigns and notarizes the onshelf binary inside
# TARBALL and repacks it in place with the same name and layout.
sign_and_notarize() {
  local tarball="$1" name stage result status
  name="$(basename "$tarball" .tar.gz)"
  stage="${work_dir}/${name}"
  mkdir -p "$stage"
  tar -C "$stage" -xzf "$tarball"
  if [ ! -f "${stage}/onshelf" ]; then
    release_fail "${name}.tar.gz does not contain onshelf"
  fi

  echo "Codesigning ${name}/onshelf..."
  # shellcheck disable=SC2016 # expanded by the child shell after apple-keychain-exec exports them
  "$KEYCHAIN_EXEC" -- /bin/bash -c '
    set -euo pipefail
    : "${APPLE_KEYCHAIN_PATH:?apple-keychain-exec did not set APPLE_KEYCHAIN_PATH}"
    : "${APPLE_SIGNING_IDENTITY:?apple-keychain-exec did not set APPLE_SIGNING_IDENTITY}"
    codesign --force --sign "$APPLE_SIGNING_IDENTITY" \
      --keychain "$APPLE_KEYCHAIN_PATH" --options runtime --timestamp "$1"
  ' sign "${stage}/onshelf"
  codesign --verify --strict --verbose=2 "${stage}/onshelf"

  echo "Notarizing ${name}/onshelf..."
  ditto -c -k --keepParent "${stage}/onshelf" "${stage}.zip"
  result="${stage}-notary.json"
  xcrun notarytool submit "${stage}.zip" \
    --key "$ASC_KEY_FILE" --key-id "$ASC_KEY_ID" --issuer "$ASC_ISSUER_ID" \
    --wait --output-format json > "$result" \
    || release_fail "notarytool submit for ${name} failed: $(cat "$result")"
  status="$(json_get status < "$result")" || release_fail "notarytool result for ${name} has no status: $(cat "$result")"
  if [ "$status" != "Accepted" ]; then
    release_fail "notarization of ${name} was ${status}, not Accepted: $(cat "$result")"
  fi

  tar -C "$stage" -czf "$tarball" onshelf
  echo "Signed and notarized ${name}.tar.gz"
}

for arch in amd64 arm64; do
  tarball="${BUNDLE_DIR}/onshelf-${VERSION}-darwin-${arch}.tar.gz"
  if [ ! -f "$tarball" ]; then
    release_fail "$(basename "$tarball") missing from binaries bundle"
  fi
  sign_and_notarize "$tarball"
done

sums="${BUNDLE_DIR}/SHA256SUMS"
: > "$sums"
for tarball in "${BUNDLE_DIR}"/onshelf-*.tar.gz; do
  printf '%s  %s\n' "$(sha256_file "$tarball")" "$(basename "$tarball")" >> "$sums"
done

resp_file="${work_dir}/gh-resp.json"
http_code="$(gh_lookup_release "$resp_file")"
if [ "$http_code" != "200" ]; then
  release_fail "lookup release ${VERSION} failed (publish must run first): HTTP ${http_code} $(cat "$resp_file")"
fi
use_release "$resp_file"

for arch in amd64 arm64; do
  upload_asset "${BUNDLE_DIR}/onshelf-${VERSION}-darwin-${arch}.tar.gz"
done
upload_asset "$sums"

echo "Replaced signed darwin archives and SHA256SUMS on GitHub Release ${VERSION}"
