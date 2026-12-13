#!/usr/bin/env bash
# Create (or converge) the local testbed. Safe to re-run.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require docker kind kubectl helm envsubst
docker info >/dev/null 2>&1 || die "docker is not running"

# 1. Cluster -------------------------------------------------------------------
if cluster_exists; then
  log "kind cluster $CLUSTER exists; refreshing kubeconfig"
  kind export kubeconfig --name "$CLUSTER" --kubeconfig "$KUBECONFIG" >/dev/null
else
  log "creating kind cluster $CLUSTER ($KIND_NODE_IMAGE)"
  kind create cluster --name "$CLUSTER" --image "$KIND_NODE_IMAGE" \
    --config "$TESTBED_DIR/kind.yaml" --kubeconfig "$KUBECONFIG" --wait 120s
fi
kubectl apply -f "$TESTBED_DIR/manifests/namespaces.yaml"

# 2. CRDs the Target Allocator reads (ServiceMonitor, PodMonitor, ...) ---------
helm_install prometheus-operator-crds kube-system "$CHART_PROM_CRDS"

# 3. OpenTelemetry Operator ----------------------------------------------------
helm_install opentelemetry-operator opentelemetry-operator-system "$CHART_OTEL_OPERATOR" otel-operator.yaml

# 4. Backends -------------------------------------------------------------------
log "mimir ($MIMIR_IMAGE)"
render "$TESTBED_DIR/manifests/mimir.yaml" | kubectl apply -f -
kubectl -n mimir rollout status statefulset/mimir --timeout=5m

helm_install loki loki "$CHART_LOKI" loki.yaml
helm_install grafana grafana "$CHART_GRAFANA" grafana.yaml

# 5. Collectors + what they scrape ---------------------------------------------
log "otel collectors (agent DaemonSet + Target Allocator, gateway)"
render "$TESTBED_DIR/manifests/otel-collectors.yaml" | kubectl apply -f -
kubectl apply -f "$TESTBED_DIR/manifests/servicemonitors.yaml"

# The operator creates these asynchronously; wait for them to exist, then be ready.
for obj in deployment/gateway-collector deployment/agent-targetallocator daemonset/agent-collector; do
  for _ in $(seq 60); do kubectl -n otel get "$obj" >/dev/null 2>&1 && break; sleep 2; done
  kubectl -n otel rollout status "$obj" --timeout=5m
done

log "testbed is up"
"$TESTBED_DIR/status.sh"
