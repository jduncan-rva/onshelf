#!/usr/bin/env bash
# Upload local files to the onshelf-static R2 bucket and print their public URLs.
#
# Usage: site/upload-static.sh <key-prefix/> <file>...
#   e.g. site/upload-static.sh screenshots/ /tmp/catalog-light.png
#
# Each setting is read from the environment first. Any unset value is read from
# env-style lines in $WEDGWOOD_SECRETS_DIR/onshelf-cloudflare (default /run/secrets):
#   R2_ACCESS_KEY_ID, R2_SECRET_ACCESS_KEY, R2_BUCKET, R2_PUBLIC_BASE_URL,
#   CLOUDFLARE_ACCOUNT_ID
# Requires curl >= 7.75 (SigV4 support). Never prints credentials.
set -euo pipefail

usage() {
  echo "usage: $0 <key-prefix/> <file>..." >&2
  exit 2
}

[[ $# -ge 2 ]] || usage
prefix="$1"
shift
if [[ ! "$prefix" =~ ^([A-Za-z0-9._-]+/)+$ ]]; then
  echo "upload-static: key prefix must look like 'screenshots/' (safe segments, trailing slash): $prefix" >&2
  exit 2
fi
if [[ "/$prefix" == */./* || "/$prefix" == */../* ]]; then
  echo "upload-static: key prefix must not contain '.' or '..' segments: $prefix" >&2
  exit 2
fi

secret_file="${WEDGWOOD_SECRETS_DIR:-/run/secrets}/onshelf-cloudflare"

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
    echo "upload-static: $key missing or empty in $secret_file" >&2
    exit 1
  fi
  printf '%s' "$value"
}

load_setting() {
  local key="$1" value
  if [[ -n "${!key:-}" ]]; then
    return
  fi
  if [[ ! -s "$secret_file" ]]; then
    echo "upload-static: $key is unset and secret file $secret_file is missing or empty" >&2
    exit 1
  fi
  value="$(read_key "$key")"
  printf -v "$key" '%s' "$value"
}

for key in R2_ACCESS_KEY_ID R2_SECRET_ACCESS_KEY R2_BUCKET R2_PUBLIC_BASE_URL CLOUDFLARE_ACCOUNT_ID; do
  load_setting "$key"
done

content_type() {
  local ext="${1##*.}"
  ext="$(printf '%s' "$ext" | tr '[:upper:]' '[:lower:]')"
  case "$ext" in
    png) echo image/png ;;
    jpg | jpeg) echo image/jpeg ;;
    webp) echo image/webp ;;
    gif) echo image/gif ;;
    avif) echo image/avif ;;
    svg) echo image/svg+xml ;;
    mp4) echo video/mp4 ;;
    webm) echo video/webm ;;
    woff2) echo font/woff2 ;;
    *)
      echo "upload-static: unsupported file type (add it to content_type): $1" >&2
      exit 1
      ;;
  esac
}

base_url="${R2_PUBLIC_BASE_URL%/}"
endpoint="https://$CLOUDFLARE_ACCOUNT_ID.r2.cloudflarestorage.com/$R2_BUCKET"

for file in "$@"; do
  if [[ ! -f "$file" ]]; then
    echo "upload-static: not a regular file: $file" >&2
    exit 1
  fi
  name="$(basename -- "$file")"
  if [[ ! "$name" =~ ^[A-Za-z0-9._-]+$ ]]; then
    echo "upload-static: file name must use only [A-Za-z0-9._-]: $name" >&2
    exit 1
  fi
  key="$prefix$name"
  ctype="$(content_type "$name")"
  # Credentials go through a config file descriptor so they never appear in argv.
  curl --fail-with-body -sS \
    --config <(printf 'user = "%s:%s"\n' "$R2_ACCESS_KEY_ID" "$R2_SECRET_ACCESS_KEY") \
    --aws-sigv4 "aws:amz:auto:s3" \
    -H "Content-Type: $ctype" \
    --upload-file "$file" \
    "$endpoint/$key"
  echo "$base_url/$key"
done
