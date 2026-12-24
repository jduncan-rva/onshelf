#!/usr/bin/env bash
set -euo pipefail

TARGET="${1:-}"
if [ -z "$TARGET" ]; then
  echo "Usage: ./deploy/deploy.sh <dev|prod>" >&2
  exit 2
fi

case "$TARGET" in
  dev)
    SERVICE_NAME="onshelf-dev.service"
    CONTAINER_NAME="onshelf-dev"
    QUADLET_SRC="deploy/onshelf-dev.container"
    QUADLET_TARGET="${ONSHELF_QUADLET_PATH:-/etc/containers/systemd/onshelf-dev.container}"
    DATA_DIR="/home/jduncan/onshelf-dev-data"
    SERVICE_PORT="8090"
    IMAGE_REPO="onshelf/onshelf-dev"
    ;;
  prod)
    SERVICE_NAME="onshelf.service"
    CONTAINER_NAME="onshelf"
    QUADLET_SRC="deploy/onshelf.container"
    QUADLET_TARGET="${ONSHELF_QUADLET_PATH:-/etc/containers/systemd/onshelf.container}"
    DATA_DIR="/home/jduncan/onshelf-data"
    SERVICE_PORT="8089"
    IMAGE_REPO="onshelf/onshelf"
    ;;
  *)
    echo "Unknown deploy target $TARGET; allowed values: dev, prod" >&2
    exit 2
    ;;
esac

DEPLOY_HOST="${WEDGWOOD_DEPLOY_HOST:-jduncan@apps.tail73a9d1.ts.net}"
REGISTRY="${WEDGWOOD_REGISTRY:-apps.tail73a9d1.ts.net:5000}"

TMP_DIR=""
cleanup() {
  if [ -n "$TMP_DIR" ]; then
    rm -rf "$TMP_DIR"
  fi
}
trap cleanup EXIT

setup_ssh() {
  local secret_path known_hosts
  secret_path="${WEDGWOOD_DEPLOY_SSH_KEY_FILE:-/run/secrets/deploy-ssh-key}"
  if [ ! -r "$secret_path" ]; then
    echo "Deploy SSH private key not readable at $secret_path" >&2
    exit 1
  fi
  known_hosts="${WEDGWOOD_DEPLOY_KNOWN_HOSTS:-deploy/known_hosts}"
  if [ ! -r "$known_hosts" ]; then
    echo "Pinned SSH known_hosts file not readable at $known_hosts" >&2
    exit 1
  fi
  TMP_DIR="$(mktemp -d)"
  cp "$secret_path" "$TMP_DIR/id_deploy"
  chmod 0600 "$TMP_DIR/id_deploy"
  SSH_OPTS=(
    -i "$TMP_DIR/id_deploy"
    -o "UserKnownHostsFile=$known_hosts"
    -o "StrictHostKeyChecking=yes"
    -o "BatchMode=yes"
  )
}

run_ssh() {
  ssh "${SSH_OPTS[@]}" "$DEPLOY_HOST" "$@"
}

shell_quote() {
  local q="'" rep="'\\''"
  printf "'%s'" "${1//"$q"/$rep}"
}

run_ssh_script() {
  local script="$1" arg command='flock "${XDG_RUNTIME_DIR:-/tmp}/onshelf-podman.lock" env'
  shift
  for arg in "$@"; do
    command+=" $(shell_quote "$arg")"
  done
  run_ssh "$command bash -c $(shell_quote "$script")"
}

resolve_release_image() {
  local image_ref="${ONSHELF_IMAGE_REF:-}"
  if [ -z "$image_ref" ]; then
    if [ -z "${WEDGWOOD_RELEASE_OUTPUTS:-}" ]; then
      echo "WEDGWOOD_RELEASE_OUTPUTS (or ONSHELF_IMAGE_REF) is required; CD does not build images" >&2
      exit 1
    fi
    image_ref="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | jq -er '.["onshelf-image"].image_ref // empty')" || {
      echo "Missing onshelf-image.image_ref in WEDGWOOD_RELEASE_OUTPUTS" >&2
      exit 1
    }
  fi
  if [[ ! "$image_ref" =~ @sha256:[0-9a-f]{64}$ ]]; then
    echo "Release image reference must be pinned by @sha256 digest, got: $image_ref" >&2
    exit 1
  fi
  IMAGE_REF="$image_ref"
}

