#!/usr/bin/env bash
# Deploy the CI-built site-bundle (or site/public when invoked locally) to the
# Cloudflare Pages project "onshelf" (onshelf.cc).
# Reads CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID (env-style lines) from
# $WEDGWOOD_SECRETS_DIR/onshelf-cloudflare (default /run/secrets).
set -euo pipefail

if ! command -v wrangler >/dev/null 2>&1; then
  echo "deploy: wrangler not found on PATH" >&2
  exit 1
fi

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
secret_file="${WEDGWOOD_SECRETS_DIR:-/run/secrets}/onshelf-cloudflare"

if [[ ! -s "$secret_file" ]]; then
  echo "deploy: secret file $secret_file is missing or empty" >&2
  exit 1
fi

read_key() {
  local key="$1" line value=""
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    line="${line#export }"
    if [[ "$line" == "$key="* ]]; then
      value="${line#"$key="}"
      value="${value#\"}"; value="${value%\"}"
      value="${value#\'}"; value="${value%\'}"
    fi
  done <"$secret_file"
  if [[ -z "$value" ]]; then
    echo "deploy: $key missing or empty in $secret_file" >&2
    exit 1
  fi
  printf '%s' "$value"
}

CLOUDFLARE_API_TOKEN="$(read_key CLOUDFLARE_API_TOKEN)"
CLOUDFLARE_ACCOUNT_ID="$(read_key CLOUDFLARE_ACCOUNT_ID)"
export CLOUDFLARE_API_TOKEN CLOUDFLARE_ACCOUNT_ID

work_dir="$(mktemp -d)"
XDG_CONFIG_HOME="${work_dir}/xdg"
mkdir -p "$XDG_CONFIG_HOME"
export XDG_CONFIG_HOME
trap 'rm -rf "$work_dir"' EXIT

cd "$root"

deploy_dir="site/public"
if [[ -n "${WEDGWOOD_RELEASE_OUTPUTS:-}" ]]; then
  if [[ -z "${WEDGWOOD_API_URL:-}" || -z "${WEDGWOOD_POD_TOKEN:-}" ]]; then
    echo "deploy: WEDGWOOD_API_URL and WEDGWOOD_POD_TOKEN are required with WEDGWOOD_RELEASE_OUTPUTS" >&2
    exit 1
  fi
  bundle_path="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | jq -er '.["site-bundle"].download_path // empty')"
  bundle_sha="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | jq -er '.["site-bundle"].sha256 // empty')"
  bundle_file="${work_dir}/onshelf-site.tar.gz"
  deploy_dir="${work_dir}/site-public"
  mkdir -p "$deploy_dir"

  echo "deploy: downloading verified site-bundle..."
  curl -fsS \
    -H "Authorization: Bearer ${WEDGWOOD_POD_TOKEN}" \
    -o "$bundle_file" \
    "${WEDGWOOD_API_URL}${bundle_path}"

  if command -v sha256sum >/dev/null 2>&1; then
    actual_sha="$(sha256sum "$bundle_file" | awk '{print $1}')"
  else
    actual_sha="$(shasum -a 256 "$bundle_file" | awk '{print $1}')"
  fi
  if [[ "$actual_sha" != "$bundle_sha" ]]; then
    echo "deploy: site-bundle SHA-256 mismatch (got ${actual_sha}, want ${bundle_sha})" >&2
    exit 1
  fi
  tar -C "$deploy_dir" -xzf "$bundle_file"
fi

# Create the Pages project on first deploy; any lookup error other than 404 fails loudly.
project_status="$(node -e '
const [account, name] = process.argv.slice(1);
fetch(`https://api.cloudflare.com/client/v4/accounts/${account}/pages/projects/${name}`, {
  headers: { Authorization: `Bearer ${process.env.CLOUDFLARE_API_TOKEN}` },
}).then(async (res) => {
  if (res.ok) { console.log("exists"); return; }
  if (res.status === 404) { console.log("missing"); return; }
  console.error(`deploy: Pages project lookup failed: HTTP ${res.status} ${await res.text()}`);
  process.exit(1);
}).catch((err) => { console.error(`deploy: Pages project lookup failed: ${err}`); process.exit(1); });
' "$CLOUDFLARE_ACCOUNT_ID" onshelf)"
if [[ "$project_status" == "missing" ]]; then
  echo "deploy: creating Cloudflare Pages project onshelf" >&2
  wrangler pages project create onshelf --production-branch main
fi

wrangler pages deploy "$deploy_dir" --project-name onshelf --branch main
