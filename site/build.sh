#!/usr/bin/env bash
# Validates site/public with sitecheck and packages the verified output into
# dist/onshelf-site.tar.gz for Wedgwood release promotion to Cloudflare Pages.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

(cd site && go run ./tools/sitecheck public)

mkdir -p "$repo_root/dist"
out_bundle="$repo_root/dist/onshelf-site.tar.gz"
tar -C "$repo_root/site/public" -czf "$out_bundle" .
echo "Wrote ${out_bundle}"
