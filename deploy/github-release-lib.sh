# shellcheck shell=bash
# Shared helpers for the github-release CD scripts (publish-github-release.sh
# on Linux, sign-macos-release.sh on the mac-mini). Sourced, never executed.
# Must stay compatible with stock macOS: bash 3.2, BSD tools, shasum, curl and
# /usr/bin/python3 for JSON (no jq, no GNU coreutils, no bash 4+ features).

RELEASE_SCRIPT="$(basename "$0")"
GITHUB_REPO="${ONSHELF_GITHUB_REPO:-jduncan-rva/onshelf}"
GITHUB_API="${ONSHELF_GITHUB_API_URL:-https://api.github.com}"
GITHUB_UPLOAD_API="${ONSHELF_GITHUB_UPLOAD_URL:-https://uploads.github.com}"
SECRETS_DIR="${WEDGWOOD_SECRETS_DIR:-/run/secrets}"
PYTHON="${ONSHELF_PYTHON:-/usr/bin/python3}"

release_fail() {
  echo "${RELEASE_SCRIPT}: $*" >&2
  exit 1
}

# json_get KEY... reads JSON on stdin and prints the nested string/number at
# KEY..., failing loudly when it is missing or empty.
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

# release_init checks the Wedgwood release env and loads GITHUB_TOKEN.
release_init() {
  if [ -z "${WEDGWOOD_RELEASE_OUTPUTS:-}" ]; then
    release_fail "WEDGWOOD_RELEASE_OUTPUTS is required"
  fi
  if [ -z "${WEDGWOOD_API_URL:-}" ] || [ -z "${WEDGWOOD_POD_TOKEN:-}" ]; then
    release_fail "WEDGWOOD_API_URL and WEDGWOOD_POD_TOKEN are required"
  fi
  local token_file="${SECRETS_DIR}/onshelf-github-release-token"
  if [ ! -s "$token_file" ]; then
    release_fail "GitHub token secret missing or empty at $token_file"
  fi
  GITHUB_TOKEN="$(tr -d '\r\n' < "$token_file")"
  case "$GITHUB_TOKEN" in
    *[![:space:]]*) ;;
    *) release_fail "GitHub token secret at $token_file is blank" ;;
  esac
}

release_output() {
  printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | json_get "$@" || release_fail "invalid WEDGWOOD_RELEASE_OUTPUTS"
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

# download_bundle WORK_DIR downloads and SHA-256-verifies the onshelf-binaries
# bundle, extracts it to BUNDLE_DIR and sets VERSION and COMMIT.
download_bundle() {
  local work_dir="$1" bin_path bin_sha bundle_file actual_sha
  bin_path="$(release_output onshelf-binaries download_path)"
  bin_sha="$(release_output onshelf-binaries sha256)"
  bundle_file="${work_dir}/onshelf-binaries.tar.gz"
  BUNDLE_DIR="${work_dir}/binaries"
  mkdir -p "$BUNDLE_DIR"

  echo "Downloading prebuilt binaries from ${WEDGWOOD_API_URL}${bin_path}..."
  curl -fsS \
    -H "Authorization: Bearer ${WEDGWOOD_POD_TOKEN}" \
    -o "$bundle_file" \
    "${WEDGWOOD_API_URL}${bin_path}"

  actual_sha="$(sha256_file "$bundle_file")"
  if [ "$actual_sha" != "$bin_sha" ]; then
    release_fail "onshelf-binaries SHA-256 mismatch (got ${actual_sha}, want ${bin_sha})"
  fi

  tar -C "$BUNDLE_DIR" -xzf "$bundle_file"
  if [ ! -s "${BUNDLE_DIR}/metadata.json" ]; then
    release_fail "metadata.json missing from binaries bundle"
  fi
  VERSION="$(json_get version < "${BUNDLE_DIR}/metadata.json")" || release_fail "metadata.json has no version"
  COMMIT="$(json_get commit < "${BUNDLE_DIR}/metadata.json")" || release_fail "metadata.json has no commit"
}

gh_curl() {
  curl -sS \
    -H "Accept: application/vnd.github+json" \
    -H "Authorization: Bearer ${GITHUB_TOKEN}" \
    -H "X-GitHub-Api-Version: 2022-11-28" \
    "$@"
}

# gh_lookup_release RESP_FILE writes the release-by-tag response for VERSION
# to RESP_FILE and prints the HTTP status code.
gh_lookup_release() {
  gh_curl -o "$1" -w '%{http_code}' "${GITHUB_API}/repos/${GITHUB_REPO}/releases/tags/${VERSION}"
}

# use_release RESP_FILE selects the release JSON in RESP_FILE as the upload
# target (RELEASE_ID) and the source of existing assets (RELEASE_FILE).
use_release() {
  RELEASE_FILE="$1"
  RELEASE_ID="$(json_get id < "$RELEASE_FILE")" || release_fail "release response has no id: $(cat "$RELEASE_FILE")"
}

# upload_asset FILE replaces the asset of the same name on RELEASE_ID.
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
' "$RELEASE_FILE" "$name")" || release_fail "parse release assets failed"
  if [ -n "$existing_id" ]; then
    del_code="$(gh_curl -o "${scratch}/del.json" -w '%{http_code}' -X DELETE "${GITHUB_API}/repos/${GITHUB_REPO}/releases/assets/${existing_id}")"
    if [ "$del_code" != "204" ]; then
      release_fail "delete existing asset ${name} failed: HTTP ${del_code}"
    fi
  fi

  up_code="$(gh_curl -o "${scratch}/up.json" -w '%{http_code}' -X POST \
    -H "Content-Type: ${content_type}" \
    --data-binary "@${file_path}" \
    "${GITHUB_UPLOAD_API}/repos/${GITHUB_REPO}/releases/${RELEASE_ID}/assets?name=${name}")"
  if [ "$up_code" != "201" ]; then
    release_fail "upload asset ${name} failed: HTTP ${up_code} $(cat "${scratch}/up.json")"
  fi
  echo "Uploaded asset ${name}"
}
