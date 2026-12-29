#!/usr/bin/env bash
# Shared release archive manifest and SHA-256 helpers.
# Stock macOS compatible: bash 3.2, BSD awk/basename/sort, sha256sum or shasum.
#
# Usage:
#   source deploy/release-manifest.sh

onshelf_sha256_file() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  else
    echo "release-manifest.sh: neither sha256sum nor shasum found" >&2
    return 1
  fi
}

onshelf_release_archives() {
  local dir="$1"
  local f found=0 names=""
  for f in "$dir"/onshelf-*.tar.gz; do
    [ -f "$f" ] || continue
    if [ "$found" -eq 0 ]; then
      names="$(basename -- "$f")"
    else
      names="${names}"$'\n'"$(basename -- "$f")"
    fi
    found=1
  done
  if [ "$found" -eq 0 ]; then
    echo "release-manifest.sh: no onshelf-*.tar.gz files found in ${dir}" >&2
    return 1
  fi
  printf '%s\n' "$names" | LC_ALL=C sort
}

onshelf_write_sha256sums() {
  local dir="$1"
  local out_file="${2:-${dir}/SHA256SUMS}"
  local archives name sum tmp_file
  archives="$(onshelf_release_archives "$dir")" || return $?
  tmp_file="${out_file}.tmp.$$"
  : > "$tmp_file"
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    if ! sum="$(onshelf_sha256_file "${dir}/${name}")"; then
      rm -f "$tmp_file"
      return 1
    fi
    printf '%s  %s\n' "$sum" "$name" >> "$tmp_file"
  done <<EOF
$archives
EOF
  if ! mv "$tmp_file" "$out_file"; then
    rm -f "$tmp_file"
    return 1
  fi
}

onshelf_manifest_archives() {
  local manifest="$1"
  if [ ! -s "$manifest" ]; then
    echo "release-manifest.sh: manifest missing or empty at ${manifest}" >&2
    return 1
  fi
  awk '{
    if (length($1) != 64 || $1 !~ /^[0-9a-f]+$/ || substr($0, 65, 2) != "  " || length($0) <= 66) {
      print "release-manifest.sh: invalid SHA256SUMS line: " $0 > "/dev/stderr"
      exit 1
    }
    print substr($0, 67)
  }' "$manifest"
}
