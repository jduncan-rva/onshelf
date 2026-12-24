#!/usr/bin/env bash
# Deploy site/public to the Cloudflare Pages project "onshelf" (onshelf.cc).
# Reads CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID (env-style lines) from
# $WEDGWOOD_SECRETS_DIR/onshelf-cloudflare (default /run/secrets).
set -euo pipefail

WRANGLER_VERSION="4.177.0"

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

XDG_CONFIG_HOME="$(mktemp -d)"
export XDG_CONFIG_HOME
trap 'rm -rf "$XDG_CONFIG_HOME"' EXIT

cd "$root"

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
  npx --yes "wrangler@$WRANGLER_VERSION" pages project create onshelf --production-branch main
fi

npx --yes "wrangler@$WRANGLER_VERSION" pages deploy site/public --project-name onshelf --branch main
