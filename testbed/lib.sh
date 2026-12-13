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

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31mERROR:\033[0m %s\n' "$*" >&2; exit 1; }

require() {
  local missing=()
  for t in "$@"; do command -v "$t" >/dev/null || missing+=("$t"); done
  ((${#missing[@]} == 0)) || die "missing tools: ${missing[*]}"
}

cluster_exists() { kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; }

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

# render <file>: substitute ${VAR} placeholders from versions.env, nothing else.
render() {
  MIMIR_IMAGE=$MIMIR_IMAGE OTEL_COLLECTOR_IMAGE=$OTEL_COLLECTOR_IMAGE TENANT=$TENANT \
    envsubst '${MIMIR_IMAGE} ${OTEL_COLLECTOR_IMAGE} ${TENANT}' <"$1"
}
