#!/bin/sh
# OnShelf installer for macOS and Linux.
# Usage: curl -fsSL https://onshelf.cc/install.sh | sh
# Optional env vars:
#   ONSHELF_VERSION      Install a specific release tag (default: latest)
#   ONSHELF_INSTALL_DIR  Destination directory (default: $HOME/.local/bin)
set -eu

REPO="jduncan-rva/onshelf"

fail() {
  printf 'onshelf install error: %s\n' "$1" >&2
  exit 1
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || fail "missing required command: $1"
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    fail "missing required checksum tool (need sha256sum or shasum)"
  fi
}

shell_quote() {
  _sq_in="$1"
  _sq_out=""
  while :; do
    case "$_sq_in" in
      *"'"*)
        _sq_out="${_sq_out}${_sq_in%%"'"*}'\\''"
        _sq_in="${_sq_in#*"'"}"
        ;;
      *)
        _sq_out="${_sq_out}${_sq_in}"
        break
        ;;
    esac
  done
  printf "'%s'" "$_sq_out"
}

need_cmd curl
need_cmd tar
need_cmd awk

raw_os="$(uname -s)"
case "$raw_os" in
  Linux)  OS="linux" ;;
  Darwin) OS="darwin" ;;
  *)      fail "unsupported OS: $raw_os (supported: Linux, Darwin)" ;;
esac

raw_arch="$(uname -m)"
case "$raw_arch" in
  x86_64|amd64)   ARCH="amd64" ;;
  aarch64|arm64)  ARCH="arm64" ;;
  *)              fail "unsupported architecture: $raw_arch (supported: x86_64/amd64, arm64/aarch64)" ;;
esac

if [ -n "${ONSHELF_VERSION:-}" ]; then
  VERSION="$ONSHELF_VERSION"
else
  latest_url="https://github.com/${REPO}/releases/latest"
  resolved="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$latest_url")" || fail "could not resolve latest release from ${latest_url}"
  case "$resolved" in
    */releases/tag/*)
      VERSION="${resolved##*/releases/tag/}"
      VERSION="${VERSION%%\?*}"
      VERSION="${VERSION%%#*}"
      ;;
    *)
      fail "unexpected release redirect URL: ${resolved}"
      ;;
  esac
fi

[ -n "$VERSION" ] || fail "resolved release version is empty"

if [ -n "${ONSHELF_INSTALL_DIR:-}" ]; then
  INSTALL_DIR="$ONSHELF_INSTALL_DIR"
else
  [ -n "${HOME:-}" ] || fail "HOME is not set; set ONSHELF_INSTALL_DIR explicitly"
  INSTALL_DIR="$HOME/.local/bin"
fi

FILE="onshelf-${VERSION}-${OS}-${ARCH}.tar.gz"
BASE="https://github.com/${REPO}/releases/download/${VERSION}"

tmp_dir="$(mktemp -d)"
cleanup() {
  rm -rf "$tmp_dir"
}
trap cleanup EXIT
trap 'trap - EXIT; cleanup; exit 130' INT
trap 'trap - EXIT; cleanup; exit 143' TERM

printf 'Downloading OnShelf %s (%s/%s)...\n' "$VERSION" "$OS" "$ARCH"
curl -fsSL "${BASE}/${FILE}" -o "${tmp_dir}/${FILE}" || fail "failed to download ${BASE}/${FILE}"
curl -fsSL "${BASE}/SHA256SUMS" -o "${tmp_dir}/SHA256SUMS" || fail "failed to download ${BASE}/SHA256SUMS"

expected="$(awk -v f="$FILE" '$2 == f || $2 == "*" f { print $1; exit }' "${tmp_dir}/SHA256SUMS")"
[ -n "$expected" ] || fail "checksum entry for ${FILE} not found in SHA256SUMS"
actual="$(sha256_file "${tmp_dir}/${FILE}")"
if [ "$actual" != "$expected" ]; then
  fail "SHA-256 mismatch for ${FILE} (expected ${expected}, got ${actual})"
fi

tar -xzf "${tmp_dir}/${FILE}" -C "$tmp_dir" || fail "failed to extract ${FILE}"
[ -f "${tmp_dir}/onshelf" ] || fail "archive ${FILE} did not contain onshelf binary"

mkdir -p "$INSTALL_DIR" || fail "failed to create ${INSTALL_DIR}"
chmod 0755 "${tmp_dir}/onshelf"
mv "${tmp_dir}/onshelf" "${INSTALL_DIR}/onshelf" || fail "failed to install binary to ${INSTALL_DIR}/onshelf"

printf 'Installed: %s\n' "$("${INSTALL_DIR}/onshelf" version)"
printf 'Location:  %s/onshelf\n\n' "$INSTALL_DIR"

case ":${PATH:-}:" in
  *:"${INSTALL_DIR}":*)
    run_cmd="onshelf"
    ;;
  *)
    printf 'Note: %s is not on your PATH. Add it to your shell profile, e.g.:\n' "$INSTALL_DIR"
    # shellcheck disable=SC2016
    printf '  export PATH=%s:"$PATH"\n\n' "$(shell_quote "$INSTALL_DIR")"
    run_cmd="$(shell_quote "${INSTALL_DIR}/onshelf")"
    ;;
esac

printf 'Start OnShelf with:\n'
printf '  (\n'
printf '    umask 077 &&\n'
# shellcheck disable=SC2016
printf '    mkdir -p "$HOME/.config/onshelf" &&\n'
# shellcheck disable=SC2016
printf '    chmod 700 "$HOME/.config/onshelf" &&\n'
# shellcheck disable=SC2016
printf '    key="$HOME/.config/onshelf/master.key" &&\n'
# shellcheck disable=SC2016
printf '    if [ ! -e "$key" ] && [ ! -L "$key" ]; then\n'
# shellcheck disable=SC2016
printf '      tmp="$(mktemp "$key.XXXXXX")" &&\n'
# shellcheck disable=SC2016
printf "      trap 'rm -f \"\$tmp\"' EXIT &&\n"
# shellcheck disable=SC2016
printf "      trap 'trap - EXIT; rm -f \"\$tmp\"; exit 130' INT &&\n"
# shellcheck disable=SC2016
printf "      trap 'trap - EXIT; rm -f \"\$tmp\"; exit 143' TERM &&\n"
# shellcheck disable=SC2016
printf '      openssl rand -out "$tmp" 32 &&\n'
# shellcheck disable=SC2016
printf '      chmod 600 "$tmp" &&\n'
# shellcheck disable=SC2016
printf '      { ln "$tmp" "$key" 2>/dev/null || [ -e "$key" ] || [ -L "$key" ]; }\n'
printf '    fi\n'
printf '  ) &&\n'
# shellcheck disable=SC2016
printf '  ONSHELF_DATA_DIR="$HOME/.onshelf" ONSHELF_MASTER_KEY_FILE="$HOME/.config/onshelf/master.key" %s\n' "$run_cmd"
printf 'Then open http://localhost:8085 in your browser.\n'
