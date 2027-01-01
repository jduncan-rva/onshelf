#!/usr/bin/env bash
# Resolves VERSION, COMMIT, and BUILD_TIME from Git HEAD and enforces
# WEDGWOOD_COMMIT_SHA when supplied.
#
# Usage:
#   source deploy/build-stamp.sh [--canonical]

_onshelf_resolve_git_head() {
  local canonical="$1"
  local head_sha=""
  head_sha="$(git rev-parse --verify HEAD 2>/dev/null || true)"

  local wedgwood_sha="${WEDGWOOD_COMMIT_SHA:-}"
  if [ -z "$head_sha" ]; then
    if [ "$canonical" -eq 1 ]; then
      echo "build-stamp.sh: git HEAD is required for canonical deploy stamp" >&2
      return 1
    fi
    if [ -n "$wedgwood_sha" ]; then
      echo "build-stamp.sh: WEDGWOOD_COMMIT_SHA ($wedgwood_sha) set without git HEAD" >&2
      return 1
    fi
    return 0
  fi

  if [ -n "$wedgwood_sha" ] && [ "$wedgwood_sha" != "$head_sha" ]; then
    echo "build-stamp.sh: WEDGWOOD_COMMIT_SHA ($wedgwood_sha) does not match git HEAD ($head_sha)" >&2
    return 1
  fi

  printf '%s' "$head_sha"
}

# Prints the canonical release tag for any commit: v<UTC commit date>-<7-char SHA>.
onshelf_commit_tag() {
  local sha="$1" commit_date short_sha
  commit_date="$(TZ=UTC git show -s --format=%cd --date=format-local:%Y.%m.%d "$sha" 2>/dev/null)" \
    || { echo "build-stamp.sh: cannot resolve commit ${sha} in git" >&2; return 1; }
  short_sha="$(git rev-parse --short=7 "$sha" 2>/dev/null)" \
    || { echo "build-stamp.sh: cannot shorten commit ${sha}" >&2; return 1; }
  printf 'v%s-%s' "$commit_date" "$short_sha"
}

_onshelf_resolve_build_stamp() {
  local canonical=0
  if [ "${1:-}" = "--canonical" ]; then
    canonical=1
    shift
  fi
  if [ "$#" -gt 0 ]; then
    echo "build-stamp.sh: unknown option: $1" >&2
    return 2
  fi

  local head_sha
  head_sha="$(_onshelf_resolve_git_head "$canonical")" || return $?

  local default_version="dev" default_commit="local" default_build_time
  if [ -n "$head_sha" ]; then
    default_version="$(onshelf_commit_tag "$head_sha")" || return $?
    default_commit="${head_sha}"
  fi
  default_build_time="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

  if [ "$canonical" -eq 1 ]; then
    VERSION="$default_version"
    COMMIT="$default_commit"
    BUILD_TIME="$default_build_time"
  else
    VERSION="${VERSION:-$default_version}"
    COMMIT="${COMMIT:-$default_commit}"
    BUILD_TIME="${BUILD_TIME:-$default_build_time}"
  fi

  export VERSION COMMIT BUILD_TIME
}

# ONSHELF_BUILD_STAMP_LIB_ONLY=1 sources only the helper functions, without
# resolving the stamp from git HEAD (used by publish-ghcr.sh).
if [ "${ONSHELF_BUILD_STAMP_LIB_ONLY:-0}" != 1 ]; then
  _onshelf_resolve_build_stamp "$@"
fi
