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
npx --yes "wrangler@$WRANGLER_VERSION" pages deploy site/public --project-name onshelf --branch main
