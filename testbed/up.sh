#!/usr/bin/env bash
# Create (or converge) the local testbed. Safe to re-run.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require docker kind kubectl helm envsubst python3
require_docker

# A new testbed downloads about 5 GB of images.
docker_dir="$(docker info --format '{{.DockerRootDir}}')"
free_gb=$(($(df --output=avail -k "$docker_dir" | tail -1) / 1024 / 1024))
if ! cluster_exists && ((free_gb < 6)); then
  die "only $free_gb GB free on the drive with $docker_dir; the testbed needs 6 GB"
fi

# 1. Cluster -------------------------------------------------------------------
if cluster_exists; then
  log "kind cluster $CLUSTER exists"
  node="$CLUSTER-control-plane"
  if [[ "$(docker inspect --format '{{.State.Running}}' "$node")" != true ]]; then
    log "it was stopped (testbed-stop or a reboot); starting it"
    docker start "$node" >/dev/null
    resumed="$(docker inspect --format '{{.State.StartedAt}}' "$node")"
  fi
  kind export kubeconfig --name "$CLUSTER" --kubeconfig "$KUBECONFIG" >/dev/null
else
  log "creating kind cluster $CLUSTER ($KIND_NODE_IMAGE)"
  kind create cluster --name "$CLUSTER" --image "$KIND_NODE_IMAGE" \
    --config "$TESTBED_DIR/kind.yaml" --kubeconfig "$KUBECONFIG" --wait 120s
fi
share_state
for _ in $(seq 60); do kubectl get --raw=/readyz >/dev/null 2>&1 && break; sleep 1; done
if [[ -n ${resumed:-} ]]; then
  log "waiting for everything to start again (about a minute)"
  wait_for_restart "$resumed"
fi
kubectl apply -f "$TESTBED_DIR/manifests/namespaces.yaml"

# 2. CRDs the Target Allocator reads (ServiceMonitor, PodMonitor, ...) ---------
helm_install prometheus-operator-crds kube-system "$CHART_PROM_CRDS"

# 3. OpenTelemetry Operator ----------------------------------------------------
helm_install opentelemetry-operator opentelemetry-operator-system "$CHART_OTEL_OPERATOR" otel-operator.yaml

# 4. Backends -------------------------------------------------------------------
log "mimir ($MIMIR_IMAGE)"
render "$TESTBED_DIR/manifests/mimir.yaml" | kubectl apply -f -
# Kubernetes does not replace a pod that never became ready, so remove a broken one.
if [[ "$(kubectl -n mimir get pod mimir-0 -o jsonpath='{.status.containerStatuses[0].ready}' 2>/dev/null)" == false ]]; then
  kubectl -n mimir delete pod mimir-0
fi
kubectl -n mimir rollout status statefulset/mimir --timeout=5m

helm_install loki loki "$CHART_LOKI" loki.yaml
helm_install grafana grafana "$CHART_GRAFANA" grafana.yaml

# 5. Metrics about the cluster and this computer --------------------------------
helm_install kube-state-metrics monitoring "$CHART_KUBE_STATE_METRICS" kube-state-metrics.yaml
helm_install node-exporter monitoring "$CHART_NODE_EXPORTER" node-exporter.yaml

# 6. Collectors + what they scrape ---------------------------------------------
log "otel collectors (agent DaemonSet + Target Allocator, gateway)"
render "$TESTBED_DIR/manifests/otel-collectors.yaml" | kubectl apply -f -
kubectl apply -f "$TESTBED_DIR/manifests/servicemonitors.yaml"
render "$TESTBED_DIR/manifests/logs-collector.yaml" | kubectl apply -f -

# The operator creates these asynchronously; wait for them to exist, then be ready.
for obj in deployment/gateway-collector deployment/agent-targetallocator daemonset/agent-collector daemonset/logs-collector; do
  for _ in $(seq 60); do kubectl -n otel get "$obj" >/dev/null 2>&1 && break; sleep 2; done
  kubectl -n otel rollout status "$obj" --timeout=5m
done

"$TESTBED_DIR/load.sh"

log "testbed is up"
"$TESTBED_DIR/status.sh"