resolve_expected_commit() {
  local commit=""
  if [ -n "${WEDGWOOD_RELEASE_OUTPUTS:-}" ]; then
    commit="$(printf '%s' "$WEDGWOOD_RELEASE_OUTPUTS" | jq -r '.["onshelf-image"].source_commit_sha // empty')"
  fi
  if [ -z "$commit" ]; then
    commit="${WEDGWOOD_COMMIT_SHA:-}"
  fi
  if [ -z "$commit" ]; then
    commit="$(git rev-parse --verify HEAD)"
  fi
  EXPECTED_COMMIT="$commit"
}

deploy_target() {
  local short_sha quadlet_b64 latest_tag
  resolve_release_image
  resolve_expected_commit
  short_sha="$(printf '%.7s' "$EXPECTED_COMMIT")"
  latest_tag="${REGISTRY}/${IMAGE_REPO}:latest"
  setup_ssh

  if [ ! -r "$QUADLET_SRC" ]; then
    echo "Quadlet unit not readable at $QUADLET_SRC" >&2
    exit 1
  fi
  quadlet_b64="$(REGISTRY_IMAGE="$latest_tag" awk '
    /^Image=/ { count++; print "Image=" ENVIRON["REGISTRY_IMAGE"]; next }
    { print }
    END {
      if (count != 1) {
        print "Quadlet must contain exactly one Image= line, found " count > "/dev/stderr"
        exit 1
      }
    }
  ' "$QUADLET_SRC" | base64 | tr -d '\n')"

  echo "Deploying ${TARGET} (${IMAGE_REF}, commit=${EXPECTED_COMMIT}) to ${DEPLOY_HOST}..."
  run_ssh_script "$(cat <<'REMOTE_ROLLOUT'
set -euo pipefail
LATEST="${REG}/${IMAGE_REPO}:latest"

sudo mkdir -p "$DATA_DIR"
sudo podman pull --tls-verify=false "$IMAGE_REF"

BACKUP_DIR="$(mktemp -d)"
cleanup_remote() {
  if [ -n "${BACKUP_DIR:-}" ]; then
    rm -rf "$BACKUP_DIR"
  fi
}
trap cleanup_remote EXIT

PREV_IMG="$(sudo podman inspect --format '{{.Image}}' "$CONTAINER_NAME" 2>/dev/null || true)"
PREV_LATEST_IMG="$(sudo podman image inspect --format '{{.Id}}' "$LATEST" 2>/dev/null || true)"
PREV_COMMIT=""
if resp="$(curl -fsS -m 5 "http://127.0.0.1:${SERVICE_PORT}/api/v1/health" 2>/dev/null)"; then
  prev_status="$(printf '%s' "$resp" | jq -r '.status // empty' 2>/dev/null || true)"
  if [ "$prev_status" = "ok" ]; then
    PREV_COMMIT="$(printf '%s' "$resp" | jq -r '.version.commit // empty' 2>/dev/null || true)"
  fi
fi

HAD_QUADLET=0
PREV_QUADLET_IMG=""
if sudo test -f "$QUADLET_TARGET"; then
  HAD_QUADLET=1
  sudo cat "$QUADLET_TARGET" > "$BACKUP_DIR/unit.container"
  PREV_QUADLET_IMG="$(awk '/^Image=/{sub(/^Image=/, ""); gsub(/^[[:space:]]+|[[:space:]]+$/, ""); print; exit}' "$BACKUP_DIR/unit.container" || true)"
fi

TAG_MUTATED=0
RESTART_ATTEMPTED=0

wait_for_health() {
  local expected_commit="${1:-}" deadline left resp status commit
  deadline=$((SECONDS + 30))
  while [ "$SECONDS" -lt "$deadline" ]; do
    left=$((deadline - SECONDS))
    if resp="$(curl -fsS -m "$((left < 5 ? left : 5))" "http://127.0.0.1:${SERVICE_PORT}/api/v1/health" 2>/dev/null)"; then
      status="$(printf '%s' "$resp" | jq -r '.status // empty' 2>/dev/null || true)"
      commit="$(printf '%s' "$resp" | jq -r '.version.commit // empty' 2>/dev/null || true)"
      if [ "$status" = "ok" ]; then
        if [ -z "$expected_commit" ] || [ "$commit" = "$expected_commit" ]; then
          return 0
        fi
      fi
    fi
    sleep 1
  done
  return 1
}

rollback() {
  set +e
  local reason="$1" rollback_ok=1 rollback_expected_commit=""
  echo "Rollout of $SHORT_SHA failed: $reason; rolling back..." >&2
  sudo podman logs --tail 50 "$CONTAINER_NAME" >&2 || true
  sudo journalctl -u "$SERVICE_NAME" -n 50 --no-pager >&2 || true

  if [ "$HAD_QUADLET" -eq 1 ]; then
    if ! sudo tee "$QUADLET_TARGET" < "$BACKUP_DIR/unit.container" >/dev/null; then
      rollback_ok=0
    fi
  else
    if sudo test -e "$QUADLET_TARGET" && ! sudo rm -f "$QUADLET_TARGET"; then
      rollback_ok=0
    fi
  fi

  if ! sudo systemctl daemon-reload; then
    rollback_ok=0
  fi

  if [ "$TAG_MUTATED" -eq 1 ]; then
    if [ -z "$PREV_QUADLET_IMG" ] || [ "$PREV_QUADLET_IMG" = "$LATEST" ]; then
      if [ -n "$PREV_IMG" ]; then
        if ! sudo podman tag "$PREV_IMG" "$LATEST"; then
          rollback_ok=0
        fi
      elif [ -n "$PREV_LATEST_IMG" ]; then
        if ! sudo podman tag "$PREV_LATEST_IMG" "$LATEST"; then
          rollback_ok=0
        fi
      fi
    elif [ -n "$PREV_LATEST_IMG" ]; then
      if ! sudo podman tag "$PREV_LATEST_IMG" "$LATEST"; then
        rollback_ok=0
      fi
    fi
  fi

  if [ -z "$PREV_IMG" ]; then
    echo "No running predecessor image found; rollback impossible, service left on $SHORT_SHA" >&2
    exit 1
  fi

  if [ "$RESTART_ATTEMPTED" -eq 1 ]; then
    if [ -n "$PREV_COMMIT" ] && [ "$PREV_COMMIT" != "$EXPECTED_COMMIT" ]; then
      rollback_expected_commit="$PREV_COMMIT"
    fi
    if ! sudo systemctl restart "$SERVICE_NAME" || ! wait_for_health "$rollback_expected_commit"; then
      rollback_ok=0
    fi
  fi

  if [ "$rollback_ok" -eq 1 ]; then
    echo "Rolled back ${CONTAINER_NAME} to $PREV_IMG" >&2
  else
    echo "Rollback to $PREV_IMG FAILED; manual intervention required" >&2
  fi
  exit 1
}

sudo podman tag "$IMAGE_REF" "$LATEST" || rollback "podman tag failed"
TAG_MUTATED=1

printf '%s' "$QUADLET_B64" | base64 -d | sudo tee "$QUADLET_TARGET" >/dev/null || rollback "failed to write Quadlet $QUADLET_TARGET"
sudo systemctl daemon-reload || rollback "systemctl daemon-reload failed"

RESTART_ATTEMPTED=1
sudo systemctl restart "$SERVICE_NAME" || rollback "systemctl restart failed"

if wait_for_health "$EXPECTED_COMMIT"; then
  echo "OnShelf (${CONTAINER_NAME}) healthy at $EXPECTED_COMMIT"
  exit 0
fi

rollback "health check did not report status=ok version.commit=$EXPECTED_COMMIT within 30s"
REMOTE_ROLLOUT
)" \
    REG="$REGISTRY" \
    IMAGE_REPO="$IMAGE_REPO" \
    IMAGE_REF="$IMAGE_REF" \
    CONTAINER_NAME="$CONTAINER_NAME" \
    SERVICE_NAME="$SERVICE_NAME" \
    DATA_DIR="$DATA_DIR" \
    SERVICE_PORT="$SERVICE_PORT" \
    SHORT_SHA="$short_sha" \
    EXPECTED_COMMIT="$EXPECTED_COMMIT" \
    QUADLET_B64="$quadlet_b64" \
    QUADLET_TARGET="$QUADLET_TARGET"
}

deploy_target
