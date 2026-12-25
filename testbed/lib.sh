# Shared helpers for testbed scripts. Source it, don't run it.
# shellcheck shell=bash

TESTBED_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STATE_DIR="$TESTBED_DIR/.state"
CLUSTER="seriesprune-testbed"

# shellcheck source=versions.env
source "$TESTBED_DIR/versions.env"

# Isolated kubeconfig: testbed scripts never read or modify ~/.kube/config,
# so they cannot accidentally act on any other cluster you have configured.
mkdir -p "$STATE_DIR"
export KUBECONFIG="$STATE_DIR/kubeconfig"
GRAFANA_TOKEN_FILE="$STATE_DIR/grafana-token"

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31mERROR:\033[0m %s\n' "$*" >&2; exit 1; }

require() {
  local missing=()
  for t in "$@"; do command -v "$t" >/dev/null || missing+=("$t"); done
  ((${#missing[@]} == 0)) || die "missing tools: ${missing[*]}"
}

# Needs access to Docker, unlike require_running.
cluster_exists() { kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; }

# Works without Docker access: asks the cluster itself.
require_running() {
  [[ -r $KUBECONFIG ]] && kubectl get --raw=/readyz --request-timeout=5s >/dev/null 2>&1 ||
    die "testbed is not running (sudo make testbed-up)"
}

# Only root and the docker group may use Docker.
require_docker() {
  docker info >/dev/null 2>&1 || die "cannot use Docker: is it running? You may need sudo"
}

# wait_for_restart <time>: after the cluster was stopped, wait until every pod
# has started again since <time> and is ready. Kubernetes keeps showing the old
# "ready" for a while, so asking only for readiness is not enough.
wait_for_restart() {
  local waiting=""
  for _ in $(seq 90); do
    waiting="$(kubectl get pods -A -o json 2>/dev/null | python3 -I -c '
import json, sys
since = sys.argv[1][:19]  # 2026-01-31T12:00:00, which sorts as text
for pod in json.load(sys.stdin)["items"]:
    status = pod["status"]
    if status.get("phase") == "Succeeded":
        continue
    ready = any(c["type"] == "Ready" and c["status"] == "True" for c in status.get("conditions", []))
    started = [c["state"].get("running", {}).get("startedAt", "") for c in status.get("containerStatuses", [])]
    if not ready or not started or min(started)[:19] < since:
        print(pod["metadata"]["name"])
' "$1" 2>/dev/null)" && [[ -z $waiting ]] && return
    sleep 2
  done
  log "still not ready, continuing anyway: ${waiting//$'\n'/ }"
}

# When run with sudo, give the state files back to the user who called it, so
# looking at the testbed later does not need sudo.
share_state() {
  if ((EUID == 0)) && [[ -n ${SUDO_UID:-} ]]; then chown -R "$SUDO_UID:$SUDO_GID" "$STATE_DIR"; fi
}

# helm_install <release> <namespace> <"chart|repo|version"> [values-file]
# Idempotent: install or upgrade, wait for resources to be ready.
helm_install() {
  local release=$1 ns=$2 spec=$3 values=${4:-}
  local chart repo version
  IFS='|' read -r chart repo version <<<"$spec"
  log "helm: $release ($chart $version) -> namespace $ns"
  local args=(upgrade --install "$release" "$chart" --repo "$repo" --version "$version"
    --namespace "$ns" --create-namespace --wait --timeout 10m)
  [[ -n $values ]] && args+=(--values "$TESTBED_DIR/values/$values")
  helm "${args[@]}"
}

# forward <namespace> <service> <local port> <service port>: reach a service on
# localhost until the calling script ends.
FORWARDS=()
trap '((${#FORWARDS[@]} == 0)) || kill "${FORWARDS[@]}" 2>/dev/null || true' EXIT
forward() {
  if (exec 3<>"/dev/tcp/127.0.0.1/$3") 2>/dev/null; then
    die "port $3 is already in use: is testbed-open running in another terminal?"
  fi
  kubectl -n "$1" port-forward "svc/$2" "$3:$4" >/dev/null 2>&1 &
  FORWARDS+=($!)
  for _ in $(seq 50); do
    (exec 3<>"/dev/tcp/127.0.0.1/$3") 2>/dev/null && return
    sleep 0.2
  done
  die "cannot reach $1/$2 on port $3"
}

# render <file>: substitute the listed ${VAR} placeholders, nothing else.
# CONFIG_HASH is a checksum of the file itself.
render() {
  MIMIR_IMAGE=$MIMIR_IMAGE OTEL_COLLECTOR_IMAGE=$OTEL_COLLECTOR_IMAGE TENANT=$TENANT \
    CONFIG_HASH="$(sha256sum "$1" | cut -c1-16)" \
    envsubst '${MIMIR_IMAGE} ${OTEL_COLLECTOR_IMAGE} ${TENANT} ${CONFIG_HASH}' <"$1"
}
